package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/nostrx"
)

func TestReferenceCardsAndNavigation(t *testing.T) {
	original, second := strings.Repeat("b", 64), strings.Repeat("e", 64)
	writer := strings.Repeat("c", 64)
	source := nostrx.Event{Kind: 1, ID: original, PubKey: writer, Content: "Original ☀️ https://example.org/inner.png"}
	q := nostrx.Event{Kind: 1, ID: strings.Repeat("d", 64), PubKey: testKey,
		Content: "Before nostr:" + nostrx.EncodeNEvent(original, writer) + " after https://example.org/outer.png",
		Tags:    [][]string{{"q", strings.ToUpper(original)}, {"q", original}}}
	tl := timeline{profiles: map[string]nostrx.Profile{testKey: {Display: "Ana"}, writer: {Name: "Luca"}},
		refs: map[string]nostrx.Event{original: source}}
	it := tl.note(q)
	if len(it.refs) != 1 || !strings.Contains(it.body, "Before after") || len(it.urls) != 2 || it.replyTarget().event.ID != q.ID {
		t.Fatalf("quote body %q, refs %d", it.body, len(it.refs))
	}
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Images: true}, nil, nil)
	defer m.stop()
	m.height = 60
	m.accept(loaded{doc: document{items: []item{it}}})
	frame := ansi.Strip(m.View().Content)
	for _, want := range []string{"Ana", "Luca", "[e quote]", "Original"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q in %s", want, frame)
		}
	}
	if strings.Contains(frame, "nevent1") || len(m.media.slots) != 2 {
		t.Fatal("duplicate event token or missing pictures")
	}
	slot := m.visiblePictures()[1]
	m.pictureClick(slot.x, slot.row)
	if m.media.full == nil || m.media.full.index != 1 || !strings.Contains(m.media.full.urls[1], "inner.png") {
		t.Fatal("wrong image opened from quote")
	}
	m.galleryKey("esc")
	m.key("e")
	if m.current.key != source.ID || m.selected().event.ID != source.ID {
		t.Fatal("reference did not open immediately")
	}
	m.previous()
	m.key("enter")
	if m.current.key != q.ID || m.selected().event.ID != q.ID {
		t.Fatal("Enter must open quote author's thread")
	}
	m.previous()
	q.Content += " nostr:" + nostrx.EncodeNEvent(second, writer)
	m.current.items = []item{tl.note(q)}
	m.reflow()
	m.key("e")
	if m.current.screen != references || len(m.current.items) != 2 || m.current.items[1].target.key != second {
		t.Fatal("reference picker lost the uncached target")
	}
	m.key("j")
	m.key("enter")
	if m.current.key != second {
		t.Fatal("lookup did not target missing original")
	}
}

func TestRepostIsNotAJSONNote(t *testing.T) {
	key := nostr.Generate()
	ev := nostr.Event{Kind: 1, CreatedAt: nostr.Now(), Content: "The actual post"}
	if err := ev.Sign(key); err != nil {
		t.Fatal(err)
	}
	original := nostrx.FromExternalEvent(ev)
	raw, _ := json.Marshal(original)
	e := nostrx.Event{ID: strings.Repeat("1", 64), Kind: nostrx.KindRepost, PubKey: testKey, Content: string(raw), Tags: [][]string{{"e", original.ID}}}
	it := timeline{}.note(e)
	if len(it.refs) != 1 || it.refs[0].body != original.Content || it.replyTarget().event.ID != original.ID || it.target.key != original.ID || !strings.Contains(it.title, "reposted") || it.body != "" {
		t.Fatal("lost repost attribution or original")
	}
	e.Content = strings.Replace(e.Content, "actual", "modified", 1)
	if it = (timeline{}).note(e); it.refs[0].event.ID != "" || it.target.key != original.ID || strings.Contains(it.body, "modified") {
		t.Fatal("trusted an altered embedded event")
	}
}

