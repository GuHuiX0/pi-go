package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"google.golang.org/genai"
)

type themeStyles struct {
	headerBar     lipgloss.Style
	headerBrand   lipgloss.Style
	headerMeta    lipgloss.Style
	footerBar     lipgloss.Style
	footerAccent  lipgloss.Style
	footerDim     lipgloss.Style
	userLabel     lipgloss.Style
	userBlock     lipgloss.Style
	assistLabel   lipgloss.Style
	thoughtHeader lipgloss.Style
	thoughtBody   lipgloss.Style
	codeBlock     lipgloss.Style
	heading       lipgloss.Style
	toolBorder    lipgloss.Style
	toolName      lipgloss.Style
	toolArg       lipgloss.Style
	toolOK        lipgloss.Style
	toolErr       lipgloss.Style
	toolRun       lipgloss.Style
	toolOutput    lipgloss.Style
	bashBorder    lipgloss.Style
	bashLabel     lipgloss.Style
	diffAdd       lipgloss.Style
	diffDel       lipgloss.Style
	diffCtx       lipgloss.Style
	systemNotice  lipgloss.Style
	errorNotice   lipgloss.Style
	compactNotice lipgloss.Style
	composerIdle  lipgloss.Style
	composerBusy  lipgloss.Style
	statusLine    lipgloss.Style
	itemPad       lipgloss.Style
	dim           lipgloss.Style
}

func defaultStyles() themeStyles {
	accent := lipgloss.Color("39")   // bright cyan-blue
	subtle := lipgloss.Color("242")  // muted gray
	border := lipgloss.Color("238")  // dark gray border
	green := lipgloss.Color("78")    // soft green
	red := lipgloss.Color("203")     // soft red
	amber := lipgloss.Color("214")   // amber/yellow
	purple := lipgloss.Color("141")  // soft lavender for thoughts
	surface := lipgloss.Color("235") // subtle dark background
	textBright := lipgloss.Color("255")

	return themeStyles{
		headerBar: lipgloss.NewStyle().
			Background(surface).
			Foreground(textBright).
			Padding(0, 1),
		headerBrand: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		headerMeta: lipgloss.NewStyle().
			Foreground(subtle),
		footerBar: lipgloss.NewStyle().
			Background(surface).
			Foreground(subtle).
			Padding(0, 1),
		footerAccent: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
		footerDim: lipgloss.NewStyle().
			Foreground(subtle),
		userLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		userBlock: lipgloss.NewStyle().
			Border(lipgloss.ThickBorder(), false, false, false, true).
			BorderForeground(accent).
			PaddingLeft(1),
		assistLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(green),
		thoughtHeader: lipgloss.NewStyle().
			Foreground(purple).
			Italic(true),
		thoughtBody: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(purple).
			Foreground(subtle).
			Italic(true).
			PaddingLeft(1),
		codeBlock: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(border).
			Foreground(lipgloss.Color("252")).
			PaddingLeft(1),
		heading: lipgloss.NewStyle().
			Bold(true).
			Foreground(textBright),
		toolBorder: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(border).
			Padding(0, 1),
		toolName: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		toolArg: lipgloss.NewStyle().
			Foreground(lipgloss.Color("250")),
		toolOK: lipgloss.NewStyle().
			Bold(true).
			Foreground(green),
		toolErr: lipgloss.NewStyle().
			Bold(true).
			Foreground(red),
		toolRun: lipgloss.NewStyle().
			Bold(true).
			Foreground(amber),
		toolOutput: lipgloss.NewStyle().
			Foreground(lipgloss.Color("248")),
		bashBorder: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(amber).
			Padding(0, 1),
		bashLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(amber),
		diffAdd: lipgloss.NewStyle().
			Foreground(green),
		diffDel: lipgloss.NewStyle().
			Foreground(red),
		diffCtx: lipgloss.NewStyle().
			Foreground(subtle),
		systemNotice: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(subtle).
			Foreground(lipgloss.Color("250")).
			PaddingLeft(1),
		errorNotice: lipgloss.NewStyle().
			Border(lipgloss.ThickBorder(), false, false, false, true).
			BorderForeground(red).
			Foreground(red).
			PaddingLeft(1),
		compactNotice: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(amber).
			Foreground(amber).
			PaddingLeft(1),
		composerIdle: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(accent).
			Padding(0, 1),
		composerBusy: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(border).
			Padding(0, 1),
		statusLine: lipgloss.NewStyle().
			Foreground(amber).
			Padding(0, 1),
		itemPad: lipgloss.NewStyle().
			Padding(0, 1),
		dim: lipgloss.NewStyle().
			Foreground(subtle),
	}
}

