package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	bashCommandEnvVar        = "PI_BASH_COMMAND"
	windowsEnvCommandRunner  = `: "${PI_BASH_COMMAND?pi: missing PI_BASH_COMMAND}"; eval -- "unset PI_BASH_COMMAND; $PI_BASH_COMMAND"`
	bashTailBufferBytes      = 256 * 1024 // rolling tail window kept in RAM (>5x DefaultMaxBytes)
	bashStreamUpdateInterval = 100 * time.Millisecond
	bashSpillMaxAge          = 7 * 24 * time.Hour
)

var spillPruneOnce sync.Once

func createBashSpillFile() (*os.File, error) {
	dir := filepath.Join(os.TempDir(), "pi-go-bash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	spillPruneOnce.Do(func() {
		go pruneOldSpillFiles(dir, bashSpillMaxAge)
	})
	return os.CreateTemp(dir, "bash-*.log")
}

func pruneOldSpillFiles(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".log") {
			continue
		}
		if info, err := de.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, de.Name()))
		}
	}
}

// bashWaitDelay limits how long cmd.Wait waits for inherited stdio pipes after
// the shell process exits (e.g. when a command spawns a background daemon).
var bashWaitDelay = 3 * time.Second

// BashOutput holds the structured result of a bash command execution.
type BashOutput struct {
	Output         string
	ExitCode       int
	TimedOut       bool
	Cancelled      bool
	Truncated      bool
	FullOutputPath string
	Duration       time.Duration
}

// ResolvedShell holds a pre-resolved bash binary and command-passing strategy.
type ResolvedShell struct {
	Path      string
	Args      []string
	Transport string
}

// ShellEnv reports CLI tool availability probed once in the resolved bash shell.
type ShellEnv struct {
	ShellPath string
	HasRG     bool
	HasGit    bool
	Probed    bool
}

var shellEnvCache sync.Map // resolved shell path -> ShellEnv

// ProbeShellEnv checks once per resolved shell path whether rg and git are available.
func ProbeShellEnv(_ string, customShell string) ShellEnv {
	shell, err := ResolveBashShell(customShell)
	if err != nil {
		return ShellEnv{}
	}
	return ProbeShellEnvResolved(shell)
}

// ProbeShellEnvResolved checks once per resolved shell path whether rg and git are available.
func ProbeShellEnvResolved(shell ResolvedShell) ShellEnv {
	if shell.Path == "" {
		return ShellEnv{}
	}
	if cached, ok := shellEnvCache.Load(shell.Path); ok {
		return cached.(ShellEnv)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Run without pinning a specific workspace cwd so background probes never lock temp directories on Windows.
	out, err := RunBashResolved(ctx, "", shell, `command -v rg >/dev/null 2>&1 && echo RG=1; command -v git >/dev/null 2>&1 && echo GIT=1; true`, 0, nil)
	if err != nil || out.TimedOut || out.Cancelled {
		return ShellEnv{ShellPath: shell.Path}
	}
	env := ShellEnv{
		ShellPath: shell.Path,
		HasRG:     strings.Contains(out.Output, "RG=1"),
		HasGit:    strings.Contains(out.Output, "GIT=1"),
		Probed:    true,
	}
	shellEnvCache.Store(shell.Path, env)
	return env
}

// BashTool executes shell commands via bash.
type BashTool struct {
	cwd        string
	resolved   ResolvedShell
	resolveErr error
}

// NewBashTool creates a BashTool anchored at cwd, resolving the bash binary once.
func NewBashTool(cwd string, shellPath string) *BashTool {
	resolved, err := ResolveBashShell(shellPath)
	return &BashTool{
		cwd:        cwd,
		resolved:   resolved,
		resolveErr: err,
	}
}

// ResolvedShell returns the shell binary resolved when the BashTool was constructed.
func (t *BashTool) ResolvedShell() (ResolvedShell, error) {
	return t.resolved, t.resolveErr
}

func (t *BashTool) Name() string { return "bash" }

func (t *BashTool) SummarizeArgs(args map[string]any) string {
	cmd, _ := args["command"].(string)
	cmd = strings.Join(strings.Fields(cmd), " ")
	runes := []rune(cmd)
	if len(runes) <= 90 {
		return cmd
	}
	return string(runes[:87]) + "..."
}
func (t *BashTool) PromptSnippet() string {
	return "Execute bash commands (ls, rg, find, git, tests, etc.)"
}
func (t *BashTool) PromptGuidelines() []string {
	return []string{"Use bash for listing, searching, git operations, builds, and running tests."}
}

func (t *BashTool) Description() string {
	return fmt.Sprintf(
		"Execute a bash command in the working directory. Returns combined stdout and stderr, truncated to the last %d lines or %s (whichever is hit first). Full output is saved to a temp file when truncated.",
		DefaultMaxLines,
		FormatSize(DefaultMaxBytes),
	)
}

func (t *BashTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "Bash command to execute",
			},
			"timeout": map[string]any{
				"type":        "integer",
				"description": "Optional timeout in seconds",
			},
		},
		"required": []string{"command"},
	}
}

