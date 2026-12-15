package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"google.golang.org/genai"

	"pi-go/internal/fsutil"
)

// Result is the outcome of executing a Tool.
type Result struct {
	Output string         // Model-facing text result.
	Diff   string         // Optional human-readable diff (e.g. from edit).
	Meta   map[string]any // Optional structured metadata for UI/logging.
}

// Tool is the single abstraction every agent tool implements.
type Tool interface {
	Name() string
	Description() string
	PromptSnippet() string
	PromptGuidelines() []string
	Parameters() map[string]any
	Execute(ctx context.Context, args json.RawMessage, onUpdate func(string)) (Result, error)
}

// ReadOnlyTool may be implemented by side-effect-free tools that can safely execute
// concurrently with other read-only tools in the same model turn.
type ReadOnlyTool interface {
	ReadOnly() bool
}

// FileOp reports workspace paths read or modified by a single tool invocation.
type FileOp struct {
	Read     []string
	Modified []string
}

// FileTool may be implemented by tools that read or modify workspace files so compaction
// checkpoints can track touched files without hardcoding tool names.
type FileTool interface {
	FileOps(args map[string]any) FileOp
}

// ArgSummarizer may be implemented by tools to return a concise 1-line summary of call arguments
// for display in the UI.
type ArgSummarizer interface {
	SummarizeArgs(args map[string]any) string
}

// Registry stores tools in deterministic registration order.
type Registry struct {
	mu          sync.RWMutex
	order       []string
	tools       map[string]Tool
	cachedGenAI []*genai.Tool
}

// NewRegistry creates an empty tool registry.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// DefaultRegistry registers the four core coding tools: read, write, edit, bash.
func DefaultRegistry(cwd string, shellPath string) *Registry {
	locker := newFileLocker()
	reg := NewRegistry()
	reg.Register(NewReadTool(cwd))
	reg.Register(NewWriteTool(cwd, locker))
	reg.Register(NewEditTool(cwd, locker))
	reg.Register(NewBashTool(cwd, shellPath))
	return reg
}

// ForDirectory rebinds only built-in tools. Keep the registry's custom tools,
// shell resolution and shared file locks across concurrent workspaces.
func (r *Registry) ForDirectory(cwd string) *Registry {
	reg := NewRegistry()
	for _, t := range r.All() {
		switch v := t.(type) {
		case *ReadTool:
			t = NewReadTool(cwd)
		case *WriteTool:
			t = NewWriteTool(cwd, v.locker)
		case *EditTool:
			t = NewEditTool(cwd, v.locker)
		case *BashTool:
			bash := *v
			bash.cwd = cwd
			t = &bash
		}
		reg.Register(t)
	}
	return reg
}

// Register adds or replaces a tool by name.
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Name()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
	r.cachedGenAI = nil
}

// Get retrieves a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	return t, ok
}

// IsReadOnly reports whether name refers to a registered tool opting into parallel read-only execution.
func (r *Registry) IsReadOnly(name string) bool {
	t, ok := r.Get(name)
	if !ok {
		return false
	}
	ro, ok := t.(ReadOnlyTool)
	return ok && ro.ReadOnly()
}

// FileOps returns the workspace paths read or modified by a tool call if the tool implements FileTool.
func (r *Registry) FileOps(name string, args map[string]any) FileOp {
	t, ok := r.Get(name)
	if !ok {
		return FileOp{}
	}
	ft, ok := t.(FileTool)
	if !ok {
		return FileOp{}
	}
	return ft.FileOps(args)
}

// SummarizeArgs returns a concise 1-line argument summary if the tool implements ArgSummarizer.
func (r *Registry) SummarizeArgs(name string, args map[string]any) (string, bool) {
	t, ok := r.Get(name)
	if !ok {
		return "", false
	}
	as, ok := t.(ArgSummarizer)
	if !ok {
		return "", false
	}
	return as.SummarizeArgs(args), true
}

// Names returns all registered tool names in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	out := append([]string(nil), r.order...)
	r.mu.RUnlock()
	return out
}

// All returns all registered tools in registration order.
func (r *Registry) All() []Tool {
	r.mu.RLock()
	out := make([]Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name])
	}
	r.mu.RUnlock()
	return out
}

