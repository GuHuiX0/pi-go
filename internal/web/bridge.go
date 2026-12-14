package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/agent"
	"pi-go/internal/app"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

// preparedInput holds a parsed user submission whose @image files and uploads have
// already been resolved into a *genai.Content outside s.mu.
type preparedInput struct {
	parsed      app.ParsedInput
	content     *genai.Content
	imgLabels   []string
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
		prep.content, prep.imgLabels, prep.warnings = app.BuildUserContentWithImages(cwd, parsed.Raw, uploads...)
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

// SubmitInitial queues an initial CLI prompt through the exact same input pipeline as the WebUI.
func (s *Server) SubmitInitial(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	prep := prepareInput(s.rt.CWD(), raw, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.submitPreparedLocked(prep)
}

func (s *Server) submitPreparedLocked(prep preparedInput) (quit bool, status string) {
	if s.switching {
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
		if s.runningPrompt {
			for _, w := range prep.warnings {
				if item := s.transcript.appendNotice(w, true); item != nil {
					s.broadcastLocked("item_add", map[string]any{"item": *item})
				}
			}
			s.rt.EnqueueSteering(prep.content)
			s.queuedSteering = append(s.queuedSteering, prep)
			s.broadcastLocked("run_state", s.buildRunStateLocked())
			return false, "steered"
		}
		s.queuedFollowUps = append(s.queuedFollowUps, prep)
		s.broadcastLocked("run_state", s.buildRunStateLocked())
		return false, "queued"
	}

	switch prep.parsed.Kind {
	case app.InputSlash:
		outcome := app.HandleSlashCommand(s.rt, prep.parsed.Command, prep.parsed.Args)
		switch outcome.Action {
		case app.ActionQuit:
			s.broadcastLocked("shutdown", map[string]any{"reason": "Session closed via /quit."})
			return true, "quit"
		case app.ActionCompact:
			s.startAsyncRunLocked("Compacting context...", false, func(ctx context.Context, emit func(agent.Event)) error {
				_, err := s.rt.Compact(ctx, outcome.ArgText, emit)
				return err
			})
			return false, "compacting"
		case app.ActionReloadHistory:
			s.transcript.loadFromStore(s.rt, s.rt.Store())
			s.broadcastLocked("snapshot", s.buildSnapshotLocked())
			if outcome.Notice != "" {
				s.broadcastLocked("toast", map[string]any{"message": outcome.Notice})
			}
			return false, "reloaded"
		default:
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
			s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))
			return false, "command"
		}

	case app.InputBashContext:
		cmd := prep.parsed.Command
		s.startAsyncRunLocked("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.ExecBash(ctx, cmd, false, emit)
			return err
		})
		return false, "bash"

	case app.InputBashExcluded:
		cmd := prep.parsed.Command
		s.startAsyncRunLocked("Running shell command...", false, func(ctx context.Context, emit func(agent.Event)) error {
			_, err := s.rt.ExecBash(ctx, cmd, true, emit)
			return err
		})
		return false, "bash"

	default:
		s.startPreparedPromptLocked(prep)
		return false, "started"
	}
}

func (s *Server) startPreparedPromptLocked(prep preparedInput) {
	for _, w := range prep.warnings {
		if item := s.transcript.appendNotice(w, true); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}
	}
	if item := s.transcript.appendUser("", prep.parsed.Raw, prep.imgLabels); item != nil {
		s.broadcastLocked("item_add", map[string]any{"item": *item})
	}
	content := prep.content
	s.startAsyncRunLocked("Thinking...", true, func(ctx context.Context, emit func(agent.Event)) error {
		return s.rt.PromptContent(ctx, content, emit)
	})
}

func (s *Server) startAsyncRunLocked(label string, isPrompt bool, fn func(ctx context.Context, emit func(agent.Event)) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.running = true
	s.runningPrompt = isPrompt
	s.runLabel = label
	s.runStartedAt = time.Now()
	s.runErrorShown = false
	s.cancelRun = cancel
	s.runDone = done
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	go func() {
		defer close(done)
		err := fn(ctx, func(ev agent.Event) {
			s.mu.Lock()
			s.applyAgentEventLocked(ev)
			s.mu.Unlock()
		})
		s.mu.Lock()
		s.finishRunLocked(err)
		s.mu.Unlock()
	}()
}

