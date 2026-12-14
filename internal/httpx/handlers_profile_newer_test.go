package httpx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/nostrx"
)

func TestSignedInProfileColdPostsFinishInFirstDocument(t *testing.T) {
	srv, st := newTestServer(t, testServerOptions{relayTimeout: time.Second})
	note := signedMutationEvent(t, nostrx.KindTextNote, "first post from relay", nil)
	if err := st.SaveEvent(context.Background(), nostrx.Event{
		ID: testEventID("reply", note.PubKey), Kind: nostrx.KindTextNote,
		PubKey: note.PubKey, CreatedAt: note.CreatedAt, Tags: [][]string{{"e", note.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	relay := newRelayWithEvents(t, []nostrx.Event{note})
	defer relay.Close()
	req := httptest.NewRequest(http.MethodGet, "/u/"+note.PubKey, nil)
	markTestRequestLoggedIn(req)
	req.Header.Set(headerRelays, wsURL(relay.URL))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="note-`+note.ID+`"`) ||
		strings.Contains(rec.Body.String(), `data-retro-loader-type="profile-posts"`) {
		t.Fatalf("cold signed-in profile did not render relay post in first response (HTTP %d)", rec.Code)
	}
}

func TestSignedInProfileWithoutPostsReturnsEmptyState(t *testing.T) {
	srv, _ := testServer(t)
	req := httptest.NewRequest(http.MethodGet, "/u/"+strings.Repeat("e", 64), nil)
	markTestRequestLoggedIn(req)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "No cached posts found yet.") ||
		!strings.Contains(body, "Check again") || strings.Contains(body, `data-retro-loader-type="profile-posts"`) ||
		!strings.Contains(body, `hidden data-has-more="0"`) {
		t.Fatalf("signed-in profile without posts did not settle (HTTP %d)", rec.Code)
	}
}

func TestProfilePostsPagePaginatesPastRecentReplies(t *testing.T) {
	srv, st := testServer(t)
	ctx := context.Background()
	author := strings.Repeat("d", 64)
	events := make([]nostrx.Event, 0, 330)
	for i := 0; i < 330; i++ {
		ev := nostrx.Event{ID: fmt.Sprintf("%064x", i+1), Kind: nostrx.KindTextNote, PubKey: author, CreatedAt: 100}
		if i >= 30 {
			ev.Tags = [][]string{{"e", strings.Repeat("b", 64)}}
		}
		events = append(events, ev)
	}
	if _, err := st.SaveEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	for _, storeOnly := range []bool{true, false} {
		first, more := srv.profileTimelinePage(ctx, author, "posts", 0, "", 25, nil, storeOnly)
		if len(first) != 25 || !more || first[0].ID != events[29].ID || first[24].ID != events[5].ID {
			t.Fatalf("storeOnly=%t: unexpected first page (%d posts, more=%t)", storeOnly, len(first), more)
		}
		next, _ := srv.profileTimelinePage(ctx, author, "posts", first[24].CreatedAt, first[24].ID, 25, nil, storeOnly)
		if len(next) != 5 || next[0].ID != events[4].ID || next[4].ID != events[0].ID {
			t.Fatalf("storeOnly=%t: unexpected second page (%d posts)", storeOnly, len(next))
		}
	}
}
