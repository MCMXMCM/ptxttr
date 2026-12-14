package main

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

type palette struct {
	accent, muted, title lipgloss.Style
}

func colors(theme string) palette {
	bold := lipgloss.NewStyle().Bold(true)
	if theme == "mono" {
		return palette{bold, lipgloss.NewStyle(), bold}
	}
	accent, muted := "#6DDFBF", "#95A6BC"
	if theme == "light" {
		accent, muted = "#00654D", "#52627A"
	}
	return palette{bold.Foreground(lipgloss.Color(accent)), lipgloss.NewStyle().Foreground(lipgloss.Color(muted)), bold}
}

func (m *model) columns() int   { return max(1, min(100, m.width-2)) }
func (m *model) rows() int      { return max(2, m.height-5) }
func (m *model) maxScroll() int { return max(0, len(m.lines)-m.rows()) }
func (m *model) atLine(row int) int {
	return max(0, sort.Search(len(m.starts), func(i int) bool { return m.starts[i] > row })-1)
}

func (m *model) bottom(index int) int {
	if index+1 == len(m.starts) {
		return len(m.lines)
	}
	return m.starts[index+1] - 1
}

func (m *model) ensureVisible() {
	cur := &m.current
	if len(m.starts) == 0 {
		cur.scroll = 0
		return
	}
	top, end := m.starts[cur.index], m.bottom(cur.index)
	if end-top <= m.rows() {
		cur.scroll = max(end-m.rows(), min(cur.scroll, top))
	} else {
		cur.scroll = max(top, min(cur.scroll, end-m.rows()))
	}
	cur.scroll = max(0, min(cur.scroll, m.maxScroll()))
}

func (m *model) selectIndex(index int) {
	if index < 0 || index >= len(m.starts) {
		return
	}
	m.current.index = index
	m.current.scroll = min(m.current.scroll, m.starts[index])
	m.ensureVisible()
}

func (m *model) step(direction int) {
	cur := &m.current
	if len(m.starts) == 0 {
		return
	}
	if direction > 0 && m.bottom(cur.index) > cur.scroll+m.rows() {
		cur.scroll++
	} else if direction < 0 && m.starts[cur.index] < cur.scroll {
		cur.scroll--
	} else {
		m.selectIndex(cur.index + direction)
	}
}

func (m *model) scrollBy(delta int) {
	cur := &m.current
	cur.scroll = min(max(0, cur.scroll+delta), m.maxScroll())
	row := cur.scroll
	if delta > 0 {
		row += m.rows() - 1
	}
	cur.index = m.atLine(row)
}

func (m *model) reflow() {
	m.starts = nil
	m.lines = nil
	for i, it := range m.current.items {
		if i > 0 {
			m.lines = append(m.lines, "")
		}
		m.starts = append(m.starts, len(m.lines))
		m.lines = append(m.lines, m.itemLines(it)...)
	}
	m.ensureVisible()
}

func (m *model) itemLines(it item) []string {
	indent := strings.Repeat("  ", min(max(0, it.depth), 5, m.columns()/10))
	width := max(16, m.columns()-2-len(indent))
	title, body, meta := singleLine(it.title), clean(it.body), singleLine(it.meta)
	if len(it.urls) > 0 && m.current.screen != links {
		meta += " · [o] links"
	}
	lines := []string{title}
	if it.note {
		preview, collapsed := httpx.ASCIINotePreview(width, body, m.current.screen != conversation)
		if collapsed {
			meta += " · more"
		}
		lines[0] = "+- " + ansi.Truncate(title, width-6, "…") + " "
		lines[0] += strings.Repeat("-", max(1, width-ansi.StringWidth(lines[0])-1)) + "+"
		lines = append(lines, preview...)
		footer := "+- " + ansi.Truncate(meta, width-6, "…") + " "
		lines = append(lines, footer+strings.Repeat("-", max(1, width-ansi.StringWidth(footer)-1))+"+")
	} else {
		if meta != "" {
			lines = append(lines, meta)
		}
		if m.current.screen == article {
			lines = append(lines, markdown(body, width, m.prefs.Theme)...)
		} else if body != "" {
			lines = append(lines, httpx.ASCIITextLines(body, width)...)
		}
	}
	for i, line := range lines {
		lines[i] = indent + ansi.Truncate(line, width, "…")
	}
	return lines
}

func markdown(body string, width int, theme string) []string {
	if theme == "mono" {
		theme = "ascii"
	}
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle(theme), glamour.WithWordWrap(width), glamour.WithTableWrap(true))
	if err == nil {
		if text, err := r.Render(body); err == nil {
			// Keep style codes, drop OSC links and other terminal commands.
			// Links, including media, are opened only via the explicit picker.
			var out strings.Builder
			var state byte
			for len(text) > 0 {
				seq, _, n, next := ansi.DecodeSequence(text, state, nil)
				if n == 0 {
					break
				}
				if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
					out.WriteString(seq)
				} else if !strings.HasPrefix(seq, "\x1b") {
					out.WriteString(clean(seq))
				}
				state, text = next, text[n:]
			}
			return strings.Split(strings.Trim(out.String(), "\n"), "\n")
		}
	}
	return httpx.ASCIITextLines(body, width)
}

