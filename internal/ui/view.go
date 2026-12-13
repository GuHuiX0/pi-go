package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"pi-go/internal/app"
)

func (m *tuiModel) View() tea.View {
	var content string
	if !m.ready {
		content = "Initializing pi-go..."
	} else {
		stats := m.stats

		// 1. Header bar.
		cwdShort := truncateLeftRunes(filepath.ToSlash(stats.CWD), max(16, m.width-34))
		headerLeft := m.styles.headerBrand.Render("pi-go") + "  " + m.styles.headerMeta.Render(cwdShort)
		headerRight := m.styles.headerMeta.Render("session:" + stats.SessionID)
		headerGap := max(1, m.width-lipgloss.Width(headerLeft)-lipgloss.Width(headerRight)-2)
		header := m.styles.headerBar.Width(m.width).Render(headerLeft + strings.Repeat(" ", headerGap) + headerRight)

		// 2. Status / hint line.
		var statusText string
		switch {
		case m.comp.active:
			statusText = m.styles.dim.Padding(0, 1).Render(formatCompletionHints(m.comp, m.width))
		case m.running:
			elapsed := time.Since(m.runStartedAt).Round(time.Second)
			queuedCount := len(m.queuedSteering) + len(m.queuedFollowUps)
			queueHint := ""
			if queuedCount > 0 {
				var first string
				if len(m.queuedSteering) > 0 {
					first = m.queuedSteering[0]
				} else {
					first = m.queuedFollowUps[0]
				}
				queueHint = fmt.Sprintf("  ·  queued(%d): %q", queuedCount, truncateOneLine(first, 32))
			}
			statusText = m.styles.statusLine.Render(
				fmt.Sprintf("%s %s (%s)%s  ·  Enter to steer · Esc to cancel", m.spinner.View(), m.runLabel, elapsed, queueHint),
			)
		case time.Since(m.lastCtrlC) < 2*time.Second:
			statusText = m.styles.statusLine.Render("Press Ctrl+C again to quit.")
		default:
			if hints := app.SlashHints(m.composer.Value()); hints != "" {
				statusText = m.styles.dim.Padding(0, 1).Render(hints)
			} else if !m.followTail {
				statusText = m.styles.dim.Padding(0, 1).Render("↑ scrolled up (PgDn or scroll down to follow live output)")
			} else {
				statusText = " "
			}
		}

		// 3. Composer box.
		boxStyle := m.styles.composerIdle
		if m.running {
			boxStyle = m.styles.composerBusy
		}
		composerBox := boxStyle.Width(max(20, m.width)).Render(m.composer.View())

		// 4. Footer bar.
		ctxPct := 0.0
		if stats.ContextWindow > 0 {
			ctxPct = float64(stats.ContextTokens) * 100 / float64(stats.ContextWindow)
		}
		footerLeft := m.styles.footerAccent.Render(stats.Model) +
			m.styles.footerDim.Render(fmt.Sprintf(" · think:%s", stats.ThinkingLevel))
		footerMid := m.styles.footerDim.Render(
			fmt.Sprintf("ctx %s/%s (%.1f%%) · tok %s",
				app.FormatTokens(stats.ContextTokens),
				app.FormatTokens(stats.ContextWindow),
				ctxPct,
				app.FormatTokens(stats.TotalUsage.TotalTokens),
			),
		)
		footerRight := m.styles.footerDim.Render("Ctrl+T think · Ctrl+O expand · /help")

		footerContent := footerLeft + "   " + footerMid
		gap := m.width - lipgloss.Width(footerContent) - lipgloss.Width(footerRight) - 2
		if gap >= 2 {
			footerContent += strings.Repeat(" ", gap) + footerRight
		}
		footer := m.styles.footerBar.Width(m.width).Render(footerContent)

		content = lipgloss.JoinVertical(
			lipgloss.Left,
			header,
			m.viewport.View(),
			statusText,
			composerBox,
			footer,
		)
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "pi-go"
	return v
}
