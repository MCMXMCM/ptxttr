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
	accent, muted, title, rail, author, highlight lipgloss.Style
	selectionBG                                   string
}

func colors(theme string) palette {
	bold := lipgloss.NewStyle().Bold(true)
	base := lipgloss.NewStyle()
	if theme == "mono" {
		return palette{accent: bold, muted: base, title: bold, rail: base, author: bold, highlight: bold}
	}
	accent, muted, rail, link := "#70DCC4", "#A7ABBB", "#677386", "#92BCFF"
	fill := "#1C282E"
	if theme == "light" {
		accent, muted, rail, link = "#142F57", "#556478", "#8B96A3", "#2056AA"
		fill = "#EAF0F7"
	}
	return palette{
		accent:      bold.Foreground(lipgloss.Color(accent)),
		muted:       base.Foreground(lipgloss.Color(muted)),
		rail:        base.Foreground(lipgloss.Color(rail)),
		title:       bold,
		author:      bold.Foreground(lipgloss.Color(link)),
		highlight:   base.Foreground(lipgloss.Color(accent)),
		selectionBG: ansi.NewStyle().BackgroundColor(lipgloss.Color(fill)).String(),
	}
}

func (m *model) columns() int {
	l, r := m.railWidths()
	return max(1, min(maxColumns, m.width-2-l-r))
}
func (m *model) rows() int      { return max(2, m.height-m.bodyTop()-footerRows) }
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
	m.media.slots = nil
	m.refHits = nil
	m.layoutItems(0)
	m.ensureVisible()
}

func (m *model) layoutItems(start int) {
	p := colors(m.prefs.Theme)
	for i := start; i < len(m.current.items); i++ {
		it := m.current.items[i]
		m.starts = append(m.starts, len(m.lines))
		switch {
		case it.profile != nil:
			m.drawProfile(it, p)
		case it.role == treeNote:
			m.drawTreeNote(it, p)
		case it.note:
			m.drawLinearNote(i, it, p)
		default:
			m.lines = append(m.lines, m.itemLines(it)...)
			m.notePicture(it, 0, m.columns(), "", p)
			m.lines = append(m.lines, "")
		}
	}
	if len(m.lines) > 0 {
		m.lines = m.lines[:len(m.lines)-1]
	}
}