// GenAITools returns cached native Gemini tool declarations in registration order.
func (r *Registry) GenAITools() []*genai.Tool {
	r.mu.RLock()
	if r.cachedGenAI != nil {
		cached := r.cachedGenAI
		r.mu.RUnlock()
		return cached
	}
	if len(r.order) == 0 {
		r.mu.RUnlock()
		return nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cachedGenAI != nil {
		return r.cachedGenAI
	}
	if len(r.order) == 0 {
		return nil
	}
	decls := make([]*genai.FunctionDeclaration, 0, len(r.order))
	for _, name := range r.order {
		t := r.tools[name]
		decls = append(decls, &genai.FunctionDeclaration{
			Name:                 t.Name(),
			Description:          t.Description(),
			ParametersJsonSchema: t.Parameters(),
		})
	}
	r.cachedGenAI = []*genai.Tool{{FunctionDeclarations: decls}}
	return r.cachedGenAI
}

// Execute dispatches a tool invocation by name with raw JSON arguments.
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage, onUpdate func(string)) (Result, error) {
	t, ok := r.Get(name)
	if !ok {
		return Result{}, fmt.Errorf("unknown tool %q", name)
	}
	return t.Execute(ctx, args, onUpdate)
}

// ExecuteMap dispatches a tool invocation directly from genai.FunctionCall.Args.
func (r *Registry) ExecuteMap(ctx context.Context, name string, args map[string]any, onUpdate func(string)) (Result, error) {
	raw := json.RawMessage(`{}`)
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			return Result{}, fmt.Errorf("marshal tool %q args: %w", name, err)
		}
		raw = b
	}
	return r.Execute(ctx, name, raw, onUpdate)
}

// ResolvePath resolves a model-supplied path relative to cwd, expanding ~ and stripping leading @.
func ResolvePath(cwd, raw string) string {
	return fsutil.ResolvePath(cwd, raw)
}

// FormatMeta formats structured tool Result.Meta into a concise 1-line summary for UI display and persistence.
func FormatMeta(meta map[string]any) string {
	if len(meta) == 0 {
		return ""
	}
	var parts []string
	if code, ok := metaInt(meta["exit_code"]); ok && code != 0 {
		parts = append(parts, fmt.Sprintf("exit %d", code))
	}
	if dur, ok := meta["duration"].(string); ok && strings.TrimSpace(dur) != "" {
		parts = append(parts, strings.TrimSpace(dur))
	}
	if edits, ok := metaInt(meta["edits"]); ok && edits > 0 {
		if edits == 1 {
			parts = append(parts, "1 edit")
		} else {
			parts = append(parts, fmt.Sprintf("%d edits", edits))
		}
	}
	if lines, ok := metaInt(meta["lines"]); ok && lines > 0 {
		parts = append(parts, fmt.Sprintf("%d lines", lines))
	} else if totalLines, ok := metaInt(meta["total_lines"]); ok && totalLines > 0 {
		parts = append(parts, fmt.Sprintf("%d lines", totalLines))
	}
	if nBytes, ok := metaInt(meta["bytes"]); ok && nBytes > 0 {
		parts = append(parts, fsutil.FormatSize(nBytes))
	} else if sz, ok := metaInt(meta["file_size"]); ok && sz > 0 && len(parts) == 0 {
		parts = append(parts, fsutil.FormatSize(sz))
	}
	if trunc, ok := meta["truncated"].(bool); ok && trunc {
		parts = append(parts, "truncated")
	}
	return strings.Join(parts, " · ")
}

func metaInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	default:
		return 0, false
	}
}

// fileLocker serializes mutations targeting the same file path.
type fileLocker struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newFileLocker() *fileLocker {
	return &fileLocker{locks: make(map[string]*sync.Mutex)}
}

func (fl *fileLocker) Lock(path string) func() {
	key := canonicalLockKey(path)
	fl.mu.Lock()
	m, ok := fl.locks[key]
	if !ok {
		m = &sync.Mutex{}
		fl.locks[key] = m
	}
	fl.mu.Unlock()

	m.Lock()
	return m.Unlock
}

// canonicalLockKey normalizes symlinks and case-insensitive OS paths so aliases share one mutex.
func canonicalLockKey(path string) string {
	key := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	} else if target, err := fsutil.ResolveWriteTarget(key); err == nil {
		if dirResolved, derr := filepath.EvalSymlinks(filepath.Dir(target)); derr == nil {
			key = filepath.Join(dirResolved, filepath.Base(target))
		} else {
			key = target
		}
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		key = strings.ToLower(key)
	}
	return key
}
