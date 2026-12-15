package main

import (
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	leftRail   = 23
	rightRail  = 29
	rightInset = 4 // two spaces, divider, space
	maxColumns = 100
)

func (m *model) sidebar() bool {
	return m.viewer.Pubkey != "" && !m.sidebarHidden && m.width >= 108 && m.height >= 19
}

func (m *model) sidebarLeft() int {
	return max(1, (m.width-leftRail-maxColumns-rightRail)/2)
}

// Only terminal size and the sidebar toggle determine the column layout.
// Reserve the right column even on pages without any sidebar content.
func (m *model) railWidths() (int, int) {
	if !m.sidebar() {
		return 0, 0
	}
	if m.width >= 144 {
		return leftRail, rightRail
	}
	return leftRail, 0
}

func (m *model) bodyTop() int {
	if m.sidebar() && !m.stickyProfileBar() {
		return contentTop - 1
	}
	return contentTop
}

func (m *model) bodyLeft() int {
	l, r := m.railWidths()
	if m.media.full != nil {
		if l == 0 {
			return 0
		}
		return m.sidebarLeft() + l
	}
	return (m.width-m.columns()-l-r)/2 + l
}

func (m *model) resizePanels() {
	m.input.SetWidth(max(1, m.columns()-5))
	if m.draft != nil {
		m.draft.resize(m.columns(), m.height)
	}
	m.reflow()
}

func (m *model) toggleSidebar() tea.Cmd {
	m.sidebarHidden = !m.sidebarHidden
	m.resizePanels()
	if m.sidebarHidden && !m.account && m.draft == nil && !m.searching && m.media.full == nil {
		m.message = "Sidebars hidden · \\ to show"
	}
	return nil
}

// Clicking the rail may leave a dialog. Never forward a masked input to
// search or abandon a draft without the editor's discard confirmation.
func (m *model) activateMenu(key string) tea.Cmd {
	if key == "\\" {
		return m.toggleSidebar()
	}
	if c := m.draft; c != nil {
		if key == "c" || c.busy {
			return nil
		}
		if c.editor.Value() != "" || len(c.files) > 0 || c.picking {
			c.requestDiscard(key)
			return nil
		}
		m.draft = nil
	}
	if m.account {
		if key == "s" {
			return nil
		}
		m.accountKey("esc")
	}
	if m.searching {
		if key == "/" {
			return nil
		}
		m.searching = false
		m.input.Reset()
		m.input.Blur()
	}
	if m.media.full != nil {
		if key == "i" {
			return m.galleryKey(key)
		}
		m.media.full = nil
	}
	return m.key(key)
}

type railEntry struct {
	row        int
	key, label string
}

func (m *model) menuEntries() []railEntry {
	menu := []railEntry{
		{2, "f", "Feed"}, {3, "t", "Trending"}, {4, "r", "Reads"}, {5, "b", "Bookmarks"},
		{6, "n", "Notifications"}, {7, "p", "My profile"}, {8, "R", "Relays"},
		{10, "/", "Search"}, {11, "i", "Images off"},
		{13, "s", "Sign in"}, {m.height - 3, "?", "Key guide"}, {m.height - 2, "\\", "Collapse"},
	}
	if m.media.enabled {
		menu[8].label = "Images on"
	}
	if m.current.connections() {
		menu[7].label = "Filter accounts"
	}
	if m.signer != nil {
		menu[9].label = "Account"
		menu = append(menu, railEntry{14, "c", "[ Compose ]"})
	}
	return menu
}

func (m *model) activeMenuKey() string {
	switch {
	case m.account:
		return "s"
	case m.draft != nil:
		return "c"
	case m.media.full != nil:
		return "i"
	case m.searching:
		return "/"
	}
	// A discussion, link picker or author profile belongs to the section
	// it was opened from.
	r := m.current.route
	for i := len(m.back); ; i-- {
		switch r.screen {
		case feed:
			return "f"
		case trending:
			return "t"
		case reads, article:
			return "r"
		case bookmarks:
			return "b"
		case notifications:
			return "n"
		case profile:
			if r.key == m.viewer.Pubkey {
				return "p"
			}
		case relays:
			return "R"
		case search, people, tag:
			return "/"
		case help:
			return "?"
		}
		if i == 0 {
			return ""
		}
		r = m.back[i-1].route
	}
}

func (m *model) rightPanelVisible() bool {
	_, r := m.railWidths()
	return r > 0 && !m.searching && !m.account && m.media.full == nil
}

func (m *model) showActiveThreads() bool {
	return m.draft == nil && (m.current.screen == feed || m.current.screen == trending) && m.rightPanelVisible()
}

func (m *model) panelAuthor() item {
	if !m.rightPanelVisible() {
		return item{}
	}
	// A reply keeps its original target even if the timeline refreshes.
	if m.draft != nil {
		return m.draft.parent
	}
	if m.current.screen == conversation {
		return m.selected()
	}
	return item{}
}

// The portrait is fixed to the panel, independent of the thread scroll offset.
func (m *model) authorPortrait() pictureSlot {
	if !m.media.enabled || m.media.support.Protocol == tea.ImageProtocolHalfBlocks {
		return pictureSlot{}
	}
	it := m.panelAuthor()
	if it.author == "" || it.avatar == "" {
		return pictureSlot{}
	}
	size := min(7, max(2, m.height-18))
	return pictureSlot{raw: it.avatar, avatar: true, row: m.bodyTop(),
		x: m.columns() + rightInset, width: 2 * size, height: size}
}

