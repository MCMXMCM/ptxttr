package main

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/nostrx"
)

func TestPersistentNavigation(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Mouse: true}, nil, nil)
	defer m.stop()
	m.Update(tea.WindowSizeMsg{Width: 166, Height: 26})
	m.accept(loaded{doc: document{items: []item{{title: "First"}, {title: "Second"}}}})
	m.selectIndex(1)
	bodyLeft, columns := m.bodyLeft(), m.columns()
	left := strings.Index(ansi.Strip(m.View().Content), "Plain Text Nostr")
	if left < 0 {
		t.Fatal("missing feed navigation")
	}
	check := func(key string) {
		t.Helper()
		frame := ansi.Strip(m.View().Content)
		lines := strings.Split(frame, "\n")
		if len(lines) != m.height || strings.Index(lines[0], "Plain Text Nostr") != left || strings.Index(lines[3], "t  Trending") != left {
			t.Fatalf("navigation moved on %s: %s", m.current.screen, frame)
		}
		if m.bodyLeft() != bodyLeft || m.columns() != columns {
			t.Fatalf("reading column shifted on %s", m.current.screen)
		}
		hasThreads := m.current.screen == feed || m.current.screen == trending
		if m.activeMenuKey() != key || strings.Contains(frame, "Active threads") != hasThreads {
			t.Fatalf("wrong section for %s, want %q: %s", m.current.screen, key, frame)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > m.width {
				t.Fatalf("overflow on %s: %q", m.current.screen, line)
			}
		}
	}
	pressKey(m, 't', 0)
	check("t") // before the relay response
	note := timeline{}.note(nostrx.Event{Kind: 1, PubKey: testKey, ID: strings.Repeat("a", 64), Content: "Trending note"})
	m.accept(loaded{id: m.request, doc: document{items: []item{note}}})
	check("t")
	pressKey(m, tea.KeyEnter, 0)
	check("t") // keep the originating section highlighted in the discussion
	pressKey(m, 'h', 0)
	pressKey(m, 'h', 0)
	check("f")
	if m.selected().title != "Second" {
		t.Fatal("return lost feed selection")
	}
	for _, step := range []struct {
		key  rune
		want screen
	}{{'r', reads}, {'b', bookmarks}, {'n', notifications}, {'R', relays}, {'?', help}, {'p', profile}} {
		pressKey(m, step.key, 0)
		if m.current.screen != step.want {
			t.Fatalf("shortcut %c opened %s", step.key, m.current.screen)
		}
		check(string(step.key))
	}
	pressKey(m, '4', 0)
	check("p")
	m.Update(tea.MouseClickMsg{X: bodyLeft + columns + 5, Y: m.height - 2, Button: tea.MouseLeft})
	if m.current.screen != profile {
		t.Fatal("empty right column still responds to clicks")
	}
	frame := strings.Split(ansi.Strip(m.View().Content), "\n")
	x := strings.Index(frame[navigationRow], "5 Followers")
	if x < 0 || m.current.section != "following" || m.bodyTop() != contentTop {
		t.Fatal("profile tabs or shortcuts lost")
	}
	before, _, _ := strings.Cut(frame[navigationRow], "5 Followers")
	m.Update(tea.MouseClickMsg{X: ansi.StringWidth(before), Y: navigationRow, Button: tea.MouseLeft})
	if m.current.section != "followers" {
		t.Fatal("profile tabs missed with sidebar")
	}
	m.Update(tea.MouseClickMsg{X: left + 3, Y: 3, Button: tea.MouseLeft})
	if m.current.screen != trending {
		t.Fatal("navigation hit missed after changing sections")
	}
	pressKey(m, '\\', 0)
	pressKey(m, 'r', 0)
	if m.sidebar() || strings.Contains(m.View().Content, "Plain Text Nostr") {
		t.Fatal("navigation reopened after collapse")
	}
	pressKey(m, '\\', 0)
	check("r")
	m.Update(tea.WindowSizeMsg{Width: 107, Height: 26})
	if m.sidebar() || !strings.Contains(strings.Split(ansi.Strip(m.View().Content), "\n")[navigationRow], "Trending") {
		t.Fatal("compact navigation missing")
	}
}

