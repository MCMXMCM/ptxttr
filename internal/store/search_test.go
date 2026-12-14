package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/nostrx"
)

func TestPrepareSearch(t *testing.T) {
	query := PrepareSearch("  Nostr!!! lightning, wallet  ")
	if query.Empty() {
		t.Fatal("query.Empty() = true, want false")
	}
	if query.Normalized != "nostr lightning wallet" {
		t.Fatalf("normalized = %q, want %q", query.Normalized, "nostr lightning wallet")
	}
	if query.Match != "nostr* AND lightning* AND wallet*" {
		t.Fatalf("match = %q, want %q", query.Match, "nostr* AND lightning* AND wallet*")
	}
}

func TestPrepareSearchRejectsEmptyAfterFiltering(t *testing.T) {
	query := PrepareSearch(" a # % !")
	if !query.Empty() {
		t.Fatalf("query.Empty() = false, want true (normalized=%q)", query.Normalized)
	}
}

func TestPrepareSearchCapsLengthAndTokenCount(t *testing.T) {
	raw := strings.Repeat("abcd ", 20)
	query := PrepareSearch(raw)
	if query.Empty() {
		t.Fatal("query.Empty() = true, want false")
	}
	parts := strings.Fields(query.Normalized)
	if len(parts) != 1 {
		t.Fatalf("token dedupe mismatch: got %d tokens (%q), want 1 token", len(parts), query.Normalized)
	}

	raw = "one two three four five six seven eight nine ten"
	query = PrepareSearch(raw)
	if query.Empty() {
		t.Fatal("query.Empty() = true, want false")
	}
	parts = strings.Fields(query.Normalized)
	if len(parts) != 6 {
		t.Fatalf("token cap = %d, want 6 (%q)", len(parts), query.Normalized)
	}
}

func TestPrepareSearchSupportsUnicodeLetters(t *testing.T) {
	query := PrepareSearch("  Café 日本語 cafe  ")
	if query.Empty() {
		t.Fatal("query.Empty() = true, want false")
	}
	if query.Normalized != "café 日本語 cafe" {
		t.Fatalf("normalized = %q, want %q", query.Normalized, "café 日本語 cafe")
	}
}

func TestSearchNoteSummariesPaginationIsConsistent(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	author := strings.Repeat("a", 64)
	// Deliberately vary term frequency so bm25 rank would disagree with created_at.
	notes := []nostrx.Event{
		{ID: strings.Repeat("1", 64), PubKey: author, CreatedAt: 100, Kind: nostrx.KindTextNote, Content: "bitcoin bitcoin bitcoin bitcoin", Sig: strings.Repeat("0", 128)},
		{ID: strings.Repeat("2", 64), PubKey: author, CreatedAt: 200, Kind: nostrx.KindTextNote, Content: "casual mention of bitcoin", Sig: strings.Repeat("0", 128)},
		{ID: strings.Repeat("3", 64), PubKey: author, CreatedAt: 300, Kind: nostrx.KindTextNote, Content: "bitcoin bitcoin", Sig: strings.Repeat("0", 128)},
		{ID: strings.Repeat("4", 64), PubKey: author, CreatedAt: 400, Kind: nostrx.KindTextNote, Content: "single bitcoin note", Sig: strings.Repeat("0", 128)},
	}
	for _, ev := range notes {
		mustSaveEvent(t, ctx, st, ev)
	}
	var seen []string
	var before int64
	var beforeID string
	for page := 0; page < 5; page++ {
		res, err := st.SearchNoteSummaries(ctx, SearchNotesQuery{
			Text:     PrepareSearch("bitcoin"),
			Kinds:    []int{nostrx.KindTextNote},
			Before:   before,
			BeforeID: beforeID,
			Limit:    2,
		})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, ev := range res.Events {
			seen = append(seen, ev.ID)
		}
		if !res.HasMore {
			break
		}
		before = res.NextCreatedAt
		beforeID = res.NextID
	}
	if len(seen) != 4 {
		t.Fatalf("got %d paginated search results (%v), want all 4 without skips", len(seen), seen)
	}
	wantOrder := []string{strings.Repeat("4", 64), strings.Repeat("3", 64), strings.Repeat("2", 64), strings.Repeat("1", 64)}
	for i, want := range wantOrder {
		if seen[i] != want {
			t.Fatalf("seen[%d] = %s, want %s", i, seen[i], want)
		}
	}
}

func TestCreateShareArtifactPrunesInactiveAndExcessLinks(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	now := time.Now().Unix()
	// One expired link and a full set of active links before the next insert.
	_, err := st.db.ExecContext(ctx, `WITH RECURSIVE links(n) AS (
		SELECT 0 UNION ALL SELECT n+1 FROM links WHERE n < ?
	) INSERT INTO share_artifacts(token, viewer_pubkey, note_id, surface, live_thread_url, payload_json, created_at, last_accessed_at)
		SELECT printf('link-%d',n), '', 'n', 'thread', '/thread/n', '{}', ?, CASE WHEN n=0 THEN 0 ELSE ?+n END FROM links`,
		defaultShareArtifactMaxRows, now, now-defaultShareArtifactMaxRows)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateShareArtifact(ctx, ShareArtifactRecord{Token: "new", NoteID: "n", Surface: "thread", LiveThreadURL: "/thread/n", PayloadJSON: "{}", CreatedAt: now, LastAccessedAt: now}); err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]bool{"link-0": false, "link-1": false, "link-2": true, "new": true} {
		if _, ok, err := st.ShareArtifactByToken(ctx, token); err != nil || ok != want {
			t.Fatalf("ShareArtifactByToken(%q) found=%v err=%v, want found=%v", token, ok, err, want)
		}
	}
}
