package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/genai"

	"pi-go/internal/limits"
	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
)

const (
	DefaultMaxTurns  = 64
	UnlimitedTurns   = -1
	maxParallelTools = 8
)

// ErrMaxTurnsReached is returned (wrapped in *MaxTurnsError) when a prompt hits MaxTurns.
var ErrMaxTurnsReached = errors.New("max turns reached")

// MaxTurnsError indicates the agent paused after executing Turns model/tool iterations.
type MaxTurnsError struct {
	Turns int
}

func (e *MaxTurnsError) Error() string {
	return fmt.Sprintf("reached max turns (%d)", e.Turns)
}

func (e *MaxTurnsError) Unwrap() error {
	return ErrMaxTurnsReached
}

// EventKind identifies lifecycle and streaming events emitted by Runtime.
type EventKind string

const (
	EventModelStart       EventKind = "model_start"
	EventExecuting        EventKind = "executing"
	EventTurnStart        EventKind = "turn_start"
	EventTextDelta        EventKind = "text_delta"
	EventThoughtDelta     EventKind = "thought_delta"
	EventToolStart        EventKind = "tool_start"
	EventToolUpdate       EventKind = "tool_update"
	EventToolEnd          EventKind = "tool_end"
	EventAssistantEnd     EventKind = "assistant_end"
	EventCompactionStart  EventKind = "compaction_start"
	EventCompactionEnd    EventKind = "compaction_end"
	EventBashStart        EventKind = "bash_start"
	EventBashUpdate       EventKind = "bash_update"
	EventBashEnd          EventKind = "bash_end"
	EventSteeringInjected EventKind = "steering_injected"
	EventError            EventKind = "error"
)

// Event carries incremental updates from the agent loop to the UI.
type Event struct {
	Span               *session.Span
	Kind               EventKind
	EntryID            string
	StopReason         string
	Delta              string
	CallKey            string
	FunctionCall       *genai.FunctionCall
	ToolResult         *tool.Result
	Output             string
	Content            *genai.Content
	Usage              *llm.Usage
	Reason             string
	Compaction         *session.CompactionRecord
	Bash               *session.BashRecord
	Command            string
	ExcludeFromContext bool
	Err                error
}

// Hooks lets Go callers customize turns and tool calls directly without a dynamic plugin loader.
type Hooks struct {
	BeforeTurn     func(ctx context.Context, contents *[]*genai.Content, cfg *genai.GenerateContentConfig) error
	BeforeToolCall func(ctx context.Context, call *genai.FunctionCall) error
	AfterToolCall  func(ctx context.Context, call *genai.FunctionCall, res *tool.Result, err error)
}

// Config configures a Runtime instance.
type Config struct {
	Stream             llm.StreamFunc
	Tools              *tool.Registry
	Store              *session.Store
	CWD                string
	SessionDir         string
	ShellPath          string
	ShellEnv           *tool.ShellEnv
	Model              string
	ThinkingLevel      llm.ThinkingLevel
	CustomPrompt       string
	AppendSystemPrompt string
	Compaction         session.CompactionConfig
	MaxTurns           int
	Hooks              Hooks
	NoSession          bool
}

// SessionStats summarizes current session metrics for status bars and /stats.
type SessionStats struct {
	SessionID     string
	SessionPath   string
	ParentID      string
	BranchFromID  string
	CWD           string
	Model         string
	ThinkingLevel llm.ThinkingLevel
	ContextTokens int
	ContextWindow int
	TotalUsage    llm.Usage
	EntryCount    int
}

// Runtime orchestrates Gemini streaming turns, tool execution, JSONL persistence,
// auto-compaction, and interactive shell escapes.
type Runtime struct {
	mu                 sync.RWMutex
	stream             llm.StreamFunc
	tools              *tool.Registry
	store              *session.Store
	cwd                string
	sessionDir         string
	resolvedShell      tool.ResolvedShell
	resolvedShellErr   error
	shellProbeOnce     sync.Once
	shellEnvDone       chan struct{}
	shellEnv           tool.ShellEnv
	baseModel          string
	baseThinking       llm.ThinkingLevel
	model              string
	thinking           llm.ThinkingLevel
	customPrompt       string
	appendSystemPrompt string
	compaction         session.CompactionConfig
	maxTurns           int
	hooks              Hooks
	noSession          bool

	steerMu    sync.Mutex
	steerQueue []*genai.Content
}