func (s *Server) applyAgentEventLocked(ev agent.Event) {
	switch ev.Kind {
	case agent.EventTurnStart:
		if id, ok := s.transcript.setLastUserEntryID(ev.EntryID); ok {
			s.broadcastLocked("item_entry_id", map[string]any{"id": id, "entryId": ev.EntryID})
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
		if id := s.transcript.finishStreamingAssistant(ev.EntryID, ev.StopReason); id != "" {
			s.broadcastLocked("assistant_end", map[string]any{
				"id":         id,
				"entryId":    ev.EntryID,
				"stopReason": ev.StopReason,
			})
		}
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventToolStart:
		if ev.FunctionCall != nil {
			if item := s.transcript.startTool(s.rt, "", ev.CallKey, ev.FunctionCall, false); item != nil {
				s.broadcastLocked("item_add", map[string]any{"item": *item})
			}
			s.runLabel = s.transcript.activeToolsSummary(ev.FunctionCall.Name)
			s.broadcastLocked("run_state", s.buildRunStateLocked())
		}

	case agent.EventToolUpdate:
		if id, ok := s.transcript.updateTool(ev.CallKey, ev.Output); ok {
			s.broadcastLocked("tool_update", map[string]any{"id": id, "output": ev.Output})
		}

	case agent.EventToolEnd:
		var output, diff string
		var meta map[string]any
		if ev.ToolResult != nil {
			output = ev.ToolResult.Output
			diff = ev.ToolResult.Diff
			meta = ev.ToolResult.Meta
		}
		if item := s.transcript.finishTool(ev.CallKey, output, diff, meta, ev.Err); item != nil {
			s.broadcastLocked("tool_end", map[string]any{"item": *item})
		}
		s.runLabel = s.transcript.activeToolsSummary("")
		s.broadcastLocked("run_state", s.buildRunStateLocked())

	case agent.EventBashStart:
		if item := s.transcript.startBash(ev.Command, ev.ExcludeFromContext); item != nil {
			s.broadcastLocked("item_add", map[string]any{"item": *item})
		}

	case agent.EventBashUpdate:
		if id, ok := s.transcript.updateBash(ev.Output); ok {
			s.broadcastLocked("bash_update", map[string]any{"id": id, "output": ev.Output})
		}

	case agent.EventBashEnd:
		if item := s.transcript.finishBash(ev.EntryID, ev.Bash, ev.Err); item != nil {
			s.broadcastLocked("bash_end", map[string]any{"item": *item})
		}
		if ev.Err != nil {
			s.runErrorShown = true
		}
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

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
		s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))

	case agent.EventSteeringInjected:
		if len(s.queuedSteering) > 0 {
			s.queuedSteering = s.queuedSteering[1:]
		}
		if item := s.transcript.appendUser(ev.EntryID, llm.ContentText(ev.Content), app.InlineImageLabelsFromContent(ev.Content)); item != nil {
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
	s.runningPrompt = false
	s.runLabel = ""
	s.cancelRun = nil
	s.runDone = nil
	errShown := s.runErrorShown
	s.runErrorShown = false

	if id := s.transcript.finishStreamingAssistant("", ""); id != "" {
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

		// Return any unconsumed steering/follow-ups to the composer (and explicitly report
		// any uploaded images that weren't sent so nothing vanishes silently).
		var leftoverText []string
		var droppedImages []string
		for _, q := range s.queuedSteering {
			if strings.TrimSpace(q.parsed.Raw) != "" {
				leftoverText = append(leftoverText, q.parsed.Raw)
			}
			droppedImages = append(droppedImages, q.uploadNames...)
		}
		for _, q := range s.queuedFollowUps {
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
	} else if len(s.queuedSteering) > 0 {
		// Steering submitted after the agent's last check before finish: promote to follow-ups.
		s.queuedFollowUps = append(s.queuedSteering, s.queuedFollowUps...)
		s.queuedSteering = nil
	}

	s.broadcastLocked("stats", statsDTOFromRuntime(s.rt))
	s.broadcastLocked("run_state", s.buildRunStateLocked())

	if err == nil && len(s.queuedFollowUps) > 0 {
		next := s.queuedFollowUps[0]
		s.queuedFollowUps = s.queuedFollowUps[1:]
		s.startPreparedPromptLocked(next)
	}
}

func (s *Server) queueAssistantDeltaLocked(id, kind, delta string) {
	if delta == "" || len(s.subs) == 0 {
		return
	}
	if s.pendingDelta.buf.Len() > 0 && (s.pendingDelta.id != id || s.pendingDelta.kind != kind) {
		s.flushPendingDeltaLocked()
	}
	s.pendingDelta.id = id
	s.pendingDelta.kind = kind
	s.pendingDelta.buf.WriteString(delta)
	if s.pendingDelta.timer == nil {
		s.pendingDelta.timer = time.AfterFunc(deltaCoalesceWindow, s.flushPendingDelta)
	}
}

func (s *Server) flushPendingDelta() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.shutdownCh:
		s.stopPendingDeltaLocked()
		return
	default:
	}
	s.flushPendingDeltaLocked()
}