func TestPollFromFeedToThread(t *testing.T) {
	ctx := t.Context()
	core, err := apprun.StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "poll.sqlite"), RequestTimeout: time.Millisecond, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	other, id := strings.Repeat("c", 64), strings.Repeat("d", 64)
	now := time.Now().Unix()
	prompt := nostrx.Event{ID: id, Kind: nostrx.KindPoll, PubKey: testKey, Content: "Which options?", CreatedAt: now - 100,
		Tags: [][]string{{"polltype", "multiplechoice"}, {"option", "a", "Morning"}, {"option", "b", "Evening"}, {"option", "b", "Duplicate"}, {"option", "bad"}, {"endsAt", fmt.Sprint(now - 10)}}}
	vote := func(idx int, pk string, when int64, options ...string) nostrx.Event {
		e := nostrx.Event{ID: fmt.Sprintf("%064x", idx), Kind: nostrx.KindPollResponse, PubKey: pk, CreatedAt: when, Tags: [][]string{{"e", id}}}
		for _, opt := range options {
			e.Tags = append(e.Tags, []string{"response", opt})
		}
		return e
	}
	events := []nostrx.Event{prompt, vote(1, testKey, now-80, "b"), vote(2, testKey, now-65, "a", "a", "fake"), vote(3, other, now-50, "a", "b"), vote(4, other, now-2, "b"),
		{ID: fmt.Sprintf("%064x", 5), Kind: nostrx.KindZapReceipt, PubKey: other, CreatedAt: now - 1, Tags: [][]string{{"e", id}, {"amount", "42000"}}}}
	for i := range events {
		events[i].Sig = "fixture"
	}
	if _, err := core.Store.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	m := newModel(ctx, preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	defer m.stop()
	m.height = 36
	for _, r := range []route{{screen: feed}, {screen: profile, key: testKey}, {screen: conversation, key: id}} {
		d, err := read(ctx, core.App, m.viewer, r)
		if err != nil {
			t.Fatal(r.screen, err)
		}
		a := d.activity[id]
		if a.voters != 2 || a.counts["a"] != 2 || a.counts["b"] != 1 || !a.mine["a"] || a.mine["b"] || a.sats != 42 {
			t.Fatalf("%s tally %+v", r.screen, a)
		}
		m.current = location{route: r}
		m.accept(loaded{doc: d})
		frame := ansi.Strip(m.View().Content)
		for _, want := range []string{"Which options?", "multiple choice", "closed", "* Morning", "Evening", "2 known voters", "42 sats"} {
			if !strings.Contains(frame, want) {
				t.Fatalf("%s missing %s: %s", r.screen, want, frame)
			}
		}
	}
}

func TestResponsiveFeedRailAlignment(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Mouse: true}, nil, nil)
	defer m.stop()
	d := document{}
	for i := 1; i <= 6; i++ {
		it := timeline{}.note(nostrx.Event{ID: fmt.Sprintf("%064x", i), Kind: 1, PubKey: testKey, Content: fmt.Sprintf("Message %d", i)})
		it.replies = i
		d.items = append(d.items, it)
	}
	m.accept(loaded{doc: d})
	for _, w := range []int{28, 80, 107, 108, 120, 144, 160, 210} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 32})
		frame := ansi.Strip(m.View().Content)
		lines := strings.Split(frame, "\n")
		if len(lines) != 32 || strings.Contains(frame, "Plain Text Nostr") != (w >= 108) || strings.Contains(frame, "Active threads") != (w >= 144) {
			t.Fatal("bad rails", w)
		}
		if ansi.StringWidth(strings.Split(lines[m.bodyTop()], "┌")[0]) != m.bodyLeft() {
			t.Fatal("content offset", w)
		}
	}
	m.key("\\")
	if m.sidebar() {
		t.Fatal("collapse ignored")
	}
	m.key("\\")
	m.Update(tea.MouseClickMsg{X: m.bodyLeft() + m.columns() + 6, Y: 3, Button: tea.MouseLeft})
	if m.current.key != d.items[5].event.ID || !m.sidebar() || strings.Contains(m.View().Content, "Active threads") {
		t.Fatal("right rail did not open the most active thread")
	}
	m.previous()
	m.Update(tea.MouseClickMsg{X: m.bodyLeft() - leftRail + 2, Y: 3, Button: tea.MouseLeft})
	if m.current.screen != trending || !m.sidebar() {
		t.Fatal("left rail hit missed")
	}
}

