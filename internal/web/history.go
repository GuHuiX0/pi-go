package web

import (
	"net/http"
	"strconv"
	"strings"
)

const (
	historyWindow     = 120
	deferredBodyBytes = 4096
)

func (t *webTranscript) page(start, limit int) []ViewItem {
	if start >= len(t.items) || limit <= 0 {
		return []ViewItem{}
	}
	n := min(len(t.items)-start, limit)
	out := make([]ViewItem, n)
	for i := range out {
		v := t.items[start+i].materialize()
		if (v.ToolDone && len(v.ToolOutput)+len(v.ToolDiff) > deferredBodyBytes) ||
			(v.BashDone && len(v.BashOutput) > deferredBodyBytes) {
			v.Deferred = true
			v.ToolOutput = ""
			v.ToolDiff = ""
			v.BashOutput = ""
		}
		out[i] = v
	}
	return out
}

type historyMatch struct {
	ID          string `json:"id"`
	Index       int    `json:"index"`
	OpenThought bool   `json:"openThought,omitempty"`
	OpenBox     bool   `json:"openBox,omitempty"`
}

// findHistory searches the transcript text outside Server.mu in small batches,
// aborting with 409 if a concurrent reload alters the transcript generation.
func (s *Server) findHistory(w http.ResponseWriter, r *http.Request, q string) {
	hits := make([]historyMatch, 0)
	has := func(v string) bool { return strings.Contains(strings.ToLower(v), q) }

	s.mu.Lock()
	total, gen := len(s.transcript.items), s.historyGen
	s.mu.Unlock()

	var batch [64]ViewItem
	for off := 0; off < total; off += len(batch) {
		if r.Context().Err() != nil {
			return
		}
		end := min(total-off, len(batch))
		s.mu.Lock()
		if gen != s.historyGen || len(s.transcript.items) < total {
			s.mu.Unlock()
			writeJSONError(w, http.StatusConflict, "history changed")
			return
		}
		for i := 0; i < end; i++ {
			batch[i] = s.transcript.items[off+i].materialize()
		}
		s.mu.Unlock()

		for i, v := range batch[:end] {
			text := has(v.Text) || has(v.ToolName) || has(v.ToolArg) || has(v.BashCmd)
			thought := has(v.Thought)
			box := has(v.ToolOutput) || has(v.ToolDiff) || has(v.ToolCmd) || has(v.BashOutput) || has(v.CompactSummary)
			if text || thought || box {
				hits = append(hits, historyMatch{
					ID:          v.ID,
					Index:       off + i,
					OpenThought: thought && !text,
					OpenBox:     box,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, hits)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if needle := strings.ToLower(strings.TrimSpace(q.Get("find"))); needle != "" {
		s.findHistory(w, r, needle)
		return
	}

	start, _ := strconv.Atoi(q.Get("start"))
	id, entry := q.Get("item"), q.Get("entry")

	s.mu.Lock()
	t := &s.transcript
	n := len(t.items)
	if id != "" || entry != "" {
		found := false
		for i := range t.items {
			v := &t.items[i].item
			if id != "" && v.ID == id {
				item := t.items[i].materialize()
				s.mu.Unlock()
				writeJSON(w, http.StatusOK, item)
				return
			}
			if entry != "" && (v.EntryID == entry || v.ResponseEntryID == entry) {
				start = i - historyWindow/2
				found = true
				break
			}
		}
		if !found {
			s.mu.Unlock()
			writeJSONError(w, http.StatusNotFound, "item no longer present")
			return
		}
	}

	limit := historyWindow
	if q.Has("around") {
		i, err := strconv.Atoi(q.Get("around"))
		if err != nil || i < 0 || i >= n {
			s.mu.Unlock()
			writeJSONError(w, http.StatusBadRequest, "invalid position")
			return
		}
		limit = 48
		start = i - limit/2
	}

	start = max(0, min(start, max(n-limit, 0)))
	page := t.page(start, limit)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": page, "start": start, "total": n})
}
