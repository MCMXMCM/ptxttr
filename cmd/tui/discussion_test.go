package main

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

func sampleDiscussion(t *testing.T, selected int, parents ...int) httpx.ThreadPageData {
	t.Helper()
	data := httpx.ThreadPageData{Profiles: map[string]nostrx.Profile{}, ReplyCounts: map[string]int{}}
	var notes []nostrx.Event
	for i, parent := range parents {
		id := fmt.Sprintf("%064x", i+1)
		author := fmt.Sprintf("%064x", 100+i)
		data.Profiles[author] = nostrx.Profile{PubKey: author, Name: fmt.Sprintf("User %d", i+1), Picture: fmt.Sprintf("https://images.example/avatar%d.png", i+1)}
		note := nostrx.Event{ID: id, PubKey: author, Kind: 1, CreatedAt: int64(i + 1), Content: fmt.Sprintf("Message %d", i+1)}
		if parent > 0 {
			note.Tags = [][]string{{"e", notes[0].ID, "", "root"}, {"e", notes[parent-1].ID, "", "reply"}}
			data.ReplyCounts[notes[parent-1].ID]++
		}
		notes = append(notes, note)
	}
	data.Thread = thread.BuildSelected(notes[0], notes[selected-1], notes[1:])
	data.SelectedID = notes[selected-1].ID
	return data
}

func openSample(t *testing.T, data httpx.ThreadPageData) *model {
	t.Helper()
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	m.current.route = route{screen: conversation, key: data.SelectedID}
	m.height = 44
	m.accept(loaded{doc: threadDocument(data)})
	t.Cleanup(m.stop)
	return m
}

func requireNotes(t *testing.T, m *model, want ...int) {
	t.Helper()
	got := []int{}
	for _, item := range m.current.items {
		var num int
		fmt.Sscanf(item.body, "Message %d", &num)
		got = append(got, num)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("notes = %v, want %v", got, want)
	}
}

func TestWebThreadAndTree(t *testing.T) {
	data := sampleDiscussion(t, 3, 0, 1, 2, 3, 2, 5, 1, 1)
	m := openSample(t, data)
	requireNotes(t, m, 2, 3, 4)
	if m.current.index != 1 || m.selected().role != focusReply {
		t.Fatal("focus must follow its parent")
	}
	m.key("u")
	requireNotes(t, m, 1, 2, 3, 4)
	m.key("u")
	m.key("O")
	requireNotes(t, m, 2, 3, 4, 7, 8)
	m.key("O")
	m.selectIndex(1)
	if m.key("tab") != nil {
		t.Fatal("switch triggered network read")
	}
	requireNotes(t, m, 1, 2, 3, 4, 5, 6, 7, 8)
	if m.selected().event.ID != data.SelectedID {
		t.Fatal("switch lost focus")
	}
	check := func(index int, want string) {
		t.Helper()
		got := ansi.Strip(m.lines[m.starts[index]])
		if !strings.HasPrefix(got, want) {
			t.Fatalf("branch %d = %q, want prefix %q", index, got, want)
		}
	}
	check(0, "[U] User 1 ")
	check(1, " ├──[U] User 2 ")
	check(2, " │   ├──[U] User 3 ")
	check(3, " │   │   └──[U] User 4 ")
	check(4, " │   └──[U] User 5 ")
	check(5, " │       └──[U] User 6 ")
	check(7, " └──[U] User 8 ")
	m.key("k")
	m.key("z")
	requireNotes(t, m, 1, 2, 7, 8)
	m.accept(loaded{id: m.request, doc: threadDocument(data)})
	requireNotes(t, m, 1, 2, 7, 8)
	if !strings.Contains(m.View().Content, "[+4]") || m.selected().body != "Message 2" {
		t.Fatal("fold state or cursor lost on refresh")
	}
	m.key("z")
	m.selectIndex(5)
	m.key("enter")
	requireNotes(t, m, 5, 6)
	if m.current.tree || m.selected().body != "Message 6" {
		t.Fatal("enter should open a focused thread from the tree")
	}
	m.key("h")
	if !m.current.tree || m.selected().body != "Message 6" {
		t.Fatal("back did not restore tree selection")
	}
}

