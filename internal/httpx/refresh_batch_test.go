package httpx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fnostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"ptxt-nstr/internal/nostrx"
)

// Serve one batch and record exactly which authors the client requested.
func batchTestRelay(t *testing.T, events []fnostr.Event) (string, <-chan []string) {
	t.Helper()
	requested := make(chan []string, 4)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		var req []json.RawMessage
		if wsjson.Read(r.Context(), ws, &req) != nil || len(req) < 3 {
			return
		}
		var filter struct{ Authors []string }
		if json.Unmarshal(req[2], &filter) != nil {
			return
		}
		select {
		case requested <- filter.Authors:
		default:
			return
		}
		for _, ev := range events {
			if wsjson.Write(r.Context(), ws, []any{"EVENT", req[1], ev}) != nil {
				return
			}
		}
		_ = wsjson.Write(r.Context(), ws, []any{"EOSE", req[1]})
		_, _, _ = ws.Read(r.Context())
	}))
	t.Cleanup(relay.Close)
	return "ws" + strings.TrimPrefix(relay.URL, "http"), requested
}

func TestRecentFeedWaitsForOlderRelayPage(t *testing.T) {
	s, st := newTestServer(t, testServerOptions{requestTimeout: 3 * time.Second, relayTimeout: 2 * time.Second})
	ctx := t.Context()
	older := fnostr.Event{Kind: nostrx.KindTextNote, CreatedAt: fnostr.Now() - 60, Content: "older"}
	if err := older.Sign(fnostr.Generate()); err != nil {
		t.Fatal(err)
	}
	relay, _ := batchTestRelay(t, []fnostr.Event{older})
	viewer := strings.Repeat("a", 64)
	saveTestFollowList(t, st, viewer, []string{older.PubKey.Hex()}, time.Now().Unix()-120)
	st.MarkRefreshed(ctx, "author", viewer)
	v := Viewer{Pubkey: viewer, Relays: []string{relay}}
	page := Page{Cursor: time.Now().Unix(), CursorID: strings.Repeat("f", 64)}
	data := s.RecentFeed(ctx, v, page)
	if len(data.Feed) != 1 || data.Feed[0].ID != older.ID.Hex() {
		t.Fatalf("expected an uncached note from the relay, got %v", data.Feed)
	}
}

func TestBatchRefreshUsesAuthorHintOnlyForMissingProfile(t *testing.T) {
	s, st := newTestServer(t, testServerOptions{relayTimeout: 3 * time.Second})
	ctx := t.Context()
	profiles := make([]fnostr.Event, 2)
	for i := range profiles {
		profiles[i] = fnostr.Event{CreatedAt: fnostr.Now(), Kind: nostrx.KindProfileMetadata, Content: `{"name":"member"}`}
		if err := profiles[i].Sign(fnostr.Generate()); err != nil {
			t.Fatal(err)
		}
	}
	common, primary := batchTestRelay(t, profiles[:1])
	extra, fallback := batchTestRelay(t, profiles[1:])
	first, second := profiles[0].PubKey.Hex(), profiles[1].PubKey.Hex()
	err := st.SaveEvent(ctx, nostrx.Event{ID: strings.Repeat("a", 64), PubKey: second, CreatedAt: 100, Kind: nostrx.KindRelayListMetadata, Tags: [][]string{{"r", extra, "write"}}})
	if err != nil {
		t.Fatal(err)
	}
	s.refreshAuthorsBatchWithTTL(ctx, []string{first, second}, []string{common}, time.Minute)
	if len(primary) != 1 || len(<-primary) != 2 {
		t.Fatal("expected one shared metadata request")
	}
	if len(fallback) != 1 {
		t.Fatal("missing targeted metadata request")
	}
	if got := <-fallback; len(got) != 1 || got[0] != second {
		t.Fatalf("unexpected authors at individual relay: %v", got)
	}
	for _, ev := range profiles {
		if p := s.CachedProfile(ctx, ev.PubKey.Hex()); p.EventID != ev.ID.Hex() {
			t.Fatal("profile not cached")
		}
	}
}

func TestFullReactionBatchKeepsUnseenNoteEligible(t *testing.T) {
	s, st := newTestServer(t, testServerOptions{relayTimeout: 3 * time.Second})
	ctx := t.Context()
	active, quiet := strings.Repeat("1", 64), strings.Repeat("2", 64)
	events := make([]fnostr.Event, 80)
	signer := fnostr.Generate()
	for i := range events {
		events[i] = fnostr.Event{CreatedAt: fnostr.Now(), Kind: nostrx.KindReaction, Tags: fnostr.Tags{{"e", active}, {"nonce", fmt.Sprint(i)}}, Content: "+"}
		if err := events[i].Sign(signer); err != nil {
			t.Fatal(err)
		}
	}
	relay, _ := batchTestRelay(t, events)
	s.refreshReactionsForNotesBatch(ctx, []string{active, quiet}, []string{relay})
	if st.ShouldRefresh(ctx, "noteReactions", active, time.Minute) || !st.ShouldRefresh(ctx, "noteReactions", quiet, time.Minute) {
		t.Fatal("only the note covered by the full reaction batch should be fresh")
	}
}
