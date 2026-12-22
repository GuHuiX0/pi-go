# pi

An ultra-clean, all-in-one Go coding agent refactored from `pi-coding-agent` for Gemini models.

Built directly on Google's official [`google.golang.org/genai`](https://pkg.go.dev/google.golang.org/genai) SDK (**only 1 direct dependency**) and Go's standard library: native `*genai.Content` is stored directly in JSONL sessions (so `thoughtSignature` preservation comes for free), and the sole frontend is a zero-build, `go:embed` minimalist WebUI driven by Server-Sent Events (SSE) with Light/Dark themes.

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
│   ├── store.go             Active conversation, RewindTo, ForkAt and ForEachEntry
│   ├── tree.go              Parent links, saved paths and active leaf selection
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
- `/fork` — copy the active path into a new independent session
- `/undo` — rewind one turn and keep the previous path in History
- `/clear` or `/new` — start a fresh session
- `/sessions` / `/resume <index|id>` — list and switch between saved sessions
- `/rename <title>` — set or clear a custom title for the active session
- `/stats` — show context window usage, cumulative tokens, and session file path
- `/quit` — stop the local server and exit
- `!<command>` — run a bash command and include its output in the LLM context
- `!!<command>` — run a bash command locally without sending its output to the LLM

### Conversation history

- Choose **Edit** on a prompt to go back to just before it and return its text to the composer. Choose **Rewind** on an answer, shell command or compaction to continue after it. Sending a new prompt creates another path in the same session.
- Open **Trace → History** or **Session actions → Conversation history**. Green dots mark the active path. Choose a saved point with a click or ↑ / ↓ and Enter, then select **Continue here**. Choose **Start of conversation** to start a path from the root. Tool calls and their results stay together.
- **Fork** copies the chosen path into an independent session. Search covers saved paths, including inactive ones. A match on another path opens History so you can decide whether to switch.
- Rewind changes the conversation available to the model. File edits and shell actions stay in effect. All paths remain in the session log, including messages you edited or undid.

Each new JSONL entry links to its parent with `parent_entry_id`. A `leaf` record selects an existing entry or the empty root. Only the selected path contributes to the transcript, context, compaction, settings and token counters. Older linear logs open as a single path without conversion. After the first rewind, the log contains leaf records that older versions of pi cannot open.

### Agent Harness

- **Console** shows the conversation, grouped file reads, tool output and diffs. The composer stays available in both views for steering and queued work. While a run is active, the strip at the top of the composer shows its progress and **Stop**. The strip also appears when the agent needs input or the last run failed. History before a compaction is shown in a muted color.
- **Trace → Events** lists the events in the loaded window. **Waterfall** shows measured calls for the latest or a pinned run when timings are available. **Errors** retains the predecessors of failed calls. Use the window controls to load older or newer events. **History** shows the whole session tree, including paths without timings.
- Click a row in Events or Waterfall, or navigate with ↑ / ↓ and Enter, to inspect it. Selection follows you back to Console.
- **Inspector** opens the session overview or the selected operation's identifiers, timings, event metadata, output and available diff. Use ← / → to switch between its tabs. Esc closes the inspector before stopping a run.
- **Session overview** shows the current context window separately from cumulative token usage. The meter turns amber at 60% and red at 80%. Hover over a folder or file name, or select it to show the full path. The adjacent copy button always copies the full path.
- The runtime records optional span metadata alongside session entries. Durations come from a monotonic server clock. In-progress values are browser estimates. Older entries without timings remain available under **Events**. Only completed entries written to the session can be replayed after restart.

### WebUI Shortcuts & Security

- Open the model or thinking menu in the composer to change the active configuration. Use the arrow keys to navigate, Enter to choose and Escape to dismiss. **Custom model ID…** accepts a Gemini or fine-tuned model ID.
- On a new desktop session, select the path below the composer to browse folders on the machine running pi. During a conversation, use the folder in the top bar. Starting a session there keeps existing sessions in their original directories.
- The sidebar shows saved sessions for the current directory or shared `--session-dir`. Running jobs, sessions needing attention, ephemeral sessions and drafts stay accessible across directories. Drafts are local to the tab. Unused sessions stay hidden. Bash cards start collapsed.
- Fenced and indented code blocks support local syntax highlighting. Short blocks with an unknown language use automatic detection. The browser loads the bundled highlighter and math renderer independently on first use. Click the language to fold a block or **Copy** to copy the original source.
- Use `$…$` or `\(…\)` for inline math and `$$…$$`, `\[…\]` or a `math` fence for display math. Rendering uses native MathML and bundled assets. See [third-party notices](internal/web/THIRD_PARTY_NOTICES.txt).

