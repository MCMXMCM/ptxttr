package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

type loader func(context.Context, httpx.Viewer, route) (document, error)
type loaded struct {
	id  int
	doc document
	err error
}
type opened struct {
	id  int
	err error
}
type tick time.Time
type focusSettled struct {
	generation int
	id         string
}
type checkReplies int

type location struct {
	threadState
	route
	document
	index, scroll int
	ready         bool
	stale         bool
	pageStarts    []int // first item of each appended timeline page
}

type model struct {
	graph              panelGraph
	follow             *followAction
	readFollows        func(context.Context, httpx.Viewer) (*nostrx.Event, error)
	publishFollows     func(context.Context, httpx.Viewer, string, nostrx.Event, nostrx.AuthSigner) (nostrx.PublishResult, error)
	sidebarHidden      bool
	preferTree         bool
	autoTheme          bool
	signer             *signingKey
	account, keyBusy   bool
	keySaved           bool
	confirmKey         string
	publish            publisher
	likes              map[string]likeState
	draft              *composer
	receipt            string
	media              pictures
	ctx                context.Context
	prefs              preferences
	viewer             httpx.Viewer
	viewerName         string
	lookupViewer       func(context.Context, string) nostrx.Profile
	nextViewerLookup   time.Time
	load               loader
	prefetch           func(httpx.Viewer, string)
	focusGeneration    int
	cancel             context.CancelFunc
	request            int
	loading, searching bool
	appending, advance bool
	input              textinput.Model
	current            location
	back               []location
	message            string
	width, height      int
	lines              []string
	refHits            []refHit
	fetchActivity      activityReader
	cancelActivity     context.CancelFunc
	starts             []int
	lastRead           time.Time
	lastInput          time.Time
	activityMode       string
	setActivity        func(string)
}

const (
	idleReducedAfter = 2 * time.Minute
	idlePausedAfter  = 10 * time.Minute
)

func newModel(ctx context.Context, p preferences, relays []string, load loader) *model {
	input := textinput.New()
	input.CharLimit = 256
	input.Prompt = "> "
	input.SetWidth(64)
	input.Placeholder = "npub1… or nsec1…"
	input.EchoMode = textinput.EchoPassword
	if p.Blossom == "" {
		p.Blossom = defaultBlossom
	}
	autoTheme := p.Theme == "auto"
	if autoTheme {
		p.Theme = "dark"
	}
	input.SetStyles(textinput.DefaultStyles(p.Theme != "light"))
	pub, _ := publicKey(p.NPub)
	return &model{ctx: ctx, prefs: p, autoTheme: autoTheme, preferTree: p.ThreadView == "tree", media: newPictures(p.Images), viewer: httpx.Viewer{Pubkey: pub, Relays: relays, WoT: httpx.WebOfTrust{Depth: 1}},
		current: location{route: route{screen: feed}}, load: load, input: input, width: 80, height: 24, lastInput: time.Now(), activityMode: "foreground"}
}

func (m *model) syncActivity(now time.Time) string {
	idle := now.Sub(m.lastInput)
	mode := "foreground"
	switch {
	case idle >= idlePausedAfter:
		mode = "paused"
	case idle >= idleReducedAfter:
		mode = "reduced"
	}
	if mode != m.activityMode {
		m.activityMode = mode
		if m.setActivity != nil {
			m.setActivity(mode)
		}
	}
	return mode
}

func (m *model) clockTick() tea.Cmd {
	interval := 3 * time.Second
	switch m.activityMode {
	case "paused":
		interval = 60 * time.Second
	case "reduced":
		interval = 30 * time.Second
	}
	return tea.Tick(interval, func(t time.Time) tea.Msg { return tick(t) })
}

func (m *model) Init() tea.Cmd {
	var background tea.Cmd
	if m.autoTheme {
		background = tea.RequestBackgroundColor
	}
	if m.viewer.Pubkey == "" {
		return tea.Batch(m.input.Focus(), background)
	}
	return tea.Batch(m.startSession(), background)
}

