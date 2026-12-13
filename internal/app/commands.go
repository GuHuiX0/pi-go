package app

import (
	"fmt"
	"strconv"
	"strings"

	"pi-go/internal/agent"
	"pi-go/internal/llm"
	"pi-go/internal/session"
)

// InputKind classifies raw user input from an interactive frontend.
type InputKind int

const (
	InputPrompt InputKind = iota
	InputSlash
	InputBashContext  // !cmd  (included in LLM context)
	InputBashExcluded // !!cmd (local only, excluded from LLM context)
)

// ParsedInput represents parsed user input.
type ParsedInput struct {
	Kind    InputKind
	Command string // Slash command name (lowercase) or bash command text
	Args    string // Raw argument string for slash commands
	Raw     string
}

// ParseInput inspects user input for !cmd, !!cmd, /slash commands, or ordinary prompts.
func ParseInput(raw string) ParsedInput {
	trimmed := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(trimmed, "!!"):
		cmd := strings.TrimSpace(strings.TrimPrefix(trimmed, "!!"))
		if cmd != "" {
			return ParsedInput{Kind: InputBashExcluded, Command: cmd, Raw: raw}
		}
	case strings.HasPrefix(trimmed, "!"):
		cmd := strings.TrimSpace(strings.TrimPrefix(trimmed, "!"))
		if cmd != "" {
			return ParsedInput{Kind: InputBashContext, Command: cmd, Raw: raw}
		}
	case strings.HasPrefix(trimmed, "/"):
		body := strings.TrimPrefix(trimmed, "/")
		fields := strings.SplitN(body, " ", 2)
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		args := ""
		if len(fields) > 1 {
			args = strings.TrimSpace(fields[1])
		}
		return ParsedInput{Kind: InputSlash, Command: name, Args: args, Raw: raw}
	}
	return ParsedInput{Kind: InputPrompt, Raw: trimmed}
}

// SlashCommandInfo describes a built-in slash command for /help and autocomplete hints.
type SlashCommandInfo struct {
	Name        string `json:"name"`
	Usage       string `json:"usage"`
	Description string `json:"description"`
	HasArgs     bool   `json:"hasArgs,omitempty"`
}

// BuiltinCommands lists all supported slash commands.
var BuiltinCommands = []SlashCommandInfo{
	{Name: "help", Usage: "/help", Description: "Show commands and keybindings"},
	{Name: "model", Usage: "/model [name|index]", Description: "List or switch Gemini model", HasArgs: true},
	{Name: "thinking", Usage: "/thinking [off|minimal|low|medium|high]", Description: "Show or set thinking effort", HasArgs: true},
	{Name: "compact", Usage: "/compact [instructions]", Description: "Summarize older turns to free context", HasArgs: true},
	{Name: "fork", Usage: "/fork", Description: "Clone this session into a new branch"},
	{Name: "undo", Usage: "/undo", Description: "Remove the last turn from conversation history"},
	{Name: "clear", Usage: "/clear", Description: "Start a fresh session (alias: /new)"},
	{Name: "new", Usage: "/new", Description: "Start a fresh session"},
	{Name: "sessions", Usage: "/sessions", Description: "List recent saved sessions for this directory"},
	{Name: "resume", Usage: "/resume <id|index>", Description: "Switch to a saved session", HasArgs: true},
	{Name: "rename", Usage: "/rename <title>", Description: "Set or clear custom title for current session", HasArgs: true},
	{Name: "stats", Usage: "/stats", Description: "Show token usage and session path"},
	{Name: "quit", Usage: "/quit", Description: "Exit pi-go (alias: /exit)"},
}

// SlashCommandHasArgs reports whether a built-in slash command accepts an argument after a space.
func SlashCommandHasArgs(name string) bool {
	for _, c := range BuiltinCommands {
		if c.Name == name {
			return c.HasArgs
		}
	}
	return false
}

// CommandAction specifies what the frontend should do after handling a slash command.
type CommandAction int

const (
	ActionNone CommandAction = iota
	ActionCompact
	ActionReloadHistory
	ActionQuit
)

// CommandOutcome is the result of executing a synchronous slash command.
type CommandOutcome struct {
	Action  CommandAction
	Notice  string
	Err     error
	ArgText string // e.g. custom instructions for ActionCompact
}

