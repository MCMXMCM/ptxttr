package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

// Exercise the real store, projections and thread assembly with no network,
// HTTP listener, templates or browser fixtures.
func TestReadFromCore(t *testing.T) {
	ctx := t.Context()
	cfg := config.Config{DBPath: filepath.Join(t.TempDir(), "events.sqlite"), RequestTimeout: time.Millisecond, DiskPressurePercent: 100}
	core, err := apprun.StartCore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	v := httpx.Viewer{Pubkey: testKey, WoT: httpx.WebOfTrust{Depth: 1}}
	author, muted := strings.Repeat("b", 64), strings.Repeat("c", 64)
	root, reply, long := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	now := time.Now().Unix()
	events := []nostrx.Event{
		{ID: strings.Repeat("4", 64), PubKey: testKey, Kind: nostrx.KindFollowList, Tags: [][]string{{"p", author}, {"p", muted}}},
		{ID: strings.Repeat("5", 64), PubKey: testKey, Kind: nostrx.KindMuteList, Tags: [][]string{{"p", muted}}},
		{ID: strings.Repeat("6", 64), PubKey: author, Kind: nostrx.KindProfileMetadata, Content: "{\"name\":\"Ada\",\"about\":\"Reader\"}"},
		{ID: root, PubKey: author, Kind: nostrx.KindTextNote, Content: "Telescope #sky", Tags: [][]string{{"t", "sky"}}},
		{ID: reply, PubKey: author, Kind: nostrx.KindTextNote, Content: "Visible reply", Tags: [][]string{{"e", root, "", "root"}, {"p", testKey}}},
		{ID: strings.Repeat("7", 64), PubKey: muted, Kind: nostrx.KindTextNote, Content: "Hidden reply", Tags: [][]string{{"e", root, "", "root"}}},
		{ID: long, PubKey: author, Kind: nostrx.KindLongForm, Content: "## Chapter", Tags: [][]string{{"d", "stars"}, {"title", "Stargazing"}}},
		{ID: strings.Repeat("8", 64), PubKey: testKey, Kind: nostrx.KindBookmarkList, Tags: [][]string{{"e", root}}},
		{ID: strings.Repeat("9", 64), PubKey: testKey, Kind: nostrx.KindRelayListMetadata, Tags: [][]string{{"r", "wss://relay.example", "read"}}},
	}
	for i := range events {
		events[i].CreatedAt = now - int64(len(events)-i)
		events[i].Sig = "sig"
	}
	if _, err := core.Store.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Store.BuildThreadGraphCache(ctx, root, 500); err != nil {
		t.Fatal(err)
	}
	if err := core.Store.WriteTrendingCache(ctx, "24h", "", []store.TrendingItem{{NoteID: root, ReplyCount: 1}}, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		r    route
		want string
	}{
		{route{screen: feed}, "Telescope"},
		{route{screen: conversation, key: root}, "Visible reply"},
		{route{screen: conversation, key: reply}, "Telescope"},
		{route{screen: profile, key: author}, "Reader"},
		{route{screen: profile, key: author, section: "replies"}, "Visible reply"},
		{route{screen: search, key: "Telescope"}, "Telescope"},
		{route{screen: tag, key: "sky"}, "Telescope"},
		{route{screen: people, key: "Ada"}, "Ada"},
		{route{screen: trending}, "Telescope"},
		{route{screen: notifications}, "Visible reply"},
		{route{screen: bookmarks}, "Telescope"},
		{route{screen: reads}, "Stargazing"},
		{route{screen: article, key: long}, "Chapter"},
		{route{screen: relays}, "relay.example"},
	} {
		t.Run(string(tc.r.screen), func(t *testing.T) {
			d, err := read(ctx, core.App, v, tc.r)
			if err != nil {
				t.Fatal(err)
			}
			var text strings.Builder
			for _, it := range d.items {
				text.WriteString(it.title + " " + it.body + "\n")
				if it.author == muted {
					t.Error("muted note leaked into timeline")
				}
			}
			if !strings.Contains(text.String(), tc.want) {
				t.Errorf("wanted %q in %q", tc.want, text.String())
			}
			if tc.r.key == reply && (d.focus != 1 || !strings.Contains(d.items[d.focus].body, "Visible reply")) {
				t.Error("did not focus the selected reply")
			}
		})
	}
	if _, err := read(ctx, core.App, v, route{screen: conversation, key: strings.Repeat("d", 64)}); err == nil {
		t.Error("missing note did not report an error")
	}
}