func (m *model) startSession() tea.Cmd {
	return tea.Batch(m.reload(), m.loadViewerName(), m.clockTick())
}

// A command captures only its own immutable inputs. A late reply cannot
// overwrite a new route, even when an underlying relay ignores cancellation.
func (m *model) stop() {
	m.graph.cancel()
	m.request++
	if m.cancelActivity != nil {
		m.cancelActivity()
		m.cancelActivity = nil
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.loading = false
	m.appending, m.advance = false, false
}

func (m *model) reload() tea.Cmd { return m.loadPage(false) }

func (m *model) loadPage(refreshGraph bool) tea.Cmd {
	r := m.current.route
	r.refreshGraph = refreshGraph
	return m.requestPage(r)
}

func (m *model) requestPage(r route) tea.Cmd {
	m.stop()
	m.loading = true
	ctx, cancel := context.WithTimeout(m.ctx, 25*time.Second)
	m.cancel = cancel
	id, load, v := m.request, m.load, m.viewer
	return func() tea.Msg {
		defer cancel()
		d, err := load(ctx, v, r)
		return loaded{id, d, err}
	}
}

func (m *model) navigate(r route) tea.Cmd {
	if r == m.current.route {
		return m.reload()
	}
	preview := m.selected()
	for _, ref := range preview.refs {
		if ref.target == r {
			preview = ref
			break
		}
	}
	if r.screen == conversation && m.current.discussion != nil && m.selected().event.ID == r.key && preview.target == r {
		return m.openBranch(preview)
	}
	m.push(r)
	// The timeline item already has the unabridged note. Paint it in this
	// update, even if SQLite is busy. The full view will set its own focus.
	if r.screen == conversation && preview.note && preview.target == r {
		preview.target = route{}
		preview.depth = 0
		preview.role = card
		m.current.items = []item{preview}
		m.reflow()
	}
	return m.reload()
}

func (m *model) push(r route) {
	m.stop()
	m.back = append(m.back, m.current)
	if len(m.back) > 24 {
		m.back = append([]location(nil), m.back[1:]...)
	}
	m.current = location{route: r, threadState: threadState{tree: r.screen == conversation && m.preferTree}}
	m.lines, m.starts, m.media.slots = nil, nil, nil
	m.message = ""
}

func (m *model) previous() tea.Cmd {
	if len(m.back) == 0 {
		return nil
	}
	m.stop()
	n := len(m.back) - 1
	m.current = m.back[n]
	m.back[n] = location{}
	m.back = m.back[:n]
	m.reflow()
	if !m.current.ready || m.current.stale {
		return m.reload()
	}
	return nil
}

func (m *model) selected() item {
	if m.current.index >= len(m.current.items) {
		return item{}
	}
	return m.current.items[m.current.index]
}

func (m *model) accept(result loaded) {
	if result.id != m.request {
		return
	}
	m.loading = false
	m.lastRead = time.Now()
	if m.appending {
		m.appending = false
		m.appendPage(result)
		m.advance = false
		return
	}
	if result.err != nil {
		if !m.account {
			m.message = result.err.Error()
		}
		return
	}
	cur := &m.current
	result.doc.project(cur.threadState, cur.key)
	index := result.doc.focus
	offset := 0
	preserved := false
	if cur.ready && len(cur.items) > 0 {
		prev := m.selected()
		// Follow new head items only when already at the top of the feed.
		if cur.screen != feed || cur.index > 0 || cur.scroll > 0 {
			for i, it := range result.doc.items {
				if sameItem(it, prev) {
					index = i
					offset = cur.scroll - m.starts[cur.index]
					preserved = true
					break
				}
			}
		}
	}
	cur.document, cur.ready, cur.index = result.doc, true, index
	cur.stale, cur.pageStarts = false, nil
	if cur.screen == profile && cur.key == m.viewer.Pubkey && len(cur.items) > 0 {
		if p := cur.items[0].profile; p != nil {
			if name := viewerDisplayName(*p); name != "" {
				m.viewerName = name
			}
		}
	}
	if cur.connections() {
		if m.graph.cache != nil {
			m.graph.cache.Remove(connectionKey{m.viewer.Pubkey, cur.key})
		}
		// The graph refresh can change both counts while the previous profile
		// is in history. Keep its summary in sync when navigating back.
		for i := range m.back {
			prev := &m.back[i]
			if prev.screen != profile || prev.key != cur.key {
				continue
			}
			prev.following, prev.followers = cur.following, cur.followers
		}
	}
	if !m.account {
		m.message = ""
	}
	m.reflow()
	if len(m.starts) > 0 {
		if preserved || result.doc.discussion == nil {
			cur.scroll = m.starts[index] + offset
		} else if cur.screen == conversation {
			cur.scroll = max(0, m.starts[index]-m.rows()/3)
		}
		m.ensureVisible()
	}
}

func queryRoute(text string) (route, error) {
	text = singleLine(text)
	if text == "" {
		return route{}, errors.New("Enter a search term.")
	}
	if strings.Contains(strings.ToLower(text), "nsec1") {
		return route{}, errors.New("Private keys are not accepted.")
	}
	if ref, err := nostrx.DecodeNIP27Reference(text); err == nil {
		if ref.Event != "" {
			return route{screen: conversation, key: ref.Event}, nil
		}
		if ref.PubKey != "" {
			return route{screen: profile, key: ref.PubKey}, nil
		}
	}
	if len(text) > 1 {
		switch text[0] {
		case '#':
			name, ok := nostrx.NormalizeHashtag(text)
			if !ok {
				return route{}, errors.New("Use letters, numbers or underscores in a hashtag.")
			}
			return route{screen: tag, key: name}, nil
		case '@':
			return route{screen: people, key: strings.TrimSpace(text[1:])}, nil
		}
	}
	return route{screen: search, key: text}, nil
}

func (m *model) submit() tea.Cmd {
	if m.viewer.Pubkey == "" || m.account {
		value := strings.TrimSpace(m.input.Value())
		m.input.Reset()
		if m.account || strings.HasPrefix(strings.ToLower(value), "nsec") {
			key, err := parseKey(value)
			if err != nil {
				m.message = err.Error()
				return nil
			}
			return m.loginKey(key)
		}
		pub, err := publicKey(value)
		if err != nil {
			m.message = err.Error()
			return nil
		}
		m.viewer.Pubkey = pub
		m.input.Blur()
		m.message = ""
		return m.startSession()
	}
	if m.current.connections() {
		return m.filterConnections()
	}
	r, err := queryRoute(m.input.Value())
	if err != nil {
		m.message = err.Error()
		return nil
	}
	m.input.Blur()
	m.searching = false
	m.message = ""
	return m.navigate(r)
}

func (m *model) focusedNote() string {
	if m.current.screen != feed || m.searching || m.account || m.draft != nil || m.media.full != nil {
		return ""
	}
	if target := m.selected().target; target.screen == conversation {
		return target.key
	}
	return ""
}

func isUserActivityMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseClickMsg, tea.MouseWheelMsg, tea.PasteMsg, tea.WindowSizeMsg:
		return true
	default:
		return false
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasPaused := false
	if isUserActivityMsg(msg) {
		wasPaused = m.activityMode == "paused"
		m.lastInput = time.Now()
		m.syncActivity(m.lastInput)
	}
	before := m.focusedNote()
	model, cmd := m.update(msg)
	if wasPaused && cmd == nil && m.current.ready && !m.loading && !m.searching && m.draft == nil && m.media.full == nil && !m.account && m.current.refreshable() && time.Since(m.lastRead) >= 30*time.Second {
		switch m.current.screen {
		case feed, conversation, trending:
			cmd = m.reload()
		}
	}
	if f := m.follow; f != nil && !f.sending && (m.followTarget().author != f.author || m.viewer.Pubkey != f.viewer) {
		m.cancelFollow()
	}
	if result, ok := msg.(loaded); ok && result.err == nil && m.request == result.id {
		cmd = tea.Batch(cmd, m.refreshActivity())
	}
	if pictures := m.schedulePictures(); pictures != nil {
		cmd = tea.Batch(cmd, pictures)
	}
	if lookup := m.scheduleConnections(); lookup != nil {
		cmd = tea.Batch(cmd, lookup)
	}
	if after := m.focusedNote(); m.prefetch != nil && before != after {
		m.focusGeneration++
		if after != "" {
			intent := focusSettled{m.focusGeneration, after}
			return model, tea.Batch(cmd, tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return intent }))
		}
	}
	return model, cmd
}