type bashArgs struct {
	Command string `json:"command"`
	Timeout *int   `json:"timeout,omitempty"`
}

func (t *BashTool) Execute(ctx context.Context, rawArgs json.RawMessage, onUpdate func(string)) (Result, error) {
	var args bashArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{}, fmt.Errorf("invalid bash arguments: %w", err)
	}
	if strings.TrimSpace(args.Command) == "" {
		return Result{}, errors.New("command is required")
	}

	var timeout time.Duration
	if args.Timeout != nil {
		if *args.Timeout <= 0 {
			return Result{}, errors.New("timeout must be a positive number of seconds")
		}
		timeout = time.Duration(*args.Timeout) * time.Second
	}

	if t.resolveErr != nil {
		return Result{}, t.resolveErr
	}

	out, err := RunBashResolved(ctx, t.cwd, t.resolved, args.Command, timeout, onUpdate)
	if err != nil {
		return Result{}, err
	}

	text := out.Output
	if text == "" {
		text = "(no output)"
	}

	if out.Truncated {
		if out.FullOutputPath != "" {
			text += fmt.Sprintf("\n\n[Output truncated. Full output saved to: %s]", out.FullOutputPath)
		} else {
			text += "\n\n[Output truncated]"
		}
	}

	meta := map[string]any{
		"exit_code": out.ExitCode,
		"truncated": out.Truncated,
		"duration":  out.Duration.Round(time.Millisecond).String(),
	}
	if out.FullOutputPath != "" {
		meta["full_output_path"] = out.FullOutputPath
	}

	if out.Cancelled {
		return Result{Output: text + "\n\nCommand cancelled.", Meta: meta}, errors.New("command cancelled")
	}
	if out.TimedOut {
		msg := fmt.Sprintf("%s\n\nCommand timed out after %s.", text, timeout)
		return Result{Output: msg, Meta: meta}, fmt.Errorf("command timed out after %s", timeout)
	}
	if out.ExitCode != 0 {
		msg := fmt.Sprintf("%s\n\nCommand exited with code %d.", text, out.ExitCode)
		return Result{Output: msg, Meta: meta}, fmt.Errorf("command exited with code %d", out.ExitCode)
	}
	return Result{Output: text, Meta: meta}, nil
}

// RunBash resolves the shell and executes a command, streaming combined stdout/stderr updates.
func RunBash(
	ctx context.Context,
	cwd string,
	customShell string,
	command string,
	timeout time.Duration,
	onUpdate func(string),
) (BashOutput, error) {
	shell, err := ResolveBashShell(customShell)
	if err != nil {
		return BashOutput{}, err
	}
	return RunBashResolved(ctx, cwd, shell, command, timeout, onUpdate)
}

