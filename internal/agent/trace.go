package agent

import (
	"context"
	"errors"
	"time"

	"pi-go/internal/session"
)

// Only the scheduling goroutine advances the dependency frontier. Workers
// measure offsets against the same monotonic clock, never browser wall time.
type runTrace struct {
	id    string
	start time.Time
	deps  []string
}

func newTrace(id string) *runTrace {
	return &runTrace{id: id, start: time.Now()}
}

func (t *runTrace) offset() float64 {
	return float64(time.Since(t.start)) / float64(time.Millisecond)
}

func (t *runTrace) queue(parent string) session.Span {
	return session.Span{
		RunID: t.id, ID: session.NewID(), ParentID: parent, DependsOn: t.deps,
		Epoch: t.start.UnixMilli(), Queued: t.offset(), Status: "queued",
	}
}

// Send immutable copies. The broker may still be encoding a snapshot while
// a worker starts or finishes the corresponding operation.
func (t *runTrace) begin(s *session.Span) *session.Span {
	s.Start, s.Status = t.offset(), "running"
	v := *s
	return &v
}

func (t *runTrace) finish(s *session.Span, err error) *session.Span {
	s.End = t.offset()
	if s.Status == "queued" {
		// Cancelled or refused before acquiring an execution slot.
		s.Start = s.End
	}
	s.Status = "done"
	if errors.Is(err, context.Canceled) {
		s.Status = "stopped"
	} else if err != nil {
		s.Status = "failed"
	}
	v := *s
	return &v
}