func (m *model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case likeSent:
		m.finishLike(ev)
		return m, nil
	case followChecked:
		m.followChecked(ev)
		return m, nil
	case followSent:
		return m, m.followSent(ev)
	case connectionResult:
		m.graph.accept(ev)
		return m, nil
	case activityLoaded:
		if m.request == ev.request {
			m.current.tally(ev.events, m.viewer.Pubkey)
			m.reflow()
		}
		return m, nil
	case viewerNameLoaded:
		if ev.key == m.viewer.Pubkey {
			m.viewerName = ev.name
		}
		return m, nil
	case tea.BackgroundColorMsg:
		if m.autoTheme && ev.Color != nil {
			theme := "light"
			if ev.IsDark() {
				theme = "dark"
			}
			if m.prefs.Theme != theme {
				m.prefs.Theme = theme
				m.input.SetStyles(textinput.DefaultStyles(theme != "light"))
				if m.draft != nil {
					m.draft.setTheme(theme)
				}
				m.reflow()
			}
		}
		return m, nil
	case tea.ImageSupportMsg:
		m.media.support = ev
		return m, nil
	case pictureResult:
		delete(m.media.loading, ev.raw)
		if ev.pic != nil || !ev.retry.IsZero() {
			m.media.cache.Add(ev.raw, ev)
		}
		return m, nil
	case attached:
		return m, m.onAttached(ev)
	case sent:
		return m, m.onSent(ev)
	case keyResult:
		m.keyBusy = false
		if ev.key != nil {
			cmd := m.loginKey(ev.key)
			if m.signer != nil {
				m.keySaved = true
				m.message = "Unlocked saved key."
			}
			return m, cmd
		}
		m.keySaved = ev.saved
		m.message = ev.message
		return m, nil
	case focusSettled:
		if m.prefetch != nil && ev.generation == m.focusGeneration && ev.id == m.focusedNote() {
			m.prefetch(m.viewer, ev.id)
		}
		return m, nil
	case checkReplies:
		if int(ev) == m.request && !m.loading && !m.searching && m.draft == nil && m.media.full == nil && !m.account && m.current.refreshing {
			return m, m.reload()
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, ev.Width), max(1, ev.Height)
		m.resizePanels()
		return m, nil
	case loaded:
		initial := !m.current.ready
		m.accept(ev)
		if initial && ev.id == m.request && ev.err == nil && m.current.connections() && m.current.listPage == 0 && m.current.filter == "" {
			return m, m.loadPage(true)
		}
		if initial && ev.id == m.request && ev.err == nil && ev.doc.refreshing {
			// Pick up fast relay responses ahead of the regular polling tick.
			return m, tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return checkReplies(ev.id) })
		}
		return m, nil
	case opened:
		if ev.id == m.request {
			m.message = "Opened in browser."
			if ev.err != nil {
				m.message = "Could not start the system browser."
			}
		}
		return m, nil
	case tick:
		mode := m.syncActivity(time.Now())
		if mode == "paused" {
			return m, m.clockTick()
		}
		var refresh tea.Cmd
		cur := m.current
		feedRefreshInterval := 30 * time.Second
		if mode == "reduced" {
			feedRefreshInterval = 2 * time.Minute
		}
		if cur.ready && !m.loading && !m.searching && m.draft == nil && m.media.full == nil && !m.account && cur.refreshable() {
			switch cur.screen {
			case profile:
				if cur.connections() && time.Since(m.lastRead) >= max(15*time.Second, feedRefreshInterval/2) {
					refresh = m.reload()
				}
			case feed, conversation, trending:
				if len(cur.items) == 0 || (cur.screen == conversation && cur.hint != "") || time.Since(m.lastRead) >= feedRefreshInterval {
					refresh = m.reload()
				}
			}
		}
		var viewerCmd tea.Cmd
		if mode == "foreground" || m.viewerName == "" {
			viewerCmd = m.loadViewerName()
		}
		return m, tea.Batch(m.clockTick(), refresh, viewerCmd)
	}
	if ev, ok := msg.(tea.KeyPressMsg); ok && ev.String() == "ctrl+c" {
		m.stop()
		return m, tea.Quit
	}
	if m.keyBusy {
		return m, nil
	}
	if click, ok := msg.(tea.MouseClickMsg); ok && click.Button == tea.MouseLeft && m.current.screen == profile && !m.account && !m.searching && m.draft == nil && m.media.full == nil {
		switch hit := m.profileActionHit(click); hit {
		case "F":
			return m, m.key("F")
		case "enter", "o":
			m.selectIndex(0)
			return m, m.key(hit)
		case "confirm":
			return m, m.confirmFollow()
		case "esc":
			m.cancelFollow()
			return m, nil
		}
	}
	if f := m.follow; f != nil && !f.sending {
		switch ev := msg.(type) {
		case tea.KeyPressMsg:
			switch ev.String() {
			case "enter":
				return m, m.confirmFollow()
			case "F":
				return m, nil
			case "esc":
				m.cancelFollow()
				return m, nil
			}
			m.cancelFollow()
		case tea.MouseClickMsg, tea.MouseWheelMsg:
			if click, ok := msg.(tea.MouseClickMsg); ok && click.Button == tea.MouseLeft && m.current.screen == conversation && m.rightPanelVisible() {
				x := click.X - m.bodyLeft() - m.columns()
				if x >= rightInset && x < rightRail {
					switch click.Y {
					case m.height - 2:
						return m, m.confirmFollow()
					case m.height - 1:
						m.cancelFollow()
						return m, nil
					}
				}
			}
			m.cancelFollow()
		}
	}
	if ev, ok := msg.(tea.MouseClickMsg); ok && ev.Button == tea.MouseLeft && m.sidebar() && ev.X < m.bodyLeft() {
		x := ev.X - m.sidebarLeft()
		if x >= 0 && x < leftRail-3 {
			for _, entry := range m.menuEntries() {
				if entry.row == ev.Y {
					return m, m.activateMenu(entry.key)
				}
			}
		}
		return m, nil
	}
	if paste, ok := msg.(tea.PasteMsg); ok && (m.draft != nil || m.searching) && strings.Contains(strings.ToLower(paste.Content), "nsec1") {
		const warning = "Private key paste blocked."
		if m.draft != nil {
			m.draft.status = warning
		} else {
			m.message = warning
		}
		return m, nil
	}
	if ev, ok := msg.(tea.KeyPressMsg); ok {
		if m.draft != nil {
			return m, m.edit(msg)
		}
		if (m.media.full != nil || (m.account && m.signer != nil && m.confirmKey == "")) && !m.searching {
			if ev.String() == "\\" {
				return m, m.toggleSidebar()
			}
			if m.sidebar() {
				for _, entry := range m.menuEntries() {
					if ev.String() == entry.key {
						return m, m.activateMenu(entry.key)
					}
				}
			}
		}
		if m.media.full != nil {
			return m, m.galleryKey(ev.String())
		}
		if m.account && (m.signer != nil || ev.String() == "enter" || ev.String() == "ctrl+k" || ev.String() == "esc") {
			return m, m.accountKey(ev.String())
		}
		if !m.searching && ev.String() == "ctrl+k" {
			return m, m.keyShortcut()
		}
		if m.viewer.Pubkey != "" && !m.searching && !m.account {
			return m, m.key(ev.String())
		}
		switch ev.String() {
		case "enter":
			return m, m.submit()
		case "esc":
			if !m.searching {
				return m, tea.Quit
			}
			m.searching = false
			m.input.Blur()
			m.message = ""
			return m, nil
		}
	}
	if m.draft != nil {
		return m, m.edit(msg)
	}
	if m.media.full != nil {
		switch ev := msg.(type) {
		case tea.MouseClickMsg:
			if ev.Button == tea.MouseLeft {
				return m, m.pictureClick(ev.X-m.bodyLeft(), ev.Y)
			}
		case tea.MouseWheelMsg:
			if ev.Button == tea.MouseWheelUp {
				return m, m.galleryKey("left")
			}
			if ev.Button == tea.MouseWheelDown {
				return m, m.galleryKey("right")
			}
		}
		return m, nil
	}
	if m.account && m.signer != nil {
		return m, nil
	}
	if m.viewer.Pubkey == "" || m.searching || m.account {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	switch ev := msg.(type) {
	case tea.MouseWheelMsg:
		switch ev.Button {
		case tea.MouseWheelDown:
			return m, m.key("down")
		case tea.MouseWheelUp:
			return m, m.key("up")
		}
	case tea.MouseClickMsg:
		if ev.Button == tea.MouseLeft && m.sidebar() {
			x := ev.X - m.bodyLeft()
			if x >= m.columns() {
				_, r := m.railWidths()
				if x < m.columns()+rightInset || x >= m.columns()+r {
					return m, nil
				}
				if m.panelAuthor().author != "" {
					return m, m.authorPanelClick(ev.Y)
				}
				if m.showActiveThreads() {
					if link := m.threadRailLink(); ev.Y == link.row {
						return m, m.key(link.key)
					}
					if ev.Y >= 3 && (ev.Y-3)%4 < 3 {
						return m, m.openActiveThread((ev.Y - 3) / 4)
					}
				}
				return m, nil
			}
		}
		if ev.Button == tea.MouseLeft && m.stickyProfileBar() && ev.Y == navigationRow {
			_, tab := m.profileBar(colors(m.prefs.Theme), ev.X-m.bodyLeft())
			return m, m.profileTab(tab)
		}
		if ev.Button == tea.MouseLeft && ev.Y >= m.bodyTop() && ev.Y < m.bodyTop()+m.rows() {
			row := ev.Y - m.bodyTop() + m.current.scroll
			if row < len(m.lines) {
				i := m.atLine(row)
				x := ev.X - m.bodyLeft()
				if m.current.items[i].profile != nil {
					if tab := m.profileClick(row, x); tab >= 0 {
						return m, m.profileTab(tab)
					}
				}
				for _, slot := range m.visiblePictures() {
					if ev.Y >= slot.row && ev.Y < slot.row+slot.height && x >= slot.x && x < slot.x+slot.width {
						return m, m.pictureClick(x, ev.Y)
					}
				}
				for _, hit := range m.refHits {
					if row >= hit.first && row < hit.end && x >= hit.x && x < m.columns() {
						return m, m.navigate(hit.target)
					}
				}
				if i == m.current.index {
					return m, m.key("enter")
				}
				m.selectIndex(i)
			}
		}
	}
	return m, nil
}