// RunBashResolved executes a shell command with a pre-resolved shell without per-command Stat/LookPath calls.
// Shared between the bash tool and interactive !cmd / !!cmd shell escapes.
func RunBashResolved(
	ctx context.Context,
	cwd string,
	shell ResolvedShell,
	command string,
	timeout time.Duration,
	onUpdate func(string),
) (BashOutput, error) {
	if shell.Path == "" {
		return BashOutput{}, errors.New("resolved shell path is empty")
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmdArgs := append([]string{}, shell.Args...)
	if shell.Transport == "argv" {
		cmdArgs = append(cmdArgs, command)
	}

	cmd := exec.CommandContext(runCtx, shell.Path, cmdArgs...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	configureShellProcess(cmd)
	cmd.Cancel = func() error {
		return killProcessTree(cmd)
	}
	cmd.WaitDelay = bashWaitDelay

	env := os.Environ()
	if shell.Transport == "env" {
		env = append(env, bashCommandEnvVar+"="+command)
	}
	cmd.Env = env

	if shell.Transport == "stdin" {
		cmd.Stdin = strings.NewReader(command + "\n")
	}

	writer := newStreamingBuffer(DefaultMaxLines, DefaultMaxBytes, bashTailBufferBytes, onUpdate)
	cmd.Stdout = writer
	cmd.Stderr = writer

	start := time.Now()
	if err := cmd.Start(); err != nil {
		writer.Close()
		if runCtx.Err() != nil {
			timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
			return BashOutput{
				TimedOut:  timedOut,
				Cancelled: !timedOut,
				Duration:  time.Since(start),
			}, nil
		}
		return BashOutput{}, fmt.Errorf("start bash (%s): %w", shell.Path, err)
	}

	waitErr := cmd.Wait()

	timedOut := false
	cancelled := false
	if waitErr != nil && runCtx.Err() != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			timedOut = true
		} else {
			cancelled = true
		}
	}

	tailRaw, spillPath := writer.Finish()
	trunc := TruncateTail(tailRaw, DefaultMaxLines, DefaultMaxBytes)

	res := BashOutput{
		Output:         trunc.Content,
		TimedOut:       timedOut,
		Cancelled:      cancelled,
		Truncated:      trunc.Truncated,
		FullOutputPath: spillPath,
		Duration:       time.Since(start),
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(waitErr, &exitErr):
			res.ExitCode = exitErr.ExitCode()
		case errors.Is(waitErr, exec.ErrWaitDelay):
			// Shell exited while a background child kept stdio pipes open; preserve the shell's exit code.
			if cmd.ProcessState != nil {
				res.ExitCode = cmd.ProcessState.ExitCode()
			}
		case !timedOut && !cancelled:
			res.ExitCode = 1
		}
	}

	return res, nil
}

// ResolveBashShell finds a working bash binary across Windows (preferring Git Bash) and Unix.
func ResolveBashShell(custom string) (ResolvedShell, error) {
	if custom == "" {
		custom = strings.TrimSpace(os.Getenv("PI_SHELL"))
	}
	if custom != "" {
		if _, statErr := os.Stat(custom); statErr != nil {
			return ResolvedShell{}, fmt.Errorf("custom shell not found: %s", custom)
		}
		return shellConfigForPath(custom)
	}

	if runtime.GOOS == "windows" {
		// 1. Check standard Git for Windows paths before PATH (avoids System32/WindowsApps WSL shim).
		candidates := []string{}
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			candidates = append(candidates, filepath.Join(pf, "Git", "bin", "bash.exe"))
		}
		if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
			candidates = append(candidates, filepath.Join(pf86, "Git", "bin", "bash.exe"))
		}
		for _, c := range candidates {
			if _, statErr := os.Stat(c); statErr == nil {
				return shellConfigForPath(c)
			}
		}

		// 2. Find Git Bash relative to git.exe on PATH.
		if gitPath, lookErr := exec.LookPath("git.exe"); lookErr == nil {
			// Typical layout: <GitRoot>\cmd\git.exe -> <GitRoot>\bin\bash.exe
			gitRoot := filepath.Dir(filepath.Dir(gitPath))
			gitBash := filepath.Join(gitRoot, "bin", "bash.exe")
			if _, statErr := os.Stat(gitBash); statErr == nil {
				return shellConfigForPath(gitBash)
			}
		}

		// 3. Fallback to bash.exe on PATH (MSYS2, Cygwin, WSL).
		if bashPath, lookErr := exec.LookPath("bash.exe"); lookErr == nil {
			return shellConfigForPath(bashPath)
		}

		return ResolvedShell{}, errors.New("no bash shell found; install Git for Windows or set PI_SHELL")
	}

	// Unix: prefer /bin/bash, then bash on PATH, then /bin/sh.
	if _, statErr := os.Stat("/bin/bash"); statErr == nil {
		return ResolvedShell{Path: "/bin/bash", Args: []string{"-c"}, Transport: "argv"}, nil
	}
	if bashPath, lookErr := exec.LookPath("bash"); lookErr == nil {
		return ResolvedShell{Path: bashPath, Args: []string{"-c"}, Transport: "argv"}, nil
	}
	return ResolvedShell{Path: "/bin/sh", Args: []string{"-c"}, Transport: "argv"}, nil
}

