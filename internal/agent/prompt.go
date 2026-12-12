package agent

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"pi-go/internal/tool"
)

// PromptOptions configures system prompt assembly.
type PromptOptions struct {
	CustomPrompt       string
	AppendSystemPrompt string
	CWD                string
	Tools              []tool.Tool
	ShellEnv           tool.ShellEnv
}

// BuildSystemPrompt constructs a clean, structured system prompt tailored to the registered tools.
func BuildSystemPrompt(opts PromptOptions) string {
	var sections []string

	if strings.TrimSpace(opts.CustomPrompt) != "" {
		sections = append(sections, strings.TrimSpace(opts.CustomPrompt))
	} else {
		sections = append(sections,
			"You are a focused, expert coding assistant. Help the user inspect files, run commands, debug issues, and modify code cleanly.")

		if len(opts.Tools) > 0 {
			var toolLines []string
			for _, t := range opts.Tools {
				if s := strings.TrimSpace(t.PromptSnippet()); s != "" {
					toolLines = append(toolLines, fmt.Sprintf("- %s: %s", t.Name(), s))
				}
			}
			if len(toolLines) > 0 {
				sections = append(sections, "<tools>\n"+strings.Join(toolLines, "\n")+"\n</tools>")
			}
		}

		var rules []string
		seen := make(map[string]struct{})
		addRule := func(r string) {
			r = strings.TrimSpace(r)
			if r == "" {
				return
			}
			if _, ok := seen[r]; ok {
				return
			}
			seen[r] = struct{}{}
			rules = append(rules, "- "+r)
		}
		for _, t := range opts.Tools {
			for _, g := range t.PromptGuidelines() {
				addRule(g)
			}
		}
		addRule("Read relevant code before proposing or making edits.")
		addRule("Keep responses concise and direct. Show exact file paths when referencing code.")
		sections = append(sections, "<rules>\n"+strings.Join(rules, "\n")+"\n</rules>")
	}

	if strings.TrimSpace(opts.AppendSystemPrompt) != "" {
		sections = append(sections, "<addendum>\n"+strings.TrimSpace(opts.AppendSystemPrompt)+"\n</addendum>")
	}

	envLines := []string{
		fmt.Sprintf("cwd: %s", filepath.ToSlash(opts.CWD)),
		fmt.Sprintf("os: %s/%s", runtime.GOOS, runtime.GOARCH),
		fmt.Sprintf("date: %s", time.Now().Format("2006-01-02")),
	}
	if opts.ShellEnv.Probed {
		var avail, missing []string
		if opts.ShellEnv.HasRG {
			avail = append(avail, "rg")
		} else {
			missing = append(missing, "rg")
		}
		if opts.ShellEnv.HasGit {
			avail = append(avail, "git")
		} else {
			missing = append(missing, "git")
		}
		if len(avail) > 0 {
			envLines = append(envLines, "shell_tools: "+strings.Join(avail, ", "))
		}
		if len(missing) > 0 {
			envLines = append(envLines, "missing_shell_tools: "+strings.Join(missing, ", "))
		}
		switch {
		case !opts.ShellEnv.HasRG && opts.ShellEnv.HasGit:
			envLines = append(envLines, "search_hint: rg is unavailable in this shell; prefer `git grep` (or `grep -rn`) instead of `rg`.")
		case !opts.ShellEnv.HasRG && !opts.ShellEnv.HasGit:
			envLines = append(envLines, "search_hint: rg and git are unavailable in this shell; use `grep -rn` and `find`.")
		}
	}
	sections = append(sections, "<environment>\n"+strings.Join(envLines, "\n")+"\n</environment>")

	return strings.Join(sections, "\n\n")
}