// NewRuntime creates a ready-to-use agent Runtime.
func NewRuntime(cfg Config) *Runtime {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = llm.DefaultModel
	}
	thinking := cfg.ThinkingLevel
	if thinking == "" {
		thinking = llm.ThinkingMedium
	}
	maxTurns := cfg.MaxTurns
	if maxTurns == 0 {
		maxTurns = DefaultMaxTurns
	}
	toolsReg := cfg.Tools
	if toolsReg == nil {
		toolsReg = tool.DefaultRegistry(cfg.CWD, cfg.ShellPath)
	}
	store := cfg.Store
	if store == nil {
		store = session.NewMemory(cfg.CWD)
	}

	baseModel, baseThinking := model, thinking
	savedModel, savedThinking := store.LastConfig()
	if cfg.Model == "" && savedModel != "" {
		model = savedModel
	}
	if cfg.ThinkingLevel == "" && savedThinking != "" {
		thinking = savedThinking
	}

	var (
		resolvedShell    tool.ResolvedShell
		resolvedShellErr error
	)
	if t, ok := toolsReg.Get("bash"); ok {
		if bt, ok := t.(*tool.BashTool); ok {
			resolvedShell, resolvedShellErr = bt.ResolvedShell()
		} else {
			resolvedShell, resolvedShellErr = tool.ResolveBashShell(cfg.ShellPath)
		}
	} else {
		resolvedShell, resolvedShellErr = tool.ResolveBashShell(cfg.ShellPath)
	}

	rt := &Runtime{
		stream:             cfg.Stream,
		tools:              toolsReg,
		store:              store,
		cwd:                cfg.CWD,
		sessionDir:         cfg.SessionDir,
		resolvedShell:      resolvedShell,
		resolvedShellErr:   resolvedShellErr,
		shellEnvDone:       make(chan struct{}),
		baseModel:          baseModel,
		baseThinking:       baseThinking,
		model:              model,
		thinking:           thinking,
		customPrompt:       cfg.CustomPrompt,
		appendSystemPrompt: cfg.AppendSystemPrompt,
		compaction:         cfg.Compaction,
		maxTurns:           maxTurns,
		hooks:              cfg.Hooks,
		noSession:          cfg.NoSession,
	}
	if cfg.ShellEnv != nil {
		rt.shellEnv = *cfg.ShellEnv
		rt.shellProbeOnce.Do(func() { close(rt.shellEnvDone) })
	}
	return rt
}

func (r *Runtime) Store() *session.Store {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.store
}

func (r *Runtime) CWD() string        { return r.cwd }
func (r *Runtime) SessionDir() string { return r.sessionDir }

// ToolNames returns the names of all registered tools in deterministic order.
func (r *Runtime) ToolNames() []string {
	if r.tools == nil {
		return nil
	}
	return r.tools.Names()
}

// IsReadOnlyTool reports whether name refers to a registered read-only tool.
func (r *Runtime) IsReadOnlyTool(name string) bool {
	return r.tools != nil && r.tools.IsReadOnly(name)
}

// SummarizeToolCall returns a concise 1-line summary of call's arguments using the tool's
// optional ArgSummarizer interface, falling back to compact JSON.
func (r *Runtime) SummarizeToolCall(call *genai.FunctionCall) string {
	if call == nil {
		return ""
	}
	if r.tools != nil {
		if s, ok := r.tools.SummarizeArgs(call.Name, call.Args); ok {
			return s
		}
	}
	if len(call.Args) == 0 {
		return ""
	}
	b, _ := json.Marshal(call.Args)
	s := strings.Join(strings.Fields(string(b)), " ")
	runes := []rune(s)
	if len(runes) <= 80 {
		return s
	}
	return string(runes[:77]) + "..."
}

func (r *Runtime) Model() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.model
}

func (r *Runtime) ThinkingLevel() llm.ThinkingLevel {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.thinking
}

// SetModel switches the active Gemini model and records it in the session.
func (r *Runtime) SetModel(modelID string) error {
	if strings.TrimSpace(modelID) == "" {
		return errors.New("model id cannot be empty")
	}
	return r.Configure(modelID, "")
}

