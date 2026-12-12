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
)

const (
	bashCommandEnvVar        = "PI_BASH_COMMAND"
	windowsEnvCommandRunner  = `: "${PI_BASH_COMMAND?pi: missing PI_BASH_COMMAND}"; eval -- "unset PI_BASH_COMMAND; $PI_BASH_COMMAND"`
	maxBufferedBashBytes     = 10 * 1024 * 1024 // 10MB safety cap
	bashStreamUpdateInterval = 100 * time.Millisecond
)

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

// BashTool executes shell commands via bash.
type BashTool struct {
	cwd       string
	shellPath string
}

// NewBashTool creates a BashTool anchored at cwd.
func NewBashTool(cwd string, shellPath string) *BashTool {
	return &BashTool{cwd: cwd, shellPath: shellPath}
}

func (t *BashTool) Name() string          { return "bash" }
func (t *BashTool) PromptSnippet() string { return "Execute bash commands (ls, rg, find, git, tests, etc.)" }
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

	out, err := RunBash(ctx, t.cwd, t.shellPath, args.Command, timeout, onUpdate)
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
		return Result{Output: text + "\n\nCommand cancelled.", Meta: meta}, errors.New(text + "\n\nCommand cancelled.")
	}
	if out.TimedOut {
		msg := fmt.Sprintf("%s\n\nCommand timed out after %s.", text, timeout)
		return Result{Output: msg, Meta: meta}, errors.New(msg)
	}
	if out.ExitCode != 0 {
		msg := fmt.Sprintf("%s\n\nCommand exited with code %d.", text, out.ExitCode)
		return Result{Output: msg, Meta: meta}, errors.New(msg)
	}
	return Result{Output: text, Meta: meta}, nil
}

// RunBash executes a shell command and streams combined stdout/stderr updates.
// Shared between the bash tool and interactive !cmd / !!cmd shell escapes.
func RunBash(
	ctx context.Context,
	cwd string,
	customShell string,
	command string,
	timeout time.Duration,
	onUpdate func(string),
) (BashOutput, error) {
	shell, args, transport, err := resolveBashShell(customShell)
	if err != nil {
		return BashOutput{}, err
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmdArgs := append([]string{}, args...)
	if transport == "argv" {
		cmdArgs = append(cmdArgs, command)
	}

	cmd := exec.Command(shell, cmdArgs...)
	cmd.Dir = cwd
	configureShellProcess(cmd)

	env := os.Environ()
	if transport == "env" {
		env = append(env, bashCommandEnvVar+"="+command)
	}
	cmd.Env = env

	if transport == "stdin" {
		cmd.Stdin = strings.NewReader(command + "\n")
	}

	writer := newStreamingBuffer(onUpdate)
	cmd.Stdout = writer
	cmd.Stderr = writer

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return BashOutput{}, fmt.Errorf("start bash (%s): %w", shell, err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	cancelled := false

	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			timedOut = true
		} else {
			cancelled = true
		}
		killProcessTree(cmd)
		select {
		case waitErr = <-done:
		case <-time.After(3 * time.Second):
		}
	}

	writer.FlushFinal()
	fullRaw := writer.String()
	trunc := TruncateTail(fullRaw, DefaultMaxLines, DefaultMaxBytes)

	res := BashOutput{
		Output:    trunc.Content,
		TimedOut:  timedOut,
		Cancelled: cancelled,
		Truncated: trunc.Truncated,
		Duration:  time.Since(start),
	}

	if trunc.Truncated {
		if spillPath, err := SpillToTempFile("pi-go-bash", fullRaw); err == nil {
			res.FullOutputPath = spillPath
		}
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else if !timedOut && !cancelled {
			res.ExitCode = 1
		}
	}

	return res, nil
}

// resolveBashShell finds a working bash binary across Windows (preferring Git Bash) and Unix.
func resolveBashShell(custom string) (shell string, args []string, transport string, err error) {
	if custom == "" {
		custom = strings.TrimSpace(os.Getenv("PI_SHELL"))
	}
	if custom != "" {
		if _, statErr := os.Stat(custom); statErr != nil {
			return "", nil, "", fmt.Errorf("custom shell not found: %s", custom)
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

		return "", nil, "", errors.New("no bash shell found; install Git for Windows or set PI_SHELL")
	}

	// Unix: prefer /bin/bash, then bash on PATH, then /bin/sh.
	if _, statErr := os.Stat("/bin/bash"); statErr == nil {
		return "/bin/bash", []string{"-c"}, "argv", nil
	}
	if bashPath, lookErr := exec.LookPath("bash"); lookErr == nil {
		return bashPath, []string{"-c"}, "argv", nil
	}
	return "/bin/sh", []string{"-c"}, "argv", nil
}

func shellConfigForPath(path string) (string, []string, string, error) {
	if runtime.GOOS != "windows" {
		return path, []string{"-c"}, "argv", nil
	}
	lower := strings.ToLower(filepath.Clean(path))
	// Legacy WSL launcher in System32 reads command from stdin cleanly.
	if strings.HasSuffix(lower, `\system32\bash.exe`) || strings.HasSuffix(lower, `\sysnative\bash.exe`) {
		return path, []string{"-s"}, "stdin", nil
	}
	// WindowsApps WSL alias does not pass Windows env vars; use argv.
	if strings.Contains(lower, `\windowsapps\`) {
		return path, []string{"-c"}, "argv", nil
	}
	// Git Bash / MSYS2 / Cygwin: pass command via env var to avoid Cygwin's ~8KB argv/newline bug.
	base := strings.ToLower(filepath.Base(lower))
	if base == "bash.exe" || base == "bash" {
		return path, []string{"-c", windowsEnvCommandRunner}, "env", nil
	}
	return path, []string{"-c"}, "argv", nil
}

// streamingBuffer safely accumulates command output and emits throttled tail updates.
type streamingBuffer struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	onUpdate   func(string)
	lastUpdate time.Time
	dirty      bool
}

func newStreamingBuffer(onUpdate func(string)) *streamingBuffer {
	return &streamingBuffer{onUpdate: onUpdate}
}

func (s *streamingBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.buf.Len() < maxBufferedBashBytes {
		remain := maxBufferedBashBytes - s.buf.Len()
		if len(p) > remain {
			s.buf.Write(p[:remain])
		} else {
			s.buf.Write(p)
		}
	}
	s.dirty = true

	if s.onUpdate != nil && time.Since(s.lastUpdate) >= bashStreamUpdateInterval {
		s.lastUpdate = time.Now()
		s.dirty = false
		snap := TruncateTail(s.buf.String(), 40, 8*1024).Content
		s.onUpdate(snap)
	}
	return len(p), nil
}

func (s *streamingBuffer) FlushFinal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onUpdate != nil && s.dirty {
		s.dirty = false
		snap := TruncateTail(s.buf.String(), 40, 8*1024).Content
		s.onUpdate(snap)
	}
}

func (s *streamingBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
