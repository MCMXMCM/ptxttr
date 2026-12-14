package main

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	lru "github.com/hashicorp/golang-lru/v2"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

const (
	connectionPageSize = 100
	panelNames         = 3
)

type connectionKey struct{ viewer, author string }

type connectionRequest struct {
	key    connectionKey
	cancel context.CancelFunc
}

type connectionResult struct {
	request *connectionRequest
	data    httpx.AuthorConnections
	failed  bool
}

type cachedConnections struct {
	httpx.AuthorConnections
	until  time.Time
	failed bool
}

type panelGraph struct {
	lookup  func(context.Context, string, string, int, int) (httpx.AuthorConnections, error)
	cache   *lru.Cache[connectionKey, cachedConnections]
	pending *connectionRequest
}

func (g *panelGraph) cancel() {
	if g.pending != nil {
		g.pending.cancel()
		g.pending = nil
	}
}

// Run off the UI loop, and skip authors passed over while holding j/k.
func (m *model) scheduleConnections() tea.Cmd {
	g := &m.graph
	if g.lookup == nil {
		return nil
	}
	key := connectionKey{m.viewer.Pubkey, m.panelAuthor().author}
	if m.current.screen == profile && m.draft == nil && !m.account && m.media.full == nil && !m.searching {
		key.author = m.followTarget().author
		if key.author == key.viewer {
			key.author = ""
		}
	}
	if g.pending != nil && g.pending.key == key {
		return nil
	}
	g.cancel()
	if key.author == "" {
		return nil
	}
	if g.cache == nil {
		g.cache, _ = lru.New[connectionKey, cachedConnections](256)
	}
	if cached, ok := g.cache.Get(key); ok && time.Now().Before(cached.until) {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	req := &connectionRequest{key, cancel}
	g.pending = req
	lookup := g.lookup
	return func() tea.Msg {
		defer cancel()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
		read, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		data, err := lookup(read, key.viewer, key.author, panelNames, 0)
		return connectionResult{req, data, err != nil}
	}
}

func (g *panelGraph) accept(result connectionResult) {
	if g.pending != result.request {
		return
	}
	g.pending = nil
	key := result.request.key
	entry := cachedConnections{AuthorConnections: result.data, until: time.Now().Add(2 * time.Minute)}
	if result.failed {
		// Retain previous values on transient lock contention. Never present a
		// failed lookup as zero followers or immediately retry on each frame.
		previous, ok := g.cache.Peek(key)
		entry = previous
		entry.failed = !ok || previous.failed
		entry.until = time.Now().Add(5 * time.Second)
	}
	g.cache.Add(key, entry)
}

func (m *model) cachedConnections(author string) (cachedConnections, bool) {
	if m.graph.cache == nil {
		return cachedConnections{}, false
	}
	return m.graph.cache.Peek(connectionKey{m.viewer.Pubkey, author})
}

func connectionName(p nostrx.Profile) string {
	if p.Display == "" && p.Name == "" && p.NIP05 != "" {
		return singleLine(strings.TrimPrefix(p.NIP05, "_@"))
	}
	return profileLabel(p, p.PubKey)
}

func (m *model) followedByRow() int {
	return m.bodyTop() + m.authorPortrait().height + 2
}

func (m *model) firstNameRow() int {
	if m.height < 21 {
		return m.followedByRow() + 1
	}
	return m.followedByRow() + 2
}

func (m *model) visibleNames(data cachedConnections) []nostrx.Profile {
	return data.FollowedBy[:min(len(data.FollowedBy), m.panelNameLimit())]
}

func (m *model) panelNameLimit() int {
	return min(panelNames, max(1, m.height-23))
}

func (m *model) renderConnections(rows []string, it item, p palette) int {
	const width = rightRail - rightInset
	data, ok := m.cachedConnections(it.author)
	number := func(n int) string {
		if !ok {
			return "…"
		}
		if data.failed {
			return "—"
		}
		return strconv.Itoa(n)
	}
	link := func(key, label, value string) string {
		if m.draft == nil {
			label = p.author.Render(key) + " " + p.title.Render(label)
		}
		return padRight(label, width-ansi.StringWidth(value)) + p.muted.Render(value)
	}
	rows[len(rows)-4] = link("4", "Following", number(data.Following))
	rows[len(rows)-3] = link("5", "Followers", number(data.Followers)+" known")
	y := m.followedByRow()
	m.renderRelationship(rows, it.author, data, p)
	caption := number(data.Total) + " people you follow"
	switch {
	case !ok:
		caption = "Checking local cache…"
	case data.failed:
		caption = "Cache unavailable"
	case data.Total == 0:
		caption = "No known overlap"
	case data.Total == 1:
		caption = "1 person you follow"
	}
	if m.height < 21 {
		rows[y] = link("m", "Followed by", number(data.Total))
	} else {
		rows[y] = link("m", "Followed by", "")
		rows[y+1] = p.muted.Render(caption)
	}
	y = m.firstNameRow()
	for i, person := range m.visibleNames(data) {
		rows[y+i] = p.author.Render(ansi.Truncate(connectionName(person), width, "…"))
	}
	// Reserve the same space while the cache is loading to avoid moving the bio.
	return y + m.panelNameLimit()
}

func (m *model) authorPanelClick(row int) tea.Cmd {
	it := m.panelAuthor()
	switch row {
	case m.height - 4:
		return m.key("4")
	case m.height - 3:
		return m.key("5")
	case m.height - 1:
		return m.key("F")
	}
	if row >= m.followedByRow() && row < m.firstNameRow() {
		return m.key("m")
	}
	data, _ := m.cachedConnections(it.author)
	if i, names := row-m.firstNameRow(), m.visibleNames(data); i >= 0 && i < len(names) {
		return m.navigate(route{screen: profile, key: names[i].PubKey})
	}
	return m.key("a")
}
