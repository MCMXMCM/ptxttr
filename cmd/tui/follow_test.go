package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

func signedList(t *testing.T, k *signingKey, ts int64, tags nostr.Tags) nostrx.Event {
	t.Helper()
	ev := nostr.Event{Kind: 3, CreatedAt: nostr.Timestamp(ts), Tags: tags, Content: `{"wss://example.org":{"read":true}}`}
	if err := k.sign(&ev); err != nil {
		t.Fatal(err)
	}
	return nostrx.FromExternalEvent(ev)
}

func TestCompactRelationshipHeading(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 1, 0, 1))
	m.Update(tea.WindowSizeMsg{Width: 144, Height: 19})
	author := m.selected().author
	p := colors("light")
	for _, tc := range []struct {
		out, in bool
		want    string
	}{
		{true, true, "Author Mutual follow"},
		{true, false, "Author Followed by you"},
		{false, true, "Author Follows you"},
		{false, false, "Author"},
	} {
		var data cachedConnections
		data.ViewerKnown, data.AuthorKnown = true, true
		data.YouFollow, data.FollowsYou = tc.out, tc.in
		rows := make([]string, m.height)
		rows[0] = p.title.Render("Author")
		m.renderRelationship(rows, author, data, p)
		if got := strings.Join(strings.Fields(ansi.Strip(rows[0])), " "); got != tc.want || ansi.StringWidth(rows[0]) > rightRail-rightInset {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
		if strings.Join(rows[1:m.height-2], "") != "" {
			t.Fatal("relationship used extra profile rows")
		}
	}
	if m.followedByRow() != m.bodyTop()+2 {
		t.Fatal("unused relationship rows before shared connections")
	}
}