func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// formatToolCallArg extracts a concise 1-line argument summary for a FunctionCall header.
func formatToolCallArg(call *genai.FunctionCall) string {
	if call == nil {
		return ""
	}
	m := call.Args
	switch call.Name {
	case "read":
		p, _ := m["path"].(string)
		var extra []string
		if v, ok := m["offset"]; ok {
			extra = append(extra, fmt.Sprintf("offset=%v", v))
		}
		if v, ok := m["limit"]; ok {
			extra = append(extra, fmt.Sprintf("limit=%v", v))
		}
		if len(extra) > 0 {
			return fmt.Sprintf("%s (%s)", p, strings.Join(extra, ", "))
		}
		return p
	case "write", "edit":
		p, _ := m["path"].(string)
		return p
	case "bash":
		cmd, _ := m["command"].(string)
		return truncateOneLine(cmd, 90)
	default:
		b, _ := json.Marshal(m)
		return truncateOneLine(string(b), 80)
	}
}

func truncateOneLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:max(0, maxLen)])
	}
	return string(runes[:maxLen-3]) + "..."
}

func truncateLeftRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[len(runes)-max(0, maxRunes):])
	}
	return "..." + string(runes[len(runes)-(maxRunes-3):])
}

func (st themeStyles) renderDiff(diff string, maxLines int, expanded bool) string {
	lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	truncated := 0
	if !expanded && maxLines > 0 && len(lines) > maxLines {
		truncated = len(lines) - maxLines
		lines = lines[:maxLines]
	}
	out := make([]string, 0, len(lines)+1)
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "+"):
			out = append(out, st.diffAdd.Render(line))
		case strings.HasPrefix(line, "-"):
			out = append(out, st.diffDel.Render(line))
		default:
			out = append(out, st.diffCtx.Render(line))
		}
	}
	if truncated > 0 {
		out = append(out, st.dim.Render(fmt.Sprintf("... (%d more diff lines; Ctrl+O to expand)", truncated)))
	}
	return strings.Join(out, "\n")
}

func (st themeStyles) renderSnippet(text string, maxLines int, expanded bool) string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if !expanded && maxLines > 0 && len(lines) > maxLines {
		hidden := len(lines) - maxLines
		lines = lines[len(lines)-maxLines:]
		head := st.dim.Render(fmt.Sprintf("... (%d earlier lines hidden; Ctrl+O to expand)", hidden))
		return head + "\n" + st.toolOutput.Render(strings.Join(lines, "\n"))
	}
	return st.toolOutput.Render(strings.Join(lines, "\n"))
}

// renderMarkdownLight applies lightweight terminal styling to assistant prose and fenced code blocks
// without heavy external markdown renderer dependencies.
func (st themeStyles) renderMarkdownLight(text string, width int) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	var (
		out      []string
		inCode   bool
		codeBuf  []string
		codeLang string
	)

	flushCode := func() {
		if len(codeBuf) == 0 && !inCode {
			return
		}
		header := ""
		if codeLang != "" {
			header = st.dim.Render("```"+codeLang) + "\n"
		}
		block := st.codeBlock.Width(max(20, width)).Render(header + strings.Join(codeBuf, "\n"))
		out = append(out, block)
		codeBuf = nil
		codeLang = ""
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			} else {
				inCode = false
				flushCode()
			}
			continue
		}
		if inCode {
			codeBuf = append(codeBuf, line)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			out = append(out, st.heading.Render(wrapLine(line, width)))
			continue
		}
		out = append(out, wrapLine(line, width))
	}
	if inCode && len(codeBuf) > 0 {
		flushCode()
	}
	return strings.Join(out, "\n")
}

func wrapLine(s string, width int) string {
	if width <= 10 {
		return s
	}
	measured := s
	if strings.ContainsRune(s, '\t') {
		// Expand tabs conservatively (8-col terminal tab stops) before deciding whether wrapping is needed.
		measured = strings.ReplaceAll(s, "\t", "        ")
	}
	if lipgloss.Width(measured) <= width {
		return s
	}
	return lipgloss.NewStyle().Width(width).Render(s)
}
