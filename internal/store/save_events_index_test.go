package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"ptxt-nstr/internal/nostrx"
)

// legacyFTSInsertTrigger is the per-row trigger that databases created before
// SaveEvents indexed notes itself still carry until migrate drops it.
var legacyFTSInsertTrigger = fmt.Sprintf(`CREATE TRIGGER trg_events_fts_insert AFTER INSERT ON events
	WHEN NEW.kind IN (%d, %d)
	BEGIN
		INSERT INTO events_fts(rowid, content) VALUES (NEW.rowid, NEW.content);
	END`, nostrx.KindTextNote, nostrx.KindRepost)

func hexID(n int) string {
	return fmt.Sprintf("%064x", n)
}

func noteWithContent(n int, author string, kind int, content string) nostrx.Event {
	ev := event(hexID(n), author, int64(1000+n), kind, nil)
	ev.Content = content
	return ev
}

func scanInt(t *testing.T, ctx context.Context, st *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func searchNoteIDs(t *testing.T, ctx context.Context, st *Store, term string) []string {
	t.Helper()
	res, err := st.SearchNoteSummaries(ctx, SearchNotesQuery{
		Text:  PrepareSearch(term),
		Kinds: []int{nostrx.KindTextNote, nostrx.KindRepost},
		Limit: 50,
	})
	if err != nil {
		t.Fatalf("search %q: %v", term, err)
	}
	ids := make([]string, 0, len(res.Events))
	for _, ev := range res.Events {
		ids = append(ids, ev.ID)
	}
	return ids
}

func assertFTSConsistent(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	if _, err := st.db.ExecContext(ctx, `INSERT INTO events_fts(events_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("events_fts integrity check: %v", err)
	}
}

func TestSaveEventsIndexesBatchForSearch(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	author := strings.Repeat("a", 64)
	batch := []nostrx.Event{
		noteWithContent(1, author, nostrx.KindTextNote, "first note about zebras"),
		noteWithContent(2, author, nostrx.KindTextNote, "second note about walruses"),
		noteWithContent(3, author, nostrx.KindRepost, "reposting the zebras"),
		noteWithContent(4, author, nostrx.KindProfileMetadata, `{"name":"zebras fan"}`),
	}
	saved, err := st.SaveEvents(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	if saved != len(batch) {
		t.Fatalf("saved = %d, want %d", saved, len(batch))
	}
	if got := scanInt(t, ctx, st, `SELECT count(*) FROM events_fts`); got != 3 {
		t.Fatalf("events_fts rows = %d, want 3 (notes and reposts only)", got)
	}
	if got := searchNoteIDs(t, ctx, st, "zebras"); len(got) != 2 {
		t.Fatalf("search zebras = %v, want the note and the repost", got)
	}
	if got := searchNoteIDs(t, ctx, st, "walruses"); len(got) != 1 || got[0] != hexID(2) {
		t.Fatalf("search walruses = %v, want [%s]", got, hexID(2))
	}
	assertFTSConsistent(t, ctx, st)
}

// A batch must reach the full-text index as one segment. FTS5 starts a new
// segment every time it flushes, and it flushes whenever a statement opens a
// savepoint, so indexing note by note (as the old insert trigger did) leaves
// one small segment per note for it to merge again later.
func TestSaveEventsWritesOneFTSSegmentPerBatch(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	author := strings.Repeat("a", 64)
	batch := make([]nostrx.Event, 0, 20)
	for i := 0; i < 20; i++ {
		// Relays deliver notes in no particular order, so IDs and timestamps
		// here are a permutation of insertion order. FTS5 also flushes when
		// handed a rowid lower than the last one, so the notes must reach it
		// in rowid order whichever index the planner reads them through.
		n := (i*7)%20 + 1
		ev := noteWithContent(n, author, nostrx.KindTextNote, fmt.Sprintf("note number %d about otters", n))
		// Tag rows are what made the old trigger flush once per note.
		ev.Tags = [][]string{{"t", "otters"}, {"p", author}}
		batch = append(batch, ev)
	}
	if _, err := st.SaveEvents(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if got := scanInt(t, ctx, st, `SELECT count(DISTINCT segid) FROM events_fts_idx`); got != 1 {
		t.Fatalf("events_fts has %d segments after one batch, want 1", got)
	}
	if got := searchNoteIDs(t, ctx, st, "otters"); len(got) != 20 {
		t.Fatalf("search otters returned %d notes, want 20", len(got))
	}
}

// The indexing statement runs once per saved batch, so it has to find the
// batch's rows by primary key. A plan that walks one of the kind indexes reads
// every stored note each time and gets slower as the cache grows.
func TestIndexSavedNotesQueryLooksUpByPrimaryKey(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	// A relay-sized batch: with only a few ids the planner prefers the primary
	// key whatever else the statement filters on.
	const batchSize = 50
	args := make([]any, batchSize)
	for i := range args {
		args[i] = hexID(i + 1)
	}
	rows, err := st.db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+indexSavedNotesQuery(batchSize), args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "; ")
	if !strings.Contains(joined, "(id=?)") || strings.Contains(joined, "kind") {
		t.Fatalf("indexing query plan = %q, want a primary-key lookup on events.id", joined)
	}
}

func TestSaveEventsSkipsIndexingNoteDeletedInSameBatch(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	author := strings.Repeat("a", 64)
	doomed := noteWithContent(1, author, nostrx.KindTextNote, "retracted note about narwhals")
	deletion := event(hexID(2), author, 2000, nostrx.KindEventDeletion, [][]string{{"e", doomed.ID}})
	deletion.Content = ""
	kept := noteWithContent(3, author, nostrx.KindTextNote, "surviving note about narwhals")
	if _, err := st.SaveEvents(ctx, []nostrx.Event{doomed, deletion, kept}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetEvent(ctx, doomed.ID); err != nil || got != nil {
		t.Fatalf("deleted note still stored: event=%v err=%v", got, err)
	}
	if got := scanInt(t, ctx, st, `SELECT count(*) FROM events_fts`); got != 1 {
		t.Fatalf("events_fts rows = %d, want 1", got)
	}
	if got := searchNoteIDs(t, ctx, st, "narwhals"); len(got) != 1 || got[0] != kept.ID {
		t.Fatalf("search narwhals = %v, want [%s]", got, kept.ID)
	}
	assertFTSConsistent(t, ctx, st)
}

func TestSaveEventsIndexesEachNoteOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	author := strings.Repeat("a", 64)
	note := noteWithContent(1, author, nostrx.KindTextNote, "one note about ospreys")
	// The same event twice in one batch, then again in a later batch, as
	// overlapping relay replies deliver it.
	if _, err := st.SaveEvents(ctx, []nostrx.Event{note, note}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveEvents(ctx, []nostrx.Event{note}); err != nil {
		t.Fatal(err)
	}
	if got := scanInt(t, ctx, st, `SELECT count(*) FROM events_fts`); got != 1 {
		t.Fatalf("events_fts rows = %d, want 1", got)
	}
	if got := searchNoteIDs(t, ctx, st, "ospreys"); len(got) != 1 {
		t.Fatalf("search ospreys = %v, want one result", got)
	}
	assertFTSConsistent(t, ctx, st)
}

// An older binary opening the same database re-creates the insert trigger.
// Saving must keep working, and must not index a note twice, until the next
// migrate drops the trigger again.
func TestSaveEventsToleratesLegacyFTSInsertTrigger(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	if _, err := st.db.ExecContext(ctx, legacyFTSInsertTrigger); err != nil {
		t.Fatal(err)
	}
	author := strings.Repeat("a", 64)
	batch := []nostrx.Event{
		noteWithContent(1, author, nostrx.KindTextNote, "first note about herons"),
		noteWithContent(2, author, nostrx.KindTextNote, "second note about herons"),
	}
	if _, err := st.SaveEvents(ctx, batch); err != nil {
		t.Fatalf("save with legacy trigger present: %v", err)
	}
	if got := scanInt(t, ctx, st, `SELECT count(*) FROM events_fts`); got != 2 {
		t.Fatalf("events_fts rows = %d, want 2", got)
	}
	if got := searchNoteIDs(t, ctx, st, "herons"); len(got) != 2 {
		t.Fatalf("search herons = %v, want both notes", got)
	}
	assertFTSConsistent(t, ctx, st)
}

func TestMigrateDropsLegacyFTSInsertTrigger(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	const triggerCount = `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'trg_events_fts_insert'`
	author := strings.Repeat("a", 64)

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, legacyFTSInsertTrigger); err != nil {
		t.Fatal(err)
	}
	// Indexed by the legacy trigger, as on a database an older binary wrote.
	mustSaveEvent(t, ctx, st, noteWithContent(1, author, nostrx.KindTextNote, "old note about ibises"))
	if got := scanInt(t, ctx, st, triggerCount); got != 1 {
		t.Fatalf("setup: legacy trigger count = %d, want 1", got)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st = openTestStoreAtPath(t, ctx, path)
	if got := scanInt(t, ctx, st, triggerCount); got != 0 {
		t.Fatalf("legacy insert trigger survived migrate (count = %d)", got)
	}
	mustSaveEvent(t, ctx, st, noteWithContent(2, author, nostrx.KindTextNote, "new note about ibises"))
	if got := searchNoteIDs(t, ctx, st, "ibises"); len(got) != 2 {
		t.Fatalf("search ibises = %v, want the old and the new note", got)
	}
	assertFTSConsistent(t, ctx, st)
}

func TestSaveEventsStmtsReusesPreparedStatements(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	const insert = `INSERT INTO app_meta(key, value) VALUES (?, ?)`
	const lookup = `SELECT value FROM app_meta WHERE key = ?`
	var stmts saveEventsStmts
	defer stmts.close()
	for i := 0; i < 3; i++ {
		if _, err := stmts.exec(ctx, tx, insert, fmt.Sprintf("k%d", i), fmt.Sprintf("v%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	var value string
	if err := stmts.queryRow(ctx, tx, lookup, "k1").Scan(&value); err != nil || value != "v1" {
		t.Fatalf("queryRow = %q, %v; want v1", value, err)
	}
	rows, err := stmts.query(ctx, tx, lookup, "k2")
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal("query returned no row for k2")
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(stmts.cached) != 2 {
		t.Fatalf("cached statements = %d, want 2 (one per distinct query)", len(stmts.cached))
	}
	if first, again := stmts.prepared(ctx, tx, insert), stmts.prepared(ctx, tx, insert); first == nil || first != again {
		t.Fatalf("prepared returned %p then %p for the same query, want one reused statement", first, again)
	}
	// A statement that cannot be prepared is reported by the fallback path.
	if _, err := stmts.exec(ctx, tx, `INSERT INTO no_such_table VALUES (1)`); err == nil {
		t.Fatal("exec on a missing table returned no error")
	}
}

// Callers that own a one-off transaction pass a nil cache.
func TestSaveEventsStmtsNilReceiverRunsUnprepared(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, ctx)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	var stmts *saveEventsStmts
	if _, err := stmts.exec(ctx, tx, `INSERT INTO app_meta(key, value) VALUES (?, ?)`, "k", "v"); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := stmts.queryRow(ctx, tx, `SELECT value FROM app_meta WHERE key = ?`, "k").Scan(&value); err != nil || value != "v" {
		t.Fatalf("queryRow = %q, %v; want v", value, err)
	}
	rows, err := stmts.query(ctx, tx, `SELECT value FROM app_meta WHERE key = ?`, "missing")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		t.Fatal("query returned a row for a missing key")
	}
	if err := rows.Err(); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
}