func (m *model) key(key string) tea.Cmd {
	m.message, m.receipt = "", ""
	cur := &m.current
	it := m.selected()
	if key == "\\" {
		return m.toggleSidebar()
	}
	if m.showActiveThreads() && len(key) == 1 && key[0] >= '1' && key[0] <= '5' {
		return m.openActiveThread(int(key[0] - '1'))
	}
	if key == "F" {
		return m.startFollow(m.followTarget())
	}
	if cur.screen == conversation && it.author != "" {
		switch key {
		case "4", "5":
			return m.navigate(route{screen: profile, key: it.author, section: profileSections[key[0]-'1']})
		case "m":
			return m.navigate(route{screen: followedBy, key: it.author})
		}
	}
	if cur.screen == profile && len(key) == 1 && key[0] >= '1' && key[0] <= '6' {
		return m.profileTab(int(key[0] - '1'))
	}
	if (cur.connections() || cur.screen == followedBy) && (key == "]" || key == "[") {
		return m.pageConnections(key == "]")
	}
	switch key {
	case "s":
		return m.showAccount()
	case "c", "y":
		return m.compose(key == "y")
	case "x":
		return m.like()
	case "i":
		m.media.enabled = !m.media.enabled
		m.reflow()
		m.message = "Images off"
		if m.media.enabled {
			m.message = "Images on · v to expand"
		}
	case "v":
		m.showPicture(it.album())
	case "e":
		return m.openReferences(it)
	case "q":
		m.stop()
		return tea.Quit
	case "esc", "backspace", "left", "h", "[":
		return m.previous()
	case "down", "j", "G", "end", "pgdown", "ctrl+d", "space", " ":
		return m.moveDown(key)
	case "up", "k":
		m.step(-1)
	case "g", "home":
		m.selectIndex(0)
	case "pgup", "ctrl+u":
		m.scrollBy(1 - m.rows())
	case "]":
		if cur.next != (httpx.Page{}) && cur.next != cur.page {
			r := cur.route
			r.page = cur.next
			return m.navigate(r)
		}
		m.message = "No older page."
	case "enter", "l", "right":
		if it.profile != nil {
			m.push(route{screen: identifiers})
			cur.items = []item{{title: "npub", body: nostrx.EncodeNPub(it.author)}, {title: "Hex public key", body: it.author}}
			cur.ready = true
			m.reflow()
			return nil
		}
		if it.event.IsRepost() && len(it.refs) > 0 {
			return m.openReferences(it)
		}
		if m.media.enabled && len(it.album()) > 0 && it.target.screen == "" {
			m.showPicture(it.album())
			return nil
		}
		if cur.screen == links && len(it.urls) == 1 {
			id, ctx, link := m.request, m.ctx, it.urls[0]
			return func() tea.Msg { return opened{id, openLink(ctx, link)} }
		}
		if cur.screen == conversation && cur.tree && it.note {
			return m.openBranch(it)
		}
		if it.target.screen != "" {
			return m.navigate(it.target)
		}
	case "o":
		if cur.screen == links {
			if len(it.urls) > 0 {
				id, ctx, link := m.request, m.ctx, it.urls[0]
				return func() tea.Msg { return opened{id, openLink(ctx, link)} }
			}
			return nil
		}
		if len(it.urls) == 0 {
			m.message = "No web links or media on this item."
			break
		}
		m.push(route{screen: links})
		for i, raw := range it.urls {
			u, _ := url.Parse(raw)
			entry := item{title: fmt.Sprintf("%d · %s", i+1, u.Hostname()), body: raw, urls: []string{raw}}
			for _, image := range it.album() {
				if image == raw {
					entry.pictures = []string{raw}
					break
				}
			}
			cur.items = append(cur.items, entry)
		}
		cur.ready = true
		m.reflow()
	case "?":
		if cur.screen == help {
			return m.previous()
		}
		m.push(route{screen: help})
		cur.items = keyHelp
		cur.ready = true
		m.reflow()
	case "/":
		m.input.Reset()
		m.input.SetWidth(max(1, m.columns()-5))
		m.input.EchoMode = textinput.EchoNormal
		m.input.Placeholder = "Notes, #tag, @name or Nostr ID"
		if cur.connections() {
			m.input.Placeholder = "Filter by name, npub or NIP-05"
			m.input.SetValue(cur.filter)
		}
		m.searching = true
		return m.input.Focus()
	case "ctrl+r":
		if cur.connections() {
			return m.loadPage(true)
		}
		if cur.screen != links && cur.screen != help && cur.screen != identifiers && cur.screen != references && !(cur.screen == relays && cur.key != "") {
			return m.reload()
		}
	case "f":
		return m.navigate(route{screen: feed})
	case "t":
		return m.navigate(route{screen: trending})
	case "p":
		return m.navigate(route{screen: profile, key: m.viewer.Pubkey})
	case "a":
		if it.author != "" {
			return m.navigate(route{screen: profile, key: it.author})
		}
	case "z", "u", "O":
		if cur.screen == conversation {
			m.threadKey(key)
		}
	case "tab":
		if cur.screen == conversation {
			m.threadKey(key)
			return nil
		}
		if cur.screen == profile {
			return m.profileTab((slices.Index(profileSections, cur.section) + 1) % len(profileSections))
		}
	case "n":
		return m.navigate(route{screen: notifications})
	case "r":
		return m.navigate(route{screen: reads})
	case "b":
		return m.navigate(route{screen: bookmarks})
	case "R":
		return m.navigate(route{screen: relays})
	}
	return nil
}

