package session

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"

	"google.golang.org/genai"

	"pi-go/internal/llm"
)

func assertPath(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	var got []string
	s.ForEachEntry(func(e Entry) bool {
		got = append(got, e.ID)
		return true
	})
	leaf := ""
	if len(ids) > 0 {
		leaf = ids[len(ids)-1]
	}
	if !slices.Equal(got, ids) || s.History().LeafID != leaf || s.Stats().EntryCount != len(ids) {
		t.Fatalf("path=%v leaf=%q, want %v", got, s.History().LeafID, ids)
	}
}

func TestRewindKeepsSiblingPathsAcrossRestart(t *testing.T) {
	s := newTestStore(t)
	a := saveTestMessage(t, s, "shared")
	b := saveTestMessage(t, s, "original prompt")
	c, err := s.AppendContent(genai.NewContentFromText("old answer", genai.RoleModel), "old-model", "stop", &llm.Usage{TotalTokens: 50})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	prev, err := s.InspectRewind(b, CutBefore, nil)
	if err != nil || prev.RestoredText != "original prompt" || prev.RemovedEntries != 2 {
		t.Fatalf("preview = %+v, %v", prev, err)
	}
	assertPath(t, s, a, b, c)
	if got, err := s.RewindTo(b, CutBefore, nil); got != prev || err != nil {
		t.Fatalf("rewind = %+v, %v", got, err)
	}
	after, err := os.ReadFile(s.FilePath())
	if err != nil || !bytes.HasPrefix(after, before) || bytes.Count(after[len(before):], []byte("\n")) != 1 {
		t.Fatalf("rewind must only append one cursor record: %v", err)
	}
	s = reopenTestStore(t, s)
	assertPath(t, s, a)
	d := saveTestMessage(t, s, "new prompt")
	e, err := s.AppendCompaction(CompactionRecord{Summary: "new summary", FirstKeptID: d})
	if err != nil {
		t.Fatal(err)
	}
	s = reopenTestStore(t, s)
	assertPath(t, s, a, d, e)
	tree := s.History()
	if len(tree.Nodes) != 5 || tree.Nodes[1].ParentID != a || tree.Nodes[3].ParentID != a ||
		!s.BuildContext().HasCompaction || s.Stats().TotalUsage.TotalTokens != 0 {
		t.Fatalf("incorrect branch state: %+v", tree)
	}
	if err := s.SelectLeaf(c, e); err != nil {
		t.Fatal(err)
	}
	s = reopenTestStore(t, s)
	assertPath(t, s, a, b, c)
	api := s.BuildAPIContents()
	// PrepareContentsForAPI merges consecutive user messages into one turn.
	if len(api) != 2 || llm.ContentText(api[0]) != "sharedoriginal prompt" || llm.ContentText(api[1]) != "old answer" ||
		s.BuildContext().HasCompaction || s.Stats().TotalUsage.TotalTokens != 50 {
		t.Fatalf("incorrect model context on original: %+v", s.BuildContext())
	}
	fork, err := s.Fork("")
	if err != nil {
		t.Fatal(err)
	}
	fork = reopenTestStore(t, fork)
	assertPath(t, fork, a, b, c)
	if fork.ParentID() != s.ID() || len(fork.History().Nodes) != 3 || fork.SelectLeaf(e, c) == nil {
		t.Fatal("independent fork included a sibling")
	}
	if err := s.SelectLeaf(e, c); err != nil {
		t.Fatal(err)
	}
	assertPath(t, s, a, d, e)
	if api := s.BuildAPIContents(); len(api) != 1 || llm.ContentText(api[0]) != FormatCompactionContextMessage(*s.Entries()[2].Compaction)+"new prompt" {
		t.Fatalf("incorrect compacted context: %+v", api)
	}
}

func TestLegacyLogUndoRootAndStaleSelection(t *testing.T) {
	s := newTestStore(t)
	const old = `{"type":"session","id":"old","version":2,"cwd":"x"}
{"type":"content","id":"a","content":{"role":"user","parts":[{"text":"hello"}]}}
{"type":"content","id":"b","content":{"role":"model","parts":[{"text":"answer"}]}}
`
	if err := os.WriteFile(s.FilePath(), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	s = reopenTestStore(t, s)
	assertPath(t, s, "a", "b")
	if n, err := s.UndoLastTurn(); err != nil || n != 2 {
		t.Fatalf("undo = %d, %v", n, err)
	}
	s = reopenTestStore(t, s)
	assertPath(t, s)
	if !s.HasHistory() {
		t.Fatal("saved path missing at root")
	}
	c := saveTestMessage(t, s, "different start")
	s = reopenTestStore(t, s)
	assertPath(t, s, c)
	if s.SelectLeaf("b", "a") == nil || s.SelectLeaf("missing", c) == nil {
		t.Fatal("accepted stale or missing target")
	}
	assertPath(t, s, c)
	stale := reopenTestStore(t, s)
	if err := s.SelectLeaf("b", c); err != nil {
		t.Fatal(err)
	}
	if err := stale.SelectLeaf("", c); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale move error = %v", err)
	}
	assertPath(t, stale, c)
	s = reopenTestStore(t, s)
	assertPath(t, s, "a", "b")
	if err := s.SelectLeaf("", "b"); err != nil {
		t.Fatal(err)
	}
	assertPath(t, reopenTestStore(t, s))
}

func TestTreeRejectsMalformedLinks(t *testing.T) {
	for _, line := range []string{
		`{"type":"content","id":"dup"}`,
		`{"type":"leaf","id":"cursor","parent_entry_id":"gone"}`,
		`{"type":"bash","id":"loop","parent_entry_id":"loop"}`,
	} {
		s := newTestStore(t)
		log := "{\"type\":\"session\",\"id\":\"s\"}\n{\"type\":\"content\",\"id\":\"dup\"}\n" + line + "\n"
		if err := os.WriteFile(s.FilePath(), []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(s.FilePath()); err == nil {
			t.Fatalf("accepted malformed tree: %s", line)
		}
	}
}

func TestHistoryPreservesToolBoundaryInMemory(t *testing.T) {
	s := NewMemory(t.TempDir())
	a := saveTestMessage(t, s, "read")
	call := &genai.FunctionCall{ID: "c1", Name: "read"}
	m, err := s.AppendContent(genai.NewContentFromParts([]*genai.Part{{FunctionCall: call}}, genai.RoleModel), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.AppendContent(genai.NewContentFromParts([]*genai.Part{llm.NewFunctionResponsePart(call, "ok", nil)}, genai.RoleUser), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b := saveTestMessage(t, s, "later")
	if _, err := s.RewindTo(m, CutAfter, nil); err != nil {
		t.Fatal(err)
	}
	assertPath(t, s, a, m, r)
	if s.SelectLeaf(m, r) == nil || !s.History().Nodes[1].PairedCall {
		t.Fatal("allowed an unpaired tool call")
	}
	if _, err := s.RewindTo(r, CutBefore, nil); err != nil {
		t.Fatal(err)
	}
	assertPath(t, s, a)
	if err := s.SelectLeaf(b, a); err != nil {
		t.Fatal(err)
	}
	assertPath(t, s, a, m, r, b)
}
