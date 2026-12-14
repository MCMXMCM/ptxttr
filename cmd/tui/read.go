package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

type screen string

const (
	feed          screen = "Feed"
	conversation  screen = "Thread"
	profile       screen = "Profile"
	notifications screen = "Notifications"
	search        screen = "Search"
	people        screen = "People"
	tag           screen = "Hashtag"
	trending      screen = "Trending"
	reads         screen = "Reads"
	article       screen = "Article"
	bookmarks     screen = "Bookmarks"
	relays        screen = "Relays"
	links         screen = "Links"
	help          screen = "Keys"
)

type route struct {
	screen  screen
	key     string
	page    httpx.Page
	section string
}

type item struct {
	title, body, meta string
	author            string
	target            route
	urls              []string
	depth             int
	note              bool
}

type document struct {
	items      []item
	focus      int
	next       httpx.Page
	hint       string
	refreshing bool
}

func (d *document) pagination(cursor int64, id string, more bool) {
	if more {
		d.next = httpx.Page{Cursor: cursor, CursorID: id}
	}
}

type timeline struct {
	profiles           map[string]nostrx.Profile
	refs               map[string]nostrx.Event
	replies, reactions map[string]int
}

func (t timeline) note(e nostrx.Event) item {
	label := ""
	if e.Kind == nostrx.KindRepost {
		id := nostrx.CanonicalHex64(e.FirstTagValue("e"))
		label = "reposted by " + httpx.ASCIIAuthor(36, t.profiles, e.PubKey)
		if original, ok := t.refs[id]; ok {
			e = original
		} else if original, ok := nostrx.ParseEmbeddedRepost(e.Content, id); ok {
			e = original
		} else if id != "" {
			return item{title: label, body: "Open original note", target: route{screen: conversation, key: id}, author: e.PubKey, note: true}
		}
	}
	target := route{screen: conversation, key: e.ID}
	if e.Kind == nostrx.KindLongForm {
		target.screen = article
	}
	title := httpx.ASCIIAuthor(65, t.profiles, e.PubKey)
	if label != "" {
		title += " · " + label
	}
	body, _ := httpx.RewriteASCIIMentions(e.Content, t.profiles)
	if body == "" {
		body = e.FirstTagValue("title")
	}
	if body == "" {
		body = "(empty note)"
	}
	meta := timestamp(e.CreatedAt)
	if n := t.replies[e.ID]; n > 0 {
		meta += " · " + countLabel(n, "reply", "replies")
	}
	if n := t.reactions[e.ID]; n > 0 {
		meta += " · " + countLabel(n, "reaction", "reactions")
	}
	return item{title: title, body: body, meta: meta, author: e.PubKey, target: target, urls: eventLinks(e), note: true}
}

func (t timeline) list(events []nostrx.Event) []item {
	items := make([]item, 0, len(events))
	for _, e := range events {
		items = append(items, t.note(e))
	}
	return items
}

func countLabel(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func timestamp(unix int64) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(unix, 0).Local().Format("02 Jan 06 15:04")
}

