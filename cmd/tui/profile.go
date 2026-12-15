package main

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

func (r route) connections() bool {
	return r.screen == profile && (r.section == "following" || r.section == "followers")
}

func profileLabel(p nostrx.Profile, key string) string {
	name := singleLine(nostrx.DisplayName(p))
	if p.Display == "" && p.Name == "" && p.NIP05 == "" {
		raw := nostrx.EncodeNPub(key)
		if len(raw) > 20 {
			return raw[:12] + "…" + raw[len(raw)-6:]
		}
	}
	return name
}

func (d *document) profileInfo(data httpx.UserPageData, key string) {
	d.profileName = profileLabel(data.Profile, key)
	d.following = data.FollowingList.CachedTotal
	d.followers = data.FollowersList.CachedTotal
}

func connectionDocument(data httpx.UserPageData, r route) document {
	var d document
	d.profileInfo(data, r.key)
	d.userRelays = data.UserRelays
	d.list = data.FollowersList
	d.hint = "No followers discovered yet. Only known followers appear here."
	if r.section == "following" {
		d.list = data.FollowingList
		d.hint = "No public follows in the cache yet."
	}
	for _, key := range d.list.Items {
		p := data.ContactProfiles[key]
		meta := nostrx.EncodeNPub(key)
		if nip := singleLine(p.NIP05); nip != "" {
			meta = nip + " · " + meta
		}
		d.items = append(d.items, item{title: profileLabel(p, key), author: key, meta: meta, avatar: avatarURL(p), target: route{screen: profile, key: key}})
	}
	if r.filter != "" {
		d.hint = "No cached accounts matched. Press / and submit an empty filter to clear."
	}
	return d
}

var profileSections = []string{"", "replies", "media", "following", "followers"}
var profileLabels = []string{"Posts", "Replies", "Media", "Following", "Followers"}

func (m *model) profileTab(n int) tea.Cmd {
	if n == 5 {
		pub, addresses := m.current.key, m.current.userRelays
		m.push(route{screen: relays, key: pub})
		for _, addr := range addresses {
			m.current.items = append(m.current.items, item{title: singleLine(addr)})
		}
		m.current.ready = true
		m.current.hint = "No published relay list in the local cache."
		m.reflow()
		return nil
	}
	if n < 0 || n >= len(profileSections) {
		return nil
	}
	r := route{screen: profile, key: m.current.key, section: profileSections[n]}
	if r == m.current.route && r.connections() {
		return m.loadPage(true)
	}
	return m.navigate(r)
}

func (m *model) profileBar(p palette, click int) (string, int) {
	w := m.columns()
	labels := append([]string(nil), profileLabels...)
	if w >= 80 {
		labels[3] += fmt.Sprintf(" %d", m.current.following)
		labels[4] += fmt.Sprintf(" %d known", m.current.followers)
	}
	if w < 58 {
		labels = []string{"Posts", "Repl", "Pics", "Following", "Followers"}
	}
	if w < 47 {
		labels = []string{"P", "R", "M", "Out", "In"}
	}
	gap := "  "
	if w < 58 {
		gap = " "
	}
	var bar string
	for i, label := range labels {
		if i > 0 {
			bar += gap
		}
		start := ansi.StringWidth(bar)
		text := fmt.Sprintf("%d %s", i+1, label)
		if profileSections[i] == m.current.section {
			text = p.accent.Underline(true).Render(text)
		} else {
			text = p.author.Render(text[:1]) + p.muted.Render(text[1:])
		}
		bar += text
		if click >= start && click < ansi.StringWidth(bar) {
			return bar, i
		}
	}
	return bar, -1
}

func (m *model) connectionStatus() string {
	cur := m.current
	text := fmt.Sprintf("%d following", cur.following)
	if cur.section == "followers" {
		text = fmt.Sprintf("%d known followers", cur.followers)
	}
	if cur.filter != "" {
		text = fmt.Sprintf("%d matching “%s” · %s", cur.list.FilteredTotal, singleLine(cur.filter), text)
	}
	if cur.list.HasNext || cur.list.HasPrev {
		text += fmt.Sprintf("   Page %d   [ ] pages", cur.list.Page)
	}
	return text
}

func (m *model) filterConnections() tea.Cmd {
	r := m.current.route
	r.listPage = 0
	r.filter = singleLine(m.input.Value())
	if strings.Contains(strings.ToLower(r.filter), "nsec1") {
		m.message = "Private keys are not accepted."
		return nil
	}
	if strings.HasPrefix(r.filter, "npub1") {
		if pub, err := publicKey(r.filter); err == nil {
			r.filter = pub
		}
	}
	m.searching = false
	m.input.Blur()
	m.message = ""
	return m.navigate(r)
}