// SetThinking switches the active thinking level and records it in the session.
func (r *Runtime) SetThinking(level llm.ThinkingLevel) error {
	return r.Configure("", level)
}

// Configure atomically persists a coherent (model, thinking) pair before updating runtime state.
func (r *Runtime) Configure(model string, level llm.ThinkingLevel) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if model = strings.TrimSpace(model); model == "" {
		model = r.model
	}
	if level == "" {
		level = r.thinking
	}
	if _, err := r.store.AppendConfig(model, level); err != nil {
		return err
	}
	r.model, r.thinking = model, level
	return nil
}

// Sibling returns a new Runtime sharing provider, policy, tools, and probed shell state
// while giving the session its own conversation store, steering queue, and config.
func (r *Runtime) Sibling(store *session.Store, sessionDir string) *Runtime {
	r.mu.RLock()
	cfg := Config{
		Stream:             r.stream,
		Store:              store,
		CWD:                store.CWD(),
		SessionDir:         sessionDir,
		ShellPath:          r.resolvedShell.Path,
		Model:              r.model,
		ThinkingLevel:      r.thinking,
		CustomPrompt:       r.customPrompt,
		AppendSystemPrompt: r.appendSystemPrompt,
		Compaction:         r.compaction,
		MaxTurns:           r.maxTurns,
		Hooks:              r.hooks,
		NoSession:          store.FilePath() == "",
	}
	cfg.Tools = r.tools
	if cfg.CWD != r.cwd {
		cfg.Tools = r.tools.ForDirectory(cfg.CWD)
	}
	r.mu.RUnlock()

	select {
	case <-r.shellEnvDone:
		env := r.shellEnv
		cfg.ShellEnv = &env
	default:
	}

	if model, level := store.LastConfig(); model != "" || level != "" {
		if model != "" {
			cfg.Model = model
		}
		if level != "" {
			cfg.ThinkingLevel = level
		}
	}
	child := NewRuntime(cfg)
	child.baseModel, child.baseThinking = r.baseModel, r.baseThinking
	return child
}

