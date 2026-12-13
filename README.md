# pi-go

An ultra-clean, all-in-one Go coding agent refactored from `pi-coding-agent` for Gemini models.

Built directly on Google's official [`google.golang.org/genai`](https://pkg.go.dev/google.golang.org/genai) SDK (storing native `*genai.Content` directly in JSONL sessions so `thoughtSignature` preservation comes for free), with both a Bubble Tea v2 terminal TUI and a zero-dependency embedded WebUI (`pi --web`) sharing one `agent.Runtime`.

## Architecture

```text
cmd/pi/main.go               CLI flags, env config, background shell warmup, TUI / WebUI bootstrap
internal/
├── fsutil/                  Shared atomic writes (with Windows rename retry), path & size helpers
├── llm/                     Layer 1: Thin google.golang.org/genai streaming helper & model catalog
│   ├── gemini.go            StreamFunc, Collect, native *genai.Content helpers, APIError checks
│   └── models.go            Gemini 2.5 (thinkingBudget) & 3.x (thinkingLevel) configs
├── tool/                    Layer 2: Tool interfaces, Registry, truncation, and 4 built-in tools
│   ├── tool.go              Tool, ReadOnlyTool, FileTool, ArgSummarizer, cached GenAITools, file mutex
│   ├── truncate.go          Reverse-scan tail line+byte truncation (2000 lines / 50KB)
│   ├── read.go              Streaming file reader with offset/limit and early stop on large files
│   ├── write.go             Atomic symlink-preserving file creation/overwrite
│   ├── edit.go              Per-edit exact/fuzzy replacements, BOM/CRLF preservation
│   ├── diff.go              Replacement-anchored line diff formatter with 1D LCS
│   └── bash.go              Pre-resolved cross-platform bash, unlocked tail streaming + spill dir, rg/git probe
├── session/                 Layer 3: Append-only JSONL persistence, lazy side-file blobs & compaction
│   ├── store.go             JSONL store, /fork, /undo, single-copy API context view
│   ├── blobs.go             Content-addressed blobs/<sha256> externalization & lazy hydration
│   ├── discovery.go         Hashed CWD encoding, -c/--session resolution, head/tail session summaries
│   └── compaction.go        Zero-alloc token estimation, turn-safe cut points, file tracking, checkpointing
├── agent/                   Layer 4: Core ReAct loop, parallel read-only tools, steering & Hooks
│   ├── prompt.go            Structured system prompt builder with shell tool hints
│   └── agent.go             Runtime: streaming turns, steering queue, auto-compaction, !bash escape
├── app/                     Layer 5a: UI-agnostic interactive helpers shared by TUI & WebUI
│   ├── commands.go          Input parser (!bash, /slash), HandleSlashCommand, token formatter
│   ├── attachments.go       @image.{png,jpg,webp,gif} + uploaded image InlineData builder
│   └── fileindex.go         .gitignore-aware stale-while-revalidate workspace file index
├── ui/                      Layer 5b: Bubble Tea v2 interactive TUI
│   ├── model.go             Update loop, keybindings, native paste pills, steering & follow-ups
│   ├── transcript.go        Unified live/replay transcript builder, strings.Builder streaming, cache
│   ├── view.go              Header, viewport, status bar, composer box, footer
│   ├── complete.go          Tab/Shift+Tab autocomplete session for /commands and @file paths
│   └── styles.go            Lipgloss theme, diff highlighter, light markdown formatter
└── web/                     Layer 5c: Zero-dependency local WebUI (net/http + SSE + go:embed)
    ├── server.go            Loopback-only HTTP/SSE server, 256-bit token + Host/Origin protection
    ├── transcript.go        Atomic live/replay snapshot builder for SSE tabs & reloads
    ├── browser.go           Cross-platform default browser launcher
    ├── embed.go             go:embed static/index.html
    └── static/index.html    Single-file dark WebUI (SSE streaming, diffs, Ctrl+V images, @file)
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

- `pi` — start a new session in the terminal TUI
- `pi --web` — launch the local WebUI (binds `127.0.0.1:0` with a per-launch random token & auto-opens browser; pass `--web-addr 127.0.0.1:8765` or `--no-open` to customize)
- `pi -c` — continue the most recent session for this directory
- `pi -s <id|prefix|path>` — resume a specific session
- `pi -m gemini-3-pro-preview --thinking high` — choose model and thinking level
- `pi --max-turns 0` — allow unlimited model/tool turns per prompt (default: 64)
- `pi "explain internal/agent/agent.go"` — open TUI (or WebUI with `--web`) with an initial prompt

### Slash Commands & Shell Escapes

- `/help` — show commands and keybindings
- `/model [index|id]` — list or switch Gemini model (any valid Gemini model ID works)
- `/thinking [off|minimal|low|medium|high]` — adjust reasoning effort
- `/compact [instructions]` — manually compact older conversation turns into a structured summary
- `/fork` — clone the current session into a new independent branch
- `/undo` — remove the most recent turn from session history
- `/clear` or `/new` — start a fresh session
- `/sessions` / `/resume <index|id>` — list and switch between saved sessions
- `/stats` — show context window usage, cumulative tokens, and session file path
- `/quit` — exit
- `!<command>` — run a bash command and include its output in the LLM context
- `!!<command>` — run a bash command locally without sending its output to the LLM

### TUI Keybindings

- `Enter` — submit prompt (or queue steering while running); `Shift+Enter` / `Alt+Enter` / `Ctrl+J` for newline
- `Tab` / `Shift+Tab` — autocomplete `/commands` and `@file` paths (`@image.png` attaches inline images)
- `Up` / `Down` — browse prompt history
- `PgUp` / `PgDn` / Mouse wheel — scroll transcript
- `Ctrl+T` — toggle thinking blocks
- `Ctrl+O` — toggle full tool outputs & diffs
- `Esc` / `Ctrl+C` — cancel active generation or shell command (double `Ctrl+C` when idle quits)

## Customizing

- **Add a tool**: implement `tool.Tool` (plus optional `tool.ReadOnlyTool`, `tool.FileTool`, and `tool.ArgSummarizer`) and register it on `tool.Registry`.
- **Add hooks**: pass `agent.Hooks{BeforeTurn, BeforeToolCall, AfterToolCall}` in `agent.Config`.
