package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"google.golang.org/genai"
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

// Registry stores tools in deterministic registration order.
type Registry struct {
	order []string
	tools map[string]Tool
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

// Register adds or replaces a tool by name.
func (r *Registry) Register(t Tool) {
	name := t.Name()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
}

// Get retrieves a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// All returns all registered tools in registration order.
func (r *Registry) All() []Tool {
	out := make([]Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name])
	}
	return out
}

// GenAITools returns native Gemini tool declarations in registration order.
func (r *Registry) GenAITools() []*genai.Tool {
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
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

// Execute dispatches a tool invocation by name with raw JSON arguments.
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage, onUpdate func(string)) (Result, error) {
	t, ok := r.tools[name]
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
	p := strings.TrimSpace(raw)
	p = strings.TrimPrefix(p, "@")
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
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
	key := filepath.Clean(path)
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

// atomicWriteFile writes data to a temporary file in the same directory, fsyncs it,
// and atomically replaces path via os.Rename so crashes cannot leave a half-written file.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".pi-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
