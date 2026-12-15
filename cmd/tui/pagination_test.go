package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

func TestScrollingTimelinesFromCore(t *testing.T) {
	ctx := t.Context()
	core, err := apprun.StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "scroll.sqlite"), RequestTimeout: time.Millisecond, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close() })
	now := time.Now().Unix()
	author := strings.Repeat("b", 64)
	events := []nostrx.Event{{ID: strings.Repeat("c", 64), PubKey: testKey, Kind: nostrx.KindFollowList, Tags: [][]string{{"p", author}}, CreatedAt: now, Sig: "sig"}}
	var ranked []store.TrendingItem
	for i := 1; i <= 67; i++ {
		id := fmt.Sprintf("%064x", i)
		// Every timestamp ties. Trending runs in the opposite order to Feed.
		events = append(events, nostrx.Event{ID: id, CreatedAt: now - 1, Kind: 1, PubKey: author, Content: fmt.Sprintf("Post %d", i), Sig: "sig"})
		ranked = append(ranked, store.TrendingItem{NoteID: id, NoteCreatedAt: now - 1, ReplyCount: 68 - i, Score: 68 - i, HotScore: float64(68 - i)})
	}
	if _, err := core.Store.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	if err := core.Store.WriteTrendingCache(ctx, "24h", "", ranked, now); err != nil {
		t.Fatal(err)
	}

	for _, screen := range []screen{feed, trending} {
		t.Run(string(screen), func(t *testing.T) {
			m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, func(ctx context.Context, v httpx.Viewer, r route) (document, error) {
				return read(ctx, core.App, v, r)
			})
			defer m.stop()
			m.current.screen = screen
			m.Update(m.reload()())
			if len(m.current.items) != 30 {
				t.Fatalf("initial page length = %d", len(m.current.items))
			}
			for _, size := range []int{60, 67} {
				load := m.key("G")
				if load == nil || !m.appending {
					t.Fatalf("no next page at %d", len(m.current.items))
				}
				index, scroll := m.current.index, m.current.scroll
				m.Update(load())
				if len(m.current.items) != size || m.current.index != index || m.current.scroll != scroll || len(m.back) != 0 {
					t.Fatalf("append changed position or wrong length: %d/%d, scroll %d", m.current.index, len(m.current.items), m.current.scroll)
				}
			}
			for idx, it := range m.current.items {
				want := 67 - idx
				if screen == trending {
					want = idx + 1
				}
				if it.body != fmt.Sprintf("Post %d", want) {
					t.Fatalf("index %d: got %q, want post %d", idx, it.body, want)
				}
			}
			lines, starts := slices.Clone(m.lines), slices.Clone(m.starts)
			m.reflow()
			if !slices.Equal(lines, m.lines) || !slices.Equal(starts, m.starts) {
				t.Fatal("appended cards differ from a full layout")
			}
			m.lastRead = time.Now().Add(-time.Minute)
			m.Update(tick(time.Now()))
			if m.loading {
				t.Fatal("automatic refresh would discard older pages")
			}
			m.key("enter")
			m.key("h")
			if m.current.index != 59 || len(m.current.items) != 67 {
				t.Fatal("back lost the selected note or its neighbors")
			}
		})
	}
}

func TestScrollPrefetchAndRetry(t *testing.T) {
	anchor := httpx.Page{Cursor: 42, CursorID: "anchor"}
	doc := document{next: anchor}
	for i := range 10 {
		doc.items = append(doc.items, timeline{}.note(nostrx.Event{ID: fmt.Sprintf("%064x", i), PubKey: testKey, Kind: 1, Content: "a note"}))
	}
	calls := 0
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, func(_ context.Context, _ httpx.Viewer, r route) (document, error) {
		if r.page != anchor {
			t.Fatalf("lost cursor: %+v", r.page)
		}
		calls++
		if calls == 1 {
			return document{}, errors.New("offline")
		}
		add := timeline{}.note(nostrx.Event{ID: testKey, Kind: 1, PubKey: testKey, Content: "new"})
		return document{items: []item{doc.items[9], add, add}, next: anchor}, nil
	})
	defer m.stop()
	m.accept(loaded{doc: doc})
	m.selectIndex(4)
	_, load := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if load == nil || m.current.index != 5 {
		t.Fatal("wheel did not prefetch near the end")
	}
	if m.key("pgdown") != nil || m.key("G") != nil {
		t.Fatal("started concurrent loads")
	}
	m.Update(load())
	if len(m.current.items) != 10 || m.current.next != anchor || m.loading {
		t.Fatal("failed load dropped notes or cursor")
	}
	retry := m.key("j")
	if retry == nil || m.key("down") != nil {
		t.Fatal("expected one retry")
	}
	m.Update(retry())
	if len(m.current.items) != 11 || m.selected().body != "new" || m.key("j") != nil {
		t.Fatal("did not honor one pending step, deduplicate, or stop at repeated cursor")
	}
}

func TestOlderPageDoesNotOverwriteNavigation(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, func(ctx context.Context, _ httpx.Viewer, r route) (document, error) {
		if ctx.Err() == nil {
			t.Fatal("navigation did not cancel older load")
		}
		return document{items: []item{{title: "late"}}}, nil
	})
	defer m.stop()
	m.accept(loaded{doc: document{items: []item{{title: "first"}}, next: httpx.Page{Cursor: 1}}})
	load := m.key("pgdown")
	m.key("t")
	m.Update(load())
	if m.current.screen != trending || len(m.current.items) != 0 || !m.loading || m.appending {
		t.Fatal("late page affected a new screen")
	}
}
