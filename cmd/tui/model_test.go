package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

var testKey = strings.Repeat("a", 64)

func TestPublicLogin(t *testing.T) {
	npub := nostrx.EncodeNPub(testKey)
	for _, invalid := range []string{"", "nsec1invalid", testKey, npub[:len(npub)-1], "nostr:" + npub} {
		if _, err := publicKey(invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	m := newModel(t.Context(), preferences{}, nil, nil)
	m.Init()
	m.input.SetValue("nsec1invalid")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.viewer.Pubkey != "" || m.input.Value() != "" || m.message == "" {
		t.Fatal("invalid input retained or accepted")
	}
	m.Update(tea.PasteMsg{Content: npub})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	defer m.stop()
	if cmd == nil || m.viewer.Pubkey != testKey || !m.loading {
		t.Fatal("valid npub did not start a feed load")
	}
}

func TestConfigAndOverrides(t *testing.T) {
	dir := t.TempDir()
	if p, err := settings(dir, ""); err != nil || p.NPub != "" || p.Mouse {
		t.Fatalf("defaults: %+v %v", p, err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{\"theme\":\"light\",\"mouse\":true,\"npub\":\"bad\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := settings(dir, ""); err == nil {
		t.Fatal("invalid saved login")
	}
	if p, err := settings(dir, nostrx.EncodeNPub(testKey)); err != nil || p.Theme != "light" || !p.Mouse {
		t.Fatalf("settings: %+v %v", p, err)
	}
}

func TestSearchRouting(t *testing.T) {
	id := strings.Repeat("1", 64)
	for input, want := range map[string]route{
		" go client ":              {screen: search, key: "go client"},
		"#nostr":                   {screen: tag, key: "nostr"},
		"@Ada":                     {screen: people, key: "Ada"},
		nostrx.EncodeNPub(testKey): {screen: profile, key: testKey},
		"nostr:" + nostrx.EncodeNEvent(id, testKey): {screen: conversation, key: id},
	} {
		if got, err := queryRoute(input); err != nil || got != want {
			t.Fatalf("query %q: %+v %v", input, got, err)
		}
	}
	for _, q := range []string{" ", "#bad tag", "nsec1invalid"} {
		if _, err := queryRoute(q); err == nil {
			t.Fatalf("accepted %q", q)
		}
	}
}

func TestNavigationCancelsStaleLoadsAndRestoresSelection(t *testing.T) {
	started := make(chan context.Context, 1)
	finished := make(chan tea.Msg, 1)
	mock := func(ctx context.Context, _ httpx.Viewer, r route) (document, error) {
		if r.screen == conversation {
			started <- ctx
			<-ctx.Done()
		}
		return document{items: []item{{title: string(r.screen)}}}, nil
	}
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, mock)
	defer m.stop()
	d := document{items: []item{
		{title: "one", target: route{screen: conversation, key: "1"}},
		{title: "two", target: route{screen: conversation, key: "2"}},
	}, next: httpx.Page{Cursor: 42, CursorID: "2"}}
	m.accept(loaded{doc: d})
	m.key("j")
	load := m.key("enter")
	go func() { finished <- load() }()
	first := <-started
	if m.current.key != "2" {
		t.Fatal("did not open second note")
	}
	m.key("h")
	if first.Err() == nil {
		t.Fatal("outgoing load is not canceled")
	}
	m.Update(<-finished)
	if m.current.screen != feed || m.selected().title != "two" {
		t.Fatal("stale result replaced the feed")
	}
	m.key("]")
	if m.current.page != d.next {
		t.Fatal("did not preserve both cursor fields")
	}
	m.key("h")
	m.key("/")
	m.input.SetValue("test")
	m.submit()
	if m.current.screen != search || m.current.key != "test" {
		t.Fatal("search did not navigate")
	}
	m.key("h")
	if m.selected().title != "two" {
		t.Fatal("back lost the selected item")
	}
}

func TestFeedSelectionPaintsBeforeLoadAndKeepsFocusWhenRepliesArrive(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	defer m.stop()
	var warmed []string
	m.prefetch = func(_ httpx.Viewer, id string) { warmed = append(warmed, id) }
	notes := timeline{}.list([]nostrx.Event{
		{ID: "one", Kind: nostrx.KindTextNote, PubKey: testKey, Content: "earlier"},
		{ID: "two", Kind: nostrx.KindTextNote, PubKey: testKey, Content: "first\nsecond\nthird\nlast line"},
	})
	m.Update(loaded{doc: document{items: notes}})
	old := focusSettled{m.focusGeneration, "one"}
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(old)
	m.Update(focusSettled{m.focusGeneration, "two"})
	if !slices.Equal(warmed, []string{"two"}) {
		t.Fatalf("warmed obsolete selections: %v", warmed)
	}

	// Don't run the asynchronous command. Even a blocked reader must show
	// the full selected note in the same update as Enter.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || !m.loading || m.current.ready || m.current.screen != conversation {
		t.Fatal("expected an in-progress thread")
	}
	first := ansi.Strip(m.View().Content)
	if !strings.Contains(first, "last line") || strings.Contains(first, "Loading thread") {
		t.Fatalf("first view: %q", first)
	}
	selected := m.selected()
	m.Update(loaded{id: m.request, doc: document{items: []item{selected}, refreshing: true}})
	check := checkReplies(m.request)
	_, cmd = m.Update(check)
	if cmd == nil || !m.loading {
		t.Fatal("no follow-up read for pending replies")
	}
	m.Update(loaded{id: m.request, doc: document{items: []item{
		{title: "parent", target: route{screen: conversation, key: "parent"}}, selected, {title: "new reply"},
	}, focus: 1}})
	if m.current.index != 1 || !strings.Contains(m.View().Content, "new reply") {
		t.Fatalf("lost selected note or replies: %q", m.View().Content)
	}
	m.key("h")
	m.Update(check)
	if m.current.screen != feed || m.selected().target.key != "two" || m.loading {
		t.Fatal("a delayed refresh disturbed back navigation")
	}
}

func TestScrollRefreshAndResize(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	m.Update(tea.WindowSizeMsg{Width: 43, Height: 13})
	d := document{}
	for i := 0; i < 12; i++ {
		d.items = append(d.items, item{title: "こんにちは", body: strings.Repeat("wide 葉 ", 8), note: true, target: route{screen: conversation, key: string(rune('A' + i))}})
	}
	m.accept(loaded{doc: d})
	for range 5 {
		m.key("j")
	}
	if m.current.scroll == 0 {
		t.Fatal("selection never scrolled")
	}
	selected := m.selected().target
	d.items = append([]item{{title: "new head"}}, d.items...)
	m.accept(loaded{doc: d})
	if m.selected().target != selected {
		t.Fatal("refresh moved selection")
	}
	for _, width := range []int{1, 27, 28, 39, 71, 110} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > 12 {
			t.Fatalf("height overflow: %d", len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > width {
				t.Fatalf("width %d overflow: %q", width, line)
			}
		}
	}
	m.current.screen = conversation
	m.accept(loaded{doc: document{items: []item{{title: "long", body: strings.Repeat("unabridged\n", 50), note: true}}}})
	m.key("pgdown")
	if m.current.scroll == 0 {
		t.Fatal("could not scroll inside a long note")
	}
	m.key("g")
	if m.current.scroll != 0 {
		t.Fatal("did not return to top")
	}
}

func TestUntrustedContentAndLinkPicker(t *testing.T) {
	unsafe := "\x1b]52;c;YWJj\x07\x1b[2J\u202ehello\u009b"
	if strings.ContainsAny(clean(unsafe), "\x1b\u202e\u009b\x07") {
		t.Fatal("control code escaped filtering")
	}
	for _, raw := range []string{"file:///tmp/a", "javascript:alert(1)", "https://safe.org@other.org", "https://", "https://foo/\x1b[0m", "https://a/\u202eb"} {
		if validLink(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
	e := nostrx.Event{Content: "See [here](https://example.org/a_(b)). https://example.org/a_(b)", Tags: [][]string{
		{"imeta", "url https://example.org/photo.jpg", "m image/jpeg"}, {"image", "file:///private"},
	}}
	want := []string{"https://example.org/a_(b)", "https://example.org/photo.jpg"}
	if got := eventLinks(e); !slices.Equal(got, want) {
		t.Fatalf("links: %#v", got)
	}
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	m.accept(loaded{doc: document{items: []item{{title: unsafe, body: unsafe, urls: want}}}})
	if strings.ContainsAny(ansi.Strip(m.View().Content), "\x1b\u202e\u009b\x07") {
		t.Fatal("unsafe note in rendered output")
	}
	if cmd := m.key("o"); cmd != nil || m.current.screen != links || len(m.current.items) != 2 {
		t.Fatal("link picker skipped")
	}
	m.key("j")
	if m.selected().urls[0] != want[1] {
		t.Fatal("wrong media selected")
	}
	m.key("esc")
	if m.current.screen != feed {
		t.Fatal("did not return to feed")
	}
}

func TestArticleRendersWithoutTerminalLinks(t *testing.T) {
	for _, theme := range []string{"dark", "light", "mono"} {
		lines := markdown("# Heading\n\nThis is **readable**. [Link](https://example.net)", 48, theme)
		rendered := strings.Join(lines, "\n")
		if !strings.Contains(ansi.Strip(rendered), "readable") || strings.Contains(rendered, "\x1b]") || strings.Contains(rendered, "[Link](") {
			t.Fatalf("%s: %q", theme, rendered)
		}
	}
}

func TestIdleActivityThrottlesAndWakesOnInput(t *testing.T) {
	var modes []string
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, func(context.Context, httpx.Viewer, route) (document, error) {
		return document{items: []item{{title: "post"}}}, nil
	})
	defer m.stop()
	m.setActivity = func(mode string) { modes = append(modes, mode) }
	m.accept(loaded{doc: document{items: []item{{title: "post"}}}})

	// After 3 minutes without input: reduced mode, no 30s reload yet.
	m.lastInput = time.Now().Add(-3 * time.Minute)
	m.lastRead = time.Now().Add(-45 * time.Second)
	m.Update(tick(time.Now()))
	if m.activityMode != "reduced" || m.loading {
		t.Fatalf("after 3m idle: mode=%q loading=%v, want reduced/false", m.activityMode, m.loading)
	}

	// After 11 minutes without input: paused mode, never reloads even if stale.
	m.lastInput = time.Now().Add(-11 * time.Minute)
	m.lastRead = time.Now().Add(-10 * time.Minute)
	m.Update(tick(time.Now()))
	if m.activityMode != "paused" || m.loading {
		t.Fatalf("after 11m idle: mode=%q loading=%v, want paused/false", m.activityMode, m.loading)
	}

	// User presses j: immediately returns to foreground and schedules a catch-up reload.
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if m.activityMode != "foreground" || !m.loading || cmd == nil {
		t.Fatalf("on wake keypress: mode=%q loading=%v cmd=%v", m.activityMode, m.loading, cmd != nil)
	}
	wantModes := []string{"reduced", "paused", "foreground"}
	if !slices.Equal(modes, wantModes) {
		t.Fatalf("activity transitions = %v, want %v", modes, wantModes)
	}
}