// NewSession resets to a fresh empty session store.
func (r *Runtime) NewSession() error {
	var (
		store *session.Store
		err   error
	)
	if r.noSession {
		store = session.NewMemory(r.cwd)
	} else {
		store, err = session.New(r.cwd, r.sessionDir)
		if err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.store = store
	r.mu.Unlock()
	r.ClearSteering()
	return nil
}

// SwitchSession loads an existing session file and restores its saved model/thinking config.
func (r *Runtime) SwitchSession(path string) error {
	store, err := session.Open(path)
	if err != nil {
		return err
	}
	savedModel, savedThinking := store.LastConfig()
	r.mu.Lock()
	r.store = store
	if savedModel != "" {
		r.model = savedModel
	}
	if savedThinking != "" {
		r.thinking = savedThinking
	}
	r.mu.Unlock()
	r.ClearSteering()
	return nil
}

// ForkSession clones the active session into a new independent session and switches to it.
func (r *Runtime) ForkSession() (oldID, newID string, err error) {
	oldID, newID, _, err = r.ForkAt("", session.CutAfter)
	return oldID, newID, err
}

// ForkAt branches the active session at entryID into a brand-new independent session and switches to it.
func (r *Runtime) ForkAt(entryID string, mode session.CutMode) (oldID, newID, restoredText string, err error) {
	r.mu.RLock()
	store := r.store
	sessionDir := r.sessionDir
	r.mu.RUnlock()

	oldID = store.ID()
	forked, restoredText, err := store.ForkAt(entryID, mode, sessionDir)
	if err != nil {
		return "", "", "", err
	}
	r.mu.Lock()
	r.store = forked
	r.mu.Unlock()
	r.syncConfigFromStore(forked)
	r.ClearSteering()
	return oldID, forked.ID(), restoredText, nil
}

// UndoLastTurn moves before the most recent user/bash/compaction turn.
func (r *Runtime) UndoLastTurn() (int, error) {
	store := r.Store()
	removed, err := store.UndoLastTurn()
	if err != nil {
		return 0, err
	}
	r.ClearSteering()
	r.syncConfigFromStore(store)
	return removed, nil
}

// InspectRewind previews the effect of rewinding to entryID without modifying the session.
func (r *Runtime) InspectRewind(entryID string, mode session.CutMode) (session.RewindResult, error) {
	return r.Store().InspectRewind(entryID, mode, r.isMutatingCall)
}

// SelectLeaf resumes a saved path without replaying any tool calls.
func (r *Runtime) SelectLeaf(id, fromID string) error {
	store := r.Store()
	if err := store.SelectLeaf(id, fromID); err != nil {
		return err
	}
	r.ClearSteering()
	r.syncConfigFromStore(store)
	return nil
}

// RewindTo moves the cursor before or after entryID and syncs runtime config.
func (r *Runtime) RewindTo(entryID string, mode session.CutMode) (session.RewindResult, error) {
	store := r.Store()
	res, err := store.RewindTo(entryID, mode, r.isMutatingCall)
	if err != nil {
		return session.RewindResult{}, err
	}
	r.ClearSteering()
	r.syncConfigFromStore(store)
	return res, nil
}

func (r *Runtime) isMutatingCall(call *genai.FunctionCall) bool {
	if call == nil {
		return false
	}
	return !r.IsReadOnlyTool(call.Name)
}

func (r *Runtime) syncConfigFromStore(store *session.Store) {
	savedModel, savedThinking := store.LastConfig()
	r.mu.Lock()
	r.model, r.thinking = r.baseModel, r.baseThinking
	if savedModel != "" {
		r.model = savedModel
	}
	if savedThinking != "" {
		r.thinking = savedThinking
	}
	r.mu.Unlock()
}

// Stats returns live token/session metadata for status indicators.
func (r *Runtime) Stats() SessionStats {
	r.mu.RLock()
	store := r.store
	model := r.model
	thinking := r.thinking
	r.mu.RUnlock()

	st := store.Stats()
	modelInfo := llm.LookupModel(model)

	return SessionStats{
		SessionID:     st.SessionID,
		SessionPath:   st.SessionPath,
		ParentID:      st.ParentID,
		BranchFromID:  st.BranchFromID,
		CWD:           r.cwd,
		Model:         model,
		ThinkingLevel: thinking,
		ContextTokens: st.ContextTokens,
		ContextWindow: modelInfo.ContextWindow,
		TotalUsage:    st.TotalUsage,
		EntryCount:    st.EntryCount,
	}
}

// WarmupShellEnv starts the one-time rg/git shell availability probe asynchronously
// so the first prompt does not pay cold-start latency. Safe to call multiple times.
func (r *Runtime) WarmupShellEnv() {
	r.shellProbeOnce.Do(func() {
		if _, hasBash := r.tools.Get("bash"); !hasBash || r.resolvedShellErr != nil {
			close(r.shellEnvDone)
			return
		}
		shell := r.resolvedShell
		go func() {
			defer close(r.shellEnvDone)
			r.shellEnv = tool.ProbeShellEnvResolved(shell)
		}()
	})
}

func (r *Runtime) resolvedShellEnv() tool.ShellEnv {
	r.WarmupShellEnv()
	<-r.shellEnvDone
	return r.shellEnv
}

// SystemPrompt renders the current system prompt.
func (r *Runtime) SystemPrompt() string {
	return BuildSystemPrompt(PromptOptions{
		CustomPrompt:       r.customPrompt,
		AppendSystemPrompt: r.appendSystemPrompt,
		CWD:                r.cwd,
		Tools:              r.tools.All(),
		ShellEnv:           r.resolvedShellEnv(),
	})
}

func safeEmit(emit func(Event)) func(Event) {
	if emit == nil {
		return func(Event) {}
	}
	var mu sync.Mutex
	return func(ev Event) {
		mu.Lock()
		defer mu.Unlock()
		emit(ev)
	}
}

// EnqueueSteering queues a user Content turn to be injected before the next Gemini call
// while Prompt/PromptContent is actively executing.
func (r *Runtime) EnqueueSteering(content *genai.Content) {
	if content == nil || len(content.Parts) == 0 {
		return
	}
	cp := llm.CloneContent(content)
	if cp.Role == "" {
		cp.Role = genai.RoleUser
	}
	r.steerMu.Lock()
	r.steerQueue = append(r.steerQueue, cp)
	r.steerMu.Unlock()
}

// EnqueueSteeringText queues plain text steering guidance for the next model turn.
func (r *Runtime) EnqueueSteeringText(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	r.EnqueueSteering(llm.UserContent(text))
}

// PendingSteering reports the number of queued steering messages waiting to inject.
func (r *Runtime) PendingSteering() int {
	r.steerMu.Lock()
	defer r.steerMu.Unlock()
	return len(r.steerQueue)
}

// ClearSteering drains and returns any unconsumed steering messages.
func (r *Runtime) ClearSteering() []*genai.Content {
	r.steerMu.Lock()
	defer r.steerMu.Unlock()
	if len(r.steerQueue) == 0 {
		return nil
	}
	out := r.steerQueue
	r.steerQueue = nil
	return out
}

type steeringKey struct{}

// WithSteering supplies an externally owned steering queue. The caller removes
// each item only upon receiving the corresponding EventSteeringInjected.
func WithSteering(ctx context.Context, get func() []*genai.Content) context.Context {
	return context.WithValue(ctx, steeringKey{}, get)
}

func (r *Runtime) injectSteering(ctx context.Context, store *session.Store, send func(Event)) (bool, error) {
	queued := r.ClearSteering()
	if read, ok := ctx.Value(steeringKey{}).(func() []*genai.Content); ok && read != nil {
		queued = append(queued, read()...)
	}
	if len(queued) == 0 {
		return false, nil
	}
	for _, sc := range queued {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		entryID, perr := store.AppendContent(sc, "", "", nil)
		if perr != nil {
			perr = fmt.Errorf("persist steering message: %w", perr)
			send(Event{Kind: EventError, Err: perr})
			return false, perr
		}
		send(Event{Kind: EventSteeringInjected, EntryID: entryID, Content: llm.CloneContentSharedMedia(sc)})
	}
	return true, nil
}

// Prompt appends userText to the session and runs the linear ReAct loop until Gemini finishes
// or ctx is cancelled.
func (r *Runtime) Prompt(ctx context.Context, userText string, emit func(Event)) error {
	return r.PromptContent(ctx, llm.UserContent(userText), emit)
}

// PromptContent appends a native user *genai.Content (text and/or inline media) and runs
// the linear ReAct loop until Gemini finishes or ctx is cancelled.
func (r *Runtime) PromptContent(ctx context.Context, userContent *genai.Content, emit func(Event)) error {
	send := safeEmit(emit)
	if userContent == nil || len(userContent.Parts) == 0 {
		return errors.New("prompt content cannot be empty")
	}
	content := userContent
	if content.Role == "" {
		content = &genai.Content{Role: genai.RoleUser, Parts: userContent.Parts}
	}

	store := r.Store()
	userEntryID, err := store.AppendContent(content, "", "", nil)
	if err != nil {
		err = fmt.Errorf("persist user message: %w", err)
		send(Event{Kind: EventError, Err: err})
		return err
	}

	send(Event{Kind: EventTurnStart, EntryID: userEntryID})

	trace := newTrace(userEntryID)
	overflowRetried := false
	callSeq := 0

	for turn := 0; r.maxTurns < 0 || turn < r.maxTurns; turn++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if err := r.maybeAutoCompact(ctx, "auto", send); err != nil && !errors.Is(err, context.Canceled) {
			send(Event{Kind: EventError, Err: err})
		}

		r.mu.RLock()
		model := r.model
		thinking := r.thinking
		r.mu.RUnlock()

		contents := store.BuildAPIContents()
		genCfg := &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText(r.SystemPrompt(), genai.RoleUser),
			Tools:             r.tools.GenAITools(),
			ThinkingConfig:    llm.BuildThinkingConfig(model, thinking),
		}

		if r.hooks.BeforeTurn != nil {
			if err := r.hooks.BeforeTurn(ctx, &contents, genCfg); err != nil {
				send(Event{Kind: EventError, Err: err})
				return err
			}
		}

		modelSpan := trace.queue("")
		send(Event{Kind: EventModelStart, Span: trace.begin(&modelSpan)})
		turnRes, err := llm.Collect(ctx, r.stream, model, contents, genCfg, llm.StreamCallbacks{
			OnText: func(delta string) {
				send(Event{Kind: EventTextDelta, Delta: delta})
			},
			OnThought: func(delta string) {
				send(Event{Kind: EventThoughtDelta, Delta: delta})
			},
		})

		finished := trace.finish(&modelSpan, err)
		trace.deps = []string{modelSpan.ID}
		if err != nil {
			if llm.IsContextOverflow(err) && !overflowRetried && r.compaction.Enabled {
				overflowRetried = true
				if _, cerr := r.compactWithReason(ctx, "overflow", "", send); cerr == nil {
					send(Event{Kind: EventAssistantEnd, Span: finished})
					continue
				}
			}
			if partial := llm.StripFunctionCalls(turnRes.Content); partial != nil && llm.ContentText(partial) != "" {
				entryID, saveErr := store.AppendTracedContent(partial, model, turnRes.StopReason, turnRes.Usage, nil, nil, []session.Span{modelSpan})
				if saveErr != nil {
					send(Event{Kind: EventAssistantEnd, Span: finished})
					return errors.Join(err, fmt.Errorf("persist partial reply: %w", saveErr))
				}
				send(Event{Kind: EventAssistantEnd, Span: finished, EntryID: entryID, StopReason: turnRes.StopReason, Content: partial})
			} else {
				send(Event{Kind: EventAssistantEnd, Span: finished})
			}
			if !errors.Is(err, context.Canceled) {
				send(Event{Kind: EventError, Err: err})
			}
			return err
		}

		if turnRes.Content != nil && len(turnRes.Content.Parts) > 0 {
			modelEntryID, perr := store.AppendTracedContent(turnRes.Content, model, turnRes.StopReason, turnRes.Usage, nil, nil, []session.Span{modelSpan})
			if perr != nil {
				send(Event{Kind: EventAssistantEnd, Span: finished})
				perr = fmt.Errorf("persist model turn: %w", perr)
				send(Event{Kind: EventError, Err: perr})
				return perr
			}
			send(Event{Kind: EventAssistantEnd, Span: finished, EntryID: modelEntryID, StopReason: turnRes.StopReason, Content: turnRes.Content})
		} else {
			send(Event{Kind: EventAssistantEnd, Span: finished})
		}

		calls := llm.ContentFunctionCalls(turnRes.Content)
		if len(calls) == 0 {
			injected, serr := r.injectSteering(ctx, store, send)
			if serr != nil {
				return serr
			}
			if injected {
				continue
			}
			return nil
		}

		// Execute requested function calls, running consecutive read-only calls concurrently,
		// and always persist a matching FunctionResponse for every call in original order.
		spans := make([]session.Span, len(calls))
		respParts, toolDiffs, toolMeta, cancelErr := r.executeToolCalls(ctx, calls, &callSeq, send, trace, modelSpan.ID, spans)

		toolTurn := genai.NewContentFromParts(respParts, genai.RoleUser)
		if _, perr := store.AppendTracedContent(toolTurn, "", "", nil, toolDiffs, toolMeta, spans); perr != nil {
			perr = fmt.Errorf("persist tool responses: %w", perr)
			send(Event{Kind: EventError, Err: perr})
			return perr
		}
		if cancelErr != nil {
			return cancelErr
		}
		if _, serr := r.injectSteering(ctx, store, send); serr != nil {
			return serr
		}
	}

	return &MaxTurnsError{Turns: r.maxTurns}
}