func TestProfileFollowControls(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	owner := nostr.Generate().Public().Hex()
	other := nostr.Generate().Public().Hex()
	base := signedList(t, m.signer, int64(nostr.Now()), nostr.Tags{{"p", other}})
	m.current.route = route{screen: feed}
	m.accept(loaded{id: m.request, doc: document{items: []item{{author: owner}}}})
	m.load = func(_ context.Context, _ httpx.Viewer, r route) (document, error) {
		p := &nostrx.Profile{PubKey: r.key, Display: "Elliot Park"}
		return document{items: []item{
			{author: r.key, title: p.Display, profile: p, urls: []string{"https://example.org"}},
			{author: other, title: "Someone else", target: route{screen: conversation, key: "note"}},
		}}, nil
	}
	m.graph.lookup = func(_ context.Context, _, key string, _, _ int) (httpx.AuthorConnections, error) {
		if key != owner {
			t.Fatalf("looked up %s instead of the profile owner", key)
		}
		var data httpx.AuthorConnections
		data.ViewerKnown, data.AuthorKnown, data.FollowsYou = true, true, true
		data.YouFollow = len(base.Tags) == 2
		return data, nil
	}
	m.readFollows = func(context.Context, httpx.Viewer) (*nostrx.Event, error) { return &base, nil }
	m.publishFollows = func(_ context.Context, _ httpx.Viewer, prev string, next nostrx.Event, _ nostrx.AuthSigner) (nostrx.PublishResult, error) {
		if prev != base.ID || len(next.Tags) != 2 || next.Tags[1][1] != owner {
			t.Fatalf("wrong follow target: %v", next.Tags)
		}
		base = next
		return nostrx.PublishResult{Results: []nostrx.PublishRelayResult{{Accepted: true}}}, nil
	}
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				run(sub)
			}
			return
		}
		_, next := m.Update(msg)
		run(next)
	}
	frame := func() string { return ansi.Strip(m.View().Content) }
	click := func(text string) {
		t.Helper()
		for y, line := range strings.Split(frame(), "\n") {
			if before, _, ok := strings.Cut(line, text); ok {
				_, cmd := m.Update(tea.MouseClickMsg{X: ansi.StringWidth(before) + 1, Y: y, Button: tea.MouseLeft})
				run(cmd)
				return
			}
		}
		t.Fatalf("missing %q: %s", text, frame())
	}
	run(pressKey(m, 'a', 0))
	for _, width := range []int{28, 48, 62, 80, 160} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 36})
		if !strings.Contains(frame(), "Follows you") || !strings.Contains(frame(), "[ Follow ]") {
			t.Fatalf("profile controls missing at width %d: %s", width, frame())
		}
		rows := strings.Split(frame(), "\n")[m.bodyTop():]
		name, _, hasName := strings.Cut(rows[1], "Elliot Park")
		status, _, hasStatus := strings.Cut(rows[2], "Follows you")
		if !hasName || !hasStatus || ansi.StringWidth(name) != ansi.StringWidth(status) || !strings.Contains(rows[0], "[ Follow ]") {
			t.Fatalf("expected controls above the name and relationship at width %d: %s", width, frame())
		}
		click("[ Follow ]")
		if m.follow == nil || m.follow.author != owner {
			t.Fatal("wrong profile action")
		}
		click("Esc Cancel")
		if m.follow != nil {
			t.Fatal("click did not cancel")
		}
	}
	click("[o links]")
	if m.current.screen != links || m.selected().body != "https://example.org" {
		t.Fatal("profile links button missed")
	}
	pressKey(m, 'h', 0)
	click("[Enter IDs]")
	if m.current.screen != identifiers || m.selected().body != nostrx.EncodeNPub(owner) {
		t.Fatal("profile IDs button missed")
	}
	pressKey(m, 'h', 0)
	pressKey(m, 'j', 0)
	if m.selected().author != other {
		t.Fatal("expected a different note author")
	}
	run(pressKey(m, 'F', 0))
	if !strings.Contains(frame(), "Follow Elliot Park") {
		t.Fatal("confirmation did not name profile owner", frame())
	}
	click("Confirm follow")
	if !strings.Contains(frame(), "Mutual follow") || !strings.Contains(frame(), "[ Unfollow ]") {
		t.Fatal("profile did not refresh", frame())
	}
	click("[ Unfollow ]")
	pressKey(m, tea.KeyEscape, 0)
	run(pressKey(m, 'p', 0))
	if !strings.Contains(frame(), "Your account") || strings.Contains(frame(), "[ Unfollow ]") || pressKey(m, 'F', 0) != nil {
		t.Fatal("own profile offered a follow action")
	}
}

