package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/limits"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

const (
	maxQueuedPrompts = 16
	maxPendingBytes  = 48 << 20
)

var (
	globalPendingCap = int64(limits.Setting("PI_QUEUE_MIB", 192, 4096)) << 20
	globalPending    atomic.Int64
)

// preparedInput holds a parsed user submission whose @image files and uploads have
// already been resolved into a *genai.Content outside s.mu.
type preparedInput struct {
	parsed      app.ParsedInput
	content     *genai.Content
	imgRefs     []app.ImageAttachmentRef
	blobs       []memBlob
	warnings    []string
	uploadNames []string
}

func prepareInput(cwd, raw string, uploads []app.ImageUpload) preparedInput {
	parsed := app.ParseInput(raw)
	if len(uploads) > 0 && parsed.Kind != app.InputPrompt {
		// Treat inputs carrying explicit image uploads as prompts rather than commands.
		parsed = app.ParsedInput{Kind: app.InputPrompt, Raw: strings.TrimSpace(raw)}
	}
	prep := preparedInput{parsed: parsed}
	if parsed.Kind == app.InputPrompt {
		var imgLabels []string
		prep.content, imgLabels, prep.warnings = app.BuildUserContentWithImages(cwd, parsed.Raw, uploads...)
		if prep.content == nil {
			return prep
		}
		prep.imgRefs = app.InlineImageRefsFromContent(prep.content, imgLabels)
		prep.blobs = extractBlobsWithRefs(prep.content, prep.imgRefs)
		for i, u := range uploads {
			name := strings.TrimSpace(u.Name)
			if name == "" {
				name = fmt.Sprintf("image-%d", i+1)
			}
			prep.uploadNames = append(prep.uploadNames, filepath.Base(name))
		}
	}
	return prep
}

func (p preparedInput) size() int64 {
	n := int64(len(p.parsed.Raw))
	for _, blob := range p.blobs {
		n += int64(len(blob.data))
	}
	return n
}

func (s *Server) reserveLocked(p preparedInput) bool {
	n := p.size()
	if len(s.queuedSteering)+len(s.queuedFollowUps) >= maxQueuedPrompts || s.pending+n > maxPendingBytes {
		return false
	}
	if globalPending.Add(n) > globalPendingCap {
		globalPending.Add(-n)
		return false
	}
	s.pending += n
	return true
}

func (s *Server) releaseLocked(p preparedInput) {
	n := p.size()
	globalPending.Add(-n)
	s.pending -= n
}

func shortPreview(v string) string {
	if len(v) <= 160 {
		return v
	}
	v = v[:160]
	for len(v) > 0 && !utf8.ValidString(v) {
		v = v[:len(v)-1]
	}
	return v
}

// SubmitInitial queues an initial CLI prompt through the exact same input pipeline as the WebUI.
func (s *Server) SubmitInitial(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	prep := prepareInput(s.rt.CWD(), raw, nil)
	if prep.parsed.Kind == app.InputPrompt && prep.content == nil {
		s.mu.Lock()
		s.transcript.appendNotice("attachment budget exceeded", true)
		s.mu.Unlock()
		return
	}
	_, _ = s.submitPrepared(prep)
}

func (s *Server) submitPrepared(prep preparedInput) (quit bool, status string) {
	if prep.parsed.Kind == app.InputSlash {
		return s.submitSlashCommand(prep)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.switching || s.stoppedLocked() {
		s.broadcastLocked("toast", map[string]any{"message": "Session switch in progress — try again in a moment."})
		return false, "busy"
	}

	if s.running {
		if prep.parsed.Kind != app.InputPrompt {
			s.broadcastLocked("toast", map[string]any{
				"message": "Wait for the active run to finish (or press Esc) before running /commands or !bash.",
			})
			return false, "busy"
		}
		if !s.reserveLocked(prep) {
			s.broadcastLocked("toast", map[string]any{"message": "Queue full — keep this draft and retry in a moment."})
			return false, "full"
		}
		if s.runningPrompt {
			for _, w := range prep.warnings {
				if item := s.transcript.appendNotice(w, true); item != nil {
					s.broadcastLocked("item_add", map[string]any{"item": *item})
				}
			}
			s.queuedSteering = append(s.queuedSteering, prep)
			s.broadcastLocked("run_state", s.buildRunStateLocked())
			return false, "steered"
		}
		s.queuedFollowUps = append(s.queuedFollowUps, prep)
		s.broadcastLocked("run_state", s.buildRunStateLocked())
		return false, "queued"
	}

	switch prep.parsed.Kind {
	case app.InputBashContext, app.InputBashExcluded:
		cmd, excluded := prep.parsed.Command, prep.parsed.Kind == app.InputBashExcluded
		s.startAsyncRunLocked("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.ExecBash(ctx, cmd, excluded, emit)
			return err
		})
		return false, "bash"

	default:
		s.startPreparedPromptLocked(prep)
		return false, "started"
	}
}