func (r *Runtime) executeToolCalls(
	ctx context.Context,
	calls []*genai.FunctionCall,
	callSeq *int,
	send func(Event),
	trace *runTrace,
	parent string,
	spans []session.Span,
) ([]*genai.Part, map[string]string, map[string]string, error) {
	respParts := make([]*genai.Part, len(calls))
	diffs := make([]string, len(calls))
	metas := make([]string, len(calls))
	var cancelErr error

	for i := 0; i < len(calls); {
		if ctx.Err() != nil {
			cancelErr = ctx.Err()
			for j := i; j < len(calls); j++ {
				respParts[j] = llm.NewFunctionResponsePart(calls[j], "", errors.New("cancelled"))
			}
			break
		}

		// Group consecutive read-only calls into one concurrent batch.
		batchEnd := i + 1
		if r.tools.IsReadOnly(calls[i].Name) {
			for batchEnd < len(calls) && r.tools.IsReadOnly(calls[batchEnd].Name) {
				batchEnd++
			}
		}

		// Scheduling order is deterministic even when workers complete out of order.
		// Siblings depend on the previous batch, never on one another.
		batchLen := batchEnd - i
		keys := make([]string, batchLen)
		next := make([]string, batchLen)
		for off := range batchLen {
			k := i + off
			keys[off] = nextCallKey(calls[k], callSeq)
			queued := trace.queue(parent)
			spans[k] = queued
			next[off] = queued.ID
			send(Event{Kind: EventToolStart, CallKey: keys[off], FunctionCall: calls[k], Span: &queued})
		}
		workers := min(batchLen, maxParallelTools)
		work := func(start int) {
			for off := start; off < batchLen; off += workers {
				k := i + off
				respParts[k], diffs[k], metas[k] = r.runToolCallBody(ctx, calls[k], keys[off], send, trace, &spans[k])
			}
		}
		if workers == 1 {
			work(0)
		} else {
			var wg sync.WaitGroup
			for start := range workers {
				wg.Go(func() { work(start) })
			}
			wg.Wait()
		}
		trace.deps = next
		if ctx.Err() != nil {
			cancelErr = ctx.Err()
		}
		i = batchEnd
	}

	toolDiffs := collectPerCallStrings(calls, diffs)
	toolMeta := collectPerCallStrings(calls, metas)
	return respParts, toolDiffs, toolMeta, cancelErr
}

