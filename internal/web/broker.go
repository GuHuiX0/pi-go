package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	sseSubscriberBuffer = 1024
	sseKeepalivePeriod  = 20 * time.Second
	deltaCoalesceWindow = 16 * time.Millisecond
)

type sseMessage struct {
	event string
	data  []byte
}

type subscriber struct {
	ch chan sseMessage
}

type pendingAssistantDelta struct {
	id    string
	kind  string
	buf   strings.Builder
	timer *time.Timer
}

// sseBroker manages connected SSE subscribers and 16ms delta coalescing.
// All *Locked methods must be called while holding Server.mu so subscriber registration,
// pending delta flushes, and snapshot captures stay strictly linearized.
type sseBroker struct {
	subs         map[*subscriber]struct{}
	pendingDelta pendingAssistantDelta
}

func newSSEBroker() *sseBroker {
	return &sseBroker{
		subs: make(map[*subscriber]struct{}),
	}
}

// registerLocked flushes any pending coalesced deltas to existing subscribers BEFORE adding
// the newcomer so the newcomer's atomic snapshot never duplicates an already-included delta.
func (b *sseBroker) registerLocked() *subscriber {
	b.flushDeltaLocked()
	sub := &subscriber{ch: make(chan sseMessage, sseSubscriberBuffer)}
	b.subs[sub] = struct{}{}
	return sub
}

func (b *sseBroker) unregisterLocked(sub *subscriber) {
	if _, exists := b.subs[sub]; exists {
		delete(b.subs, sub)
		close(sub.ch)
	}
}

func (b *sseBroker) closeAllLocked() {
	b.stopPendingDeltaLocked()
	for sub := range b.subs {
		close(sub.ch)
		delete(b.subs, sub)
	}
}

func (b *sseBroker) queueDeltaLocked(id, kind, delta string, onTimer func()) {
	if delta == "" || len(b.subs) == 0 {
		return
	}
	if b.pendingDelta.buf.Len() > 0 && (b.pendingDelta.id != id || b.pendingDelta.kind != kind) {
		b.flushDeltaLocked()
	}
	b.pendingDelta.id = id
	b.pendingDelta.kind = kind
	b.pendingDelta.buf.WriteString(delta)
	if b.pendingDelta.timer == nil {
		b.pendingDelta.timer = time.AfterFunc(deltaCoalesceWindow, onTimer)
	}
}

func (b *sseBroker) stopPendingDeltaLocked() {
	if b.pendingDelta.timer != nil {
		b.pendingDelta.timer.Stop()
		b.pendingDelta.timer = nil
	}
	b.pendingDelta.id = ""
	b.pendingDelta.kind = ""
	b.pendingDelta.buf.Reset()
}

type deltaPayload struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Delta string `json:"delta"`
}

func (b *sseBroker) flushDeltaLocked() {
	if b.pendingDelta.timer != nil {
		b.pendingDelta.timer.Stop()
		b.pendingDelta.timer = nil
	}
	if b.pendingDelta.buf.Len() == 0 {
		b.pendingDelta.id = ""
		b.pendingDelta.kind = ""
		return
	}
	id := b.pendingDelta.id
	kind := b.pendingDelta.kind
	delta := b.pendingDelta.buf.String()
	b.pendingDelta.id = ""
	b.pendingDelta.kind = ""
	b.pendingDelta.buf.Reset()

	if len(b.subs) == 0 {
		return
	}
	data, err := json.Marshal(deltaPayload{
		ID:    id,
		Kind:  kind,
		Delta: delta,
	})
	if err != nil {
		return
	}
	b.broadcastRawLocked("assistant_delta", data)
}

func (b *sseBroker) broadcastLocked(event string, payload any) {
	b.flushDeltaLocked()
	if len(b.subs) == 0 {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	b.broadcastRawLocked(event, data)
}

func (b *sseBroker) broadcastPreMarshaledLocked(event string, data []byte) {
	b.flushDeltaLocked()
	if len(b.subs) == 0 || len(data) == 0 {
		return
	}
	b.broadcastRawLocked(event, data)
}

func (b *sseBroker) broadcastRawLocked(event string, data []byte) {
	if len(b.subs) == 0 {
		return
	}
	msg := sseMessage{event: event, data: data}
	for sub := range b.subs {
		select {
		case sub.ch <- msg:
		default:
			// Slow subscriber: drop cleanly so agent execution is never blocked;
			// EventSource will reconnect and receive a fresh atomic snapshot.
			close(sub.ch)
			delete(b.subs, sub)
		}
	}
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, event string, data []byte) bool {
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}
	flusher.Flush()
	return true
}
