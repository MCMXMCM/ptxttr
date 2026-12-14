package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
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
	route
	document
	index, scroll int
	ready         bool
}

type model struct {
	ctx                context.Context
	prefs              preferences
	viewer             httpx.Viewer
	load               loader
	prefetch           func(httpx.Viewer, string)
	focusGeneration    int
	cancel             context.CancelFunc
	request            int
	loading, searching bool
	input              textinput.Model
	current            location
	back               []location
	message            string
	width, height      int
	lines              []string
	starts             []int
	lastRead           time.Time
}

func newModel(ctx context.Context, p preferences, relays []string, load loader) *model {
	input := textinput.New()
	input.CharLimit = 256
	input.Prompt = "> "
	input.SetWidth(64)
	input.Placeholder = "npub1…"
	if p.Theme == "light" {
		input.SetStyles(textinput.DefaultLightStyles())
	}
	pub, _ := publicKey(p.NPub)
	return &model{ctx: ctx, prefs: p, viewer: httpx.Viewer{Pubkey: pub, Relays: relays, WoT: httpx.WebOfTrust{Depth: 1}},
		current: location{route: route{screen: feed}}, load: load, input: input, width: 80, height: 24}
}

func clockTick() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg { return tick(t) })
}

func (m *model) Init() tea.Cmd {
	if m.viewer.Pubkey == "" {
		return m.input.Focus()
	}
	return tea.Batch(m.reload(), clockTick())
}

// A command captures only its own immutable inputs. A late reply cannot
// overwrite a new route, even when an underlying relay ignores cancellation.
func (m *model) stop() {
	m.request++
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.loading = false
}