func read(ctx context.Context, app *httpx.Server, v httpx.Viewer, r route) (document, error) {
	var d document
	switch r.screen {
	case feed:
		data := app.RecentFeed(ctx, v, r.page)
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}.list(data.Feed)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
		if r.page == (httpx.Page{}) {
			d.hint = "No notes yet. Checking relays for follows and posts… Press R to inspect relays."
		} else {
			d.hint = "No older posts in the cache. Press Ctrl+r to check again or h to go back."
		}
	case trending:
		data := app.Trending(ctx, v.Timeline(r.page))
		t := timeline{profiles: data.Profiles, reactions: data.ReactionTotals}
		for _, n := range data.Trending {
			it := t.note(n.Event)
			it.meta += " · " + countLabel(n.ReplyCount, "reply", "replies")
			d.items = append(d.items, it)
		}
		d.hint = "No trending notes in the last 24 hours."
	case conversation:
		result := app.Thread(ctx, v, r.key, r.page)
		if result.Status == httpx.ThreadRenderNotFound {
			return d, errors.New("Note unavailable in the cache or on the selected relays.")
		}
		d = threadDocument(result.Data)
		d.refreshing = result.Refreshing
		if result.Refreshing {
			d.hint = "Checking for replies…"
		} else if result.Status == httpx.ThreadRenderPartial {
			d.hint = "Some thread context is still loading."
		}
	case profile:
		data := app.Profile(ctx, v, r.key, httpx.ProfileQuery{Page: r.page, Section: r.section, FetchMissing: true})
		p := data.Profile
		bio := strings.TrimSpace(strings.Join([]string{nostrx.EncodeNPub(r.key), p.About, p.Website}, "\n"))
		d.items = []item{{
			title: nostrx.DisplayName(p), body: bio, author: r.key, urls: findLinks(bio),
			meta: fmt.Sprintf("%d following · %s", data.FollowingList.CachedTotal, countLabel(data.FollowersList.CachedTotal, "follower", "followers")),
		}}
		t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}
		d.items = append(d.items, t.list(data.Feed)...)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case notifications:
		data := app.Notifications(ctx, v, r.page, r.page == (httpx.Page{}))
		t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}
		for _, entry := range data.Entries {
			if entry.Type == "event" {
				it := t.note(entry.Event)
				it.title = entry.Category + " · " + it.title
				d.items = append(d.items, it)
			} else {
				d.items = append(d.items, item{
					title: fmt.Sprintf("%d reacted to your note", entry.Rollup.ReactorCount),
					body:  "Open discussion", meta: timestamp(entry.CreatedAt),
					target: route{screen: conversation, key: entry.Rollup.NoteID},
				})
			}
		}
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case search, people:
		mode := "notes"
		if r.screen == people {
			mode = "users"
		}
		data := app.Search(ctx, v, httpx.SearchQuery{Page: r.page, Text: r.key, Scope: "all", Mode: mode})
		for _, hit := range data.ProfileResults {
			d.items = append(d.items, item{title: nostrx.DisplayName(hit.Profile), body: hit.Profile.About,
				meta: hit.Profile.NIP05, author: hit.PubKey, target: route{screen: profile, key: hit.PubKey}})
		}
		if r.screen == search {
			d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}.list(data.Feed)
			d.pagination(data.Cursor, data.CursorID, data.HasMore)
		}
		d.hint = "No matches in the local cache."
	case tag:
		data := app.Tag(ctx, httpx.TagRequest{Pubkey: v.Pubkey, WoT: v.WoT, Relays: v.Relays, Tag: r.key,
			Cursor: r.page.Cursor, CursorID: r.page.CursorID, Scope: "all"})
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}.list(data.Feed)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case bookmarks:
		data := app.Bookmarks(ctx, v)
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}.list(data.Items)
		d.hint = "No public bookmarks found. Private bookmarks require decryption."
	case reads:
		data := app.Reads(ctx, v.Timeline(r.page))
		for _, result := range data.Items {
			e := result.Event
			d.items = append(d.items, item{title: result.Title, body: result.Summary,
				meta:   httpx.ASCIIAuthor(48, data.Profiles, e.PubKey) + " · " + timestamp(result.PublishedAt),
				author: e.PubKey, target: route{screen: article, key: e.ID}, urls: eventLinks(e)})
		}
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case article:
		data, ok := app.Read(ctx, v, r.key)
		if !ok {
			return d, errors.New("Article unavailable in the cache or on the selected relays.")
		}
		e := data.Read.Event
		d.items = []item{{title: data.Read.Title, body: e.Content, urls: eventLinks(e), author: e.PubKey,
			meta:   httpx.ASCIIAuthor(48, data.Profiles, e.PubKey) + " · " + timestamp(data.Read.PublishedAt),
			target: route{screen: conversation, key: r.key}}}
	case relays:
		d.items = relayItems(app.Relays(ctx, v, nil))
	}
	return d, ctx.Err()
}

func relayItems(data httpx.RelayInsight) []item {
	var items []item
	index := make(map[string]int)
	add := func(address, label, status string) {
		i, ok := index[address]
		if !ok {
			i = len(items)
			index[address] = i
			items = append(items, item{title: address})
		}
		row := &items[i]
		if row.body != "" {
			row.body += " · "
		}
		row.body += label
		if status != "" {
			row.meta = status
		}
	}
	for _, url := range data.EffectiveDefaultRelays {
		add(url, "default", "")
	}
	for _, group := range []struct {
		label   string
		entries []httpx.RelayInsightEntry
	}{
		{"published", data.PublishedRelays}, {"discovered", data.DiscoveredRelays}, {"recommended", data.RecommendedRelays},
	} {
		for _, e := range group.entries {
			add(e.URL, group.label+" ("+e.Usage+")", e.Status)
		}
	}
	return items
}

func threadDocument(data httpx.ThreadPageData) document {
	t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals}
	var d document
	seen := make(map[string]bool)
	add := func(e nostrx.Event, depth int) {
		if seen[e.ID] {
			return
		}
		seen[e.ID] = true
		it := t.note(e)
		it.depth = depth
		if e.ID == data.SelectedID {
			d.focus = len(d.items)
			if it.target.screen == conversation {
				it.target = route{}
			}
		}
		d.items = append(d.items, it)
	}
	for i, e := range data.TraversalPath {
		add(e, i)
	}
	if selected := data.Thread.Selected; selected != nil {
		add(*selected, data.SelectedDepth)
	}
	var walk func([]thread.Node)
	walk = func(nodes []thread.Node) {
		for _, n := range nodes {
			add(n.Event, n.Depth)
			walk(n.Children)
		}
	}
	if data.Thread.FocusMode && data.Thread.SelectedNode != nil {
		walk(data.Thread.SelectedNode.Children)
	} else {
		walk(data.Thread.Nodes)
	}
	d.pagination(data.ReplyCursor, data.ReplyCursorID, data.HasMore)
	return d
}