func (s *Server) submitSlashCommand(prep preparedInput) (quit bool, status string) {
	s.mu.Lock()
	if s.switching || s.stoppedLocked() {
		s.broadcastLocked("toast", map[string]any{"message": "Session switch in progress — try again in a moment."})
		s.mu.Unlock()
		return false, "busy"
	}
	if s.running {
		s.broadcastLocked("toast", map[string]any{
			"message": "Wait for the active run to finish (or press Esc) before running /commands or !bash.",
		})
		s.mu.Unlock()
		return false, "busy"
	}

	s.switching = true
	baseSeq := s.transcript.seq
	s.mu.Unlock()

	released := false
	defer func() {
		if !released {
			s.mu.Lock()
			s.switching = false
			s.mu.Unlock()
		}
	}()

	outcome := app.HandleSlashCommand(s.rt, prep.parsed.Command, prep.parsed.Args)
	switch outcome.Action {
	case app.ActionQuit:
		s.mu.Lock()
		s.switching = false
		released = true
		s.broadcastLocked("shutdown", map[string]any{"reason": "Session closed via /quit."})
		s.mu.Unlock()
		return true, "quit"
	case app.ActionCompact:
		s.mu.Lock()
		s.switching = false
		released = true
		s.startAsyncRunLocked("Compacting context...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.Compact(ctx, outcome.ArgText, emit)
			return err
		})
		s.mu.Unlock()
		return false, "compacting"
	case app.ActionReloadHistory:
		var followups []sessionOpFollowup
		if outcome.Notice != "" {
			followups = append(followups, sessionOpFollowup{
				event:   "toast",
				payload: map[string]any{"message": outcome.Notice},
			})
		}
		s.commitReloadedTranscript(&released, baseSeq, followups)
		return false, "reloaded"
	default:
		var (
			refreshedMeta bool
			metaID        string
			meta          session.SessionMeta
		)
		if prep.parsed.Command == "rename" && outcome.Err == nil {
			metaID, meta = s.loadActiveMeta()
			refreshedMeta = true
		}
		s.mu.Lock()
		if refreshedMeta {
			s.activeMetaID = metaID
			s.activeMeta = meta
		}
		if outcome.Err != nil {
			if item := s.transcript.appendNotice(outcome.Err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		} else if outcome.Notice != "" {
			if item := s.transcript.appendNotice(outcome.Notice, false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		}
		if prep.parsed.Command == "rename" && outcome.Err == nil {
			s.broadcastLocked("sessions_changed", map[string]any{"id": s.rt.Store().ID()})
		}
		s.broadcastLocked("stats", s.statsDTOLocked())
		s.switching = false
		released = true
		s.mu.Unlock()
		return false, "command"
	}
}

func (s *Server) startPreparedPromptLocked(prep preparedInput) {
	for _, w := range prep.warnings {
		if item := s.transcript.appendNotice(w, true); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
	}
	s.submitting = prep
	content := prep.content
	s.startAsyncRunLocked("Thinking...", true, func(ctx context.Context, emit func(agent.Event)) error {
		return s.rt.PromptContent(agent.WithSteering(ctx, func() []*genai.Content {
			s.mu.Lock()
			defer s.mu.Unlock()
			if ctx.Err() != nil {
				return nil
			}
			queued := make([]*genai.Content, len(s.queuedSteering))
			for i, q := range s.queuedSteering {
				queued[i] = q.content
			}
			return queued
		}), content, emit)
	})
}

func (s *Server) startAsyncRunLocked(label string, isPrompt bool, fn func(ctx context.Context, emit func(agent.Event)) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.running = true
	s.hub.signal()
	s.runningPrompt = isPrompt
	s.runLabel = label
	s.runStartedAt = time.Now()
	s.runErrorShown = false
	s.cancelRun = cancel
	s.runDone = done
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	go func() {
		defer close(done)
		defer cancel()

		interrupted := false
		err := func() (err error) {
			defer func() {
				if v := recover(); v != nil {
					interrupted = true
					log.Printf("run interrupted: %v\n%s", v, debug.Stack())
					err = errors.New("run interrupted by an internal error")
				}
			}()
			release, rerr := s.rt.Store().BeginRun()
			if rerr != nil {
				return rerr
			}
			defer release()
			return fn(ctx, s.handleAgentEvent)
		}()

		if interrupted || errors.Is(err, session.ErrConflict) {
			st := s.rt.Store()
			if path := st.FilePath(); path != "" {
				if _, statErr := os.Stat(path); statErr == nil {
					if reloadErr := s.rt.SwitchSession(path); reloadErr != nil {
						err = errors.Join(err, reloadErr)
					} else {
						err = fmt.Errorf("%w. Saved history refreshed", err)
					}
				}
			}
			s.mu.Lock()
			seq := s.transcript.seq
			s.mu.Unlock()
			var released bool
			s.commitReloadedTranscript(&released, seq, nil)
		}

		s.mu.Lock()
		if ctx.Err() != nil && err == nil {
			err = ctx.Err()
		}
		if s.stoppedLocked() {
			err = context.Canceled
		}
		s.finishRunLocked(err)
		s.mu.Unlock()
	}()
}

type updateEventPayload struct {
	ID     string `json:"id"`
	Output string `json:"output"`
}

type itemEventPayload struct {
	Item ViewItem `json:"item"`
}

func (s *Server) handleAgentEvent(ev agent.Event) {
	switch ev.Kind {
	case agent.EventToolUpdate:
		s.mu.Lock()
		id, ok := s.transcript.updateTool(ev.CallKey, ev.Output)
		s.mu.Unlock()
		if !ok {
			return
		}
		data, err := json.Marshal(updateEventPayload{ID: id, Output: ev.Output})
		if err != nil {
			return
		}
		s.mu.Lock()
		s.broker.broadcastPreMarshaledLocked("tool_update", data)
		s.mu.Unlock()

	case agent.EventBashUpdate:
		s.mu.Lock()
		id, ok := s.transcript.updateBash(ev.Output)
		s.mu.Unlock()
		if !ok {
			return
		}
		data, err := json.Marshal(updateEventPayload{ID: id, Output: ev.Output})
		if err != nil {
			return
		}
		s.mu.Lock()
		s.broker.broadcastPreMarshaledLocked("bash_update", data)
		s.mu.Unlock()

	case agent.EventToolEnd:
		var output, diff string
		var meta map[string]any
		if ev.ToolResult != nil {
			output = ev.ToolResult.Output
			diff = ev.ToolResult.Diff
			meta = ev.ToolResult.Meta
		}
		s.mu.Lock()
		item := s.transcript.finishTool(ev.CallKey, output, diff, meta, ev.Err)
		if item == nil {
			s.runLabel = s.transcript.activeToolsSummary("")
			s.broadcastLocked("run_state", s.buildRunStateLocked())
			s.mu.Unlock()
			return
		}
		item.Span = ev.Span
		itemCopy := *item
		s.mu.Unlock()

		data, err := json.Marshal(itemEventPayload{Item: itemCopy})
		s.mu.Lock()
		if err == nil {
			s.broker.broadcastPreMarshaledLocked("tool_end", data)
		}
		s.runLabel = s.transcript.activeToolsSummary("")
		s.broadcastLocked("run_state", s.buildRunStateLocked())
		s.mu.Unlock()

	case agent.EventBashEnd:
		s.mu.Lock()
		item := s.transcript.finishBash(ev.EntryID, ev.Bash, ev.Err)
		if ev.Err != nil {
			s.runErrorShown = true
		}
		if item == nil {
			s.broadcastLocked("stats", s.statsDTOLocked())
			s.mu.Unlock()
			return
		}
		item.Span = ev.Span
		itemCopy := *item
		s.mu.Unlock()

		data, err := json.Marshal(itemEventPayload{Item: itemCopy})
		s.mu.Lock()
		if err == nil {
			s.broker.broadcastPreMarshaledLocked("bash_end", data)
		}
		s.broadcastLocked("stats", s.statsDTOLocked())
		s.mu.Unlock()

	default:
		var (
			preRefs  []app.ImageAttachmentRef
			preBlobs []memBlob
		)
		if ev.Kind == agent.EventSteeringInjected && ev.Content != nil {
			preRefs = app.InlineImageRefsFromContent(ev.Content, nil)
			preBlobs = extractBlobsWithRefs(ev.Content, preRefs)
		}
		s.mu.Lock()
		s.applyAgentEventLocked(ev, preRefs, preBlobs)
		s.mu.Unlock()
	}
}

func (s *Server) applyAgentEventLocked(ev agent.Event, preRefs []app.ImageAttachmentRef, preBlobs []memBlob) {
	switch ev.Kind {
	case agent.EventTurnStart:
		prep := s.submitting
		s.submitting = preparedInput{}
		s.putMemBlobsLocked(prep.blobs)
		if item := s.transcript.appendUser(ev.EntryID, prep.parsed.Raw, prep.imgRefs); item != nil {
			s.broadcastLocked("item_add", itemEventPayload{Item: *item})
			if len(s.transcript.items) == 1 && s.hub != nil {
				s.hub.signal()
			}
		}

	case agent.EventModelStart:
		li, _ := s.transcript.ensureStreamingAssistant()
		li.item.Span = ev.Span
		s.broadcastLocked("item_add", itemEventPayload{Item: li.materialize()})

	case agent.EventExecuting:
		idx := len(s.transcript.items) - 1
		if ev.CallKey != "" {
			idx = s.transcript.lookupToolIndex(ev.CallKey)
		}
		if idx >= 0 {
			it := &s.transcript.items[idx].item
			if it.Span != nil && it.Span.ID == ev.Span.ID {
				it.Span = ev.Span
				s.broadcastLocked("span_start", map[string]any{"id": it.ID, "span": ev.Span})
			}
		}

	case agent.EventThoughtDelta:
		prevLabel := s.runLabel
		s.runLabel = "Thinking..."
		li, created := s.transcript.ensureStreamingAssistant()
		if created {
			s.broadcastLocked("item_add", map[string]any{"item": li.materialize()})
		}
		if prevLabel != s.runLabel {
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}
		li.appendThought(ev.Delta)
		s.queueAssistantDeltaLocked(li.item.ID, "thought", ev.Delta)

	case agent.EventTextDelta:
		prevLabel := s.runLabel
		s.runLabel = "Responding..."
		li, created := s.transcript.ensureStreamingAssistant()
		if created {
			s.broadcastLocked("item_add", map[string]any{"item": li.materialize()})
		}
		if prevLabel != s.runLabel {
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}
		li.appendText(ev.Delta)
		s.queueAssistantDeltaLocked(li.item.ID, "text", ev.Delta)

	case agent.EventAssistantEnd:
		if id := s.transcript.finishStreamingAssistant(ev.EntryID, ev.StopReason, ev.Span); id != "" {
			s.broadcastLocked("assistant_end", map[string]any{
				"id":         id,
				"entryId":    ev.EntryID,
				"stopReason": ev.StopReason,
				"span":       ev.Span,
			})
		}
		s.broadcastLocked("stats", s.statsDTOLocked())

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			if item := s.transcript.startTool(s.rt, "", ev.CallKey, ev.FunctionCall, false); item != nil {
				item.Span = ev.Span
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
			s.runLabel = s.transcript.activeToolsSummary(ev.FunctionCall.Name)
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}

	case agent.EventBashStart:
		if item := s.transcript.startBash(ev.Command, ev.ExcludeFromContext); item != nil {
			item.Span = ev.Span
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}

	case agent.EventCompactionStart:
		s.runLabel = fmt.Sprintf("Compacting context (%s)...", ev.Reason)
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventCompactionEnd:
		if ev.Err != nil {
			s.runErrorShown = true
			if item := s.transcript.appendNotice("Compaction failed: "+ev.Err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		} else if item := s.transcript.appendCompaction(ev.EntryID, ev.Reason, ev.Compaction); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
		s.broadcastLocked("stats", s.statsDTOLocked())

	case agent.EventSteeringInjected:
		imgRefs := preRefs
		blobs := preBlobs
		if len(s.queuedSteering) > 0 {
			queued := s.queuedSteering[0]
			s.releaseLocked(queued)
			s.queuedSteering[0] = preparedInput{}
			s.queuedSteering = s.queuedSteering[1:]
			if len(queued.imgRefs) > 0 {
				imgRefs = queued.imgRefs
			}
			if len(queued.blobs) > 0 {
				blobs = queued.blobs
			}
		}
		s.putMemBlobsLocked(blobs)
		if item := s.transcript.appendUser(ev.EntryID, llm.ContentText(ev.Content), imgRefs); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventError:
		if ev.Err != nil {
			s.runErrorShown = true
			if item := s.transcript.appendNotice(ev.Err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		}
	}
}

func (s *Server) finishRunLocked(err error) {
	s.running = false
	s.outcome = "Done"
	if err != nil {
		s.outcome = "Failed"
		if errors.Is(err, agent.ErrMaxTurnsReached) {
			s.outcome = "Needs input"
		}
	}
	if errors.Is(err, context.Canceled) {
		s.outcome = "Stopped"
	}
	s.hub.signal()
	s.runningPrompt = false
	s.runLabel = ""
	s.cancelRun = nil
	s.runDone = nil
	errShown := s.runErrorShown
	s.runErrorShown = false

	if id := s.transcript.finishStreamingAssistant("", "", nil); id != "" {
		s.broadcastLocked("assistant_end", map[string]any{"id": id})
	}
	s.rt.ClearSteering()

	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			if item := s.transcript.appendNotice("Cancelled.", false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		case errors.Is(err, agent.ErrMaxTurnsReached):
			msg := fmt.Sprintf("%s. Send \"continue\" to keep going, or adjust with --max-turns.", err.Error())
			if item := s.transcript.appendNotice(msg, false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		case !errShown:
			if item := s.transcript.appendNotice(err.Error(), true); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
		}

		// Return any unconsumed steering/follow-ups (plus an unpersisted initial prompt)
		// to the composer, reporting any dropped image filenames explicitly.
		var leftoverText []string
		var droppedImages []string
		if s.submitting.parsed.Kind == app.InputPrompt {
			if strings.TrimSpace(s.submitting.parsed.Raw) != "" {
				leftoverText = append(leftoverText, s.submitting.parsed.Raw)
			}
			droppedImages = append(droppedImages, s.submitting.uploadNames...)
		}
		s.submitting = preparedInput{}

		for _, q := range s.queuedSteering {
			s.releaseLocked(q)
			if strings.TrimSpace(q.parsed.Raw) != "" {
				leftoverText = append(leftoverText, q.parsed.Raw)
			}
			droppedImages = append(droppedImages, q.uploadNames...)
		}
		for _, q := range s.queuedFollowUps {
			s.releaseLocked(q)
			if strings.TrimSpace(q.parsed.Raw) != "" {
				leftoverText = append(leftoverText, q.parsed.Raw)
			}
			droppedImages = append(droppedImages, q.uploadNames...)
		}
		s.queuedSteering = nil
		s.queuedFollowUps = nil
		if len(leftoverText) > 0 || len(droppedImages) > 0 {
			s.broadcastLocked("restore_draft", map[string]any{
				"text":          strings.Join(leftoverText, "\n"),
				"droppedImages": droppedImages,
			})
		}
	} else {
		s.submitting = preparedInput{}
		if len(s.queuedSteering) > 0 {
			// Steering submitted after the agent's last check before finish: promote to follow-ups.
			s.queuedFollowUps = append(s.queuedSteering, s.queuedFollowUps...)
			s.queuedSteering = nil
		}
	}

	s.broadcastLocked("stats", s.statsDTOLocked())
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	if err == nil && len(s.queuedFollowUps) > 0 {
		next := s.queuedFollowUps[0]
		s.releaseLocked(next)
		s.queuedFollowUps[0] = preparedInput{}
		s.queuedFollowUps = s.queuedFollowUps[1:]
		s.startPreparedPromptLocked(next)
	}
}

func (s *Server) queueAssistantDeltaLocked(id, kind, delta string) {
	s.broker.queueDeltaLocked(id, kind, delta, s.flushPendingDelta)
}

func (s *Server) flushPendingDelta() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.shutdownCh:
		s.broker.stopPendingDeltaLocked()
		return
	default:
	}
	s.broker.flushDeltaLocked()
}

func (s *Server) broadcastLocked(event string, payload any) {
	s.broker.broadcastLocked(event, payload)
}

func (s *Server) buildRunStateLocked() RunStateDTO {
	rs := RunStateDTO{
		Running:       s.running,
		RunningPrompt: s.runningPrompt,
		RunLabel:      s.runLabel,
		QueuedCount:   len(s.queuedSteering) + len(s.queuedFollowUps),
	}
	if !s.running {
		rs.Outcome = s.outcome
	}
	if s.running && !s.runStartedAt.IsZero() {
		rs.StartedAtMs = s.runStartedAt.UnixMilli()
	}
	if len(s.queuedSteering) > 0 {
		rs.QueuedPreview = s.queuedSteering[0].parsed.Raw
	} else if len(s.queuedFollowUps) > 0 {
		rs.QueuedPreview = s.queuedFollowUps[0].parsed.Raw
	}
	rs.QueuedPreview = shortPreview(rs.QueuedPreview)
	return rs
}

func (s *Server) stoppedLocked() bool {
	select {
	case <-s.shutdownCh:
		return true
	default:
		return false
	}
}

func thinkingStyleString(style llm.ThinkingStyle) string {
	switch style {
	case llm.ThinkingStyleLevel:
		return "level"
	case llm.ThinkingStyleBudget:
		return "budget"
	default:
		return "none"
	}
}

func (s *Server) buildSnapshotLocked() SnapshotDTO {
	models := make([]ModelDTO, len(llm.DefaultGeminiModels))
	for i, m := range llm.DefaultGeminiModels {
		models[i] = ModelDTO{
			ID:            m.ID,
			Description:   m.Description,
			ContextWindow: m.ContextWindow,
			ThinkingStyle: thinkingStyleString(m.ThinkingStyle),
			AllowDisable:  m.AllowDisable,
		}
	}
	levels := make([]string, len(llm.ValidThinkingLevels))
	for i, l := range llm.ValidThinkingLevels {
		levels[i] = string(l)
	}
	return SnapshotDTO{
		Total:          len(s.transcript.items),
		Items:          s.transcript.snapshot(),
		Stats:          s.statsDTOLocked(),
		RunState:       s.buildRunStateLocked(),
		Models:         models,
		ThinkingLevels: levels,
		Commands:       app.BuiltinCommands,
		Tools:          s.rt.ToolNames(),
	}
}

func (s *Server) effectiveSessionDir() string {
	if s.resolvedSessionDir != "" {
		return s.resolvedSessionDir
	}
	return s.rt.SessionDir()
}

func (s *Server) loadActiveMeta() (string, session.SessionMeta) {
	st := s.rt.Stats()
	if st.SessionPath == "" {
		return st.SessionID, session.SessionMeta{}
	}
	return st.SessionID, session.GetSessionMeta(s.rt.CWD(), s.effectiveSessionDir(), st.SessionID)
}

func (s *Server) statsDTOLocked() StatsDTO {
	st := s.rt.Stats()
	var meta session.SessionMeta
	if st.SessionPath != "" && s.activeMetaID == st.SessionID {
		meta = s.activeMeta
	}
	modelInfo := llm.LookupModel(st.Model)
	return StatsDTO{
		SessionID:        st.SessionID,
		SessionPath:      st.SessionPath,
		Title:            meta.Title,
		Pinned:           meta.Pinned,
		ParentID:         st.ParentID,
		BranchFromID:     st.BranchFromID,
		Ephemeral:        st.SessionPath == "",
		CWD:              filepath.ToSlash(st.CWD),
		Model:            st.Model,
		ModelDescription: modelInfo.Description,
		ThinkingStyle:    thinkingStyleString(modelInfo.ThinkingStyle),
		AllowDisable:     modelInfo.AllowDisable,
		ThinkingLevel:    string(st.ThinkingLevel),
		ContextTokens:    st.ContextTokens,
		ContextWindow:    st.ContextWindow,
		TotalUsage: UsageDTO{
			InputTokens:   st.TotalUsage.InputTokens,
			OutputTokens:  st.TotalUsage.OutputTokens,
			ThoughtTokens: st.TotalUsage.ThoughtTokens,
			CachedTokens:  st.TotalUsage.CachedTokens,
			TotalTokens:   st.TotalUsage.TotalTokens,
		},
		EntryCount: st.EntryCount,
	}
}