func (m *model) reload() tea.Cmd {
	m.stop()
	m.loading = true
	ctx, cancel := context.WithTimeout(m.ctx, 25*time.Second)
	m.cancel = cancel
	id, load, v, r := m.request, m.load, m.viewer, m.current.route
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
	m.push(r)
	// The timeline item already has the unabridged note. Paint it in this
	// update, even if SQLite is busy. The full view will set its own focus.
	if r.screen == conversation && preview.note && preview.target == r {
		preview.target = route{}
		preview.depth = 0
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
	m.current = location{route: r}
	m.lines, m.starts = nil, nil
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
	if !m.current.ready {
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
	if result.err != nil {
		m.message = result.err.Error()
		return
	}
	cur := &m.current
	index := result.doc.focus
	offset := 0
	if cur.ready && len(cur.items) > 0 {
		prev := m.selected()
		// Follow new head items only when already at the top of the feed.
		if cur.screen != feed || cur.index > 0 || cur.scroll > 0 {
			for i, it := range result.doc.items {
				if it.target == prev.target && it.author == prev.author {
					index = i
					offset = cur.scroll - m.starts[cur.index]
					break
				}
			}
		}
	}
	cur.document, cur.ready, cur.index = result.doc, true, index
	m.message = ""
	m.reflow()
	if len(m.starts) > 0 {
		cur.scroll = m.starts[index] + offset
		m.ensureVisible()
	}
}

func queryRoute(text string) (route, error) {
	text = singleLine(text)
	if text == "" {
		return route{}, errors.New("Enter a search term.")
	}
	if strings.HasPrefix(strings.ToLower(text), "nsec1") || strings.HasPrefix(strings.ToLower(text), "nostr:nsec1") {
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
	if m.viewer.Pubkey == "" {
		pub, err := publicKey(m.input.Value())
		m.input.Reset()
		if err != nil {
			m.message = err.Error()
			return nil
		}
		m.viewer.Pubkey = pub
		m.input.Blur()
		m.message = ""
		return tea.Batch(m.reload(), clockTick())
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
	if m.current.screen != feed || m.searching {
		return ""
	}
	if target := m.selected().target; target.screen == conversation {
		return target.key
	}
	return ""
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	before := m.focusedNote()
	model, cmd := m.update(msg)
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
	case focusSettled:
		if m.prefetch != nil && ev.generation == m.focusGeneration && ev.id == m.focusedNote() {
			m.prefetch(m.viewer, ev.id)
		}
		return m, nil
	case checkReplies:
		if int(ev) == m.request && !m.loading && !m.searching && m.current.refreshing {
			return m, m.reload()
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, ev.Width), max(1, ev.Height)
		m.input.SetWidth(max(1, m.columns()-5))
		m.reflow()
		return m, nil
	case loaded:
		initial := !m.current.ready
		m.accept(ev)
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
		var refresh tea.Cmd
		cur := m.current
		if cur.ready && !m.loading && !m.searching && cur.page == (httpx.Page{}) {
			switch cur.screen {
			case feed, conversation, trending:
				if len(cur.items) == 0 || (cur.screen == conversation && cur.hint != "") || time.Since(m.lastRead) >= 30*time.Second {
					refresh = m.reload()
				}
			}
		}
		return m, tea.Batch(clockTick(), refresh)
	case tea.KeyPressMsg:
		if ev.String() == "ctrl+c" {
			m.stop()
			return m, tea.Quit
		}
		if m.viewer.Pubkey != "" && !m.searching {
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
	if m.viewer.Pubkey == "" || m.searching {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	switch ev := msg.(type) {
	case tea.MouseWheelMsg:
		switch ev.Button {
		case tea.MouseWheelDown:
			m.step(1)
		case tea.MouseWheelUp:
			m.step(-1)
		}
	case tea.MouseClickMsg:
		if ev.Button == tea.MouseLeft && ev.Y >= 3 && ev.Y < 3+m.rows() {
			row := ev.Y - 3 + m.current.scroll
			if row < len(m.lines) {
				i := m.atLine(row)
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
	m.message = ""
	cur := &m.current
	it := m.selected()
	switch key {
	case "q":
		m.stop()
		return tea.Quit
	case "esc", "backspace", "left", "h", "[":
		return m.previous()
	case "down", "j":
		m.step(1)
	case "up", "k":
		m.step(-1)
	case "g", "home":
		m.selectIndex(0)
	case "G", "end":
		m.selectIndex(len(cur.items) - 1)
		cur.scroll = m.maxScroll()
	case "pgdown", "ctrl+d", "space", " ":
		m.scrollBy(m.rows() - 1)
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
		if cur.screen == links && len(it.urls) == 1 {
			id, ctx, link := m.request, m.ctx, it.urls[0]
			return func() tea.Msg { return opened{id, openLink(ctx, link)} }
		}
		if it.target.screen != "" {
			return m.navigate(it.target)
		}
	case "o":
		if cur.screen == links {
			return nil
		}
		if len(it.urls) == 0 {
			m.message = "No web links or media on this item."
			break
		}
		m.push(route{screen: links})
		for i, raw := range it.urls {
			u, _ := url.Parse(raw)
			cur.items = append(cur.items, item{title: fmt.Sprintf("%d · %s", i+1, u.Hostname()), body: raw, urls: []string{raw}})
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
		m.input.Placeholder = "Notes, #tag, @name or Nostr ID"
		m.searching = true
		return m.input.Focus()
	case "ctrl+r":
		if cur.screen != links && cur.screen != help {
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
	case "tab":
		if cur.screen == profile {
			r := route{screen: profile, key: cur.key}
			switch cur.section {
			case "":
				r.section = "replies"
			case "replies":
				r.section = "media"
			}
			return m.navigate(r)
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
	{title: "Browse", body: "f  Feed     t  Trending     p  My profile\nn  Notifications     r  Reads     b  Bookmarks     R  Relays"},
	{title: "Navigate", body: "j/k  Move     g/G  First/last     PgUp/PgDn  Scroll\nEnter or l  Open     h or Esc  Back     ]  Older page"},
	{title: "Explore", body: "a  Author     Tab  Profile posts, replies and media\no  Choose a link or media file, then Enter to open it"},
	{title: "Search local data", body: "/  Search notes     /#tag  Hashtag     /@name  People\nPaste an npub, nprofile, note or nevent in the search box to open it."},
	{title: "Session", body: "Ctrl+r  Reload     ?  Close help     q  Quit"},
}
