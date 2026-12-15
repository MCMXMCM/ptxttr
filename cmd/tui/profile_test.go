package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/x/ansi"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

func TestProfileIdentityLayout(t *testing.T) {
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey), Images: true}, nil, nil)
	defer m.stop()
	m.current.route = route{screen: profile, key: testKey}
	prof := &nostrx.Profile{
		Display: "River Finch", Picture: "https://example.org/portrait.jpg",
		NIP05: "r@example.org", Website: "https://example.org", Lud16: "r@pay.example",
	}
	it := item{profile: prof, title: prof.Display, author: testKey, avatar: prof.Picture, verified: true, body: "Photographer"}
	m.accept(loaded{doc: document{items: []item{it}}})
	p := colors("dark")
	// Check both sides of the breakpoints where the portrait and contacts
	// move alongside the key and where the extra spacing fits again.
	for _, tc := range []struct{ width, gridWidth int }{
		{28, 25}, {32, 25}, {33, 22}, {41, 22}, {42, 25}, {60, 25},
		{61, 22}, {63, 22}, {64, 25}, {80, 25}, {108, 25}, {144, 25}, {160, 25},
	} {
		width, gridWidth := tc.width, tc.gridWidth
		m.update(tea.WindowSizeMsg{Width: width, Height: 40})
		rows := m.body(p)
		for i, line := range rows {
			if ansi.StringWidth(line) > m.columns() {
				t.Fatalf("%d columns, row %d overflows: %q", width, i, ansi.Strip(line))
			}
			rows[i] = ansi.Strip(line)
		}
		if len(m.media.slots) != 1 {
			t.Fatalf("expected one portrait at width %d", width)
		}
		portrait := m.media.slots[0]
		if portrait.row != 1 || portrait.x != 0 || !strings.HasSuffix(rows[1], prof.Display) {
			t.Fatalf("portrait and name do not start together at width %d", width)
		}
		keyRow := -1
		for i, line := range rows {
			if strings.Contains(line, "npub") {
				keyRow = i
				break
			}
		}
		if keyRow < 3 {
			t.Fatalf("missing npub below name at width %d", width)
		}
		grid := npubGrid(nostrx.EncodeNPub(testKey), gridWidth, p)
		if len(grid) != 4 || ansi.StringWidth(grid[0]) != gridWidth {
			t.Fatalf("expected a %d-column, four-row npub at width %d", gridWidth, width)
		}
		for i, groups := range grid {
			if !strings.Contains(rows[keyRow+i], ansi.Strip(groups)) {
				t.Fatalf("lost public key group at width %d: %q", width, rows[keyRow+i])
			}
		}
		contactsAt := keyRow + len(grid)
		if width >= 61 {
			if keyRow+len(grid) != portrait.row+portrait.height {
				t.Fatal("npub and portrait should be bottom-aligned")
			}
			contactsAt -= 3
		}
		for i, contact := range []string{"✓ r@example.org", "↗ example.org", "₿ r@pay.example"} {
			before, _, found := strings.Cut(rows[contactsAt+i], contact)
			if !found || (width >= 61 && ansi.StringWidth(before) != 15+gridWidth+4) {
				t.Fatalf("misplaced contact at width %d: %q", width, rows[contactsAt+i])
			}
		}
		if rows[contactsAt+4] != it.body {
			t.Fatalf("biography should start below the identity block at width %d", width)
		}
	}
}

func TestProfileConnections(t *testing.T) {
	ctx := t.Context()
	core, err := apprun.StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "test.sqlite"), RequestTimeout: time.Millisecond, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	owner, outbound, inbound := strings.Repeat("a", 64), strings.Repeat("b", 64), nostr.Generate().Public().Hex()
	now := time.Now().Unix()
	events := []nostrx.Event{
		{Kind: 0, PubKey: owner, Content: `{"name":"Atlas"}`},
		{Kind: 0, PubKey: outbound, Content: `{"name":"Bea","picture":"https://example.com/bea.jpg"}`},
		{Kind: 0, PubKey: inbound, Content: `{"name":"Carla"}`},
		{Kind: 3, PubKey: inbound, Tags: [][]string{{"p", owner}}},
		{Kind: 3, PubKey: owner, Tags: [][]string{{"p", outbound}}},
	}
	for i := range 101 {
		events[4].Tags = append(events[4].Tags, []string{"p", fmt.Sprintf("%064x", 1000+i)})
	}
	for i := range events {
		events[i].ID = fmt.Sprintf("%064x", 100+i)
		events[i].CreatedAt = now
		events[i].Sig = "fixture"
	}
	if _, err := core.Store.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	m := newModel(ctx, preferences{NPub: nostrx.EncodeNPub(inbound)}, nil, func(ctx context.Context, v httpx.Viewer, r route) (document, error) { return read(ctx, core.App, v, r) })
	defer m.stop()
	m.lookupViewer = core.App.CachedProfile
	lookup := m.loadViewerName()
	m.current.route = route{screen: profile, key: owner}
	bar, _ := m.profileBar(colors(m.prefs.Theme), -1)
	x := strings.Index(ansi.Strip(bar), "4 Following") + (m.width-m.columns())/2
	_, load := m.Update(tea.MouseClickMsg{X: x, Y: navigationRow, Button: tea.MouseLeft})
	if load == nil {
		t.Fatal("click missed Following below the two-row header")
	}
	_, refresh := m.Update(load())
	if refresh == nil || m.current.section != "following" || m.current.following != 102 || len(m.current.items) != 100 || m.selected().author != outbound || m.selected().avatar == "" {
		t.Fatalf("following count=%d len=%d", m.current.following, len(m.current.items))
	}
	m.Update(lookup())
	line, _, _ := strings.Cut(ansi.Strip(m.View().Content), "\n")
	if !strings.Contains(line, "Atlas") || !strings.HasSuffix(line, "Carla") {
		t.Fatalf("visited profile and viewer mixed up: %q", line)
	}
	m.Update(refresh())
	m.Update(m.key("]")())
	if len(m.current.items) != 2 || m.current.list.Page != 2 {
		t.Fatal("page 2 missing")
	}
	m.key("[")
	if len(m.current.items) != 100 {
		t.Fatal("previous page not restored")
	}
	m.key("/")
	m.input.SetValue("Bea")
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if len(m.current.items) != 1 || m.selected().author != outbound {
		t.Fatal("following filter failed")
	}
	m.Update(m.key("enter")())
	if m.current.key != outbound || m.current.section != "" {
		t.Fatal("did not navigate to contact")
	}
	m.key("h")
	if m.current.key != owner || m.current.filter != "Bea" || m.selected().author != outbound {
		t.Fatal("lost following list")
	}
	m.Update(m.key("5")())
	if len(m.current.items) != 1 || m.selected().author != inbound || m.current.followers != 1 || !strings.Contains(ansi.Strip(m.View().Content), "known followers") {
		t.Fatal("followers direction/count incorrect")
	}
	m.key("/")
	m.input.SetValue("nonexistent")
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if len(m.current.items) != 0 || !strings.Contains(m.current.hint, "matched") {
		t.Fatal("missing empty list state")
	}
}

