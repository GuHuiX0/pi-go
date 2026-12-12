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

	envInfo := fmt.Sprintf("<environment>\ncwd: %s\nos: %s/%s\ndate: %s\n</environment>",
		filepath.ToSlash(opts.CWD),
		runtime.GOOS,
		runtime.GOARCH,
		time.Now().Format("2006-01-02"),
	)
	sections = append(sections, envInfo)

	return strings.Join(sections, "\n\n")
}