// HandleSlashCommand executes a built-in slash command against rt.
func HandleSlashCommand(rt *agent.Runtime, name, args string) CommandOutcome {
	switch name {
	case "help", "?":
		return CommandOutcome{Notice: formatHelpText()}

	case "quit", "exit", "q":
		return CommandOutcome{Action: ActionQuit}

	case "clear", "new":
		if err := rt.NewSession(); err != nil {
			return CommandOutcome{Err: err}
		}
		return CommandOutcome{
			Action: ActionReloadHistory,
			Notice: fmt.Sprintf("Started fresh session %s.", rt.Store().ID()),
		}

	case "model":
		if args == "" {
			return CommandOutcome{Notice: formatModelList(rt.Model())}
		}
		target := args
		if idx, err := strconv.Atoi(args); err == nil && idx >= 1 && idx <= len(llm.DefaultGeminiModels) {
			target = llm.DefaultGeminiModels[idx-1].ID
		}
		if err := rt.SetModel(target); err != nil {
			return CommandOutcome{Err: err}
		}
		info := llm.LookupModel(target)
		return CommandOutcome{
			Notice: fmt.Sprintf("Switched model to %s (context window: %s tokens).", info.ID, FormatTokens(info.ContextWindow)),
		}

	case "thinking":
		if args == "" {
			var opts []string
			for _, lvl := range llm.ValidThinkingLevels {
				opts = append(opts, string(lvl))
			}
			return CommandOutcome{
				Notice: fmt.Sprintf("Current thinking level: %s\nAvailable: %s\nUsage: /thinking <level>",
					rt.ThinkingLevel(), strings.Join(opts, ", ")),
			}
		}
		lvl, ok := llm.ParseThinkingLevel(args)
		if !ok {
			return CommandOutcome{Err: fmt.Errorf("invalid thinking level %q (use: off, minimal, low, medium, high)", args)}
		}
		if err := rt.SetThinking(lvl); err != nil {
			return CommandOutcome{Err: err}
		}
		return CommandOutcome{Notice: fmt.Sprintf("Thinking level set to %s.", lvl)}

	case "compact":
		return CommandOutcome{
			Action:  ActionCompact,
			ArgText: args,
		}

	case "fork":
		oldID, newID, err := rt.ForkSession()
		if err != nil {
			return CommandOutcome{Err: err}
		}
		return CommandOutcome{
			Action: ActionReloadHistory,
			Notice: fmt.Sprintf("Forked session %s -> %s.", oldID, newID),
		}

	case "undo":
		removed, err := rt.UndoLastTurn()
		if err != nil {
			return CommandOutcome{Err: err}
		}
		return CommandOutcome{
			Action: ActionReloadHistory,
			Notice: fmt.Sprintf("Undid last turn (%d entries removed; file edits on disk are not reverted).", removed),
		}

	case "sessions":
		list, err := session.ListSessions(rt.CWD(), rt.SessionDir())
		if err != nil {
			return CommandOutcome{Err: err}
		}
		if len(list) == 0 {
			return CommandOutcome{Notice: "No saved sessions found for this directory yet."}
		}
		return CommandOutcome{Notice: formatSessionsList(list, rt.Store().ID())}

	case "resume":
		if args == "" {
			list, err := session.ListSessions(rt.CWD(), rt.SessionDir())
			if err != nil {
				return CommandOutcome{Err: err}
			}
			if len(list) == 0 {
				return CommandOutcome{Notice: "No saved sessions found for this directory."}
			}
			return CommandOutcome{Notice: formatSessionsList(list, rt.Store().ID()) + "\n\nRun /resume <index|id> to switch."}
		}
		path, err := ResolveResumeTarget(rt.CWD(), rt.SessionDir(), args)
		if err != nil {
			return CommandOutcome{Err: err}
		}
		if err := rt.SwitchSession(path); err != nil {
			return CommandOutcome{Err: err}
		}
		return CommandOutcome{
			Action: ActionReloadHistory,
			Notice: fmt.Sprintf("Resumed session %s (model: %s, thinking: %s).", rt.Store().ID(), rt.Model(), rt.ThinkingLevel()),
		}

	case "rename":
		if rt.Store().FilePath() == "" {
			return CommandOutcome{Err: fmt.Errorf("cannot rename an ephemeral (--no-session) session")}
		}
		if args == "" {
			meta := session.GetSessionMeta(rt.CWD(), rt.SessionDir(), rt.Store().ID())
			if meta.Title != "" {
				return CommandOutcome{Notice: fmt.Sprintf("Current title: %s\nUsage: /rename <new title> (or /rename - to clear)", meta.Title)}
			}
			return CommandOutcome{Notice: "Usage: /rename <title> (or /rename - to clear)"}
		}
		title := args
		if title == "-" {
			title = ""
		}
		updated, err := session.UpdateSessionMeta(rt.CWD(), rt.SessionDir(), rt.Store().ID(), &title, nil)
		if err != nil {
			return CommandOutcome{Err: err}
		}
		if updated.Title == "" {
			return CommandOutcome{Notice: "Cleared custom session title."}
		}
		return CommandOutcome{Notice: fmt.Sprintf("Renamed session to %q.", updated.Title)}

	case "stats":
		st := rt.Stats()
		pct := 0.0
		if st.ContextWindow > 0 {
			pct = float64(st.ContextTokens) * 100 / float64(st.ContextWindow)
		}
		pathStr := st.SessionPath
		if pathStr == "" {
			pathStr = "(in-memory / --no-session)"
		}
		return CommandOutcome{
			Notice: fmt.Sprintf(
				"Session:  %s\nFile:     %s\nModel:    %s (thinking: %s)\nContext:  %s / %s (%.1f%%)\nUsage:    in=%s  out=%s  thought=%s  cached=%s  total=%s",
				st.SessionID,
				pathStr,
				st.Model,
				st.ThinkingLevel,
				FormatTokens(st.ContextTokens),
				FormatTokens(st.ContextWindow),
				pct,
				FormatTokens(st.TotalUsage.InputTokens),
				FormatTokens(st.TotalUsage.OutputTokens),
				FormatTokens(st.TotalUsage.ThoughtTokens),
				FormatTokens(st.TotalUsage.CachedTokens),
				FormatTokens(st.TotalUsage.TotalTokens),
			),
		}

	default:
		return CommandOutcome{Err: fmt.Errorf("unknown command /%s (type /help for available commands)", name)}
	}
}