func TestProfileGraphRelayRefresh(t *testing.T) {
	owner, contact, follower := nostr.Generate(), nostr.Generate(), nostr.Generate()
	outgoing := nostr.Event{Kind: 3, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"p", contact.Public().Hex()}}}
	incoming := nostr.Event{Kind: 3, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"p", owner.Public().Hex()}}}
	identity := nostr.Event{Kind: 0, CreatedAt: nostr.Now(), Content: `{"name":"reader","display_name":"River Finch"}`}
	if outgoing.Sign(owner) != nil || incoming.Sign(follower) != nil || identity.Sign(owner) != nil {
		t.Fatal("fixture signing failed")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		// The client multiplexes the two graph subscriptions on one socket.
		// A second REQ may arrive before the first subscription's CLOSE.
		for {
			var frame []json.RawMessage
			if wsjson.Read(ctx, ws, &frame) != nil {
				return
			}
			if len(frame) == 2 && string(frame[0]) == `"CLOSE"` {
				continue
			}
			if len(frame) != 3 || string(frame[0]) != `"REQ"` {
				return
			}
			var sub string
			var filter map[string]json.RawMessage
			if json.Unmarshal(frame[1], &sub) != nil || json.Unmarshal(frame[2], &filter) != nil {
				return
			}
			if string(filter["kinds"]) == "[0]" && strings.Contains(string(filter["authors"]), owner.Public().Hex()) {
				wsjson.Write(ctx, ws, []any{"EVENT", sub, identity})
			}
			if string(filter["kinds"]) == "[3]" {
				var event nostr.Event
				switch {
				case strings.Contains(string(filter["authors"]), owner.Public().Hex()):
					event = outgoing
				case strings.Contains(string(filter["#p"]), owner.Public().Hex()):
					event = incoming
				default:
					t.Error("wrong graph filter")
					return
				}
				wsjson.Write(ctx, ws, []any{"EVENT", sub, event})
			}
			wsjson.Write(ctx, ws, []any{"EOSE", sub})
		}
	}))
	defer server.Close()
	v := httpx.Viewer{Pubkey: testKey, Relays: []string{"ws" + strings.TrimPrefix(server.URL, "http")}}
	ctx := t.Context()
	core, err := apprun.StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "graph.sqlite"), MetadataRelays: v.Relays, RequestTimeout: 2 * time.Second, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	m := newModel(ctx, preferences{NPub: nostrx.EncodeNPub(owner.Public().Hex())}, v.Relays, nil)
	m.lookupViewer = core.App.ViewerProfile
	m.Update(m.loadViewerName()())
	if m.viewerName != "River Finch" || core.App.CachedProfile(ctx, m.viewer.Pubkey).EventID == "" {
		t.Fatal("cold login failed to load and cache kind-0 identity")
	}
	r := route{screen: profile, key: owner.Public().Hex(), section: "following"}
	cached, err := read(ctx, core.App, v, r)
	if err != nil || len(cached.items) != 0 {
		t.Fatal("cold graph")
	}
	r.refreshGraph = true
	refreshed, err := read(ctx, core.App, v, r)
	if err != nil || len(refreshed.items) != 1 || refreshed.items[0].author != contact.Public().Hex() {
		t.Fatal("outgoing list not populated")
	}
	r.section = "followers"
	r.refreshGraph = false
	reverse, err := read(ctx, core.App, v, r)
	if err != nil || len(reverse.items) != 1 || reverse.items[0].author != follower.Public().Hex() {
		t.Fatal("missing reverse edge")
	}
}
