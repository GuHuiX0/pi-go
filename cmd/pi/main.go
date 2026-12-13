package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
	"pi-go/internal/tool"
	"pi-go/internal/ui"
	"pi-go/internal/web"
)

const version = "0.2.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var (
		modelFlag      string
		thinkingFlag   string
		apiKeyFlag     string
		baseURLFlag    string
		continueFlag   bool
		sessionFlag    string
		sessionDirFlag string
		noSessionFlag  bool
		sysPromptFlag  string
		appendSysFlag  string
		shellFlag      string
		maxTurnsFlag   int
		noCompactFlag  bool
		webFlag        bool
		webAddrFlag    string
		noOpenFlag     bool
		listModelsFlag bool
		versionFlag    bool
	)

	fs := flag.NewFlagSet("pi", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&modelFlag, "model", "", "Gemini model ID (default: PI_MODEL or gemini-2.5-pro)")
	fs.StringVar(&modelFlag, "m", "", "Shorthand for --model")
	fs.StringVar(&thinkingFlag, "thinking", "", "Thinking level: off, minimal, low, medium, high (default: medium)")
	fs.StringVar(&apiKeyFlag, "api-key", "", "Gemini API key (default: GEMINI_API_KEY or GOOGLE_API_KEY)")
	fs.StringVar(&baseURLFlag, "base-url", "", "Optional custom Gemini API base URL (default: GEMINI_BASE_URL)")
	fs.BoolVar(&continueFlag, "continue", false, "Continue the most recent session for this directory")
	fs.BoolVar(&continueFlag, "c", false, "Shorthand for --continue")
	fs.StringVar(&sessionFlag, "session", "", "Resume a specific session by ID, prefix, or .jsonl path")
	fs.StringVar(&sessionFlag, "s", "", "Shorthand for --session")
	fs.StringVar(&sessionDirFlag, "session-dir", "", "Directory for session JSONL files (default: ~/.pi-go/sessions/<cwd>)")
	fs.BoolVar(&noSessionFlag, "no-session", false, "Run with an in-memory ephemeral session")
	fs.StringVar(&sysPromptFlag, "system-prompt", "", "Replace the default system prompt")
	fs.StringVar(&appendSysFlag, "append-system-prompt", "", "Append extra instructions to the system prompt")
	fs.StringVar(&shellFlag, "shell", "", "Path to bash executable (default: auto-detected or PI_SHELL)")
	fs.IntVar(&maxTurnsFlag, "max-turns", agent.DefaultMaxTurns, "Maximum model/tool turns per prompt (0 = unlimited)")
	fs.BoolVar(&noCompactFlag, "no-compaction", false, "Disable automatic context compaction")
	fs.BoolVar(&webFlag, "web", false, "Launch local WebUI (HTTP + SSE) instead of terminal TUI")
	fs.StringVar(&webAddrFlag, "web-addr", web.DefaultAddr, "Loopback listen address for --web")
	fs.BoolVar(&noOpenFlag, "no-open", false, "Do not auto-open browser when running with --web")
	fs.BoolVar(&listModelsFlag, "list-models", false, "List curated Gemini models and exit")
	fs.BoolVar(&versionFlag, "version", false, "Print version and exit")
	fs.BoolVar(&versionFlag, "v", false, "Shorthand for --version")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "pi-go %s — minimal Go coding agent for Gemini\n\n", version)
		fmt.Fprintln(os.Stderr, "Usage:")
		fmt.Fprintln(os.Stderr, "  pi [flags] [initial prompt...]")
		fmt.Fprintln(os.Stderr, "\nFlags:")
		fs.PrintDefaults()
		fmt.Fprintln(os.Stderr, "\nEnvironment:")
		fmt.Fprintln(os.Stderr, "  GEMINI_API_KEY / GOOGLE_API_KEY   Gemini API key")
		fmt.Fprintln(os.Stderr, "  GEMINI_BASE_URL                   Optional custom Gemini API base URL")
		fmt.Fprintln(os.Stderr, "  PI_MODEL                          Default Gemini model ID")
		fmt.Fprintln(os.Stderr, "  PI_SESSION_DIR                    Default session directory")
		fmt.Fprintln(os.Stderr, "  PI_SHELL                          Custom bash shell path")
	}

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	if versionFlag {
		fmt.Printf("pi-go %s\n", version)
		return nil
	}
	if listModelsFlag {
		for _, m := range llm.DefaultGeminiModels {
			fmt.Printf("%-30s ctx=%-7d %s\n", m.ID, m.ContextWindow, m.Description)
		}
		return nil
	}

	if maxTurnsFlag < 0 {
		return fmt.Errorf("invalid --max-turns %d (must be >= 0; 0 means unlimited)", maxTurnsFlag)
	}
	maxTurns := maxTurnsFlag
	if maxTurns == 0 {
		maxTurns = agent.UnlimitedTurns
	}

	var thinkingLevel llm.ThinkingLevel
	if thinkingFlag != "" {
		lvl, ok := llm.ParseThinkingLevel(thinkingFlag)
		if !ok {
			return fmt.Errorf("invalid --thinking %q (valid: off, minimal, low, medium, high)", thinkingFlag)
		}
		thinkingLevel = lvl
	}

	apiKey := firstNonEmpty(apiKeyFlag, os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY"))
	baseURL := firstNonEmpty(baseURLFlag, os.Getenv("GEMINI_BASE_URL"))
	modelID := firstNonEmpty(modelFlag, os.Getenv("PI_MODEL"))
	sessionDir := firstNonEmpty(sessionDirFlag, os.Getenv("PI_SESSION_DIR"))
	shellPath := firstNonEmpty(shellFlag, os.Getenv("PI_SHELL"))

	stream, err := llm.NewStreamFunc(context.Background(), apiKey, baseURL)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}

	store, err := openSessionStore(cwd, sessionDir, noSessionFlag, continueFlag, sessionFlag)
	if err != nil {
		return err
	}

	compCfg := session.DefaultCompactionConfig()
	if noCompactFlag {
		compCfg.Enabled = false
	}

	rt := agent.NewRuntime(agent.Config{
		Stream:             stream,
		Tools:              tool.DefaultRegistry(cwd, shellPath),
		Store:              store,
		CWD:                cwd,
		SessionDir:         sessionDir,
		ShellPath:          shellPath,
		Model:              modelID,
		ThinkingLevel:      thinkingLevel,
		CustomPrompt:       sysPromptFlag,
		AppendSystemPrompt: appendSysFlag,
		Compaction:         compCfg,
		MaxTurns:           maxTurns,
		NoSession:          noSessionFlag,
	})

	rt.WarmupShellEnv()
	initialPrompt := strings.Join(fs.Args(), " ")
	if webFlag {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return web.Run(ctx, rt, web.Options{
			Addr:          webAddrFlag,
			InitialPrompt: initialPrompt,
			NoOpen:        noOpenFlag,
		})
	}
	return ui.RunTUI(rt, initialPrompt)
}

func openSessionStore(cwd, sessionDir string, noSession, cont bool, sessionRef string) (*session.Store, error) {
	if noSession {
		return session.NewMemory(cwd), nil
	}
	if strings.TrimSpace(sessionRef) != "" {
		path, err := session.FindSession(cwd, sessionDir, sessionRef)
		if err != nil {
			return nil, err
		}
		return session.Open(path)
	}
	if cont {
		return session.ContinueLatest(cwd, sessionDir)
	}
	return session.New(cwd, sessionDir)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