func shellConfigForPath(path string) (ResolvedShell, error) {
	if runtime.GOOS != "windows" {
		return ResolvedShell{Path: path, Args: []string{"-c"}, Transport: "argv"}, nil
	}
	lower := strings.ToLower(filepath.Clean(path))
	// Legacy WSL launcher in System32 reads command from stdin cleanly.
	if strings.HasSuffix(lower, `\system32\bash.exe`) || strings.HasSuffix(lower, `\sysnative\bash.exe`) {
		return ResolvedShell{Path: path, Args: []string{"-s"}, Transport: "stdin"}, nil
	}
	// WindowsApps WSL alias does not pass Windows env vars; use argv.
	if strings.Contains(lower, `\windowsapps\`) {
		return ResolvedShell{Path: path, Args: []string{"-c"}, Transport: "argv"}, nil
	}
	// Git Bash / MSYS2 / Cygwin: pass command via env var to avoid Cygwin's ~8KB argv/newline bug.
	base := strings.ToLower(filepath.Base(lower))
	if base == "bash.exe" || base == "bash" {
		return ResolvedShell{Path: path, Args: []string{"-c", windowsEnvCommandRunner}, Transport: "env"}, nil
	}
	return ResolvedShell{Path: path, Args: []string{"-c"}, Transport: "argv"}, nil
}

// streamingBuffer keeps a bounded rolling tail in RAM, streams full output to a temp file
// once truncation thresholds are crossed, and emits throttled tail updates for the TUI.
type streamingBuffer struct {
	mu         sync.Mutex
	maxLines   int
	maxBytes   int
	tailCap    int
	tail       []byte
	totalBytes int
	newlines   int
	lastByte   byte
	spilled    bool
	spillFile  *os.File
	spillPath  string
	spillErr   error
	onUpdate   func(string)
	lastUpdate time.Time
	dirty      bool
}

func newStreamingBuffer(maxLines, maxBytes, tailCap int, onUpdate func(string)) *streamingBuffer {
	if tailCap < maxBytes*2 {
		tailCap = maxBytes * 2
	}
	return &streamingBuffer{
		maxLines: maxLines,
		maxBytes: maxBytes,
		tailCap:  tailCap,
		onUpdate: onUpdate,
	}
}

func (s *streamingBuffer) lineCountLocked() int {
	if s.totalBytes == 0 {
		return 0
	}
	if s.lastByte == '\n' {
		return s.newlines
	}
	return s.newlines + 1
}

func (s *streamingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var (
		emitSnap string
		emitFn   func(string)
	)

	s.mu.Lock()
	s.totalBytes += len(p)
	s.newlines += bytes.Count(p, []byte{'\n'})
	s.lastByte = p[len(p)-1]

	// Lazily open spill file as soon as output crosses truncation thresholds.
	// Since tailCap > maxBytes, s.tail still holds 100% of prior bytes on first trigger.
	needSpill := s.totalBytes > s.maxBytes || s.lineCountLocked() > s.maxLines
	if needSpill && !s.spilled && s.spillErr == nil {
		f, err := createBashSpillFile()
		if err != nil {
			s.spillErr = err
		} else {
			s.spillFile = f
			s.spillPath = f.Name()
			s.spilled = true
			if len(s.tail) > 0 {
				if _, werr := f.Write(s.tail); werr != nil {
					s.failSpillLocked(werr)
				}
			}
		}
	}

	if s.spillFile != nil {
		if _, werr := s.spillFile.Write(p); werr != nil {
			s.failSpillLocked(werr)
		}
	}

	// Keep only the trailing s.tailCap bytes in RAM.
	if len(p) >= s.tailCap {
		s.tail = append(s.tail[:0], p[len(p)-s.tailCap:]...)
		s.tail = trimLeadingPartialUTF8(s.tail)
	} else {
		s.tail = append(s.tail, p...)
		if len(s.tail) > s.tailCap {
			drop := len(s.tail) - s.tailCap
			trimmed := trimLeadingPartialUTF8(s.tail[drop:])
			copy(s.tail, trimmed)
			s.tail = s.tail[:len(trimmed)]
		}
	}

	s.dirty = true
	if s.onUpdate != nil && time.Since(s.lastUpdate) >= bashStreamUpdateInterval {
		s.lastUpdate = time.Now()
		s.dirty = false
		emitSnap = tailSnippetBytes(s.tail, 40, 8*1024)
		emitFn = s.onUpdate
	}
	s.mu.Unlock()

	if emitFn != nil {
		emitFn(emitSnap)
	}
	return len(p), nil
}

func (s *streamingBuffer) failSpillLocked(err error) {
	s.spillErr = err
	if s.spillFile != nil {
		_ = s.spillFile.Close()
		s.spillFile = nil
	}
	if s.spillPath != "" {
		_ = os.Remove(s.spillPath)
		s.spillPath = ""
	}
}

func (s *streamingBuffer) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spillFile != nil {
		_ = s.spillFile.Close()
		s.spillFile = nil
	}
}

func (s *streamingBuffer) Finish() (tail string, spillPath string) {
	var (
		emitSnap string
		emitFn   func(string)
	)
	s.mu.Lock()
	if s.onUpdate != nil && s.dirty {
		s.dirty = false
		emitSnap = tailSnippetBytes(s.tail, 40, 8*1024)
		emitFn = s.onUpdate
	}
	if s.spillFile != nil {
		if err := s.spillFile.Close(); err != nil {
			s.spillFile = nil
			s.failSpillLocked(err)
		} else {
			s.spillFile = nil
		}
	}
	tail = string(s.tail)
	spillPath = s.spillPath
	s.mu.Unlock()

	if emitFn != nil {
		emitFn(emitSnap)
	}
	return tail, spillPath
}

// tailSnippetBytes scans backwards at most maxBytes / maxLines from the end of b
// without allocating a full-buffer string or splitting all lines.
func tailSnippetBytes(b []byte, maxLines, maxBytes int) string {
	end := len(b)
	if end == 0 {
		return ""
	}
	if b[end-1] == '\n' {
		end--
	}
	if end == 0 {
		return ""
	}
	minStart := 0
	if maxBytes > 0 && end > maxBytes {
		minStart = end - maxBytes
	}
	lines := 0
	pos := end
	start := end
	for pos > minStart && lines < maxLines {
		nl := bytes.LastIndexByte(b[minStart:pos], '\n')
		var lineStart int
		if nl == -1 {
			lineStart = minStart
		} else {
			lineStart = minStart + nl + 1
		}
		if end-lineStart > maxBytes {
			if lines == 0 {
				return string(trimLeadingPartialUTF8(b[minStart:end]))
			}
			break
		}
		start = lineStart
		lines++
		if nl == -1 {
			break
		}
		pos = lineStart - 1
	}
	if start == end {
		return string(trimLeadingPartialUTF8(b[minStart:end]))
	}
	return string(trimLeadingPartialUTF8(b[start:end]))
}

func trimLeadingPartialUTF8(b []byte) []byte {
	i := 0
	for i < len(b) && i < utf8.UTFMax && !utf8.RuneStart(b[i]) {
		i++
	}
	return b[i:]
}