func (m *model) heading() string {
	cur := m.current
	name := string(cur.screen)
	switch cur.screen {
	case tag:
		name = "#" + cur.key
	case search, people:
		name += " · " + cur.key
	case profile:
		section := cur.section
		if section == "" {
			section = "posts"
		}
		name += " · " + section + " [Tab]"
	case trending:
		name += " · 24h"
	}
	if cur.page != (httpx.Page{}) {
		name += " · older"
	}
	return singleLine(name)
}

func (m *model) body(p palette) []string {
	cur := m.current
	rows := make([]string, m.rows())
	if len(m.lines) == 0 {
		hint := cur.hint
		switch {
		case m.loading && !cur.ready:
			hint = "Loading " + strings.ToLower(string(cur.screen)) + "…"
		case m.message != "":
			hint = "Press Ctrl+r to retry or h to go back."
		case hint == "":
			hint = "Nothing to show yet."
		}
		copy(rows, httpx.ASCIITextLines(hint, m.columns()))
		return rows
	}
	for row := range rows {
		i := row + cur.scroll
		if i >= len(m.lines) {
			break
		}
		index := m.atLine(i)
		text := m.lines[i]
		if i == m.starts[index] {
			if index == cur.index {
				rows[row] = p.accent.Render("> " + text)
			} else {
				rows[row] = p.title.Render("  " + text)
			}
			continue
		}
		if cur.items[index].note && i == m.bottom(index)-1 || !cur.items[index].note && i == m.starts[index]+1 && cur.items[index].meta != "" {
			text = p.muted.Render(text)
		}
		prefix := "  "
		if index == cur.index && row == 0 {
			prefix = p.accent.Render("> ")
		}
		rows[row] = prefix + text
	}
	return rows
}

func (m *model) page(p palette) []string {
	cur, w := m.current, m.columns()
	title := p.accent.Render("Plain Text Nostr") + "  /  " + p.title.Render(m.heading())
	npub := nostrx.EncodeNPub(m.viewer.Pubkey)
	account := "read only · " + ansi.Truncate(npub, 14, "…")
	if gap := w - ansi.StringWidth(title) - ansi.StringWidth(account); gap >= 2 {
		title += strings.Repeat(" ", gap) + p.muted.Render(account)
	}
	nav := "f Feed    t Trending    n Notifications    r Reads    b Bookmarks    p Profile    R Relays"
	if w < ansi.StringWidth(nav) {
		nav = "f Feed  t Hot  n Inbox  r Reads  b Saved  p Me  R Relays"
	}
	if w < ansi.StringWidth(nav) {
		nav = "f Feed   / Search   ? All keys"
	}
	out := []string{title, p.muted.Render(nav), p.muted.Render(strings.Repeat("─", w))}
	out = append(out, m.body(p)...)
	status := ""
	if len(cur.items) > 0 {
		status = fmt.Sprintf("%d/%d", cur.index+1, len(cur.items))
		if cur.next != (httpx.Page{}) {
			status += "   ] older"
		}
		if cur.hint != "" && cur.screen == conversation {
			status += "   " + cur.hint
		}
	}
	if m.loading && !cur.ready && len(cur.items) != 0 {
		status = "Loading replies…"
	} else if m.loading && cur.ready && !cur.refreshing {
		status += "   refreshing…"
	}
	if m.message != "" {
		status = singleLine(m.message)
	}
	keys := "j/k move   Enter open   h back   a author   o links   / search   ? keys   q quit"
	if w < ansi.StringWidth(keys) {
		keys = "j/k move   Enter open   h back   ? keys   q quit"
	}
	if cur.screen == links {
		keys = "Enter open in browser   h cancel"
	}
	if cur.screen == article {
		keys = "j/k or PgUp/PgDn scroll   Enter discussion   o links   h back"
	}
	if m.searching {
		if m.message == "" {
			status = "Search notes, #tag, @name or a Nostr ID · Esc cancels"
		}
		keys = m.input.View()
	}
	return append(out, p.muted.Render(status), keys)
}

func (m *model) login(p palette) []string {
	w := m.columns()
	out := make([]string, max(0, (m.height-10)/2))
	out = append(out, p.accent.Render("Plain Text Nostr")+"   /   read only", p.muted.Render(strings.Repeat("─", w)), "")
	out = append(out, httpx.ASCIITextLines("Enter your public npub to read your feed. Never paste a private key.", w)...)
	out = append(out, "", m.input.View(), "", p.muted.Render("Enter continue   Esc quit"))
	if m.message != "" {
		out = append(out, httpx.ASCIITextLines(m.message, w)...)
	}
	return out
}

func (m *model) View() tea.View {
	p := colors(m.prefs.Theme)
	var lines []string
	switch {
	case m.width < 28 || m.height < 10:
		lines = []string{"Resize to 28 × 10 or larger."}
	case m.viewer.Pubkey == "":
		lines = m.login(p)
	default:
		lines = m.page(p)
	}
	padding := strings.Repeat(" ", max(0, (m.width-m.columns())/2))
	for i, line := range lines {
		lines[i] = padding + ansi.Truncate(line, m.columns(), "…")
	}
	view := tea.NewView(strings.Join(lines[:min(m.height, len(lines))], "\n"))
	view.AltScreen = true
	if m.prefs.Mouse {
		view.MouseMode = tea.MouseModeCellMotion
	}
	return view
}
