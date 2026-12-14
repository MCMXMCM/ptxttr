package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

func TestFollowedByLocalGraph(t *testing.T) {
	ctx := t.Context()
	core, err := apprun.StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "graph.sqlite"), DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	viewer, author := strings.Repeat("a", 64), strings.Repeat("b", 64)
	local := httpx.Viewer{Pubkey: viewer}
	key := func(i int) string { return fmt.Sprintf("%064x", i+10) }
	events := []nostrx.Event{
		{Kind: 3, PubKey: viewer, Tags: [][]string{{"p", viewer}, {"p", author}, {"p", key(102)}}},
		{Kind: 3, PubKey: author, Tags: [][]string{{"p", author}, {"p", key(102)}}},
		{Kind: 3, PubKey: key(103), Tags: [][]string{{"p", author}}},
		{Kind: 0, PubKey: key(0), Content: `{"display_name":"Rowan"}`},
		{Kind: 0, PubKey: key(1), Content: `{"name":"Alex"}`},
	}
	// Exclude self-follows, strangers and contacts the author follows in the
	// opposite direction. Retain contacts without a cached display name.
	for i := 0; i < 101; i++ {
		events[0].Tags = append(events[0].Tags, []string{"p", key(i)})
		events = append(events, nostrx.Event{Kind: 3, PubKey: key(i), Tags: [][]string{{"p", author}, {"p", author}}})
	}
	for i := range events {
		events[i].ID = fmt.Sprintf("%064x", i+1000)
		events[i].CreatedAt = time.Now().Unix()
		events[i].Sig = "fixture"
	}
	if _, err = core.Store.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	result, err := core.App.CachedConnections(ctx, viewer, author, panelNames, 0)
	if err != nil || result.Following != 2 || result.Followers != 104 || result.Total != 101 || len(result.FollowedBy) != 3 ||
		!result.ViewerKnown || !result.YouFollow || !result.AuthorKnown || result.FollowsYou ||
		connectionName(result.FollowedBy[0]) != "Alex" || connectionName(result.FollowedBy[1]) != "Rowan" ||
		!strings.HasPrefix(connectionName(result.FollowedBy[2]), "npub1") {
		t.Fatalf("unexpected cached relationships: %+v, %v", result, err)
	}
	for page := 1; page <= 2; page++ {
		d, err := read(ctx, core.App, local, route{screen: followedBy, key: author, listPage: page})
		if err != nil || d.list.CachedTotal != 101 || d.list.HasNext != (page == 1) || d.list.HasPrev != (page == 2) ||
			(page == 1 && len(d.items) != 100) || (page == 2 && (len(d.items) != 1 || d.items[0].target.key != key(100))) {
			t.Fatalf("bad page %d: %+v, %v", page, d.list, err)
		}
	}
}

func TestPanelGraphDebounceAndNavigation(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 1, 0, 1, 1))
	m.Update(tea.WindowSizeMsg{Width: 143, Height: 32})
	calls := 0
	contact := strings.Repeat("d", 64)
	m.graph.lookup = func(ctx context.Context, viewer, author string, limit, offset int) (httpx.AuthorConnections, error) {
		calls++
		if author != m.selected().author || viewer != m.viewer.Pubkey || limit != panelNames || offset != 0 {
			t.Fatal("looked up wrong author or page")
		}
		return httpx.AuthorConnections{Following: 78, Followers: 42, Total: 1, FollowedBy: []nostrx.Profile{{PubKey: contact, Display: "Sam"}}}, nil
	}
	if m.scheduleConnections() != nil {
		t.Fatal("lookup while hidden")
	}
	_, first := m.Update(tea.WindowSizeMsg{Width: 160, Height: 32})
	req := m.graph.pending
	next := pressKey(m, 'j', 0)
	if first == nil || next == nil || first() != nil || calls != 0 {
		t.Fatal("did not skip a passed-over author")
	}
	m.Update(connectionResult{request: req, data: httpx.AuthorConnections{Followers: 999}})
	if strings.Contains(ansi.Strip(m.View().Content), "999 known") {
		t.Fatal("stale count appeared on another author")
	}
	author := m.selected().author
	m.Update(next())
	frame := ansi.Strip(m.View().Content)
	for _, want := range []string{"m Followed by", "Sam", "4 Following", "5 Followers", "42 known"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q in %s", want, frame)
		}
	}
	pressKey(m, 'k', 0)
	if cmd := pressKey(m, 'j', 0); cmd != nil || calls != 1 {
		t.Fatal("cached revisit scheduled another lookup")
	}
	for _, link := range []struct {
		row    int
		target route
	}{
		{m.followedByRow(), route{screen: followedBy, key: author}},
		{m.followedByRow() + 2, route{screen: profile, key: contact}},
		{m.height - 4, route{screen: profile, key: author, section: "following"}},
		{m.height - 3, route{screen: profile, key: author, section: "followers"}},
	} {
		m.Update(tea.MouseClickMsg{X: m.bodyLeft() + m.columns() + rightInset + 3, Y: link.row, Button: tea.MouseLeft})
		if m.current.route != link.target {
			t.Fatalf("got %+v, want %+v", m.current.route, link.target)
		}
		pressKey(m, 'h', 0)
		if m.selected().author != author || calls != 1 {
			t.Fatal("lost selection or cache on return")
		}
	}
}