- `Enter` — send message (or queue steering while running); `Shift+Enter` for newline
- `Tab` — autocomplete `/commands` and `@file` paths
- `Ctrl+V` / drag-drop / `+` clip / `@image.png` — attach images (`png`, `jpg`, `webp`, `gif`)
- `Ctrl+F` — find across the full conversation (including collapsed tools, thoughts, and older unmounted turns)
- `Ctrl+B` — toggle the sessions sidebar. Switch themes from the sidebar or **Session actions**. The first visit follows your system theme. Open **Session actions** to find, show thinking blocks, expand tools, undo, fork or compact. The meter beside **Send** shows context usage. Use the menu beside a session to pin, rename or delete it. In menus, use the arrow keys, Home, End or the first letter of an item.
- `Ctrl+K` — focus session search. Use ↑ and ↓ to choose a result, then Enter to open it. On macOS, ⌘ works in place of Ctrl for search and sidebar shortcuts.
- `Alt+↑` / `Alt+↓` — switch sessions. Add Shift to cycle through sessions that failed or need input.
- At the start of the composer, press ↑ to recall a prompt. Press ↓ at the end of the latest recalled prompt to return to your draft.
- Use the actions beside or below a message to copy, rewind (**Edit** on a prompt), fork or inspect it. They appear on hover or focus. The latest answer always shows them. Bash and compaction cards also offer rewind and fork.
- `Esc` — dismiss the current suggestion, search or dialog first. Otherwise, stop the active generation or shell command, or return focus to the composer when idle.
- **Local-only security**: refuses non-loopback `--addr`, enforces `Host` & `Origin` checks against DNS rebinding/CSRF, and isolates concurrent instances with port-scoped `HttpOnly; SameSite=Strict` cookies.

## Customizing

- **Add a tool**: implement `tool.Tool` (plus optional `tool.ReadOnlyTool`, `tool.FileTool`, and `tool.ArgSummarizer`) and register it on `tool.Registry`.
- **Add hooks**: pass `agent.Hooks{BeforeTurn, BeforeToolCall, AfterToolCall}` in `agent.Config`.

## Standalone WebUI and performance checks

Run from the repository root with Node 22.7 or newer. On Windows, use `node dbg` in place of `./dbg`.

```sh
./dbg ui             # Print the interactive /dbg dashboard and standalone / preview URLs
./dbg                # Run desktop and touch benchmarks in headless Chromium
./dbg perf --json    # Print machine-readable results for CI
```

The preview serves the real front-end files from disk on a random loopback port. Refresh to pick up edits. It uses read-only synthetic sessions, a directory fixture and a simulated SSE stream. It needs no Go build, Gemini key or npm packages. It cannot run shell commands, send prompts to a model or write session data. The dashboard's **Run performance tests** button exercises the current browser size. These development files are outside the embedded WebUI.

The headless commands require Playwright and Chromium, like the browser tests below. For an isolated setup, install them outside the repository and set `NODE_PATH` to that installation's `node_modules`. Set `CHROMIUM_PATH` to use a system Chromium.

The report measures initial application resources, model and thinking menus, the session overview, opening a 2,000-folder picker, slash suggestions, a 120-message conversation, its trace and 100 streamed Markdown updates. Sizes are decoded response bytes. Timings include local HTTP, DOM updates and a rendering opportunity. The stream includes 20 scheduled batches at 12 ms intervals. Compare medians of five runs on the same machine. The one-time startup sample uses a fresh preview navigation.

The CLI returns a nonzero exit code for browser errors, timeouts, incomplete rendering, layout failures or exceeded budgets. The initial limits are 256 KiB JavaScript, 80 KiB CSS, 112 KiB fonts, 48 mounted folder rows and no eager math or highlighting libraries. Timings are diagnostic and do not gate CI.

## WebUI checks

- Run `go test ./...` and `node --test scripts/markdown.test.mjs scripts/highlight.test.mjs` (Node 22.7+).
- With Playwright and Chromium, run `node --test scripts/desktop.test.cjs` against the standalone preview to check desktop typography, the folder picker and Trace. Set `CHROMIUM_PATH` to use a system browser.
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
