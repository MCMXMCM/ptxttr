package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

type screen string

const (
	feed          screen = "Feed"
	conversation  screen = "Thread"
	profile       screen = "Profile"
	followedBy    screen = "Followed by"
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
	identifiers   screen = "Identifiers"
	references    screen = "References"
)

type route struct {
	screen       screen
	key          string
	page         httpx.Page
	section      string
	listPage     int
	filter       string
	refreshGraph bool
}

type item struct {
	title, body, meta  string
	author             string
	target             route
	urls               []string
	pictures           []string
	event              nostrx.Event
	avatar             string
	replies, reactions int
	myReaction         string
	depth              int
	branch             int
	folded             bool
	rails              uint32
	role               noteRole
	note               bool
	authorProfile      *nostrx.Profile
	profile            *nostrx.Profile
	verified           bool
	refs               []item
	refLabel           string
	poll               *poll
}

type document struct {
	activityIDs          []string
	polls                map[string]*poll
	activity             map[string]activity
	profileName          string
	following, followers int
	userRelays           []string
	list                 httpx.FollowListView
	discussion           *discussion
	items                []item
	focus                int
	next                 httpx.Page
	hint                 string
	refreshing           bool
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
	viewers            map[string]string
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
	case feed, trending:
		var data httpx.FeedPageData
		if r.screen == trending {
			data = app.TrendingFeed(ctx, v, r.page)
		} else {
			data = app.RecentFeed(ctx, v, r.page)
		}
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}.list(data.Feed)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
		if r.screen == trending {
			d.hint = "No trending notes in the last 24 hours."
		} else if r.page == (httpx.Page{}) {
			d.hint = "No notes yet. Checking relays for follows and posts… Press R to inspect relays."
		} else {
			d.hint = "No older posts in the cache. Press Ctrl+r to check again or h to go back."
		}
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
	case followedBy:
		page := max(1, r.listPage)
		offset := (page - 1) * connectionPageSize
		data, err := app.CachedConnections(ctx, v.Pubkey, r.key, connectionPageSize, offset)
		if err != nil {
			return d, err
		}
		d.profileName = profileLabel(app.CachedProfile(ctx, r.key), r.key)
		d.list = httpx.FollowListView{CachedTotal: data.Total, Page: page, HasPrev: page > 1, PrevPage: page - 1,
			HasNext: offset+len(data.FollowedBy) < data.Total, NextPage: page + 1}
		d.hint = "No one you follow is known to follow this author yet."
		for _, person := range data.FollowedBy {
			d.items = append(d.items, item{title: connectionName(person), author: person.PubKey, meta: nostrx.EncodeNPub(person.PubKey), target: route{screen: profile, key: person.PubKey}})
		}
	case profile:
		if r.connections() {
			if r.refreshGraph {
				app.RefreshProfileConnections(ctx, v, r.key)
			}
			data := app.ProfileConnections(ctx, v, r.key, httpx.ProfileQuery{Section: r.section, Following: r.filter, Followers: r.filter, FollowingPage: r.listPage, FollowersPage: r.listPage})
			return connectionDocument(data, r), ctx.Err()
		}
		data := app.Profile(ctx, v, r.key, httpx.ProfileQuery{Page: r.page, Section: r.section, FetchMissing: true})
		p := data.Profile
		d.profileInfo(data, r.key)
		d.userRelays = data.UserRelays
		bio, _ := httpx.RewriteASCIIMentions(p.About, data.Profiles)
		website := strings.TrimSpace(p.Website)
		if website != "" && !strings.Contains(website, "://") {
			website = "https://" + website
		}
		d.items = []item{{
			title: d.profileName, body: bio, author: r.key, urls: findLinks(website + "\n" + p.About), avatar: avatarURL(p),
			profile: &p, verified: data.NIP05Status == nostrx.NIP05Verified,
		}}
		t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}
		d.items = append(d.items, t.list(data.Feed)...)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case notifications:
		data := app.Notifications(ctx, v, r.page, r.page == (httpx.Page{}))
		t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}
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
			d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}.list(data.Feed)
			d.pagination(data.Cursor, data.CursorID, data.HasMore)
		}
		d.hint = "No matches in the local cache."
	case tag:
		data := app.Tag(ctx, httpx.TagRequest{Pubkey: v.Pubkey, WoT: v.WoT, Relays: v.Relays, Tag: r.key,
			Cursor: r.page.Cursor, CursorID: r.page.CursorID, Scope: "all"})
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}.list(data.Feed)
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case bookmarks:
		data := app.Bookmarks(ctx, v)
		d.items = timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}.list(data.Items)
		d.hint = "No public bookmarks found. Private bookmarks require decryption."
	case reads:
		data := app.Reads(ctx, v.Timeline(r.page))
		for _, result := range data.Items {
			e := result.Event
			d.items = append(d.items, item{title: result.Title, body: result.Summary,
				meta:   httpx.ASCIIAuthor(48, data.Profiles, e.PubKey) + " · " + timestamp(result.PublishedAt),
				author: e.PubKey, target: route{screen: article, key: e.ID}, urls: eventLinks(e), pictures: pictureURLs(e), event: e})
		}
		d.pagination(data.Cursor, data.CursorID, data.HasMore)
	case article:
		data, ok := app.Read(ctx, v, r.key)
		if !ok {
			return d, errors.New("Article unavailable in the cache or on the selected relays.")
		}
		e := data.Read.Event
		d.items = []item{{title: data.Read.Title, body: e.Content, urls: eventLinks(e), pictures: pictureURLs(e), event: e, author: e.PubKey,
			meta:   httpx.ASCIIAuthor(48, data.Profiles, e.PubKey) + " · " + timestamp(data.Read.PublishedAt),
			target: route{screen: conversation, key: r.key}}}
	case relays:
		d.items = relayItems(app.Relays(ctx, v, nil))
	}
	d.activityTargets(r)
	if len(d.activityIDs) > 0 {
		d.tally(app.NoteActivity(ctx, v, d.activityIDs, false), v.Pubkey)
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
