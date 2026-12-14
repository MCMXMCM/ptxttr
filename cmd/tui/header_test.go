package main

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/nostrx"
)

func TestViewerNameArrivesAfterLogin(t *testing.T) {
	m := newModel(t.Context(), preferences{}, nil, nil)
	defer m.stop()
	profile := nostrx.Profile{PubKey: testKey}
	m.lookupViewer = func(_ context.Context, key string) nostrx.Profile {
		if key != testKey {
			t.Fatal("lookup used the viewed author")
		}
		return profile
	}
	m.Init()
	m.input.SetValue(nostrx.EncodeNPub(testKey))
	m.submit()
	if m.nextViewerLookup.IsZero() || !strings.Contains(m.View().Content, "My account") {
		t.Fatal("expected a placeholder while waiting for metadata")
	}
	m.nextViewerLookup = time.Time{}
	profile.EventID, profile.Name, profile.Display = "one", "handle", "River\nFinch\u202e"
	m.Update(m.loadViewerName()())
	if m.viewerName != "River Finch" || m.loadViewerName() != nil {
		t.Fatal("expected a single sanitized display name from the cache")
	}
	m.Update(viewerNameLoaded{"another account", "Wrong name"})
	if m.viewerName != "River Finch" {
		t.Fatal("stale identity replaced the active viewer")
	}
	m.nextViewerLookup = time.Time{}
	profile.Display = ""
	m.Update(m.loadViewerName()())
	if m.viewerName != "handle" {
		t.Fatal("expected username fallback")
	}
}

func TestTwoRowHeaderAtTerminalWidths(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 1, 0, 1))
	m.viewerName = strings.Repeat("地球 🌙 ", 15)
	npub := nostrx.EncodeNPub(m.viewer.Pubkey)
	for _, width := range []int{28, 32, 43, 47, 48, 58, 72, 80, 96, 130} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 16})
		for _, option := range []string{"[Thread]  Tree", "Thread  [Tree]"} {
			top, bottom := m.header(colors(m.prefs.Theme))
			if ansi.StringWidth(top) != m.columns() || ansi.StringWidth(bottom) != m.columns() {
				t.Fatalf("width %d: %q / %q", width, top, bottom)
			}
			top, bottom = ansi.Strip(top), ansi.Strip(bottom)
			leftTop, _, hasTitle := strings.Cut(top, "Tab to switch")
			leftBottom, _, hasViews := strings.Cut(bottom, option)
			if !hasTitle || !hasViews || ansi.StringWidth(leftTop) != ansi.StringWidth(leftBottom) || strings.Contains(bottom, "Tab") {
				t.Fatalf("misaligned view switch at %d: %q / %q", width, top, bottom)
			}
			if !strings.HasSuffix(top, "…") || !strings.Contains(bottom, npub[:6]) ||
				!strings.HasSuffix(bottom, npub[len(npub)-3:]) || !strings.Contains(bottom, "…") {
				t.Fatalf("identity truncated incorrectly at %d: %q / %q", width, top, bottom)
			}
			lines := strings.Split(ansi.Strip(m.View().Content), "\n")
			if len(lines) != m.height || !strings.Contains(lines[navigationRow], "Feed") ||
				!strings.Contains(lines[contentTop], "User 1") {
				t.Fatalf("wrong content position at %d", width)
			}
			m.key("tab")
		}
	}
}

func TestMouseSelectsVisibleNoteBelowHeader(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 1, 0, 1, 1))
	click := func(y int) {
		m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 20, Y: y})
	}
	click(contentTop - 1)
	if m.current.index != 0 {
		t.Fatal("divider changed selection")
	}
	click(contentTop + m.starts[1])
	if m.current.index != 1 {
		t.Fatal("missed first reply")
	}
}