func (m *model) renderThreadAuthor(rows []string, it item, p palette) {
	const width = rightRail - rightInset
	rows[0] = p.title.Render("Author")
	rows[1] = p.muted.Render(compactNPub(it.author, width))
	rows[2] = p.rail.Render(strings.Repeat("─", width))
	if m.draft == nil {
		rows[len(rows)-2] = p.author.Render("a") + " Open profile"
	}
	y := m.bodyTop()
	if slot := m.authorPortrait(); slot.raw != "" {
		for row := range slot.height {
			rows[y+row] = portraitRow(it, row, slot.height, p)
		}
		y += slot.height
	}
	prof := it.authorProfile
	next := m.renderConnections(rows, it, p)
	if prof == nil {
		rows[y] = p.muted.Render("Profile not cached yet")
		return
	}
	name := singleLine(prof.Display)
	handle := strings.TrimPrefix(singleLine(prof.Name), "@")
	if name == "" {
		name = handle
	}
	if name != "" {
		rows[y] = p.accent.Render(ansi.Truncate(name, width, "…"))
		y++
	}
	if handle != "" && !strings.EqualFold(handle, strings.TrimPrefix(name, "@")) {
		rows[y] = p.muted.Render(ansi.Truncate("@"+handle, width, "…"))
	} else if name == "" && prof.EventID == "" {
		rows[y] = p.muted.Render("Profile not cached yet")
	}
	y = next
	end := len(rows) - 4
	// Thread metadata does not include the full profile's NIP-05 verification.
	if contacts := profileContacts(prof, false, width, p); len(contacts) > 0 {
		if end-y > len(contacts)+1 {
			y++
		}
		y += copy(rows[y:end], contacts)
	}
	if strings.TrimSpace(prof.About) != "" {
		if end-y > 1 {
			y++
		}
		if limit := end - y; limit > 0 {
			bio, _ := m.noteBody(item{body: prof.About}, width, limit)
			copy(rows[y:], bio)
		}
	}
}

func (m *model) threadRailLink() railEntry {
	if m.current.screen == trending {
		return railEntry{m.height - 2, "f", "Feed"}
	}
	return railEntry{m.height - 2, "t", "Trending"}
}

// Keep ranking work bounded even after scrolling through many pages.
func (m *model) activeThreads() []int {
	cur := &m.current
	first, end := 0, len(cur.items)
	page := sort.SearchInts(cur.pageStarts, cur.index+1)
	if page > 0 {
		first = cur.pageStarts[page-1]
	}
	if page < len(cur.pageStarts) {
		end = cur.pageStarts[page]
	}
	var indexes []int
	for i := first; i < end; i++ {
		it := cur.items[i]
		if it.replies > 0 && it.target.screen == conversation {
			indexes = append(indexes, i)
		}
	}
	sort.SliceStable(indexes, func(i, j int) bool { return m.current.items[indexes[i]].replies > m.current.items[indexes[j]].replies })
	return indexes[:min(len(indexes), 5, (m.height-5)/4)]
}

func (m *model) renderRails(lines []string, p palette) []string {
	l, r := m.railWidths()
	if m.media.full != nil {
		r = 0
	}
	if len(lines) < m.height {
		lines = append(lines, make([]string, m.height-len(lines))...)
	}
	left, right := make([]string, len(lines)), make([]string, len(lines))
	left[0] = p.accent.Render("Plain Text Nostr")
	active := m.activeMenuKey()
	for _, e := range m.menuEntries() {
		style := p.title
		if e.key == active {
			style = p.accent.Underline(true)
		} else if e.key == "c" {
			style = p.accent
		}
		left[e.row] = p.author.Render(e.key) + "  " + style.Render(e.label)
	}
	if m.showActiveThreads() {
		right[0] = p.title.Render("Active threads")
		right[1] = p.muted.Render("Most replies on this page")
		top := m.activeThreads()
		if len(top) == 0 {
			right[3] = p.muted.Render("No replies yet")
		}
		for j, i := range top {
			it := m.current.items[i]
			at := 3 + 4*j
			body := singleLine(it.body)
			if body == "" && len(it.refs) > 0 {
				body = singleLine(it.refs[0].body)
			}
			right[at] = p.author.Render(strconv.Itoa(j+1)) + " " + p.title.Render(ansi.Truncate(singleLine(it.title), r-6, "…"))
			right[at+1] = ansi.Truncate(body, r-4, "…")
			right[at+2] = p.muted.Render(countLabel(it.replies, "reply", "replies"))
		}
		link := m.threadRailLink()
		right[link.row] = p.author.Render(link.key) + " " + link.label
	} else if it := m.panelAuthor(); it.author != "" {
		m.renderThreadAuthor(right, it, p)
	}
	gap := strings.Repeat(" ", m.bodyLeft()-m.sidebarLeft()-l)
	for y, line := range lines {
		out := padRight(left[y], l-3) + p.rail.Render("│  ") + gap
		if r > 0 {
			out += padRight(line, m.columns()) + p.rail.Render("  │ ") + right[y]
		} else {
			out += line
		}
		lines[y] = out
	}
	return lines
}

func (m *model) openActiveThread(n int) tea.Cmd {
	top := m.activeThreads()
	if n >= len(top) {
		return nil
	}
	m.selectIndex(top[n])
	return m.key("enter")
}