func (s *Server) stopPendingDeltaLocked() {
	if s.pendingDelta.timer != nil {
		s.pendingDelta.timer.Stop()
		s.pendingDelta.timer = nil
	}
	s.pendingDelta.id = ""
	s.pendingDelta.kind = ""
	s.pendingDelta.buf.Reset()
}

func (s *Server) flushPendingDeltaLocked() {
	if s.pendingDelta.timer != nil {
		s.pendingDelta.timer.Stop()
		s.pendingDelta.timer = nil
	}
	if s.pendingDelta.buf.Len() == 0 {
		s.pendingDelta.id = ""
		s.pendingDelta.kind = ""
		return
	}
	id := s.pendingDelta.id
	kind := s.pendingDelta.kind
	delta := s.pendingDelta.buf.String()
	s.pendingDelta.id = ""
	s.pendingDelta.kind = ""
	s.pendingDelta.buf.Reset()

	if len(s.subs) == 0 {
		return
	}
	data, err := json.Marshal(map[string]any{
		"id":    id,
		"kind":  kind,
		"delta": delta,
	})
	if err != nil {
		return
	}
	s.broadcastRawLocked("assistant_delta", data)
}

func (s *Server) broadcastLocked(event string, payload any) {
	s.flushPendingDeltaLocked()
	if len(s.subs) == 0 {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.broadcastRawLocked(event, data)
}

func (s *Server) broadcastRawLocked(event string, data []byte) {
	if len(s.subs) == 0 {
		return
	}
	msg := sseMessage{event: event, data: data}
	for sub := range s.subs {
		select {
		case sub.ch <- msg:
		default:
			// Slow subscriber: drop cleanly so agent execution is never blocked;
			// EventSource will reconnect and receive a fresh atomic snapshot.
			close(sub.ch)
			delete(s.subs, sub)
		}
	}
}

func (s *Server) buildRunStateLocked() RunStateDTO {
	rs := RunStateDTO{
		Running:       s.running,
		RunningPrompt: s.runningPrompt,
		RunLabel:      s.runLabel,
		QueuedCount:   len(s.queuedSteering) + len(s.queuedFollowUps),
	}
	if s.running && !s.runStartedAt.IsZero() {
		rs.StartedAtMs = s.runStartedAt.UnixMilli()
	}
	if len(s.queuedSteering) > 0 {
		rs.QueuedPreview = s.queuedSteering[0].parsed.Raw
	} else if len(s.queuedFollowUps) > 0 {
		rs.QueuedPreview = s.queuedFollowUps[0].parsed.Raw
	}
	return rs
}

func (s *Server) buildSnapshotLocked() SnapshotDTO {
	models := make([]ModelDTO, len(llm.DefaultGeminiModels))
	for i, m := range llm.DefaultGeminiModels {
		style := "budget"
		if m.ThinkingStyle == llm.ThinkingStyleLevel {
			style = "level"
		}
		models[i] = ModelDTO{
			ID:            m.ID,
			Description:   m.Description,
			ContextWindow: m.ContextWindow,
			ThinkingStyle: style,
			AllowDisable:  m.AllowDisable,
		}
	}
	levels := make([]string, len(llm.ValidThinkingLevels))
	for i, l := range llm.ValidThinkingLevels {
		levels[i] = string(l)
	}
	return SnapshotDTO{
		Items:          s.transcript.snapshot(),
		Stats:          statsDTOFromRuntime(s.rt),
		RunState:       s.buildRunStateLocked(),
		Models:         models,
		ThinkingLevels: levels,
		Commands:       app.BuiltinCommands,
		Tools:          s.rt.ToolNames(),
	}
}

func statsDTOFromRuntime(rt *agent.Runtime) StatsDTO {
	st := rt.Stats()
	var meta session.SessionMeta
	if st.SessionPath != "" {
		meta = session.GetSessionMeta(rt.CWD(), rt.SessionDir(), st.SessionID)
	}
	return StatsDTO{
		SessionID:     st.SessionID,
		SessionPath:   st.SessionPath,
		Title:         meta.Title,
		Pinned:        meta.Pinned,
		ParentID:      st.ParentID,
		BranchFromID:  st.BranchFromID,
		Ephemeral:     st.SessionPath == "",
		CWD:           filepath.ToSlash(st.CWD),
		Model:         st.Model,
		ThinkingLevel: string(st.ThinkingLevel),
		ContextTokens: st.ContextTokens,
		ContextWindow: st.ContextWindow,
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
