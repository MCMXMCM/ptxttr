package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"ptxt-nstr/internal/nostrx"
)

func countTagRows(t *testing.T, ctx context.Context, st *Store, eventID string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE event_id = ?`, eventID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// orphanTagRows saves a note with tags and deletes the event with foreign keys
// off, reproducing deletes that ran on pooled connections before the
// connection hook enabled cascades.
func orphanTagRows(t *testing.T, ctx context.Context, st *Store, id string) {
	t.Helper()
	mustSaveEvent(t, ctx, st, event(id, "erin", 50, nostrx.KindTextNote, [][]string{{"e", "root"}, {"p", "alice"}}))
	conn, err := st.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	if got := countTagRows(t, ctx, st, id); got != 2 {
		t.Fatalf("orphan tag rows for %q = %d, want 2", id, got)
	}
}

func TestFollowAndMuteListsStoreNoTagRows(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)

	dave := strings.Repeat("d", 64) // mute projections keep only valid pubkeys
	follow := event("follow", "alice", 10, nostrx.KindFollowList, [][]string{{"p", "bob"}, {"p", "carol"}, {"t", "nostr"}})
	mute := event("mute", "alice", 11, nostrx.KindMuteList, [][]string{{"p", dave}, {"word", "spam"}})
	note := event("note", "bob", 12, nostrx.KindTextNote, [][]string{{"e", "root"}, {"t", "nostr"}})
	for _, ev := range []nostrx.Event{follow, mute, note} {
		mustSaveEvent(t, ctx, st, ev)
	}

	for id, want := range map[string]int{"follow": 0, "mute": 0, "note": 2} {
		if got := countTagRows(t, ctx, st, id); got != want {
			t.Fatalf("tag rows for %q = %d, want %d", id, got, want)
		}
	}
	followers, err := st.FollowerPubkeys(ctx, "carol", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(followers, []string{"alice"}) {
		t.Fatalf("followers of carol = %#v, want alice", followers)
	}
	muted, err := st.MutedPubkeys(ctx, "alice", nostrx.MaxMuteListTagRows)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(muted, []string{dave}) {
		t.Fatalf("muted by alice = %#v, want dave", muted)
	}
	latest, err := st.LatestReplaceable(ctx, "alice", nostrx.KindFollowList)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil || len(latest.Tags) != 3 {
		t.Fatalf("latest follow list = %#v, want raw tags intact", latest)
	}
}

func TestSweepStaleTagsRemovesOrphanedAndListTagRows(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)

	mustSaveEvent(t, ctx, st, event("live", "bob", 1, nostrx.KindTextNote, [][]string{{"e", "root"}, {"t", "nostr"}}))
	mustSaveEvent(t, ctx, st, event("follow", "alice", 2, nostrx.KindFollowList, [][]string{{"p", "bob"}}))
	mustSaveEvent(t, ctx, st, event("mute", "alice", 3, nostrx.KindMuteList, [][]string{{"p", "dave"}}))
	// Rows older builds wrote for follow and mute lists.
	for _, row := range [][]any{{"follow", 0, "p", "bob"}, {"mute", 0, "p", "dave"}} {
		if _, err := st.db.ExecContext(ctx, `INSERT INTO tags(event_id, idx, name, value) VALUES (?, ?, ?, ?)`, row...); err != nil {
			t.Fatal(err)
		}
	}
	orphanTagRows(t, ctx, st, "gone")

	// One two-row window per call walks the table across several calls.
	var deleted int64
	for calls := 0; ; calls++ {
		if calls > 10 {
			t.Fatal("sweep did not finish a full pass")
		}
		n, err := st.sweepStaleTags(ctx, 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		deleted += n
		if doneAt, _ := st.appMetaInt64(ctx, tagSweepDoneAtKey); doneAt > 0 {
			break
		}
	}
	if deleted != 4 {
		t.Fatalf("deleted = %d, want 4 (2 list rows + 2 orphan rows)", deleted)
	}
	for id, want := range map[string]int{"live": 2, "follow": 0, "mute": 0, "gone": 0} {
		if got := countTagRows(t, ctx, st, id); got != want {
			t.Fatalf("tag rows for %q = %d, want %d", id, got, want)
		}
	}
	if cursor, _ := st.appMetaInt64(ctx, tagSweepCursorKey); cursor != 0 {
		t.Fatalf("cursor after full pass = %d, want 0", cursor)
	}
	if followers, _ := st.FollowerPubkeys(ctx, "bob", 10); !slices.Equal(followers, []string{"alice"}) {
		t.Fatalf("followers of bob = %#v, want follow_edges untouched", followers)
	}

	// A finished pass rests until tagSweepRest elapses.
	orphanTagRows(t, ctx, st, "gone-later")
	if n, err := st.sweepStaleTags(ctx, 2, 16); err != nil || n != 0 {
		t.Fatalf("sweep during rest = (%d, %v), want (0, nil)", n, err)
	}
	restEnded := time.Now().Add(-tagSweepRest - time.Minute).Unix()
	if err := st.SetAppMeta(ctx, tagSweepDoneAtKey, strconv.FormatInt(restEnded, 10)); err != nil {
		t.Fatal(err)
	}
	if n, err := st.sweepStaleTags(ctx, 2, 16); err != nil || n != 2 {
		t.Fatalf("sweep after rest = (%d, %v), want (2, nil)", n, err)
	}
}

func TestPruneAsyncSweepsStaleTags(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	orphanTagRows(t, ctx, st, "gone")

	// A cap far above the row count prunes no events; the sweep still runs.
	st.SetEventRetention(1000)
	mustSaveEvent(t, ctx, st, event("trigger", "alice", 100, nostrx.KindTextNote, nil))

	deadline := time.Now().Add(2 * time.Second)
	for countTagRows(t, ctx, st, "gone") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("orphaned tag rows remain after the first-write prune pass")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var events int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("events = %d, want 1", events)
	}
}
