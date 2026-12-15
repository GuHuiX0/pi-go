package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHistoryWindowFindAndLazyBody(t *testing.T) {
	s := &Server{}
	for i := 0; i < 5000; i++ {
		s.transcript.appendUser(fmt.Sprint(i), fmt.Sprintf("row %d.", i), nil)
	}
	v := ViewItem{
		ID:         "tool-1",
		Kind:       "tool",
		ToolDone:   true,
		ToolOutput: strings.Repeat("x", 8192),
	}
	s.transcript.items = append(s.transcript.items, liveItem{item: v})

	page := s.transcript.snapshot()
	if len(page) != historyWindow || !page[historyWindow-1].Deferred || page[historyWindow-1].ToolOutput != "" {
		t.Fatalf("expected %d-item snapshot with deferred tool output, got len=%d last=%+v", historyWindow, len(page), page[len(page)-1])
	}

	get := func(query string, dst any) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleHistory(w, httptest.NewRequest(http.MethodGet, "/api/history?"+query, nil))
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatalf("GET /api/history?%s failed: code=%d body=%s", query, w.Code, w.Body.String())
		}
	}

	var hits []historyMatch
	get("find=ROW%200.", &hits)
	if len(hits) != 1 || hits[0].Index != 0 {
		t.Fatalf("expected 1 hit at index 0, got %+v", hits)
	}

	var p struct {
		Items []ViewItem `json:"items"`
	}
	get("around=0", &p)
	if len(p.Items) != 48 || p.Items[0].ID != hits[0].ID {
		t.Fatalf("expected 48-card page starting at hit, got len=%d first=%+v", len(p.Items), p.Items[0])
	}

	var full ViewItem
	get("item=tool-1", &full)
	if full.ToolOutput != v.ToolOutput || full.Deferred {
		t.Fatalf("expected full un-deferred tool output, got len=%d deferred=%v", len(full.ToolOutput), full.Deferred)
	}
}

func TestSlowSubscriberEviction(t *testing.T) {
	b := newSSEBroker()
	slow := b.registerLocked()
	b.broadcastRawLocked("tool", make([]byte, 5<<20))
	fast := b.registerLocked()
	b.broadcastRawLocked("tool", make([]byte, 4<<20))

	select {
	case <-slow.dropped:
	default:
		t.Fatal("expected slow subscriber to be dropped after exceeding 8 MiB backlog")
	}
	if len(b.subs) != 1 || len(fast.ch) != 1 {
		t.Fatalf("unexpected broker state: subs=%d fast_ch=%d", len(b.subs), len(fast.ch))
	}
}