func (m *model) pageConnections(next bool) tea.Cmd {
	cur := m.current
	r := cur.route
	if next && cur.list.HasNext {
		r.listPage = cur.list.NextPage
	} else if !next && cur.list.HasPrev {
		r.listPage = cur.list.PrevPage
	} else {
		m.message = "No more accounts in that direction."
		return nil
	}
	if r.listPage == 1 {
		r.listPage = 0
	}
	// Walking backwards through cached pages should not grow the Back stack.
	if n := len(m.back); n > 0 && m.back[n-1].route == r {
		return m.previous()
	}
	return m.navigate(r)
}

func (m *model) stickyProfileBar() bool {
	return m.current.screen == profile && (m.current.connections() || len(m.starts) == 0 || m.current.scroll >= m.bottom(0))
}

// Four groups of four characters. Tighten the gaps before wrapping the key.
const (
	npubCompactWidth = 4*4 + 3*2
	npubWideWidth    = 4*4 + 3*3
)

func npubGrid(npub string, width int, p palette) []string {
	gap := "  "
	if width >= npubWideWidth {
		gap = "   "
	}
	cols := max(1, min(4, (width+len(gap))/(4+len(gap))))
	var rows []string
	for offset := 0; offset < len(npub); {
		var cells []string
		for col := 0; col < cols && offset < len(npub); col++ {
			end := min(offset+4, len(npub))
			s := npub[offset:end]
			if col%2 == 0 {
				s = p.title.Render(s)
			} else {
				s = p.muted.Render(s)
			}
			cells = append(cells, s)
			offset = end
		}
		rows = append(rows, strings.Join(cells, gap))
	}
	return rows
}

func profileContacts(prof *nostrx.Profile, verified bool, width int, p palette) []string {
	var side []string
	add := func(icon, value string) {
		if value = singleLine(value); value != "" {
			side = append(side, p.muted.Render(icon+" ")+p.author.Render(ansi.Truncate(value, width-2, "…")))
		}
	}
	badge := "@"
	if verified {
		badge = "✓"
	}
	add(badge, strings.TrimPrefix(prof.NIP05, "_@"))
	add("↗", strings.TrimPrefix(strings.TrimPrefix(prof.Website, "https://"), "http://"))
	payment := prof.Lud16
	if payment == "" {
		payment = prof.Lud06
	}
	add("₿", payment)
	return side
}

func portraitRow(it item, row, size int, p palette) string {
	switch row {
	case 0:
		return p.rail.Render("┌" + strings.Repeat("-", 2*size-2) + "┐")
	case size - 1:
		return p.rail.Render("└" + strings.Repeat("-", 2*size-2) + "┘")
	}
	mid := strings.Repeat(" ", 2*size-2)
	if row == size/2 {
		mid = strings.Repeat(" ", size-2) + p.accent.Render(initial(it)) + strings.Repeat(" ", size-1)
	}
	return p.rail.Render("┆") + mid + p.rail.Render("┆")
}

func (m *model) profileControls(it item, p palette) followControls {
	data, _ := m.cachedConnections(it.author)
	return m.followControls(it.author, data, p)
}

// Lay out the actions from the right edge, keeping their click targets in sync.
func (m *model) profileActions(it item, p palette, click int) (string, string) {
	c := m.profileControls(it, p)
	right := m.columns()
	var line, hit string
	prepend := func(label, key string) {
		width := ansi.StringWidth(label)
		if width == 0 || width > right {
			return
		}
		if click >= right-width && click < right {
			hit = key
		}
		if line != "" {
			line = "  " + line
		}
		line = label + line
		right -= width + 2
	}
	if c.prompt != "" {
		prepend(c.action, "esc")
		if ansi.StringWidth(c.prompt) > right {
			c.prompt = p.accent.Render("Enter confirm")
		}
		prepend(c.prompt, "confirm")
	} else {
		prepend(c.action, "F")
		prepend(p.author.Render("[Enter IDs]"), "enter")
		if len(it.urls) > 0 {
			prepend(p.author.Render("[o links]"), "o")
		}
	}
	return strings.Repeat(" ", m.columns()-ansi.StringWidth(line)) + line, hit
}