func (m *model) itemLines(it item) []string {
	width := max(8, m.columns())
	title, body, meta := singleLine(it.title), clean(it.body), singleLine(it.meta)
	if len(it.urls) > 0 && m.current.screen != links {
		meta += " · [o] links"
	}
	if it.avatar != "" || m.current.connections() || (m.current.screen == profile && it.author != "") {
		title = m.profileHeading(it, colors(m.prefs.Theme))
	}
	lines := []string{title}
	if meta != "" {
		if m.current.connections() {
			meta = "    " + meta
		}
		lines = append(lines, meta)
	}
	if m.current.screen == article {
		lines = append(lines, markdown(body, width, m.prefs.Theme)...)
	} else if body != "" {
		lines = append(lines, httpx.ASCIITextLines(body, width)...)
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
	case conversation:
		name = "Discussion"
	case followedBy:
		if cur.profileName != "" {
			name = cur.profileName + " · Followed by"
		}
	case tag:
		name = "#" + cur.key
	case search, people:
		name += " · " + cur.key
	case profile:
		if !m.stickyProfileBar() {
			break
		}
		section := cur.section
		if section == "" {
			section = "posts"
		}
		if cur.profileName != "" {
			name = cur.profileName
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
		case m.message != "" && hint == "":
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
		start := i == m.starts[index]
		it := cur.items[index]
		switch {
		case it.profile != nil:
			switch i - m.starts[index] {
			case profileActionsRow:
				text, _ = m.profileActions(it, p, -1)
			case profileRelationshipRow:
				text += p.highlight.Render(m.profileControls(it, p).label)
			}
		case it.note:
			text = m.noteLine(index, i, p)
		case start:
			style := p.title
			if index == cur.index {
				style = p.accent.Underline(true)
			}
			text = style.Render(text)
		case i == m.starts[index]+1 && it.meta != "":
			text = p.muted.Render(text)
		}
		rows[row] = text
	}
	m.tileLabels(rows, m.bodyTop(), p)
	m.shadeSelectedNote(rows, p)
	return rows
}

func (m *model) topMenu(p palette) string {
	if m.stickyProfileBar() {
		menu, _ := m.profileBar(p, -1)
		return menu
	}
	w := m.columns()
	var nav []string
	for _, entry := range []struct {
		key  string
		name screen
	}{{"f", feed}, {"t", trending}, {"n", notifications}, {"r", reads}, {"b", bookmarks}, {"p", profile}, {"R", relays}} {
		style := p.muted
		if entry.name == m.current.screen {
			style = p.accent
		}
		nav = append(nav, p.author.Render(entry.key)+" "+style.Render(string(entry.name)))
	}
	menu := strings.Join(nav, "   ")
	if ansi.StringWidth(menu) > w {
		menu = strings.Join(nav, "  ")
	}
	if ansi.StringWidth(menu) > w {
		menu = p.muted.Render("f Feed  t Hot  n Inbox  r Reads  b Saved  p Me  R Relays")
	}
	if ansi.StringWidth(menu) > w {
		menu = p.muted.Render("f Feed   / Search   ? Keys")
	}
	return menu
}

func (m *model) page(p palette) []string {
	cur, w := m.current, m.columns()
	title, details := m.header(p)
	out := []string{title, details}
	if m.bodyTop() == contentTop {
		out = append(out, m.topMenu(p))
	}
	out = append(out, p.rail.Render(strings.Repeat("─", w)))
	out = append(out, m.body(p)...)
	status := ""
	if len(cur.items) > 0 {
		status = fmt.Sprintf("%d/%d", cur.index+1, len(cur.items))
		if m.appending {
			status += "   Loading more…"
		} else if cur.next != (httpx.Page{}) {
			status += "   ] older"
		} else if cur.index == len(cur.items)-1 {
			switch cur.screen {
			case feed:
				status += "   No older notes found"
			case trending:
				status += "   End of Trending · 24h"
			}
		}
		if cur.screen == conversation {
			status += "   " + m.threadHints()
		}
		if cur.hint != "" && cur.screen == conversation {
			status += "   " + cur.hint
		}
	}
	if cur.connections() {
		status = m.connectionStatus()
	}
	if cur.screen == followedBy && cur.ready {
		status = fmt.Sprintf("People you follow who follow this author · %d known", cur.list.CachedTotal)
		if cur.list.HasNext || cur.list.HasPrev {
			status += fmt.Sprintf("   Page %d", cur.list.Page)
		}
	}
	if m.loading && !cur.ready && len(cur.items) != 0 {
		status = "Loading replies…"
	} else if m.loading && !m.appending && cur.ready && !cur.refreshing {
		status += "   refreshing…"
	}
	if m.receipt != "" {
		status = m.receipt
	}
	if m.message != "" {
		status = singleLine(m.message)
	}
	if m.follow != nil {
		status = m.followStatus()
	}
	keys := "j/k move   Enter open   h back   s sign in   i images   o links   / search   ? keys   q quit"
	if m.signer != nil {
		keys = "j/k move   Enter open   h back   c compose   y reply   i images   v view   s account   ? keys   q quit"
	}
	if w < ansi.StringWidth(keys) {
		keys = "j/k move   h back   s sign in   i images   ? keys   q quit"
		if m.signer != nil {
			keys = "c compose   y reply   i images   v view   s account   ? keys   q quit"
		}
	}
	if m.sidebar() {
		keys = "j/k move   Enter open   h back   q quit"
		if it := m.selected(); it.note {
			keys = "j/k move   Enter open   h back   a author   v view   q quit"
			if m.signer != nil && it.replyTarget().event.Kind == nostrx.KindTextNote {
				keys += "   y reply"
			}
		}
	}
	if cur.screen == links {
		keys = "Enter open in browser   h cancel"
		if m.media.enabled {
			keys = "Enter view   o browser   h cancel"
		}
	}
	if cur.screen == article {
		keys = "j/k or PgUp/PgDn scroll   Enter discussion   o links   h back"
	}
	if cur.screen == profile {
		keys = "Tab sections   4 following   5 followers   6 relays   h back"
	}
	if cur.connections() {
		keys = "Enter profile   / filter   [ ] pages   h back   ? keys"
	}
	if cur.screen == followedBy {
		keys = "Enter profile   [ ] pages   h back"
	}
	if m.searching {
		if m.message == "" {
			status = "Search notes, #tag, @name or a Nostr ID · Esc cancels"
			if cur.connections() {
				status = "Filter cached accounts · empty clears · Esc cancels"
			}
		}
		keys = m.input.View()
	}
	if !m.searching {
		if m.selected().note && m.selected().replyTarget().event.Kind != nostrx.KindTextNote {
			keys = strings.Replace(keys, "y reply   ", "", 1)
		}
		if ansi.StringWidth(keys) > w {
			keys = "j/k move   Enter open   h back   ? keys"
		}
		if w < 40 {
			keys = "j/k move  h back  ? keys"
		}
		if cur.screen == conversation && w >= 55 {
			keys = "j/k move   Enter focus   h back   v images   ? keys"
			if m.signer != nil && w >= 65 && m.selected().replyTarget().event.Kind == nostrx.KindTextNote {
				keys += "   y reply"
			}
		}
		if f := m.follow; f != nil && !f.sending {
			keys = "Esc cancel"
			if !f.checked.IsZero() {
				keys = "Enter confirm   Esc cancel"
			}
		}
		parts := strings.Split(keys, "   ")
		for i, part := range parts {
			key, desc, ok := strings.Cut(part, " ")
			if ok {
				parts[i] = p.author.Render(key) + " " + p.muted.Render(desc)
			}
		}
		keys = strings.Join(parts, "   ")
	}
	return append(out, p.muted.Render(status), keys)
}

func (m *model) View() tea.View {
	p := colors(m.prefs.Theme)
	var lines []string
	switch {
	case m.width < 28 || m.height < 10:
		lines = []string{"Resize to 28 × 10 or larger."}
	case m.viewer.Pubkey == "" || m.account:
		lines = m.login(p)
	case m.draft != nil:
		lines = m.composeView(p)
	case m.media.full != nil:
		lines = m.galleryView(p)
	default:
		lines = m.page(p)
	}
	left, width := m.bodyLeft(), m.columns()
	if m.media.full != nil {
		width = m.galleryWidth()
	}
	if m.sidebar() {
		lines = m.renderRails(lines, p)
		_, r := m.railWidths()
		width = min(m.width, left+width+r) - m.sidebarLeft()
		left = m.sidebarLeft()
	}
	padding := strings.Repeat(" ", left)
	for i, line := range lines {
		lines[i] = padding + ansi.Truncate(line, width, "…")
	}
	view := tea.NewView(strings.Join(lines[:min(m.height, len(lines))], "\n"))
	view.AltScreen = true
	m.drawPictures(&view, m.bodyLeft())
	if m.prefs.Mouse {
		view.MouseMode = tea.MouseModeCellMotion
	}
	return view
}