func collectPerCallStrings(calls []*genai.FunctionCall, vals []string) map[string]string {
	var out map[string]string
	for idx, v := range vals {
		if v == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		key := fmt.Sprintf("#%d", idx)
		if calls[idx] != nil && calls[idx].ID != "" {
			key = calls[idx].ID
		}
		out[key] = v
	}
	return out
}

func nextCallKey(call *genai.FunctionCall, seq *int) string {
	*seq++
	if call != nil && call.ID != "" {
		return call.ID
	}
	return fmt.Sprintf("call_%d", *seq)
}

func (r *Runtime) runToolCallBody(ctx context.Context, call *genai.FunctionCall, callKey string, send func(Event), trace *runTrace, span *session.Span) (part *genai.Part, diff, meta string) {
	defer func() {
		if v := recover(); v != nil {
			err := fmt.Errorf("tool %s interrupted by panic: %v", call.Name, v)
			part = llm.NewFunctionResponsePart(call, "", err)
			send(Event{Kind: EventToolEnd, Span: trace.finish(span, err), CallKey: callKey, FunctionCall: call, Err: err})
		}
	}()

	var (
		res     tool.Result
		toolErr error
	)
	if ctx.Err() != nil {
		toolErr = ctx.Err()
	} else if r.hooks.BeforeToolCall != nil {
		toolErr = r.hooks.BeforeToolCall(ctx, call)
	}
	if toolErr == nil {
		res, toolErr = r.executeBounded(ctx, call, func() {
			send(Event{Kind: EventExecuting, CallKey: callKey, Span: trace.begin(span)})
		}, func(chunk string) {
			send(Event{Kind: EventToolUpdate, CallKey: callKey, FunctionCall: call, Output: chunk})
		})
	}
	if r.hooks.AfterToolCall != nil {
		r.hooks.AfterToolCall(ctx, call, &res, toolErr)
	}

	resCopy := res
	send(Event{
		Kind:         EventToolEnd,
		Span:         trace.finish(span, toolErr),
		CallKey:      callKey,
		FunctionCall: call,
		ToolResult:   &resCopy,
		Err:          toolErr,
	})
	return llm.NewFunctionResponsePart(call, res.Output, toolErr), res.Diff, tool.FormatMeta(res.Meta)
}