func TestDeepTreeAndUnicode(t *testing.T) {
	parents := make([]int, thread.MaxDepth+1)
	for i := range parents {
		parents[i] = i
	}
	data := sampleDiscussion(t, len(parents), parents...)
	data.Thread.Nodes[0].Event.Content = strings.Repeat("界語 🌙  ", 30) + "\nlast"
	m := openSample(t, data)
	m.key("tab")
	for _, w := range []int{28, 31, 48, 60, 80, 139} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 16})
		if len(m.current.items) != len(parents) || m.selected().event.ID != data.SelectedID {
			t.Fatal("lost deep selection")
		}
		for i, line := range m.lines {
			if ansi.StringWidth(line) > m.columns() {
				t.Fatalf("w=%d row=%d overflow %q", w, i, ansi.Strip(line))
			}
		}
		if !strings.Contains(ansi.Strip(m.View().Content), "Message 21") {
			t.Fatal("deep content missing")
		}
	}
}

func TestNoteSelectionMovesBorderAndBackground(t *testing.T) {
	for _, theme := range []string{"dark", "light", "mono"} {
		t.Run(theme, func(t *testing.T) {
			m := newModel(t.Context(), preferences{Theme: theme, NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
			defer m.stop()
			m.accept(loaded{doc: document{items: []item{
				{note: true, title: "First", body: "Dashes --- and ╎ in text"},
				{note: true, title: "Second", body: "Hello 界"},
			}}})
			p := colors(theme)
			before := m.body(p)
			m.key("j")
			after := m.body(p)
			if m.current.index != 1 || ansi.Strip(strings.Join(before, "\n")) != ansi.Strip(strings.Join(after, "\n")) {
				t.Fatal("moving the selection changed the layout")
			}
			for i, row := range m.starts {
				normal, active := before, after
				if i == 0 {
					normal, active = after, before
				}
				end := m.bottom(i) - 1
				if !strings.HasPrefix(active[row], p.selectionBG+p.highlight.Render("┌-")) ||
					!strings.HasPrefix(normal[row], p.rail.Render("┌-")) ||
					!strings.Contains(ansi.Strip(active[row]), "---┐") ||
					!strings.HasSuffix(active[end], p.highlight.Render("-┘")) {
					t.Fatalf("incorrect frame for note %d: %q / %q", i, active[row], active[end])
				}
				for j := row; j <= end; j++ {
					if theme != "mono" {
						checkNoteFill(t, active[j], p, 0, m.columns())
					}
					if strings.Contains(normal[j], "\x1b[48;") || theme == "mono" && strings.Contains(active[j], "\x1b[48;") {
						t.Fatal("unexpected background on an unselected or monochrome note")
					}
					if ansi.StringWidth(active[j]) != m.columns() || strings.ContainsAny(active[j], "›▏╭╮╰╯") {
						t.Fatalf("misaligned frame %q", active[j])
					}
					if j > row && j < end {
						side := p.highlight.Render("┆")
						if !strings.HasPrefix(active[j], p.selectionBG+side) || !strings.HasSuffix(active[j], side) {
							t.Fatalf("missing side %q", active[j])
						}
					}
				}
			}
			if !strings.Contains(before[2], "Dashes --- and ╎ in text") {
				t.Fatal("selection changed the body text")
			}
		})
	}
}

func checkNoteFill(t *testing.T, line string, p palette, start, width int) {
	t.Helper()
	left, filled, ok := strings.Cut(line, p.selectionBG)
	if !ok || p.selectionBG == "" || ansi.StringWidth(left) != start || ansi.StringWidth(line) != width {
		t.Fatalf("expected background in columns [%d, %d), got %q", start, width, line)
	}
	if !strings.HasSuffix(filled, ansi.ResetStyle) {
		t.Fatalf("background leaks past the note: %q", line)
	}
	inner := strings.TrimSuffix(filled, ansi.ResetStyle)
	if strings.Contains(strings.ReplaceAll(inner, ansi.ResetStyle+p.selectionBG, ""), ansi.ResetStyle) {
		t.Fatalf("gap in background after a styled span: %q", line)
	}
}

func TestSelectionFillClipsToNoteAndViewport(t *testing.T) {
	data := sampleDiscussion(t, 2, 0, 1, 2, 1)
	m := openSample(t, data)
	p := colors(m.prefs.Theme)
	check := func(indent int) {
		t.Helper()
		rows := m.body(p)
		for row, line := range rows {
			i := m.current.scroll + row
			if i >= m.starts[m.current.index] && i < m.bottom(m.current.index) {
				checkNoteFill(t, line, p, indent, m.columns())
			} else if strings.Contains(line, p.selectionBG) {
				t.Fatalf("selection leaked into another row %d", i)
			}
		}
	}
	check(0)
	m.key("tab")
	check(4)
	m.key("z")
	check(4)
	m.key("z")
	m.key("tab")
	m.current.items[m.current.index].pictures = []string{"https://images.example/photo.jpg"}
	m.key("i")
	if !strings.Contains(ansi.Strip(m.View().Content), "Loading image") {
		t.Fatal("missing image placeholder")
	}
	check(0)
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 10})
	m.step(1)
	if m.current.scroll <= m.starts[m.current.index] {
		t.Fatal("expected the selected note to scroll off the top")
	}
	check(0)
}

