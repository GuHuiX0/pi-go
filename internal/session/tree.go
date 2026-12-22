package session

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/llm"
)

// The journal is in creation order. entries is the active root-to-leaf path
// used by the model, compaction, transcript, counters and independent forks.
// The empty ID is a virtual root, including after undoing the first prompt.
type entryTree struct {
	nodes       []Entry
	index       map[string]int
	leaf        string
	hasHistory  bool
	pairedCalls map[string]bool
}

func (t *entryTree) add(e Entry) {
	if t.index == nil {
		t.index = make(map[string]int)
	}
	if e.ParentEntryID != "" && isToolPair(t.nodes[t.index[e.ParentEntryID]], e) {
		if t.pairedCalls == nil {
			t.pairedCalls = make(map[string]bool)
		}
		t.pairedCalls[e.ParentEntryID] = true
	}
	t.index[e.ID] = len(t.nodes)
	t.nodes = append(t.nodes, e)
	t.leaf = e.ID
	if e.Type != EntryConfig {
		t.hasHistory = true
	}
}

// Replay in one pass. Parents must already exist, so cycles are impossible.
// Older linear logs lack parent_entry_id and continue from the previous entry.
// A cursor record refers to the selected entry, never becoming a node itself.
func (t *entryTree) replay(e Entry) error {
	if e.ParentEntryID != "" {
		if _, ok := t.index[e.ParentEntryID]; !ok {
			return fmt.Errorf("unknown parent entry %q", e.ParentEntryID)
		}
	}
	if e.Type == EntryLeaf {
		t.leaf = e.ParentEntryID
		return nil
	}
	if _, ok := t.index[e.ID]; ok {
		return fmt.Errorf("duplicate entry %q", e.ID)
	}
	if e.ParentEntryID == "" {
		e.ParentEntryID = t.leaf
	}
	t.add(e)
	return nil
}

func (s *Store) rebuildPathLocked() {
	path := s.entries[:0]
	for id := s.tree.leaf; id != ""; {
		e := s.tree.nodes[s.tree.index[id]]
		path = append(path, e)
		id = e.ParentEntryID
	}
	slices.Reverse(path)
	s.entries = path
	s.recomputeStatsLocked()
}

func isToolCall(e Entry) bool {
	return e.Type == EntryContent && e.Content != nil && e.Content.Role == genai.RoleModel && len(llm.ContentFunctionCalls(e.Content)) != 0
}

func isToolPair(call, result Entry) bool {
	return result.Type == EntryContent && result.Content != nil && llm.IsFunctionResponseContent(result.Content) && isToolCall(call)
}

// LeafID identifies the current path. The root has an empty ID.
func (s *Store) LeafID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tree.leaf
}

// Persist before publishing the new path. A failed or stale write must leave
// the live conversation exactly where it was.
func (s *Store) moveLeafLocked(id string) error {
	if id == s.tree.leaf {
		return nil
	}
	if id != "" {
		if _, ok := s.tree.index[id]; !ok {
			return fmt.Errorf("unknown entry %q", id)
		}
		if s.tree.pairedCalls[id] {
			return errors.New("select the tool result to keep the call and response together")
		}
	}
	if s.filePath != "" {
		marker := Entry{Type: EntryLeaf, ID: NewID(), ParentEntryID: id, Timestamp: time.Now().UTC()}
		if err := s.persistLocked(marker); err != nil {
			return err
		}
	}
	s.tree.leaf = id
	s.rebuildPathLocked()
	return nil
}

// SelectLeaf resumes any saved path in the same session. Reject stale views
// (e.g. another browser tab appended a turn since the tree was fetched).
func (s *Store) SelectLeaf(id, fromID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fromID != s.tree.leaf {
		return errors.New("conversation changed, refresh history before switching")
	}
	return s.moveLeafLocked(id)
}

// HasHistory includes inactive branches, even if the current path is empty.
func (s *Store) HasHistory() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tree.hasHistory
}

// HistoryNode omits full prompts, attachments, tool payloads and thoughts.
type HistoryNode struct {
	ID         string `json:"id"`
	ParentID   string `json:"parentId"`
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	PairedCall bool   `json:"pairedCall,omitempty"`
}

type HistoryTree struct {
	LeafID string        `json:"leafId"`
	Nodes  []HistoryNode `json:"nodes"`
}

// History returns all paths, independent of the transcript's loaded window.
func (s *Store) History() HistoryTree {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := HistoryTree{LeafID: s.tree.leaf, Nodes: make([]HistoryNode, len(s.tree.nodes))}
	for i, e := range s.tree.nodes {
		n := HistoryNode{ID: e.ID, ParentID: e.ParentEntryID, Kind: string(e.Type)}
		switch {
		case e.Content != nil:
			n.Kind = "assistant"
			switch {
			case llm.IsFunctionResponseContent(e.Content):
				n.Kind, n.Label = "result", "Tool results"
			case e.Content.Role == genai.RoleUser:
				n.Kind = "user"
			case isToolCall(e):
				n.PairedCall = s.tree.pairedCalls[e.ID]
				for _, c := range llm.ContentFunctionCalls(e.Content) {
					if n.Label != "" {
						n.Label += ", "
					}
					n.Label += c.Name
					if len(n.Label) >= 96 {
						break
					}
				}
			}
			if n.Label == "" {
				for _, p := range e.Content.Parts {
					if p != nil && !p.Thought && p.Text != "" {
						n.Label = p.Text
						break
					}
				}
			}
		case e.Bash != nil:
			n.Label = e.Bash.Command
		case e.Compaction != nil:
			n.Label = e.Compaction.Summary
		case e.Config != nil:
			n.Label = e.Config.Model + " " + string(e.Config.ThinkingLevel)
		}
		n.Label = historyLabel(n.Label)
		out.Nodes[i] = n
	}
	return out
}

func historyLabel(text string) string {
	// Bound work even for very large model messages.
	r := []rune(strings.Join(strings.Fields(text[:min(len(text), 512)]), " "))
	if len(r) > 96 {
		return string(r[:95]) + "…"
	}
	return string(r)
}