// ExecBash executes an interactive !cmd (included in context) or !!cmd (local only).
func (r *Runtime) ExecBash(ctx context.Context, command string, excludeFromContext bool, emit func(Event)) (session.BashRecord, error) {
	send := safeEmit(emit)

	trace := newTrace(session.NewID())
	span := trace.queue("")
	queued := span
	send(Event{Kind: EventBashStart, Span: &queued, Command: command, ExcludeFromContext: excludeFromContext})

	if r.resolvedShellErr != nil {
		send(Event{Kind: EventBashEnd, Span: trace.finish(&span, r.resolvedShellErr), Command: command, Err: r.resolvedShellErr})
		return session.BashRecord{}, r.resolvedShellErr
	}
	if err := toolSlots.Acquire(ctx); err != nil {
		send(Event{Kind: EventBashEnd, Span: trace.finish(&span, err), Command: command, Err: err})
		return session.BashRecord{}, err
	}
	defer toolSlots.Release()

	send(Event{Kind: EventExecuting, Span: trace.begin(&span)})
	out, err := tool.RunBashResolved(ctx, r.cwd, r.resolvedShell, command, 0, func(chunk string) {
		send(Event{Kind: EventBashUpdate, Command: command, Output: chunk})
	})
	if err != nil {
		send(Event{Kind: EventBashEnd, Span: trace.finish(&span, err), Command: command, Err: err})
		return session.BashRecord{}, err
	}

	rec := session.BashRecord{
		Command:            command,
		Output:             out.Output,
		ExitCode:           out.ExitCode,
		Cancelled:          out.Cancelled,
		Truncated:          out.Truncated,
		FullOutputPath:     out.FullOutputPath,
		ExcludeFromContext: excludeFromContext,
	}
	store := r.Store()
	var resultErr error
	if rec.Cancelled || ctx.Err() != nil {
		resultErr = context.Canceled
	} else if rec.ExitCode != 0 {
		resultErr = fmt.Errorf("exit %d", rec.ExitCode)
	}
	finished := trace.finish(&span, resultErr)
	bashEntryID, perr := store.AppendTracedBash(rec, []session.Span{span})
	if perr != nil {
		send(Event{Kind: EventBashEnd, Span: finished, Bash: &rec, Err: perr})
		return rec, perr
	}
	send(Event{Kind: EventBashEnd, Span: finished, EntryID: bashEntryID, Bash: &rec})
	if rec.Cancelled || ctx.Err() != nil {
		return rec, context.Canceled
	}
	return rec, nil
}