func TestThemeFollowsBackgroundUnlessExplicit(t *testing.T) {
	prefs, err := settings(t.TempDir(), nostrx.EncodeNPub(testKey))
	if err != nil || prefs.Theme != "auto" {
		t.Fatal("automatic theme missing")
	}
	m := newModel(t.Context(), prefs, nil, nil)
	defer m.stop()
	m.accept(loaded{doc: document{items: []item{{note: true, title: "Ada", body: "Hello"}}}})
	for _, tc := range []struct {
		bg         color.Color
		theme, rgb string
	}{{color.White, "light", "20;47;87"}, {color.Black, "dark", "112;220;196"}} {
		m.Update(tea.BackgroundColorMsg{Color: tc.bg})
		frame := m.View().Content
		if m.prefs.Theme != tc.theme || !strings.Contains(frame, "38;2;"+tc.rgb+"m┌-") {
			t.Fatalf("wrong %s border: %q", tc.theme, frame)
		}
		if tc.theme == "light" && strings.Contains(frame, "112;220;196") {
			t.Fatal("dark accent left in cached light-mode content")
		}
	}
	for _, theme := range []string{"dark", "light", "mono"} {
		m := newModel(t.Context(), preferences{Theme: theme}, nil, nil)
		m.Update(tea.BackgroundColorMsg{Color: color.White})
		m.Update(tea.BackgroundColorMsg{Color: color.Black})
		if m.prefs.Theme != theme {
			t.Fatal("terminal overrode explicit theme", theme)
		}
	}
}

func TestReplySelectionKeepsThreadRails(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 2, 0, 1, 2, 2))
	p := colors(m.prefs.Theme)
	m.key("j")
	for _, tree := range []bool{false, true} {
		if tree {
			m.key("tab")
		}
		rows := m.body(p)
		start := m.starts[m.current.index] - m.current.scroll
		if !strings.Contains(ansi.Strip(rows[start]), "----") || strings.ContainsAny(strings.Join(rows, ""), "›▏") {
			t.Fatalf("missing header selection in tree=%v", tree)
		}
		if tree {
			if strings.Contains(strings.Join(rows, ""), "┆") || !strings.Contains(rows[start+1], "│") {
				t.Fatal("tree connectors should stay solid")
			}
		} else if !strings.Contains(rows[start+1], p.rail.Render(" ┆")) {
			t.Fatal("reply selection should keep the neutral dashed conversation rail")
		}
	}
}