var keyHelp = []item{
	{title: "Threads", body: "Tab  Thread / tree     Enter  Focus note     h  Back\nz  Fold or expand branch     u  Earlier messages     O  Other replies to OP"},
	{title: "Thread author", body: "m  People you follow who follow this author\n4  Following     5  Known followers     a  Profile\nF  Follow or unfollow     Enter  Confirm     Esc  Cancel"},
	{title: "Account", body: "s  Unlock or manage signing · l locks in the account screen\nCtrl+k  Save or restore signing · s then Ctrl+x forget saved key"},
	{title: "Write", body: "c  New note     y  Reply     x  Like a note or reply publicly\nCtrl+u  Attach     Ctrl+x  Remove last     Ctrl+s  Publish"},
	{title: "Reply preview", body: "Ctrl+o  Expand or collapse the original note\nPgUp/PgDn  Scroll the expanded note while typing"},
	{title: "Images", body: "i  Toggle inline images     v  Full screen     ←/→  Browse images     g  Grid\nEnter  View an image from the link list in image mode"},
	{title: "Profiles", body: "1 Posts   2 Replies   3 Media   4 Following   5 Followers (known)   6 Relays\nF Follow or unfollow the profile owner\n/ Filter accounts    [ ] Pages    Enter Open profile    h Back"},
	{title: "Browse", body: "f  Feed     t  Trending     p  My profile\nn  Notifications     r  Reads     b  Bookmarks     R  Relays"},
	{title: "Navigate", body: "j/k  Move     g/G  First/last     PgUp/PgDn  Scroll\nFeed and Trending load more as you scroll.\nEnter or l  Open     h or Esc  Back     ]  Older page"},
	{title: "Wide screens", body: "\\  Toggle sidebars     1–5  Open an active thread on Feed or Trending"},
	{title: "Explore", body: "a  Author     Tab  Cycle profile sections\ne  Open quoted, reposted or linked notes\no  Choose a link or media file, then Enter to open it"},
	{title: "Search local data", body: "/  Search notes     /#tag  Hashtag     /@name  People\nPaste an npub, nprofile, note or nevent in the search box to open it."},
	{title: "Session", body: "Ctrl+r  Reload     ?  Close help     q  Quit"},
}