// Compact manually summarizes older session turns with optional focus instructions.
func (r *Runtime) Compact(ctx context.Context, customInstructions string, emit func(Event)) (session.CompactionRecord, error) {
	return r.compactWithReason(ctx, "manual", customInstructions, emit)
}

func (r *Runtime) maybeAutoCompact(ctx context.Context, reason string, emit func(Event)) error {
	if !r.compaction.Enabled {
		return nil
	}
	stats := r.Stats()
	if !session.ShouldCompact(stats.ContextTokens, stats.ContextWindow, r.compaction) {
		return nil
	}
	_, err := r.compactWithReason(ctx, reason, "", emit)
	return err
}

func (r *Runtime) compactWithReason(ctx context.Context, reason, custom string, emit func(Event)) (session.CompactionRecord, error) {
	send := safeEmit(emit)

	r.mu.RLock()
	store := r.store
	model := r.model
	r.mu.RUnlock()

	send(Event{Kind: EventCompactionStart, Reason: reason})
	compCfg := r.compaction
	if compCfg.FileOps == nil && r.tools != nil {
		compCfg.FileOps = func(call *genai.FunctionCall) (readPaths, modifiedPaths []string) {
			if call == nil {
				return nil, nil
			}
			op := r.tools.FileOps(call.Name, call.Args)
			return op.Read, op.Modified
		}
	}
	rec, err := session.Compact(ctx, r.stream, model, store.CompactionEntries(), compCfg, custom)
	if err != nil {
		send(Event{Kind: EventCompactionEnd, Reason: reason, Err: err})
		return session.CompactionRecord{}, err
	}
	rec.Reason = reason
	compEntryID, perr := store.AppendCompaction(rec)
	if perr != nil {
		send(Event{Kind: EventCompactionEnd, Reason: reason, Err: perr})
		return session.CompactionRecord{}, perr
	}
	send(Event{Kind: EventCompactionEnd, EntryID: compEntryID, Reason: reason, Compaction: &rec})
	return rec, nil
}

// toolSlots bounds aggregate tool and shell execution across concurrent sessions.
var toolSlots = make(limits.Pool, limits.Setting("PI_TOOL_SLOTS", maxParallelTools, 64))

func (r *Runtime) executeBounded(ctx context.Context, call *genai.FunctionCall, start func(), update func(string)) (res tool.Result, err error) {
	if err := toolSlots.Acquire(ctx); err != nil {
		return res, err
	}
	defer toolSlots.Release()
	start()
	return r.tools.ExecuteMap(ctx, call.Name, call.Args, update)
}