func TestAvatarAndRailGeometry(t *testing.T) {
	data := sampleDiscussion(t, 2, 0, 1, 2, 2, 1)
	m := openSample(t, data)
	if len(m.media.slots) > 0 {
		t.Fatal("remote photos must be opt-in")
	}
	m.key("i")
	photo := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for _, s := range m.media.slots {
		m.media.cache.Add(s.raw, pictureResult{raw: s.raw, pic: photo})
	}
	v := m.View()
	if len(v.Images) != 4 {
		t.Fatalf("expected 4 avatars, got %d", len(v.Images))
	}
	for i, im := range v.Images {
		if im.Y != m.starts[i]+contentTop || im.X != 1 || im.Height != 2 || im.Width != 3 {
			t.Fatalf("misplaced avatar %d: %v", i, im)
		}
		if i < 3 {
			line := []rune(ansi.Strip(m.lines[m.starts[i]+2]))
			if line[1] != '┆' {
				t.Error("linear rail did not meet avatar center")
			}
		}
	}
	m.key("tab")
	for _, s := range m.media.slots {
		m.media.cache.Add(s.raw, pictureResult{raw: s.raw, pic: photo})
	}
	v = m.View()
	for i, im := range v.Images {
		if im.Y != m.starts[i]+contentTop || im.X != 1+4*m.current.items[i].depth || im.Height != 1 {
			t.Fatal("tree avatar on wrong branch", i)
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 44, Height: 12})
	m.key("G")
	for _, im := range m.View().Images {
		if im.Clip.Min.Y != contentTop || im.Clip.Max.Y != 10 || im.Y >= 10 || im.Y+im.Height <= contentTop {
			t.Fatal("avatar crossed viewport")
		}
	}
}

func TestGridShapesAndGallery(t *testing.T) {
	urls := make([]string, 9)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://images.example/%d.jpg", i)
	}
	for n := 1; n <= 6; n++ {
		for _, w := range []int{18, 25, 49, 78, 103} {
			slots := imageGrid(urls[:n], 3, 4, w, 11)
			if len(slots) != n {
				t.Fatal("wrong tile count", n)
			}
			for i, a := range slots {
				r := image.Rect(a.x, a.row, a.x+a.width, a.row+a.height)
				if r.Empty() || !r.In(image.Rect(3, 4, w+3, 15)) {
					t.Fatalf("tile outside bounds: %v", r)
				}
				if i == 0 && (n == 3 || n == 5) && a.height != 11 {
					t.Error("first tile should span rows", n)
				}
				for _, b := range slots[:i] {
					if r.Overlaps(image.Rect(b.x, b.row, b.x+b.width, b.row+b.height)) {
						t.Fatal("overlapping thumbnails")
					}
				}
			}
		}
	}
	m := openSample(t, sampleDiscussion(t, 1, 0, 1))
	m.current.items[0].pictures = urls
	m.key("i")
	for _, raw := range urls {
		m.media.cache.Add(raw, pictureResult{raw: raw, pic: image.NewRGBA(image.Rect(0, 0, 50, 50))})
	}
	var tiles []pictureSlot
	for _, s := range m.visiblePictures() {
		if !s.avatar {
			tiles = append(tiles, s)
		}
	}
	if len(tiles) != 6 || !strings.Contains(m.View().Content, "+3 more") {
		t.Fatal("missing inline grid or overflow count")
	}
	hit := tiles[4]
	m.pictureClick(hit.x, hit.row)
	if m.media.full.index != 4 || len(m.View().Images) != 1 || m.View().Images[0].Fit != tea.FitContain {
		t.Fatal("wrong picture opened")
	}
	m.galleryKey("g")
	if len(m.View().Images) != 6 || !strings.Contains(ansi.Strip(m.View().Content), "▸ 5") {
		t.Fatal("missing grid selection")
	}
	m.galleryKey("right")
	m.galleryKey("right")
	if len(m.View().Images) != 3 || m.media.full.index != 6 {
		t.Fatal("second grid page")
	}
	m.galleryKey("enter")
	if m.media.full.grid || m.media.full.index != 6 {
		t.Fatal("did not expand selected image")
	}
	m.galleryKey("esc")
	if m.media.full != nil || m.current.index != 0 || len(m.View().Images) != 6 {
		t.Fatal("return lost the thread")
	}
}
