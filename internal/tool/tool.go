package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// ReadOnlyTool may be implemented by side-effect-free tools that can safely execute
// concurrently with other read-only tools in the same model turn.
type ReadOnlyTool interface {
	ReadOnly() bool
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

// IsReadOnly reports whether name refers to a registered tool opting into parallel read-only execution.
func (r *Registry) IsReadOnly(name string) bool {
	t, ok := r.tools[name]
	if !ok {
		return false
	}
	ro, ok := t.(ReadOnlyTool)
	return ok && ro.ReadOnly()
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
	} else if target, err := resolveWriteTarget(key); err == nil {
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

// resolveWriteTarget follows symlinks (including dangling symlink chains) so atomic writes
// update the symlink target rather than replacing the symlink itself with a regular file.
func resolveWriteTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	cur := path
	for i := 0; i < 40; i++ {
		li, lerr := os.Lstat(cur)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return cur, nil
			}
			return "", lerr
		}
		if li.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		target, rerr := os.Readlink(cur)
		if rerr != nil {
			return "", rerr
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		cur = filepath.Clean(target)
	}
	return "", fmt.Errorf("too many symlink hops resolving %s", path)
}

// atomicWriteFile writes data to a temporary file in the target's directory, fsyncs it,
// and atomically replaces the target via rename so crashes cannot leave a half-written file
// and existing symlinks are preserved.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	targetPath, err := resolveWriteTarget(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(targetPath)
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
	if err := renameWithRetry(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
