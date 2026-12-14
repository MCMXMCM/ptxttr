package httpx

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

func TestDefaultSeedGuestFeedSnapshotReadyRequiresNonSeedAuthor(t *testing.T) {
	seed := fmt.Sprintf("%064x", 1)
	other := fmt.Sprintf("%064x", 2)
	resolved := requestAuthors{
		allAuthors:      []string{other, seed},
		wotViewerPubkey: seed,
		loggedOut:       true,
		wotEnabled:      true,
	}
	seedOnly := &FeedPageData{
		Feed: []nostrx.Event{
			{ID: strings.Repeat("a", 64), PubKey: seed, Kind: nostrx.KindTextNote, Content: "seed only"},
		},
	}
	if defaultSeedGuestFeedAuthorsReady(seedOnly.Feed, resolved) {
		t.Fatal("expected seed-only guest snapshot to be rejected")
	}

	expanded := &FeedPageData{
		Feed: []nostrx.Event{
			{ID: strings.Repeat("b", 64), PubKey: seed, Kind: nostrx.KindTextNote, Content: "seed"},
			{ID: strings.Repeat("c", 64), PubKey: other, Kind: nostrx.KindTextNote, Content: "frontier"},
		},
	}
	if !defaultSeedGuestFeedAuthorsReady(expanded.Feed, resolved) {
		t.Fatal("expected guest snapshot with frontier author notes to be accepted")
	}
}

func TestMergePersistedDefaultSeedGuestFeedIntoShellRejectsSeedOnlySnapshot(t *testing.T) {
	srv, st := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	req := srv.canonicalDefaultLoggedOutGuestFeedRequest()
	seed, err := nostrx.DecodeIdentifier(defaultLoggedOutWOTSeedNPub)
	if err != nil {
		t.Fatalf("DecodeIdentifier() error = %v", err)
	}
	snap := &store.DefaultSeedGuestFeedSnapshot{
		RelaysHash: hashStringSlice(req.Relays),
		Feed: []nostrx.Event{
			{ID: strings.Repeat("d", 64), PubKey: seed, Kind: nostrx.KindTextNote, Content: "seed only"},
		},
		ComputedAtUnix: time.Now().Unix(),
	}
	if err := st.SaveEvent(ctx, snap.Feed[0]); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDefaultSeedGuestFeedSnapshot(ctx, snap); err != nil {
		t.Fatalf("SetDefaultSeedGuestFeedSnapshot() error = %v", err)
	}
	data := &FeedPageData{}
	if srv.mergePersistedDefaultSeedGuestFeedIntoShell(ctx, data, req) {
		t.Fatal("expected seed-only persisted guest snapshot to be rejected")
	}
	if len(data.Feed) != 0 {
		t.Fatalf("expected empty feed after rejecting seed-only snapshot, got %d events", len(data.Feed))
	}
}

func TestViewerCrawlerPerTickTimeout(t *testing.T) {
	t.Parallel()
	if got := viewerCrawlerPerTickTimeout(3500*time.Millisecond, 0); got != 2*time.Minute {
		t.Fatalf("viewerCrawlerPerTickTimeout(3.5s,0) = %v, want 2m", got)
	}
	long := 3 * time.Minute
	got := viewerCrawlerPerTickTimeout(long, 0)
	want := requestTimeout(long)
	if got != want {
		t.Fatalf("viewerCrawlerPerTickTimeout(3m,0) = %v, want %v (no floor when above 2m)", got, want)
	}
	// Larger batches need extra budget so the tick does not cancel mid-loop.
	withAuthors := viewerCrawlerPerTickTimeout(3500*time.Millisecond, 20)
	wantFloor := 2*time.Minute + 20*viewerCrawlerPerAuthorTimeoutBudget
	if withAuthors != wantFloor {
		t.Fatalf("viewerCrawlerPerTickTimeout(3.5s,20) = %v, want %v", withAuthors, wantFloor)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