func TestFeedAndTrendingColumns(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Mouse: true}, nil, nil)
	defer m.stop()
	first := timeline{}.note(nostrx.Event{Kind: 1, PubKey: testKey, ID: strings.Repeat("a", 64), Content: "First"})
	second := timeline{}.note(nostrx.Event{Kind: 1, PubKey: testKey, ID: strings.Repeat("b", 64), Content: "Second"})
	first.replies, second.replies = 1, 7
	d := document{items: []item{first, second}}
	m.accept(loaded{doc: d})
	// Compare the rendered dividers. At 144 columns both width and position
	// used to change, while above 154 only the position changed.
	divider := func() string {
		return strings.Split(ansi.Strip(m.View().Content), "\n")[navigationRow]
	}
	for _, w := range []int{108, 143, 144, 149, 154, 161, 210} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 26})
		want := divider()
		pressKey(m, 't', 0)
		if divider() != want {
			t.Fatalf("loading Trending moved the divider at width %d", w)
		}
		m.accept(loaded{id: m.request, doc: d})
		if divider() != want || strings.Contains(m.View().Content, "Active threads") != (w >= 144) {
			t.Fatalf("Trending layout at width %d differs from Feed", w)
		}
		pressKey(m, 'h', 0)
	}
	pressKey(m, 't', 0)
	m.accept(loaded{id: m.request, doc: d})
	pressKey(m, '1', 0)
	if m.current.screen != conversation || m.current.key != second.event.ID {
		t.Fatal("Trending shortcut missed the most discussed note")
	}
	pressKey(m, 'h', 0)
	m.Update(tea.MouseClickMsg{X: m.bodyLeft() + m.columns() + 5, Y: m.height - 2, Button: tea.MouseLeft})
	if m.current.screen != feed {
		t.Fatal("Trending sidebar link did not open Feed")
	}
}

func TestThreadAuthorFollowsSelection(t *testing.T) {
	d := sampleDiscussion(t, 1, 0, 1, 2)
	root, child := d.Thread.Root.PubKey, d.Thread.Nodes[0].Event.PubKey
	d.Profiles[root] = nostrx.Profile{PubKey: root, Display: "Alex", About: "First bio"}
	d.Profiles[child] = nostrx.Profile{PubKey: child, Display: "Drew", Name: "drewdev",
		About: "Second bio\n" + strings.Repeat("世界 ", 100), Website: "https://example.org",
		NIP05: "me@example.org", Lud16: "drew@pay.example", Picture: "https://example.org/drew.png"}
	delete(d.Profiles, d.Thread.Nodes[0].Children[0].Event.PubKey)
	m := openSample(t, d)
	m.Update(tea.WindowSizeMsg{Width: 144, Height: 19})
	panel := func() string {
		t.Helper()
		var out []string
		for _, row := range strings.Split(m.View().Content, "\n") {
			if ansi.StringWidth(row) > m.width {
				t.Fatalf("author panel overflowed: %q", ansi.Strip(row))
			}
			out = append(out, ansi.Strip(ansi.TruncateLeft(row, m.bodyLeft()+m.columns()+rightInset, "")))
		}
		return strings.Join(out, "\n")
	}
	if !strings.Contains(panel(), "First bio") || len(m.visiblePictures()) != 0 {
		t.Fatal("initial author missing or images loaded without opting in")
	}
	if cmd := pressKey(m, 'j', 0); cmd != nil {
		t.Fatal("cursor movement requested data for a cached profile")
	}
	for _, want := range []string{"Drew", "@drewdev", compactNPub(child, 25), "Second bio", "@ me@example.org", "↗ example.org", "₿ drew@pay.example", "a Open profile"} {
		if !strings.Contains(panel(), want) {
			t.Fatalf("missing %s in %s", want, panel())
		}
	}
	m.key("tab")
	if !strings.Contains(panel(), "Second bio") || strings.Contains(panel(), "First bio") {
		t.Fatal("switching to Tree lost the selected author")
	}
	m.key("j")
	if !strings.Contains(panel(), "Profile not cached") || strings.Contains(panel(), "Drew") {
		t.Fatal("missing metadata left stale author details")
	}
	m.key("k")
	m.key("i")
	pic := image.NewRGBA(image.Rect(0, 0, 16, 16))
	m.media.cache.Add(m.selected().avatar, pictureResult{pic: pic})
	v := m.View()
	if len(v.Images) < 2 || v.Images[0].X != m.bodyLeft()+m.columns()+rightInset || v.Images[0].Y != m.bodyTop() ||
		!strings.Contains(panel(), "a Open profile") || !strings.Contains(panel(), "Second bio") {
		t.Fatal("portrait missing, misplaced or crowding out author details")
	}
	m.Update(tea.MouseClickMsg{X: v.Images[0].X, Y: v.Images[0].Y, Button: tea.MouseLeft})
	if m.current.screen != profile || m.current.key != child {
		t.Fatal("portrait opened the wrong profile")
	}
	m.key("h")
	if !strings.Contains(panel(), "Second bio") {
		t.Fatal("return lost the selected author")
	}
	m.Update(tea.WindowSizeMsg{Width: 143, Height: 30})
	if m.panelAuthor().author != "" || m.authorPortrait().raw != "" || strings.Contains(m.View().Content, "Second bio") {
		t.Fatal("hidden panel still shown at compact width")
	}
}

