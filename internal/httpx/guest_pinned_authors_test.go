package httpx

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/nostrx"

	fnostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
)

func TestRefreshPinnedGuestAuthorsFetchesNonDirectPinnedNote(t *testing.T) {
	srv, st := newTestServer(t, testServerOptions{relayTimeout: 500 * time.Millisecond})
	ctx := context.Background()

	secret := fnostr.Generate()
	note := fnostr.Event{
		CreatedAt: fnostr.Timestamp(time.Now().Unix()),
		Kind:      fnostr.Kind(nostrx.KindTextNote),
		Content:   "non-direct pinned profile note",
	}
	if err := note.Sign(secret); err != nil {
		t.Fatalf("Sign() note error = %v", err)
	}
	author := note.PubKey.Hex()

	hintedRelay := filteredRelayWithEvents(t, []nostrx.Event{fnostrToNostrxEvent(note)})
	defer hintedRelay.Close()
	hintedRelayURL := wsURL(hintedRelay.URL)
	relayList := fnostr.Event{
		CreatedAt: fnostr.Timestamp(time.Now().Unix()),
		Kind:      fnostr.Kind(nostrx.KindRelayListMetadata),
		Tags:      fnostr.Tags{{"r", hintedRelayURL, "write"}},
	}
	if err := relayList.Sign(secret); err != nil {
		t.Fatalf("Sign() relay list error = %v", err)
	}
	defaultRelay := filteredRelayWithEvents(t, []nostrx.Event{fnostrToNostrxEvent(relayList)})
	defer defaultRelay.Close()
	defaultRelayURL := wsURL(defaultRelay.URL)
	srv.cfg.DefaultRelays = []string{defaultRelayURL}
	srv.cfg.MetadataRelays = []string{defaultRelayURL}

	if got := srv.refreshPinnedGuestAuthors(ctx, strings.Repeat("a", 64), []string{author}, time.Now()); got != 1 {
		t.Fatalf("refreshPinnedGuestAuthors() = %d, want 1", got)
	}
	stored, err := st.GetEvent(ctx, note.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.Content != note.Content {
		t.Fatalf("pinned profile note was not cached: %#v", stored)
	}
}

func filteredRelayWithEvents(t *testing.T, events []nostrx.Event) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
		ctx := context.Background()
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var envelope []json.RawMessage
		if err := json.Unmarshal(msg, &envelope); err != nil || len(envelope) < 3 {
			return
		}
		var subID string
		if err := json.Unmarshal(envelope[1], &subID); err != nil {
			return
		}
		var filter struct {
			Authors []string `json:"authors"`
			Kinds   []int    `json:"kinds"`
			Since   int64    `json:"since"`
			Until   int64    `json:"until"`
		}
		_ = json.Unmarshal(envelope[2], &filter)
		authorOK := func(pubkey string) bool {
			if len(filter.Authors) == 0 {
				return true
			}
			for _, author := range filter.Authors {
				if author == pubkey {
					return true
				}
			}
			return false
		}
		kindOK := func(kind int) bool {
			if len(filter.Kinds) == 0 {
				return true
			}
			for _, k := range filter.Kinds {
				if k == kind {
					return true
				}
			}
			return false
		}
		for _, event := range events {
			if !authorOK(event.PubKey) || !kindOK(event.Kind) {
				continue
			}
			if filter.Since > 0 && event.CreatedAt < filter.Since {
				continue
			}
			if filter.Until > 0 && event.CreatedAt > filter.Until {
				continue
			}
			encoded, err := json.Marshal(event)
			if err != nil {
				continue
			}
			message := fmt.Sprintf(`["EVENT",%q,%s]`, subID, string(encoded))
			_ = conn.Write(ctx, websocket.MessageText, []byte(message))
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`["EOSE",%q]`, subID)))
	}))
}
