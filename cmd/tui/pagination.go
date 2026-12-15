package main

import (
	"maps"

	tea "charm.land/bubbletea/v2"

	"ptxt-nstr/internal/httpx"
)

func (cur *location) refreshable() bool {
	// A head refresh returns just the first page. Don't throw away the
	// reader's place in older notes, including when resuming from idle.
	return cur.page == (httpx.Page{}) && (len(cur.pageStarts) == 0 || cur.index == 0 && cur.scroll == 0)
}

func (m *model) moveDown(key string) tea.Cmd {
	cur := &m.current
	atEnd := cur.index == len(cur.items)-1 && cur.scroll == m.maxScroll()
	switch key {
	case "G", "end":
		m.selectIndex(len(cur.items) - 1)
		cur.scroll = m.maxScroll()
		atEnd = false
	case "down", "j":
		m.step(1)
	default:
		m.scrollBy(m.rows() - 1)
	}
	if (cur.screen != feed && cur.screen != trending) || !cur.ready || len(cur.items) == 0 ||
		cur.next == (httpx.Page{}) || cur.next == cur.page || len(cur.items)-cur.index > 5 {
		return nil
	}
	// Run just one request as the last few cards come into view. If the
	// reader already tried to move past the last card, honor that step once.
	if m.appending {
		m.advance = m.advance || atEnd
		return nil
	}
	r := cur.route
	r.page = cur.next
	cmd := m.requestPage(r)
	m.appending, m.advance = true, atEnd
	return cmd
}

func (m *model) appendPage(result loaded) {
	if result.err != nil {
		m.message = "Could not load more notes. Scroll down to retry."
		return
	}
	cur, page := &m.current, result.doc
	start := len(cur.items)
	// Rankings can change between requests. Keep the first copy and its
	// position, even when an event is repeated within the new page.
	seen := make(map[string]bool, start)
	for _, it := range cur.items {
		seen[it.event.ID] = true
	}
	for _, it := range page.items {
		if id := it.event.ID; id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		cur.items = append(cur.items, it)
	}
	if page.next == cur.next || len(cur.items) == start {
		page.next = httpx.Page{}
	}
	cur.next = page.next
	if len(cur.items) == start {
		return
	}
	cur.pageStarts = append(cur.pageStarts, start)
	if len(page.activityIDs) != 0 {
		cur.activityIDs = nil
		cur.activityTargets(cur.route)
		if cur.activity == nil {
			cur.activity = make(map[string]activity)
		}
		maps.Copy(cur.activity, page.activity)
	}
	advance := m.advance && cur.index == start-1 && cur.scroll == m.maxScroll()
	// Restore the separator stripped from the last card by layoutItems.
	m.lines = append(m.lines, colors(m.prefs.Theme).rail.Render(m.replyRail(start-1)))
	m.layoutItems(start)
	if advance {
		m.step(1)
	}
}