func TestSidebarFollowRoundTrip(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 35})
	friend := &signingKey{nostr.Generate()}
	existing := nostr.Generate().Public().Hex()
	target := friend.pubkey()
	now := int64(nostr.Now())
	initial := signedList(t, m.signer, now, nostr.Tags{{"p", existing, "wss://friends.example", "Alex"}, {"t", "photography"}, {"client", "other"}})
	var mu sync.Mutex
	var published []nostrx.Event
	// Keep returning the older relay snapshot to exercise fast consecutive
	// edits before replication catches up with the first accepted write.
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		var frame []json.RawMessage
		if err := wsjson.Read(ctx, ws, &frame); err != nil || len(frame) < 2 {
			t.Errorf("bad frame: %v", err)
			return
		}
		switch string(frame[0]) {
		case `"REQ"`:
			var sub string
			if json.Unmarshal(frame[1], &sub) != nil || !strings.Contains(string(frame[2]), initial.PubKey) {
				t.Error("wrong contact filter")
				return
			}
			wsjson.Write(ctx, ws, []any{"EVENT", sub, initial})
			wsjson.Write(ctx, ws, []any{"EOSE", sub})
		case `"EVENT"`:
			var ev nostrx.Event
			if json.Unmarshal(frame[1], &ev) != nil || nostrx.ValidateSignedEvent(ev) != nil || ev.Kind != 3 || ev.PubKey != initial.PubKey {
				t.Error("invalid publication")
				return
			}
			mu.Lock()
			published = append(published, ev)
			mu.Unlock()
			wsjson.Write(ctx, ws, []any{"OK", ev.ID, true, ""})
		default:
			t.Error("unexpected relay operation")
		}
		ws.Read(ctx)
	}))
	defer relay.Close()
	core, err := apprun.StartCore(t.Context(), config.Config{DBPath: filepath.Join(t.TempDir(), "contacts.sqlite"), RequestTimeout: 3 * time.Second, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	m.viewer.Relays = []string{"ws" + strings.TrimPrefix(relay.URL, "http")}
	m.readFollows = core.App.FollowListForWrite
	m.publishFollows = core.App.PublishFollowList
	m.graph.lookup = core.App.CachedConnections
	other := signedList(t, friend, now, nostr.Tags{{"p", m.viewer.Pubkey}})
	old := signedList(t, m.signer, now-100, nostr.Tags{{"t", "outdated"}})
	if _, err := core.Store.SaveEvents(t.Context(), []nostrx.Event{other, old}); err != nil {
		t.Fatal(err)
	}
	m.current.route = route{screen: conversation, key: initial.ID}
	m.accept(loaded{id: m.request, doc: document{items: []item{{author: target, title: "Jordan", note: true}}}})
	run := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			t.Fatal("missing command")
		}
		m.Update(cmd())
	}
	run(m.scheduleConnections())
	frame := func() string { return strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ") }
	if !strings.Contains(frame(), "Author Follows you") || !strings.Contains(frame(), "[ Follow ]") {
		t.Fatal(frame())
	}
	click := func(row int) tea.Cmd {
		_, cmd := m.Update(tea.MouseClickMsg{X: m.bodyLeft() + m.columns() + rightInset + 4, Y: row, Button: tea.MouseLeft})
		return cmd
	}
	// Read the latest signed event, but do not write on a canceled action.
	run(click(m.height - 1))
	if !strings.Contains(frame(), "Confirm follow") {
		t.Fatal(frame())
	}
	pressKey(m, tea.KeyEscape, 0)
	mu.Lock()
	n := len(published)
	mu.Unlock()
	if n != 0 || m.follow != nil {
		t.Fatal("cancel published a change")
	}
	for i := 0; i < 2; i++ {
		run(pressKey(m, 'F', 0))
		var send tea.Cmd
		if i == 0 {
			send = click(m.height - 2)
		} else {
			send = pressKey(m, tea.KeyEnter, 0)
		}
		if send == nil || m.confirmFollow() != nil {
			t.Fatal("missing or duplicate publish")
		}
		_, refresh := m.Update(send())
		run(refresh)
		mu.Lock()
		got := append([]nostrx.Event(nil), published...)
		mu.Unlock()
		if len(got) != i+1 {
			t.Fatalf("published %d times: %s", len(got), frame())
		}
		event := got[i]
		want := initial.Tags
		if i == 0 {
			want = append(want, []string{"p", target})
		}
		if !reflect.DeepEqual(event.Tags, want) || event.Content != initial.Content || event.CreatedAt <= now+int64(i) {
			t.Fatalf("wrong list after change %d: %+v", i, event)
		}
		rel, err := core.Store.FollowRelationship(t.Context(), m.viewer.Pubkey, target)
		if err != nil || rel.YouFollow != (i == 0) || !rel.FollowsYou || strings.Contains(frame(), "[ Unfollow ]") != (i == 0) {
			t.Fatalf("incorrect cached relationship: %+v %v %s", rel, err, frame())
		}
	}
	// A newer event arrived between preparing and confirming a change.
	run(pressKey(m, 'F', 0))
	newer := signedList(t, m.signer, now+10, nostr.Tags{{"p", existing}, {"t", "keep"}})
	if err := core.Store.SaveEvent(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	run(pressKey(m, tea.KeyEnter, 0))
	mu.Lock()
	defer mu.Unlock()
	if len(published) != 2 || !strings.Contains(frame(), "follow list changed") {
		t.Fatal("overwrote another client's update", frame())
	}
}

func TestFollowListGuards(t *testing.T) {
	viewer := &signingKey{nostr.Generate()}
	author := nostr.Generate().Public().Hex()
	f := &followAction{viewer: viewer.pubkey(), author: author}
	added, err := signFollowChange(viewer, f)
	if err != nil || len(added.Tags) != 1 || added.Tags[0][1] != author {
		t.Fatal("could not create first list", err)
	}
	base := signedList(t, viewer, int64(nostr.Now()), nostr.Tags{{"p", author}, {"p", strings.ToUpper(author), "", "friend"}})
	f.base, f.remove = &base, true
	empty, err := signFollowChange(viewer, f)
	if err != nil || len(empty.Tags) != 0 || nostrx.ValidateSignedEvent(empty) != nil {
		t.Fatal("last contact removal failed", err)
	}
	base.Content = "tampered"
	if _, err := signFollowChange(viewer, f); err == nil {
		t.Fatal("accepted tampered contact list")
	}
	f.base = nil
	f.remove = false
	f.author = f.viewer
	if _, err := signFollowChange(viewer, f); err == nil {
		t.Fatal("accepted self-follow")
	}
}

func TestFollowCheckStaysOnSelectedAuthor(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	m.Update(tea.WindowSizeMsg{Width: 150, Height: 23})
	m.current.route = route{screen: conversation, key: "1"}
	m.accept(loaded{id: m.request, doc: threadDocument(sampleDiscussion(t, 1, 0, 1))})
	m.readFollows = func(ctx context.Context, v httpx.Viewer) (*nostrx.Event, error) { return nil, nil }
	m.publishFollows = func(context.Context, httpx.Viewer, string, nostrx.Event, nostrx.AuthSigner) (nostrx.PublishResult, error) {
		t.Fatal("unexpected publish")
		return nostrx.PublishResult{}, nil
	}
	check := pressKey(m, 'F', 0)
	pressKey(m, 'j', 0)
	m.Update(check())
	if m.follow != nil || m.current.index != 1 {
		t.Fatal("late result followed the cursor")
	}
	m.Update(pressKey(m, 'F', 0)())
	if !strings.Contains(ansi.Strip(m.View().Content), "Create a new public list") {
		t.Fatal("missing first-list warning")
	}
	pressKey(m, tea.KeyEscape, 0)
	m.lock()
	pressKey(m, 'F', 0)
	if !m.account || m.follow != nil {
		t.Fatal("read-only session attempted to edit follows")
	}
}

func TestFollowListEmptyRequiresCompleteRead(t *testing.T) {
	key := &signingKey{nostr.Generate()}
	bad := signedList(t, key, int64(nostr.Now()), nostr.Tags{{"p", testKey}})
	bad.Content = "modified"
	for _, mode := range []string{"closed", "tampered", "empty"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				var frame []json.RawMessage
				var sub string
				if wsjson.Read(ctx, ws, &frame) != nil || len(frame) < 2 || json.Unmarshal(frame[1], &sub) != nil {
					return
				}
				switch mode {
				case "closed":
					wsjson.Write(ctx, ws, []any{"CLOSED", sub, "unsupported"})
				case "tampered":
					wsjson.Write(ctx, ws, []any{"EVENT", sub, bad})
					wsjson.Write(ctx, ws, []any{"EOSE", sub})
				case "empty":
					wsjson.Write(ctx, ws, []any{"EOSE", sub})
				}
				ws.Read(ctx)
			}))
			defer srv.Close()
			got, err := nostrx.NewClient(nil, time.Second).ReadFollowList(t.Context(), []string{"ws" + strings.TrimPrefix(srv.URL, "http")}, key.pubkey())
			if got != nil || (err == nil) != (mode == "empty") {
				t.Fatal("unsafe result", got, err)
			}
		})
	}
}
