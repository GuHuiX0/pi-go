# pi

An ultra-clean, all-in-one Go coding agent refactored from `pi-coding-agent` for Gemini models.

Built directly on Google's official [`google.golang.org/genai`](https://pkg.go.dev/google.golang.org/genai) SDK (**only 1 direct dependency**) and Go's standard library: native `*genai.Content` is stored directly in JSONL sessions (so `thoughtSignature` preservation comes for free), and the sole frontend is a zero-build, `go:embed` WebUI for desktop browsers, driven by Server-Sent Events (SSE).

## Architecture

```text
cmd/pi/main.go               CLI flags, env config, background shell warmup, WebUI server launch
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
│   ├── store.go             JSONL store, RewindTo, ForkAt (with ParentID lineage), ForEachEntry
│   ├── blobs.go             Content-addressed blobs/<sha256> externalization & lazy hydration
│   ├── discovery.go         Hashed CWD encoding, -c/--session resolution, cached session summaries
│   ├── meta.go              Lightweight meta.json for session rename, pin, and delete
│   ├── search.go            Context-cancellable streaming full-text search across saved sessions
│   └── compaction.go        Zero-alloc token estimation, turn-safe cut points, file tracking, checkpointing
├── agent/                   Layer 4: Core ReAct loop, parallel read-only tools, steering & Hooks
│   ├── prompt.go            Structured system prompt builder with shell tool hints
│   └── agent.go             Runtime: streaming turns, steering queue, auto-compaction, !bash escape
├── app/                     Layer 5: Interactive command, image attachment & workspace index logic
│   ├── commands.go          Input parser (!bash, /slash), HandleSlashCommand, token formatter
│   ├── attachments.go       @image.{png,jpg,webp,gif} + uploaded image InlineData builder
│   └── fileindex.go         .gitignore-aware stale-while-revalidate workspace file index
└── web/                     Layer 6: Local HTTP/SSE server & embedded minimalist WebUI
    ├── server.go            Loopback-only HTTP/SSE server, per-port token cookie, multipart input, strict CSP
    ├── bridge.go            Lock-lean run orchestration, SSE broadcast, steering & draft/image restore
    ├── transcript.go        Atomic live/replay snapshot builder with interrupted-tool detection
    ├── browser.go           Cross-platform default browser launcher
    ├── embed.go             go:embed static/*
    └── static/              Zero-build ES modules, incremental Markdown, lazy DOM and windowed history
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

- `pi` — launch the local WebUI on `127.0.0.1:0` with a per-launch 256-bit random token and auto-open the browser
- `pi -c` — continue the most recent session for this directory
- `pi -s <id|prefix|path>` — resume a specific session
- `pi --addr 127.0.0.1:8765 --no-open` — bind a fixed loopback port without opening a browser
- `pi -m gemini-3-pro-preview --thinking high` — choose model and thinking level
- `pi --max-turns 0` — allow unlimited model/tool turns per prompt (default: 64)
- `pi "explain internal/agent/agent.go"` — start with an initial prompt already streaming

### Slash Commands & Shell Escapes

- `/help` — show commands and shortcuts
- `/model [index|id]` — list or switch Gemini model (any valid Gemini model ID works)
- `/thinking [off|minimal|low|medium|high]` — adjust reasoning effort
- `/compact [instructions]` — manually compact older conversation turns into a structured summary
- `/fork` — clone the current session into a new independent branch
- `/undo` — remove the most recent turn from session history
- `/clear` or `/new` — start a fresh session
- `/sessions` / `/resume <index|id>` — list and switch between saved sessions
- `/rename <title>` — set or clear a custom title for the active session
- `/stats` — show context window usage, cumulative tokens, and session file path
- `/quit` — stop the local server and exit
- `!<command>` — run a bash command and include its output in the LLM context
- `!!<command>` — run a bash command locally without sending its output to the LLM

### WebUI

The WebUI is made for long working sessions in a desktop browser. It has one light theme, and each fact and control has one place.

- **Console** is the conversation. Everything the agent did is one row: what ran, on what, the result and the time it took. Consecutive reads share a row. Diffs and failures open by themselves, and shell output opens on a click. After a compaction, turns that the model no longer sees are dimmed.
- **Timeline** places model calls and tools on a time axis, for the latest run, an earlier one or all events. The **failed** filter keeps the failures and what they waited for. **Graph** shows which calls ran in parallel and what waited for them. Both use the timings saved with each entry. Older sessions without timings show a plain list.
- Click the time at the end of a row, a timeline row or a graph node to open that event in the **inspector**. It shows the output or diff, the thinking, and details such as queue time and dependencies. The selection stays the same in every view. In Timeline and Graph, use ↑ and ↓ to go through events.
- The strip on top of the **composer** shows what pi is doing, for how long, and **Stop**. It also appears when a run paused or failed, or when the connection was lost. Messages sent during a run steer it. The context meter beside **Send** opens the token counts and **Compact context**. It turns amber at 80%.
- The actions beside a message copy it, rewind to it (**Edit and resend** on a prompt) or branch from it. Rewinding does not undo file edits or shell commands.
- The **sidebar** lists running sessions first, then those that need attention, pinned ones and the rest. It covers the current folder or a shared `--session-dir`, plus anything in other folders that is running, waiting for you or holds a draft. Drafts belong to the browser tab.
- Click the folder name in the top bar to start a session in another folder on the machine that runs pi. Tab completes folder names. Existing sessions stay in their own folders.
- Code blocks are highlighted, and `$…$`, `\(…\)`, `$$…$$`, `\[…\]` and `math` fences are rendered as math. Both libraries are bundled and load on first use. See [third-party notices](internal/web/THIRD_PARTY_NOTICES.txt).

### Shortcuts

Press `Ctrl+/` for the full list. On macOS, use ⌘ instead of Ctrl.

- `Enter` sends a message, steers a run or queues a follow-up. `Shift+Enter` adds a line.
- `Tab` completes `/commands` and `@file` paths.
- `Ctrl+V`, drag and drop, the `+` button and `@image.png` attach images (`png`, `jpg`, `webp`, `gif`).
- `↑` at the start of the composer recalls earlier prompts, and `↓` returns to your draft.
- `Ctrl+F` finds text in the whole conversation, including folded output and older pages.
- `Ctrl+K` searches sessions, `Ctrl+Shift+O` starts one and `Ctrl+B` toggles the sidebar.
- `Alt+↑` and `Alt+↓` switch sessions. With Shift, only those that need attention.
- `Esc` closes what is open, then stops the run.

### Security

The server refuses non-loopback `--addr` values, checks `Host` and `Origin` against DNS rebinding and CSRF, and separates concurrent instances with port-scoped `HttpOnly; SameSite=Strict` cookies.

## Customizing

- **Add a tool**: implement `tool.Tool` (plus optional `tool.ReadOnlyTool`, `tool.FileTool`, and `tool.ArgSummarizer`) and register it on `tool.Registry`.
- **Add hooks**: pass `agent.Hooks{BeforeTurn, BeforeToolCall, AfterToolCall}` in `agent.Config`.

## Standalone WebUI and performance checks

Run from the repository root with Node 22.7 or newer. On Windows, use `node dbg` in place of `./dbg`.

```sh
./dbg ui             # Print the interactive /dbg dashboard and standalone / preview URLs
./dbg                # Run the benchmarks in headless Chromium at two window sizes
./dbg perf --json    # Print machine-readable results for CI
```

The preview serves the real front-end files from disk on a random loopback port. Refresh to pick up edits. It uses read-only synthetic sessions, a directory fixture and a simulated SSE stream. It needs no Go build, Gemini key or npm packages. It cannot run shell commands, send prompts to a model or write session data. The dashboard's **Run performance tests** button exercises the current browser size. These development files are outside the embedded WebUI.

The headless commands require Playwright and Chromium, like the browser tests below. For an isolated setup, install them outside the repository and set `NODE_PATH` to that installation's `node_modules`. Set `CHROMIUM_PATH` to use a system Chromium.

The report measures initial application resources, model and thinking menus, the inspector, opening a 2,000-folder picker, slash suggestions, a 120-message conversation, its timeline and 100 streamed Markdown updates. Sizes are decoded response bytes. Timings include local HTTP, DOM updates and a rendering opportunity. The stream includes 20 scheduled batches at 12 ms intervals. Compare medians of five runs on the same machine. The one-time startup sample uses a fresh preview navigation.

The CLI returns a nonzero exit code for browser errors, timeouts, incomplete rendering, layout failures or exceeded budgets. The initial limits are 200 KiB JavaScript, 48 KiB CSS, 64 KiB fonts, 48 mounted folder rows and no eager math or highlighting libraries. Timings are diagnostic and do not gate CI.

## WebUI checks

- Run `go test ./...` and `node --test scripts/markdown.test.mjs scripts/highlight.test.mjs` (Node 22.7+).
- With Playwright and Chromium, run `node --test scripts/desktop.test.cjs` to check daily use on the preview's sample data: streaming, keyboard and focus, find, drafts, the three views, and layout and contrast at several window sizes. Set `CHROMIUM_PATH` to use a system browser.
- For an optional end-to-end check, run `node --test scripts/web.test.cjs` with Playwright available to Node and Chromium installed. Set `CHROMIUM_PATH` to use a system Chromium. This test builds the Go binary, uses a temporary workspace and streams from a local model fixture. It needs no Gemini key.

## GitIngest snapshot and recovery

Download the raw `gitingest.txt` and `scripts/restore_from_gitingest.py` from the same revision. Put both in one folder and run these commands there with Python 3.9 or newer. Recovery uses the Python standard library and works offline.

```sh
python3 restore_from_gitingest.py gitingest.txt --dry-run
python3 restore_from_gitingest.py gitingest.txt -o restored-pi-go
cd restored-pi-go
go build -o pi ./cmd/pi
```

The script checks the snapshot checksum before writing. Existing files are protected unless you pass `--force`. Older text-only snapshots still work without a checksum. Building requires Go and access to the dependencies listed in `go.mod`.

The snapshot includes source, tests, `go.sum`, `dbg`, and the embedded web assets. The binary fonts are Base64-encoded at the end. It excludes Git history, the `patches/` archive, and `gitingest.txt` itself.

To refresh the snapshot, stage the project files you want to publish and run these commands from the repository root. The generator reads the Git index, so unstaged edits and untracked files stay out of the snapshot.

```sh
python3 scripts/generate_gitingest.py
python3 scripts/generate_gitingest.py --check
git add gitingest.txt
```