// ResolveResumeTarget resolves a 1-based session list index, session ID/prefix, or file path.
func ResolveResumeTarget(cwd, sessionDir, ref string) (string, error) {
	if idx, err := strconv.Atoi(ref); err == nil && idx >= 1 {
		list, lerr := session.ListSessions(cwd, sessionDir)
		if lerr != nil {
			return "", lerr
		}
		if idx <= len(list) {
			return list[idx-1].Path, nil
		}
	}
	return session.FindSession(cwd, sessionDir, ref)
}

// FormatTokens formats a token count compactly (e.g., 12500 -> "12.5k", 1048576 -> "1.0M").
func FormatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatHelpText() string {
	var sb strings.Builder
	sb.WriteString("Commands:\n")
	for _, c := range BuiltinCommands {
		fmt.Fprintf(&sb, "  %-38s %s\n", c.Usage, c.Description)
	}
	sb.WriteString("\nShell escape:\n")
	sb.WriteString("  !<command>                             Run bash command and include output in LLM context\n")
	sb.WriteString("  !!<command>                            Run bash command locally (excluded from LLM context)\n")
	sb.WriteString("\nShortcuts:\n")
	sb.WriteString("  Enter                                  Send message (or queue steering while running)\n")
	sb.WriteString("  Shift+Enter                            Insert newline\n")
	sb.WriteString("  Tab                                    Autocomplete /commands and @file paths\n")
	sb.WriteString("  @image.png / Ctrl+V / Drag-Drop        Attach images (png/jpg/webp/gif) to prompt\n")
	sb.WriteString("  Up / Down (at input start/end)         Browse prompt history\n")
	sb.WriteString("  Ctrl+F                                 Search inside current transcript\n")
	sb.WriteString("  Ctrl+B                                 Toggle sessions sidebar\n")
	sb.WriteString("  Esc                                    Abort active generation or command\n")
	return strings.TrimRight(sb.String(), "\n")
}

func formatModelList(current string) string {
	var sb strings.Builder
	sb.WriteString("Gemini models (use /model <index|id> — any Gemini model ID works):\n")
	for i, m := range llm.DefaultGeminiModels {
		marker := "  "
		if strings.EqualFold(m.ID, current) {
			marker = "* "
		}
		fmt.Fprintf(&sb, "%s%d. %-28s %s\n", marker, i+1, m.ID, m.Description)
	}
	return strings.TrimRight(sb.String(), "\n")
}

func formatSessionsList(list []session.SessionSummary, currentID string) string {
	var sb strings.Builder
	sb.WriteString("Saved sessions for this directory (newest first):\n")
	limit := min(len(list), 15)
	for i := 0; i < limit; i++ {
		s := list[i]
		marker := "  "
		if s.ID == currentID {
			marker = "* "
		}
		preview := s.Preview
		if preview == "" {
			preview = "(empty)"
		}
		countLabel := fmt.Sprintf("%d msgs", s.MessageCount)
		if s.MessageCount == 0 && s.FileSize > 0 {
			countLabel = fmt.Sprintf("%.1fKB", float64(s.FileSize)/1024)
		}
		fmt.Fprintf(&sb, "%s%2d. %s  %s  (%s)  %s\n",
			marker,
			i+1,
			s.ID,
			s.UpdatedAt.Local().Format("2006-01-02 15:04"),
			countLabel,
			preview,
		)
	}
	sb.WriteString("\nUse /resume <index|id> to switch.")
	return sb.String()
}

// SlashHints returns matching slash command hints for the current input prefix.
func SlashHints(input string) string {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, " ") {
		return ""
	}
	prefix := strings.ToLower(strings.TrimPrefix(trimmed, "/"))
	var matches []string
	for _, c := range BuiltinCommands {
		if prefix == "" || strings.HasPrefix(c.Name, prefix) {
			matches = append(matches, "/"+c.Name)
		}
	}
	if len(matches) == 0 {
		return ""
	}
	return "Commands: " + strings.Join(matches, "  ")
}
