package apprun

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"

	nostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// The server holds all responses until the first thread read has returned.
// Both the reply graph and profile metadata start cold.
func TestCoreThreadShowsCachedNoteWhileRelayIsBlocked(t *testing.T) {
	now := nostr.Timestamp(time.Now().Unix() - 30)
	root := nostr.Event{Kind: nostr.KindTextNote, CreatedAt: now, Content: "Already in the feed"}
	if err := root.Sign(nostr.Generate()); err != nil {
		t.Fatal(err)
	}
	reply := nostr.Event{Kind: nostr.KindTextNote, CreatedAt: now + 1, Content: "From a slow relay",
		Tags: nostr.Tags{{"e", root.ID.Hex(), "", "root"}}}
	if err := reply.Sign(nostr.Generate()); err != nil {
		t.Fatal(err)
	}
	unblock, release := context.WithCancel(t.Context())
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var req []json.RawMessage
		if wsjson.Read(r.Context(), c, &req) != nil || len(req) < 3 {
			return
		}
		var op, id string
		var filter map[string]json.RawMessage
		if json.Unmarshal(req[0], &op) != nil || op != "REQ" || json.Unmarshal(req[1], &id) != nil || json.Unmarshal(req[2], &filter) != nil {
			return
		}
		<-unblock.Done()
		var targets []string
		var kinds []int
		_ = json.Unmarshal(filter["#e"], &targets)
		_ = json.Unmarshal(filter["kinds"], &kinds)
		if slices.Contains(targets, root.ID.Hex()) && slices.Contains(kinds, int(reply.Kind)) {
			_ = wsjson.Write(r.Context(), c, []any{"EVENT", id, reply})
		}
		_ = wsjson.Write(r.Context(), c, []any{"EOSE", id})
	}))
	defer relay.Close()
	defer release()
	relays := []string{"ws" + strings.TrimPrefix(relay.URL, "http")}
	ctx := t.Context()
	core, err := StartCore(ctx, config.Config{DBPath: filepath.Join(t.TempDir(), "events.sqlite"), DefaultRelays: relays,
		MetadataRelays: relays, RequestTimeout: 3 * time.Second, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	if err := core.Store.SaveEvent(ctx, nostrx.Event{ID: root.ID.Hex(), PubKey: root.PubKey.Hex(), CreatedAt: int64(root.CreatedAt), Kind: int(root.Kind), Content: root.Content}); err != nil {
		t.Fatal(err)
	}
	v := httpx.Viewer{Pubkey: root.PubKey.Hex(), Relays: relays}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	done := core.App.BeginForeground()
	initial := core.App.Thread(readCtx, v, root.ID.Hex(), httpx.Page{})
	done()
	release()
	if readCtx.Err() != nil || !initial.Refreshing || initial.Data.SelectedID != root.ID.Hex() || len(initial.Data.Thread.Nodes) != 0 {
		t.Fatalf("first read: err=%v status=%s refreshing=%v selected=%q", readCtx.Err(), initial.Status, initial.Refreshing, initial.Data.SelectedID)
	}
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if saved, _ := core.Store.GetEvent(ctx, reply.ID.Hex()); saved != nil {
			got := core.App.Thread(ctx, v, root.ID.Hex(), httpx.Page{})
			if len(got.Data.Thread.Nodes) == 1 && got.Data.Thread.Nodes[0].Event.ID == reply.ID.Hex() {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background hydration never supplied the reply")
}

// Only the relay fixture listens. The reader starts with an empty database
// and must discover the followed author before it can fetch their note.
func TestCoreFillsColdFeed(t *testing.T) {
	now := nostr.Timestamp(time.Now().Unix() - 30)
	post := nostr.Event{Kind: nostr.KindTextNote, CreatedAt: now, Content: "A first post"}
	if err := post.Sign(nostr.Generate()); err != nil {
		t.Fatal(err)
	}
	follows := nostr.Event{Kind: nostr.KindFollowList, CreatedAt: now, Tags: nostr.Tags{{"p", post.PubKey.Hex()}}}
	if err := follows.Sign(nostr.Generate()); err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		var req []json.RawMessage
		if wsjson.Read(ctx, c, &req) != nil || len(req) < 3 {
			return
		}
		var op, id string
		var filter struct {
			Authors []string
			Kinds   []int
		}
		if json.Unmarshal(req[0], &op) != nil || json.Unmarshal(req[1], &id) != nil {
			return
		}
		if op == "EVENT" {
			t.Error("reader tried to publish")
			return
		}
		if op != "REQ" || json.Unmarshal(req[2], &filter) != nil {
			return
		}
		for _, e := range []nostr.Event{follows, post} {
			if slices.Contains(filter.Authors, e.PubKey.Hex()) && slices.Contains(filter.Kinds, int(e.Kind)) {
				_ = wsjson.Write(ctx, c, []any{"EVENT", id, e})
			}
		}
		_ = wsjson.Write(ctx, c, []any{"EOSE", id})
	}))
	t.Cleanup(relay.Close)
	relays := []string{"ws" + strings.TrimPrefix(relay.URL, "http")}
	cfg := config.Config{DBPath: filepath.Join(t.TempDir(), "events.sqlite"), Addr: "invalid", DefaultRelays: relays,
		MetadataRelays: relays, RequestTimeout: time.Second, DiskPressurePercent: 100}
	core, err := StartCore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	viewer := httpx.Viewer{Pubkey: follows.PubKey.Hex(), Relays: relays, WoT: httpx.WebOfTrust{Depth: 1}}
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		done := core.App.BeginForeground()
		page := core.App.RecentFeed(t.Context(), viewer, httpx.Page{})
		done()
		if len(page.Feed) > 0 && page.Feed[0].ID == post.ID.Hex() {
			return
		}
		time.Sleep(220 * time.Millisecond)
	}
	t.Fatal("followed note did not arrive from the relay")
}