func TestProfileLayoutAndSectionClicks(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Mouse: true, Images: true}, nil, nil)
	defer m.stop()
	m.current.route = route{screen: profile, key: testKey}
	p := &nostrx.Profile{PubKey: testKey, Display: "River Finch", Website: "https://example.org", Picture: "https://example.org/avatar.jpg", NIP05: "_@example.org", Lud16: "river@example.org"}
	m.height = 36
	m.accept(loaded{doc: document{items: []item{{profile: p, title: p.Display, body: "About this profile", author: testKey, avatar: p.Picture}}, following: 77, followers: 9, userRelays: []string{"wss://example.org"}}})
	frame := ansi.Strip(m.View().Content)
	if len(m.media.slots) != 1 || m.media.slots[0].width < 8 || m.viewerName != p.Display {
		t.Fatal("missing profile portrait or display name")
	}
	for _, want := range []string{"About this profile", "₿ river@example.org", "↗ example.org", "4 Following (77)", "5 Followers (9 known)", "6 Relays", "1 Posts", "2 Replies", "3 Media"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q: %s", want, frame)
		}
	}
	if strings.Index(frame, "About this profile") > strings.Index(frame, "4 Following") || m.stickyProfileBar() {
		t.Fatal("hero must precede stats and timeline tabs")
	}
	grid := npubGrid(nostrx.EncodeNPub(testKey), 42, colors("light"))
	if len(grid) != 4 || strings.ReplaceAll(ansi.Strip(strings.Join(grid, "")), " ", "") != nostrx.EncodeNPub(testKey) {
		t.Fatal("npub grid lost data")
	}
	m.key("enter")
	if m.current.screen != identifiers || !strings.Contains(ansi.Strip(m.View().Content), nostrx.EncodeNPub(testKey)) {
		t.Fatal("missing copyable ID")
	}
	m.key("h")
	clickY := contentTop + m.bottom(0) - 3
	line := strings.Split(ansi.Strip(m.View().Content), "\n")[clickY]
	before, _, found := strings.Cut(line, "6 Relays")
	if !found {
		t.Fatal("relay shortcut missing")
	}
	m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: ansi.StringWidth(before), Y: clickY})
	if m.current.screen != relays || m.selected().title != "wss://example.org" {
		t.Fatal("wrong profile relay")
	}
	m.key("h")
	m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: clickY})
	if m.current.section != "following" {
		t.Fatal("missed Following link")
	}
}

func TestReferencesRespectTreeAndNarrowLayout(t *testing.T) {
	data := sampleDiscussion(t, 1, 0, 1, 1)
	source := nostrx.Event{ID: strings.Repeat("a", 64), PubKey: strings.Repeat("d", 64), Kind: nostrx.KindLongForm, Tags: [][]string{{"title", "An article"}, {"summary", "Read this article."}}}
	data.Thread.Root.Tags = [][]string{{"q", source.ID}}
	data.ReferencedEvents = map[string]nostrx.Event{source.ID: source}
	m := openSample(t, data)
	for _, width := range []int{28, 44, 84} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 40})
		for range 2 {
			if !strings.Contains(ansi.Strip(m.View().Content), "An article") {
				t.Fatal("article preview missing", width)
			}
			for _, line := range m.body(colors("dark")) {
				if ansi.StringWidth(line) > m.columns() {
					t.Fatal("reference overflow", width, ansi.Strip(line))
				}
			}
			m.key("tab")
		}
	}
	m.key("e")
	if m.current.screen != article || m.current.key != source.ID {
		t.Fatal("article reference target")
	}
}