func (m *model) profileActionHit(click tea.MouseClickMsg) string {
	if click.Y != m.bodyTop() || m.current.scroll != 0 {
		return ""
	}
	it := m.followTarget()
	if it.profile == nil {
		return ""
	}
	_, hit := m.profileActions(it, colors(m.prefs.Theme), click.X-m.bodyLeft())
	return hit
}

// Offsets from the start of the profile. The controls and relationship are
// painted at view time so a cached follow result never shifts the timeline.
const (
	profileActionsRow      = 0
	profileRelationshipRow = 2
)

func (m *model) drawProfile(it item, p palette) {
	w := m.columns()
	prof := it.profile
	m.lines = append(m.lines, "") // right-aligned actions

	// The portrait uses two terminal columns per row. Preserve all four
	// groups of the public key even when they must move below the portrait.
	size := min(7, max(4, (w-npubCompactWidth-1)/2))
	if m.height < 23 {
		size = min(size, 5)
	}
	if m.media.enabled && it.avatar != "" {
		m.media.slots = append(m.media.slots, pictureSlot{row: len(m.lines), raw: it.avatar, width: 2 * size, height: size, avatar: true})
	}
	nameX := 2*size + 1
	gridX := nameX
	if w-nameX < npubCompactWidth {
		gridX = 0
	}
	// Reserve room for the contacts before widening the key.
	const contactGap, minContactWidth = 4, 18
	gridWidth := w - gridX
	beside := gridWidth >= npubCompactWidth+contactGap+minContactWidth
	if beside {
		gridWidth -= contactGap + minContactWidth
	}
	grid := npubGrid(nostrx.EncodeNPub(it.author), gridWidth, p)
	gridY := max(2, size-len(grid))
	if gridX == 0 {
		gridY = size
	}
	contactX := 0
	if beside && len(grid) > 0 {
		contactX = gridX + ansi.StringWidth(grid[0]) + contactGap
	}
	contacts := profileContacts(prof, it.verified, w-contactX, p)
	height := gridY + len(grid)
	contactY := height - len(contacts)
	for row := range height {
		var line string
		if row < size {
			line = portraitRow(it, row, size, p)
		}
		switch {
		case row == 0:
			line += " " + p.accent.Render(ansi.Truncate(singleLine(it.title), max(1, w-nameX), "…"))
		case row == 1:
			line += " " // relationship below the name
		case row >= gridY:
			line = padRight(line, gridX) + grid[row-gridY]
			if contactX > 0 && row >= contactY {
				line = padRight(line, contactX) + contacts[row-contactY]
			}
		}
		m.lines = append(m.lines, line)
	}
	if contactX == 0 {
		m.lines = append(m.lines, contacts...)
	}
	if strings.TrimSpace(it.body) != "" {
		if m.height >= 26 {
			m.lines = append(m.lines, "")
		}
		lines, _ := m.noteBody(it, w, 0)
		m.lines = append(m.lines, lines...)
	}
	if prof.CreatedAt > 0 {
		m.lines = append(m.lines, p.muted.Render("Metadata · "+age(prof.CreatedAt)))
	}
	stats, _ := m.profileLinks(true, p, -1)
	tabs, _ := m.profileLinks(false, p, -1)
	m.lines = append(m.lines, stats, p.rail.Render(strings.Repeat("-", w)), tabs, "")
}

func (m *model) profileLinks(stats bool, p palette, x int) (string, int) {
	first := 0
	labels := []string{"1 Posts", "2 Replies", "3 Media"}
	if stats {
		first = 3
		labels = []string{fmt.Sprintf("4 Following (%d)", m.current.following), fmt.Sprintf("5 Followers (%d known)", m.current.followers), "6 Relays"}
		if len(strings.Join(labels, "   ")) > m.columns() {
			labels = []string{fmt.Sprintf("4 Out %d", m.current.following), fmt.Sprintf("5 In %d", m.current.followers), "6 Relays"}
		}
	}
	sep := " · "
	if len(strings.Join(labels, "   ")) > m.columns() {
		sep = " "
	}
	var line string
	for i, label := range labels {
		if i > 0 {
			line += p.muted.Render(sep)
		}
		start := ansi.StringWidth(line)
		style := p.author
		if !stats && m.current.section == profileSections[i] {
			style = p.accent.Underline(true)
		}
		line += style.Render(label)
		if x >= start && x < ansi.StringWidth(line) {
			return line, first + i
		}
	}
	return line, -1
}

func (m *model) profileClick(row, x int) int {
	switch offset := m.bottom(0) - row; offset {
	case 1, 3:
		_, tab := m.profileLinks(offset == 3, colors(m.prefs.Theme), x)
		return tab
	}
	return -1
}
