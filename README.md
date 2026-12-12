# pi-go

An ultra-clean, all-in-one Go coding agent refactored from `pi-coding-agent` for Gemini models.

Built directly on Google's official [`google.golang.org/genai`](https://pkg.go.dev/google.golang.org/genai) SDK (storing native `*genai.Content` directly in JSONL sessions so `thoughtSignature` preservation comes for free) and Charm's Bubble Tea TUI.

## Architecture

```text
cmd/pi/main.go               CLI flags, env config, TUI bootstrap
internal/
├── llm/                     Layer 1: Thin google.golang.org/genai streaming helper & model catalog
│   ├── gemini.go            StreamFunc, Collect, native *genai.Content helpers
│   └── models.go            Gemini 2.5 (thinkingBudget) & 3.x (thinkingLevel) configs
├── tool/                    Layer 2: Tool interface, Registry, truncation, and 4 built-in tools
│   ├── tool.go              Tool interface, GenAITools() declarations, per-file mutex
│   ├── truncate.go          Head/tail line+byte truncation (2000 lines / 50KB) + temp spill
│   ├── read.go              Streaming file reader with offset/limit and continuation hints
│   ├── write.go             File creation/overwrite with automatic parent directory creation
│   ├── edit.go              Batch disjoint exact+fuzzy replacements, BOM/CRLF preservation, diff
│   └── bash.go              Cross-platform bash (Git Bash on Windows, /bin/bash on Unix), live streaming
├── session/                 Layer 3: Append-only JSONL persistence (native genai.Content) & compaction
│   ├── store.go             JSONL session store, -c continue latest, --session resume, listing
│   └── compaction.go        Token estimation, turn-safe cut points, file tracking, LLM checkpointing
├── agent/                   Layer 4: Core ReAct loop, Hooks middleware, and session runtime
│   ├── prompt.go            Structured system prompt builder
│   └── agent.go             Runtime: streaming turns, tool execution, auto-compaction, !bash escape
└── ui/                      Layer 5: Bubble Tea interactive TUI
    ├── tui.go               Full-screen TUI (streaming, diffs, collapsible thoughts, footer)
    ├── commands.go          Slash commands (/model, /thinking, /compact, /clear, /sessions, /resume) + !cmd
    └── styles.go            Lipgloss theme, diff highlighter, light markdown formatter
```

## Quick Start

```bash
export GEMINI_API_KEY="your-key"
go build -o pi ./cmd/pi
./pi
```

On Windows PowerShell:

```powershell
$env:GEMINI_API_KEY = "your-key"
go build -o pi.exe ./cmd/pi
.\pi.exe
```

## Usage

- `pi` — start a new session in the current directory
- `pi -c` — continue the most recent session for this directory
- `pi -s <id|prefix|path>` — resume a specific session
- `pi -m gemini-3-pro-preview --thinking high` — choose model and thinking level
- `pi "explain internal/agent/agent.go"` — open TUI with an initial prompt

### Slash Commands & Shell Escapes

- `/help` — show commands and keybindings
- `/model [index|id]` — list or switch Gemini model (any valid Gemini model ID works)
- `/thinking [off|minimal|low|medium|high]` — adjust reasoning effort
- `/compact [instructions]` — manually compact older conversation turns into a structured summary
- `/clear` or `/new` — start a fresh session
- `/sessions` / `/resume <index|id>` — list and switch between saved sessions
- `/stats` — show context window usage, cumulative tokens, and session file path
- `/quit` — exit
- `!<command>` — run a bash command and include its output in the LLM context
- `!!<command>` — run a bash command locally without sending its output to the LLM

### TUI Keybindings

- `Enter` — submit prompt (`Alt+Enter` or `Ctrl+J` for newline)
- `Up` / `Down` — browse prompt history
- `PgUp` / `PgDn` / Mouse wheel — scroll transcript
- `Ctrl+T` — toggle thinking blocks
- `Ctrl+O` — toggle full tool outputs & diffs
- `Esc` / `Ctrl+C` — cancel active generation or shell command (double `Ctrl+C` when idle quits)

## Customizing

- **Add a tool**: implement `tool.Tool` and register it on `tool.Registry`.
- **Add hooks**: pass `agent.Hooks{BeforeTurn, BeforeToolCall, AfterToolCall}` in `agent.Config`.
