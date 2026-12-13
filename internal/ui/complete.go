package ui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"pi-go/internal/app"
	"pi-go/internal/llm"
)

type completionSession struct {
	active     bool
	row        int
	startByte  int // byte offset within logical line `row`
	endByte    int // byte offset within logical line `row` (updated after each replacement)
	lastValue  string
	candidates []string
	labels     []string // concise display labels for status hint bar
	index      int      // -1 when only LCP was inserted
}

func (cs *completionSession) reset() {
	*cs = completionSession{}
}

// computeCompletions inspects the text before the cursor on `row` and returns the
// replaceable byte span [startByte, endByte) on that line along with replacement candidates.
func computeCompletions(row int, lineBeforeCursor string, files []app.IndexedFile) (startByte int, candidates []string, labels []string, addSpaceOnSingle bool) {
	// 1. Slash command or slash command argument on line 0.
	if row == 0 && strings.HasPrefix(lineBeforeCursor, "/") {
		spaceIdx := strings.IndexByte(lineBeforeCursor, ' ')
		if spaceIdx == -1 {
			prefix := strings.ToLower(strings.TrimPrefix(lineBeforeCursor, "/"))
			for _, cmd := range app.BuiltinCommands {
				if prefix == "" || strings.HasPrefix(cmd.Name, prefix) {
					tok := "/" + cmd.Name
					candidates = append(candidates, tok)
					labels = append(labels, tok)
				}
			}
			if len(candidates) == 1 {
				name := strings.TrimPrefix(candidates[0], "/")
				addSpaceOnSingle = app.SlashCommandHasArgs(name)
			}
			return 0, candidates, labels, addSpaceOnSingle
		}

		cmdName := strings.ToLower(strings.TrimPrefix(lineBeforeCursor[:spaceIdx], "/"))
		argStart := spaceIdx + 1
		for argStart < len(lineBeforeCursor) && lineBeforeCursor[argStart] == ' ' {
			argStart++
		}
		argPrefix := lineBeforeCursor[argStart:]
		if !strings.ContainsRune(argPrefix, ' ') {
			lowerPrefix := strings.ToLower(argPrefix)
			switch cmdName {
			case "model":
				for _, m := range llm.DefaultGeminiModels {
					if lowerPrefix == "" || strings.HasPrefix(strings.ToLower(m.ID), lowerPrefix) {
						candidates = append(candidates, m.ID)
						labels = append(labels, m.ID)
					}
				}
				return argStart, candidates, labels, false
			case "thinking":
				for _, lvl := range llm.ValidThinkingLevels {
					s := string(lvl)
					if lowerPrefix == "" || strings.HasPrefix(s, lowerPrefix) {
						candidates = append(candidates, s)
						labels = append(labels, s)
					}
				}
				return argStart, candidates, labels, false
			}
		}
	}

	// 2. @file path completion anywhere in the line.
	tokStart := len(lineBeforeCursor)
	for tokStart > 0 {
		r, size := utf8.DecodeLastRuneInString(lineBeforeCursor[:tokStart])
		if unicode.IsSpace(r) {
			break
		}
		tokStart -= size
	}
	token := lineBeforeCursor[tokStart:]
	if !strings.HasPrefix(token, "@") {
		return 0, nil, nil, false
	}

	query := strings.TrimPrefix(token, "@")
	query = strings.TrimPrefix(query, `"`)
	query = strings.ReplaceAll(query, "\\", "/")
	matched := app.MatchFilePaths(files, query, 24)
	for _, p := range matched {
		if strings.ContainsRune(p, ' ') {
			candidates = append(candidates, `@"`+p+`"`)
		} else {
			candidates = append(candidates, "@"+p)
		}
		labels = append(labels, p)
	}
	return tokStart, candidates, labels, true
}

func longestCommonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	prefix := []rune(items[0])
	for _, s := range items[1:] {
		rs := []rune(s)
		n := min(len(prefix), len(rs))
		i := 0
		for i < n && prefix[i] == rs[i] {
			i++
		}
		prefix = prefix[:i]
		if len(prefix) == 0 {
			return ""
		}
	}
	return string(prefix)
}

func formatCompletionHints(cs completionSession, maxWidth int) string {
	if !cs.active || len(cs.labels) == 0 {
		return ""
	}
	header := fmt.Sprintf("Tab (%d/%d): ", max(1, cs.index+1), len(cs.labels))
	if cs.index < 0 {
		header = fmt.Sprintf("Tab (%d matches): ", len(cs.labels))
	}
	var parts []string
	start := 0
	if cs.index >= 4 {
		start = cs.index - 2
	}
	used := len(header)
	for i := start; i < len(cs.labels); i++ {
		lbl := cs.labels[i]
		if i == cs.index {
			lbl = "[" + lbl + "]"
		}
		need := len(lbl)
		if len(parts) > 0 {
			need += 2
		}
		if maxWidth > 20 && used+need > maxWidth-4 && len(parts) > 0 {
			parts = append(parts, "...")
			break
		}
		parts = append(parts, lbl)
		used += need
	}
	return header + strings.Join(parts, "  ")
}
