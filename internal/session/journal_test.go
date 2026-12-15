package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pi-go/internal/llm"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	d := t.TempDir()
	s, err := New(d, d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func reopenTestStore(t *testing.T, s *Store) *Store {
	t.Helper()
	x, err := Open(s.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func saveTestMessage(t *testing.T, s *Store, text string) string {
	t.Helper()
	id, err := s.AppendContent(llm.UserContent(text), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestOpenRecoversTornTailAndPreservesPartial(t *testing.T) {
	s := newTestStore(t)
	saveTestMessage(t, s, "old")

	f, err := os.OpenFile(s.FilePath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(`{"type":"content",`); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := reopenTestStore(t, s)
	if !strings.Contains(reopened.RecoveryNotice(), ".partial-") {
		t.Fatalf("expected recovery notice mentioning .partial- backup, got %q", reopened.RecoveryNotice())
	}
	matches, err := filepath.Glob(s.FilePath() + ".partial-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 .partial backup file, got %v err=%v", matches, err)
	}

	id := saveTestMessage(t, reopened, "first after restart")
	saveTestMessage(t, reopened, "second after restart")
	final := reopenTestStore(t, reopened)
	for _, e := range final.Entries() {
		if e.ID == id {
			return
		}
	}
	t.Fatalf("acknowledged entry disappeared: in-memory=%d reopened=%d", len(reopened.Entries()), len(final.Entries()))
}

func TestStaleWriterRejectedWithConflict(t *testing.T) {
	a := newTestStore(t)
	keep := saveTestMessage(t, a, "keep")
	saveTestMessage(t, a, "old")
	b := reopenTestStore(t, a)
	id := saveTestMessage(t, a, "new")

	if _, err := b.RewindTo(keep, CutAfter, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	c := reopenTestStore(t, a)
	for _, e := range c.Entries() {
		if e.ID == id {
			return
		}
	}
	t.Fatalf("other writer append lost: a=%d b=%d c=%d", len(a.Entries()), len(b.Entries()), len(c.Entries()))
}

func TestRejectsOversizedRecord(t *testing.T) {
	s := newTestStore(t)
	_, err := s.AppendContent(llm.UserContent(strings.Repeat("x", 33<<20)), "", "", nil)
	if err == nil {
		t.Fatal("expected oversized record append to fail")
	}
}

func TestRepairsMissingTrailingNewlineAndRejectsInteriorCorruption(t *testing.T) {
	s := newTestStore(t)
	saveTestMessage(t, s, "hello")
	p := s.FilePath()

	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(p, int64(len(b)-1)); err != nil {
		t.Fatal(err)
	}

	a := reopenTestStore(t, s)
	saveTestMessage(t, a, "next")
	if got := len(reopenTestStore(t, a).Entries()); got != 2 {
		t.Fatalf("expected 2 entries after missing-newline repair, got %d", got)
	}

	if err = os.WriteFile(p, append(b, []byte("bad\n{}\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(p); err == nil {
		t.Fatal("expected interior corruption to fail Open")
	}
}

func TestRunLeaseBlocksOtherStoreAndDelete(t *testing.T) {
	a := newTestStore(t)
	saveTestMessage(t, a, "first")
	b := reopenTestStore(t, a)

	release, err := a.BeginRun()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.AppendConfig("test", "low"); err == nil {
		t.Fatal("expected external append during run lease to fail")
	}
	if _, err = DeleteSession(a.CWD(), a.CWD(), a.ID()); err == nil {
		t.Fatal("expected delete during run lease to fail")
	}
	saveTestMessage(t, a, "next")
	release()

	if _, err = b.AppendConfig("test", "low"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict after release, got %v", err)
	}
}

func TestRunLeaseAcrossProcesses(t *testing.T) {
	const key = "PI_GO_TEST_CHILD_LOG"
	if path := os.Getenv(key); path != "" {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("PI_GO_TEST_BUSY") == "1" {
			if release, err := s.BeginRun(); err == nil {
				release()
				t.Fatal("two processes acquired the same lease")
			}
			return
		}
		if _, err := s.BeginRun(); err != nil {
			t.Fatal(err)
		}
		saveTestMessage(t, s, "child")
		return
	}

	s := newTestStore(t)
	saveTestMessage(t, s, "parent")
	runChild := func(busy string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestRunLeaseAcrossProcesses$")
		cmd.Env = append(os.Environ(), key+"="+s.FilePath(), "PI_GO_TEST_BUSY="+busy)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}

	release, err := s.BeginRun()
	if err != nil {
		t.Fatal(err)
	}
	runChild("1")
	release()
	runChild("0")

	s = reopenTestStore(t, s)
	if len(s.Entries()) != 2 {
		t.Fatalf("expected 2 entries after child append, got %d", len(s.Entries()))
	}
	release, err = s.BeginRun()
	if err != nil {
		t.Fatal(err)
	}
	release()
}