func TestReplyKeepsTargetProfile(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	m.Update(tea.WindowSizeMsg{Width: 155, Height: 28})
	author := nostrx.Profile{PubKey: testKey, Display: "June", About: "Original bio", Picture: "https://example.org/june.png"}
	event := nostrx.Event{ID: strings.Repeat("a", 64), Kind: 1, PubKey: testKey, Content: "My note"}
	note := timeline{profiles: map[string]nostrx.Profile{testKey: author}}.note(event)
	m.accept(loaded{id: m.request, doc: document{items: []item{note}}})
	m.key("i")
	m.key("y")
	// A pending feed load completes after opening the reply.
	m.accept(loaded{id: m.request, doc: document{items: []item{{title: "Different author"}}}})
	pressKey(m, 'o', tea.ModCtrl)
	m.Update(tea.PasteMsg{Content: "a"})
	frame := ansi.Strip(m.View().Content)
	slots := m.visiblePictures()
	if !strings.Contains(frame, "Original bio") || strings.Contains(frame, "Open profile") || strings.Contains(frame, "Active threads") ||
		len(slots) != 1 || slots[0].raw != author.Picture || m.draft.editor.Value() != "a" {
		t.Fatal("reply lost its author or exposed reader controls")
	}
}

func TestSidebarDialogsAndGallery(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	m.Update(tea.WindowSizeMsg{Width: 150, Height: 24})
	click := func(row int) {
		t.Helper()
		lines := strings.Split(ansi.Strip(m.View().Content), "\n")
		if len(lines) != m.height || !strings.Contains(lines[0], "Plain Text Nostr") || strings.Contains(lines[0], "Active threads") {
			t.Fatal("unexpected dialog layout", lines)
		}
		m.Update(tea.MouseClickMsg{X: m.sidebarLeft() + 3, Y: row, Button: tea.MouseLeft})
	}
	pressKey(m, 'c', 0)
	m.Update(tea.PasteMsg{Content: "draft"})
	click(3)
	if m.draft == nil || !m.draft.discard || m.current.screen != feed {
		t.Fatal("sidebar left the editor without confirmation")
	}
	pressKey(m, tea.KeyEscape, 0)
	if m.draft.editor.Value() != "draft" {
		t.Fatal("draft lost when canceling navigation")
	}
	click(3)
	pressKey(m, tea.KeyEnter, 0)
	if m.draft != nil || m.current.screen != trending {
		t.Fatal("confirmed discard did not open Trending")
	}
	pressKey(m, 's', 0)
	click(6)
	if m.account || m.current.screen != notifications {
		t.Fatal("could not leave account through navigation")
	}
	m.lock()
	pressKey(m, 's', 0)
	m.input.SetValue("masked input")
	click(10)
	if !m.searching || m.input.Value() != "" || strings.Contains(m.View().Content, "masked input") {
		t.Fatal("signing input leaked into search")
	}
	click(4)
	if m.searching || m.current.screen != reads {
		t.Fatal("could not leave search")
	}
	urls := []string{"first", "second"}
	for _, raw := range urls {
		m.media.cache.Add(raw, pictureResult{raw: raw, pic: image.NewRGBA(image.Rect(0, 0, 8, 8))})
	}
	m.showPicture(urls)
	pressKey(m, 'g', 0)
	tiles := m.View().Images
	if len(tiles) != 2 || tiles[0].X < m.sidebarLeft()+leftRail || tiles[1].X+tiles[1].Width > m.width {
		t.Fatal("gallery overlapped navigation or overflowed")
	}
	m.Update(tea.MouseClickMsg{X: tiles[1].X, Y: tiles[1].Y, Button: tea.MouseLeft})
	if m.media.full.grid || m.media.full.index != 1 {
		t.Fatal("gallery click missed the visible tile")
	}
	click(3)
	if m.media.full != nil || m.current.screen != trending {
		t.Fatal("could not leave gallery through sidebar")
	}
}
