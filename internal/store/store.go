package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"ptxt-nstr/internal/nostrx"
)

const (
	defaultSQLiteMaxOpenConns = 10
	defaultSQLiteMaxIdleConns = 4

	// maxAuthorsRecentSummariesIN bounds pubkey IN (...) placeholders per query.
	// SQLite SQLITE_MAX_VARIABLE_NUMBER is often 999; each query also binds kinds
	// plus cursor arguments, so keep a margin below that ceiling.
	maxAuthorsRecentSummariesIN = 300
)

func defaultSQLitePool(runtimeCPUs int) (open, idle int) {
	if runtimeCPUs <= 2 {
		return 4, 2
	}
	return max(defaultSQLiteMaxOpenConns, runtimeCPUs), max(defaultSQLiteMaxIdleConns, runtimeCPUs/2)
}

// RelayHintSnapshot is a single pubkey -> relay hint set update pushed into an
// optional KV sidecar. SQLite remains authoritative and can always rebuild it.
type RelayHintSnapshot struct {
	PubKey string
	Set    RelayHintSet
}

// ProfileSummary carries the denormalized metadata needed on read paths that
// should not have to parse the original kind-0 event body every time.
type ProfileSummary struct {
	PubKey      string
	EventID     string
	CreatedAt   int64
	DisplayName string
	Name        string
	About       string
	Picture     string
	NIP05       string
	Website     string
	Lud16       string
	Lud06       string
}

type ReplyStat struct {
	DirectReplies     int
	DescendantReplies int
	LastReplyEventAt  int64
}

type Store struct {
	db      *sql.DB
	writeMu sync.Mutex

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup

	retentionMax int
	// retentionByAccess evicts by last_accessed_at (LRU) instead of inserted_at (FIFO).
	retentionByAccess atomic.Bool
	// diskPrunePercent starts deleting old event rows when SQLite files exceed
	// this percentage of the backing filesystem capacity.
	diskPrunePercent int
	// diskPruneTargetPercent is the post-prune target percentage.
	diskPruneTargetPercent int
	diskBytePolicyMu       sync.RWMutex
	// diskMaxBytes is a fixed upper budget for the SQLite file and sidecars.
	diskMaxBytes int64
	// diskPruneTargetBytes is the post-prune target for the fixed byte budget.
	diskPruneTargetBytes int64
	dbPath               string

	pruneEvery int64
	writeCount atomic.Int64
	pruning    atomic.Bool

	sidecar *sidecarCaches

	// replaceableHistory keeps all replaceable revisions in events (default).
	// When false, older rows for the same (pubkey, kind) slot are deleted after
	// a successful insert for kinds 0, 3, and 10002.
	replaceableHistory bool

	dirtyRepliesMu sync.Mutex
	dirtyReplies   map[string]struct{}
}

type CacheStats struct {
	Events      int64 `json:"events"`
	Tags        int64 `json:"tags"`
	RelayEvents int64 `json:"relay_events"`
	Relays      int64 `json:"relays"`
}

type RelayStatus struct {
	URL         string
	OK          bool
	LastError   string
	LastChecked int64
}

type TrendingItem struct {
	NoteID        string
	ReplyCount    int
	ReactionCount int
	Score         int
	HotScore      float64
	NoteCreatedAt int64
}

func Open(ctx context.Context, path string) (*Store, error) {
	connHookOnce.Do(registerConnectionHook)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	defaultOpenConns, defaultIdleConns := defaultSQLitePool(runtime.NumCPU())
	maxOpenConns := positiveIntEnv("PTXT_SQLITE_MAX_OPEN_CONNS", defaultOpenConns)
	maxIdleConns := positiveIntEnv("PTXT_SQLITE_MAX_IDLE_CONNS", defaultIdleConns)
	if maxIdleConns > maxOpenConns {
		maxIdleConns = maxOpenConns
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	if idleTime := durationEnv("PTXT_SQLITE_CONN_MAX_IDLE_TIME", 2*time.Minute); idleTime > 0 {
		db.SetConnMaxIdleTime(idleTime)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	sidecarSize := positiveIntEnv("PTXT_SIDECAR_LRU_SIZE", 2048)
	store := &Store{
		db:                 db,
		dbPath:             path,
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
		pruneEvery:         1000,
		dirtyReplies:       make(map[string]struct{}),
		replaceableHistory: true,
		sidecar:            newSidecarCaches(sidecarSize, nil),
	}
	if err := store.migrate(ctx); err != nil {
		bgCancel()
		_ = db.Close()
		return nil, err
	}
	store.startBackgroundWorkers()
	return store, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if s.bgCancel != nil {
		s.bgCancel()
	}
	s.bgWG.Wait()
	return s.db.Close()
}

// Ping checks that the SQLite handle responds (cheap liveness for /healthz).
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("store not open")
	}
	return s.db.PingContext(ctx)
}

func (s *Store) ShouldRefresh(ctx context.Context, scope, key string, ttl time.Duration) bool {
	var last int64
	err := s.db.QueryRowContext(ctx, `SELECT last_fetch FROM fetch_log WHERE scope = ? AND cache_key = ?`, scope, key).Scan(&last)
	if err == nil && time.Since(time.Unix(last, 0)) < ttl {
		return false
	}
	return true
}

func (s *Store) SetEventRetention(maxEvents int) {
	if s == nil {
		return
	}
	if maxEvents < 0 {
		maxEvents = 0
	}
	s.retentionMax = maxEvents
}

// SetRetentionPolicy selects FIFO-by-insertion (default) or LRU-by-last-access eviction.
func (s *Store) SetRetentionPolicy(byAccessTime bool) {
	if s == nil {
		return
	}
	s.retentionByAccess.Store(byAccessTime)
}

// SetDiskRetentionPolicy enables disk-budget pruning. maxPercent is the SQLite
// file usage percentage that starts pruning; targetPercent is the post-prune
// target. Pass maxPercent <= 0 to disable.
func (s *Store) SetDiskRetentionPolicy(maxPercent, targetPercent int) {
	if s == nil {
		return
	}
	if maxPercent <= 0 {
		s.diskPrunePercent = 0
		s.diskPruneTargetPercent = 0
		return
	}
	if maxPercent > 99 {
		maxPercent = 99
	}
	if targetPercent <= 0 || targetPercent >= maxPercent {
		targetPercent = maxPercent - 10
		if targetPercent < 1 {
			targetPercent = maxPercent - 1
		}
	}
	if targetPercent < 1 {
		targetPercent = 1
	}
	s.diskPrunePercent = maxPercent
	s.diskPruneTargetPercent = targetPercent
}

// SetDiskByteRetentionPolicy enables a fixed SQLite cache budget. A zero max
// disables it. Invalid targets default to ninety percent of max.
func (s *Store) SetDiskByteRetentionPolicy(maxBytes, targetBytes int64) {
	if s == nil {
		return
	}
	s.diskBytePolicyMu.Lock()
	defer s.diskBytePolicyMu.Unlock()
	if maxBytes <= 0 {
		s.diskMaxBytes = 0
		s.diskPruneTargetBytes = 0
		return
	}
	if targetBytes <= 0 || targetBytes >= maxBytes {
		targetBytes = maxBytes * 9 / 10
	}
	if targetBytes < 1 {
		targetBytes = 1
	}
	s.diskMaxBytes = maxBytes
	s.diskPruneTargetBytes = targetBytes
}

// DiskByteRetentionPolicy reports the active fixed cache budget and its
// post-prune target. It is safe to call while a desktop preference update is
// changing the policy.
func (s *Store) DiskByteRetentionPolicy() (maxBytes, targetBytes int64) {
	if s == nil {
		return 0, 0
	}
	s.diskBytePolicyMu.RLock()
	defer s.diskBytePolicyMu.RUnlock()
	return s.diskMaxBytes, s.diskPruneTargetBytes
}

// DBPath returns the SQLite file path passed to Open.
func (s *Store) DBPath() string {
	if s == nil {
		return ""
	}
	return s.dbPath
}

// SetReplaceableHistory controls whether multiple replaceable revisions per
// (pubkey, kind) remain in the events table. Default is true (keep history).
func (s *Store) SetReplaceableHistory(keep bool) {
	if s == nil {
		return
	}
	s.replaceableHistory = keep
}

// SetSidecarMetricSink wires cache hit/miss counters into application metrics
// (optional). Safe to call more than once (e.g. from httpx.New).
func (s *Store) SetSidecarMetricSink(fn sidecarMetricSink) {
	if s == nil || s.sidecar == nil {
		return
	}
	s.sidecar.SetSink(fn)
}

// PutProfileSidecarForTesting seeds the in-memory profile LRU (httpx avatar tests).
func (s *Store) PutProfileSidecarForTesting(pub string, summary ProfileSummary) {
	if s == nil || s.sidecar == nil || pub == "" {
		return
	}
	summary.PubKey = pub
	s.sidecar.putProfileMulti(map[string]ProfileSummary{pub: summary})
}

func (s *Store) startBackgroundWorkers() {
	if s == nil || s.bgCtx == nil {
		return
	}
	s.runTicker(15*time.Second, s.recomputeDirtyReplyStats)
	s.runTicker(10*time.Minute, func() {
		ctx, cancel := context.WithTimeout(s.bgCtx, 5*time.Second)
		defer cancel()
		if err := s.CheckpointWAL(ctx); err != nil {
			slog.Debug("wal checkpoint failed", "err", err)
		}
	})
	// Reclaim freed pages back to the filesystem on a slow cadence. Plain
	// DELETE only releases pages to the SQLite freelist, so without this the
	// .sqlite file grows unboundedly even when retention pruning is keeping
	// the row count bounded. incremental_vacuum is cheap when there is
	// nothing to reclaim and only does work after auto_vacuum=INCREMENTAL was
	// set before the first VACUUM on the DB.
	s.runTicker(30*time.Minute, func() {
		ctx, cancel := context.WithTimeout(s.bgCtx, 30*time.Second)
		defer cancel()
		if err := s.ReclaimFreePages(ctx); err != nil {
			slog.Debug("incremental vacuum failed", "err", err)
		}
		s.maybeVacuumUnderPressure()
	})
	// Backstop full VACUUM on a slow cadence. Existing production DBs that
	// were created before auto_vacuum=INCREMENTAL was set will not honor
	// incremental_vacuum, so we still need a periodic full VACUUM to actually
	// shrink the file. VACUUM rewrites the whole DB and is expensive, so we
	// run it daily and only when retention is active (otherwise there is no
	// recurring source of free pages to recover).
	s.runTicker(24*time.Hour, s.periodicFullVacuum)
}

func (s *Store) periodicFullVacuum() {
	maxBytes, _ := s.DiskByteRetentionPolicy()
	if s.retentionMax <= 0 && s.diskPrunePercent <= 0 && maxBytes <= 0 {
		return
	}
	if !FullVacuumEnabled() {
		return
	}
	timeout := vacuumTimeout()
	ctx, cancel := context.WithTimeout(s.bgCtx, timeout)
	defer cancel()
	if err := s.VacuumFull(ctx); err != nil {
		slog.Warn("periodic vacuum failed", "err", err)
	}
}

func (s *Store) maybeVacuumUnderPressure() {
	if s == nil || s.db == nil {
		return
	}
	if s.diskPrunePercent > 0 {
		ctx, cancel := context.WithTimeout(s.bgCtx, pruneTimeout())
		deleted, err := s.PruneEventsToDiskTarget(ctx)
		cancel()
		if err != nil {
			slog.Warn("disk budget prune before vacuum failed", "err", err)
		} else if deleted > 0 {
			slog.Info("disk budget prune before vacuum complete", "deleted_events", deleted)
		}
	}
	maxBytes, _ := s.DiskByteRetentionPolicy()
	if maxBytes > 0 {
		ctx, cancel := context.WithTimeout(s.bgCtx, pruneTimeout())
		deleted, err := s.PruneEventsToByteTarget(ctx)
		cancel()
		if err != nil {
			slog.Warn("byte budget prune before vacuum failed", "err", err)
		} else if deleted > 0 {
			slog.Info("byte budget prune before vacuum complete", "deleted_events", deleted)
		}
	}
	threshold := float64(diskPressureThresholdPercent())
	if used, ok := DBDiskUsagePercent(s.dbPath); ok && used >= threshold {
		slog.Warn("disk pressure vacuum", "used_percent", used, "threshold", threshold)
		s.runVacuumWithTimeout("disk_pressure")
		return
	}
	if _, _, used, ok := DBFileUsage(s.dbPath); ok && s.diskPrunePercent > 0 && used >= float64(s.diskPrunePercent) {
		slog.Warn("db file budget vacuum", "db_file_percent", used, "threshold", s.diskPrunePercent)
		s.runVacuumWithTimeout("db_file_budget")
		return
	}
	if bytes := DBFileBytes(s.dbPath); maxBytes > 0 && bytes >= maxBytes {
		slog.Warn("db byte budget vacuum", "db_bytes", bytes, "threshold_bytes", maxBytes)
		s.runVacuumWithTimeout("db_byte_budget")
		return
	}
	if s.retentionMax <= 0 && s.diskPrunePercent <= 0 && maxBytes <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(s.bgCtx, 5*time.Second)
	ratio, err := s.FreelistRatio(ctx)
	cancel()
	if err != nil || ratio < freelistVacuumRatioThreshold() {
		return
	}
	slog.Info("freelist ratio vacuum", "ratio", ratio)
	s.runVacuumWithTimeout("freelist_ratio")
}

func (s *Store) runVacuumWithTimeout(reason string) {
	if !FullVacuumEnabled() {
		slog.Info("pressure vacuum skipped; full vacuum disabled", "reason", reason)
		return
	}
	timeout := vacuumTimeout()
	ctx, cancel := context.WithTimeout(s.bgCtx, timeout)
	defer cancel()
	if err := s.VacuumFull(ctx); err != nil {
		slog.Warn("pressure vacuum failed", "reason", reason, "err", err)
	}
}

// FreelistRatio returns freelist_count / page_count for the open database.
func (s *Store) FreelistRatio(ctx context.Context) (float64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	var pages, freelist int64
	if err := s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil {
		return 0, err
	}
	if pages <= 0 {
		return 0, nil
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freelist); err != nil {
		return 0, err
	}
	return float64(freelist) / float64(pages), nil
}

func (s *Store) pruneOrderByClause() string {
	if s.retentionByAccess.Load() {
		return "last_accessed_at ASC, inserted_at ASC, created_at ASC, id ASC"
	}
	return "inserted_at ASC, created_at ASC, id ASC"
}

func (s *Store) pruneOrphanProjectionRowsTx(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		`DELETE FROM note_links WHERE note_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM note_stats WHERE note_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM thread_graph_cache WHERE root_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM relay_events WHERE event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM note_reaction_latest WHERE note_id NOT IN (SELECT id FROM events) OR reaction_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM trending_cache WHERE note_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM profiles_cache WHERE profile_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM follow_edges WHERE follow_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM mute_list_pubkeys WHERE mute_list_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM relay_hints_ranked WHERE relay_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM contact_relay_hints WHERE follow_event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM event_pins WHERE event_id NOT IN (SELECT id FROM events)`,
		`DELETE FROM hot_thread_pins WHERE root_id NOT IN (SELECT id FROM events)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// runTicker spawns a tracked background goroutine that invokes fn on every
// tick of interval, exiting when bgCtx is cancelled.
func (s *Store) runTicker(interval time.Duration, fn func()) {
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.bgCtx.Done():
				return
			case <-ticker.C:
				fn()
			}
		}
	}()
}

func (s *Store) CheckpointWAL(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// ReclaimFreePages truncates the WAL and runs an incremental vacuum to
// release pages on the SQLite freelist back to the filesystem. It is safe to
// call on every cadence; it is a no-op when there is nothing to reclaim or
// when the DB was created without auto_vacuum=INCREMENTAL.
func (s *Store) ReclaimFreePages(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`); err != nil {
		return err
	}
	// incremental_vacuum itself writes in WAL mode. Checkpoint again so the
	// main-file truncation is visible before byte-budget code remeasures the
	// database and decides whether a full VACUUM is necessary.
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// VacuumFull rewrites the entire database file, returning all freelist pages
// to the filesystem. It is the only way to shrink a DB whose auto_vacuum was
// not set to INCREMENTAL before its first VACUUM. VACUUM holds an exclusive
// write lock for the duration of the rewrite, so callers should treat this as
// a heavy maintenance operation.
func (s *Store) VacuumFull(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	// VACUUM writes the rebuilt database through the WAL. Checkpoint once more
	// so callers do not temporarily count both the compacted main file and a
	// full-size WAL, and so the configured byte ceiling is measured accurately.
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

func (s *Store) Compact(ctx context.Context, maxEvents int) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	deleted := int64(0)
	if maxEvents > 0 {
		orderBy := s.pruneOrderByClause()
		result, err := s.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM events WHERE id IN (
			SELECT id FROM events
			WHERE NOT EXISTS (
				SELECT 1 FROM event_pins ep WHERE ep.event_id = events.id AND ep.expires_at > unixepoch()
			)
			ORDER BY %s
			LIMIT (
				SELECT CASE WHEN COUNT(*) > ? THEN COUNT(*) - ? ELSE 0 END FROM events
			)
		)`, orderBy), maxEvents, maxEvents)
		if err != nil {
			return 0, err
		}
		deleted, _ = result.RowsAffected()
	}
	if deleted > 0 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return deleted, err
		}
		if err := s.pruneOrphanProjectionRowsTx(ctx, tx); err != nil {
			_ = tx.Rollback()
			return deleted, err
		}
		if err := invalidateFeedSnapshotsTx(ctx, tx); err != nil {
			_ = tx.Rollback()
			return deleted, err
		}
		if err := tx.Commit(); err != nil {
			return deleted, err
		}
		if s.sidecar != nil {
			s.sidecar.purgeReply()
		}
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return deleted, err
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return deleted, err
	}
	return deleted, nil
}

func (s *Store) MarkRefreshed(ctx context.Context, scope, key string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.db.ExecContext(ctx, `INSERT INTO fetch_log(scope, cache_key, last_fetch)
		VALUES (?, ?, ?)
		ON CONFLICT(scope, cache_key) DO UPDATE SET last_fetch = excluded.last_fetch`,
		scope, key, time.Now().Unix())
}

func (s *Store) SaveEvent(ctx context.Context, event nostrx.Event) error {
	_, err := s.SaveEvents(ctx, []nostrx.Event{event})
	return err
}

// KnownEventSigs returns the stored signature for each event ID already
// persisted in SQLite. Callers can verify an incoming event's ID hash (SHA-256)
// and compare signatures against this map to skip redundant Schnorr verification
// on events that were already verified and saved.
func (s *Store) KnownEventSigs(ctx context.Context, ids []string) (map[string]string, error) {
	keys := uniqueNonEmpty(ids)
	if s == nil || s.db == nil || len(keys) == 0 {
		return nil, nil
	}
	const chunkSize = 500
	out := make(map[string]string, len(keys))
	for start := 0; start < len(keys); start += chunkSize {
		end := min(start+chunkSize, len(keys))
		chunk := keys[start:end]
		query := fmt.Sprintf(`SELECT id, sig FROM events WHERE id IN (%s)`, placeholders(len(chunk)))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, sig string
			if err := rows.Scan(&id, &sig); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[id] = sig
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type saveEventsStmts struct {
	insertEvent      *sql.Stmt
	insertTag        *sql.Stmt
	upsertRelayEvent *sql.Stmt
	// cached holds the projection statements that run for every saved event,
	// keyed by SQL text, so a batch parses and plans each of them once
	// instead of once per event.
	cached map[string]*sql.Stmt
}

func (st *saveEventsStmts) close() {
	if st.insertEvent != nil {
		_ = st.insertEvent.Close()
	}
	if st.insertTag != nil {
		_ = st.insertTag.Close()
	}
	if st.upsertRelayEvent != nil {
		_ = st.upsertRelayEvent.Close()
	}
	for _, stmt := range st.cached {
		_ = stmt.Close()
	}
}

// prepared returns query prepared on tx, reusing the statement for the rest
// of the transaction. Pass only fixed SQL text: every distinct string stays
// prepared until the transaction ends. It returns nil for a nil receiver
// (callers that own a one-off transaction) and when preparing fails, so the
// caller falls back to running query on tx directly, which reports the error.
func (st *saveEventsStmts) prepared(ctx context.Context, tx *sql.Tx, query string) *sql.Stmt {
	if st == nil {
		return nil
	}
	if stmt, ok := st.cached[query]; ok {
		return stmt
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return nil
	}
	if st.cached == nil {
		st.cached = make(map[string]*sql.Stmt, 8)
	}
	st.cached[query] = stmt
	return stmt
}

func (st *saveEventsStmts) exec(ctx context.Context, tx *sql.Tx, query string, args ...any) (sql.Result, error) {
	if stmt := st.prepared(ctx, tx, query); stmt != nil {
		return stmt.ExecContext(ctx, args...)
	}
	return tx.ExecContext(ctx, query, args...)
}

func (st *saveEventsStmts) queryRow(ctx context.Context, tx *sql.Tx, query string, args ...any) *sql.Row {
	if stmt := st.prepared(ctx, tx, query); stmt != nil {
		return stmt.QueryRowContext(ctx, args...)
	}
	return tx.QueryRowContext(ctx, query, args...)
}

func (st *saveEventsStmts) query(ctx context.Context, tx *sql.Tx, query string, args ...any) (*sql.Rows, error) {
	if stmt := st.prepared(ctx, tx, query); stmt != nil {
		return stmt.QueryContext(ctx, args...)
	}
	return tx.QueryContext(ctx, query, args...)
}

func (st *saveEventsStmts) eventStmt(ctx context.Context, tx *sql.Tx) (*sql.Stmt, error) {
	if st.insertEvent == nil {
		var err error
		st.insertEvent, err = tx.PrepareContext(ctx, `INSERT OR IGNORE INTO events
		(id, pubkey, created_at, kind, content, sig, raw_json, inserted_at, last_accessed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return nil, err
		}
	}
	return st.insertEvent, nil
}

func (st *saveEventsStmts) tagStmt(ctx context.Context, tx *sql.Tx) (*sql.Stmt, error) {
	if st.insertTag == nil {
		var err error
		st.insertTag, err = tx.PrepareContext(ctx, `INSERT OR REPLACE INTO tags(event_id, idx, name, value, extra) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return nil, err
		}
	}
	return st.insertTag, nil
}

func (st *saveEventsStmts) relayEventStmt(ctx context.Context, tx *sql.Tx) (*sql.Stmt, error) {
	if st.upsertRelayEvent == nil {
		// A newer replaceable event or deletion in this very batch can
		// invalidate the preflight lookup. Only record sightings for live IDs.
		var err error
		st.upsertRelayEvent, err = tx.PrepareContext(ctx, `INSERT INTO relay_events(event_id, relay_url, first_seen, last_seen)
			SELECT ?1, ?2, ?3, ?4 WHERE EXISTS (SELECT 1 FROM events WHERE id = ?1)
			ON CONFLICT(event_id, relay_url) DO UPDATE SET last_seen = excluded.last_seen`)
		if err != nil {
			return nil, err
		}
	}
	return st.upsertRelayEvent, nil
}

func (s *Store) SaveEvents(ctx context.Context, events []nostrx.Event) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	ids := make([]string, 0, len(events))
	for _, event := range events {
		if event.ID == "" {
			return 0, errors.New("event id is required")
		}
		ids = append(ids, event.ID)
	}
	// Pre-check which IDs are already persisted so duplicate relay responses
	// skip json.Marshal completely. We still upsert relay_events for existing IDs
	// when RelayURL is set.
	existing, _ := s.KnownEventSigs(ctx, ids)
	type preparedEvent struct {
		event   nostrx.Event
		raw     string
		knownDB bool
	}
	prepared := make([]preparedEvent, 0, len(events))
	seenNew := make(map[string]struct{}, len(events))
	for _, event := range events {
		_, alreadyInDB := existing[event.ID]
		_, alreadyPrepared := seenNew[event.ID]
		if alreadyInDB || alreadyPrepared {
			if event.RelayURL == "" {
				continue
			}
			prepared = append(prepared, preparedEvent{event: event, knownDB: true})
			continue
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return 0, err
		}
		seenNew[event.ID] = struct{}{}
		prepared = append(prepared, preparedEvent{event: event, raw: string(raw)})
	}
	if len(prepared) == 0 {
		return 0, nil
	}
	var dirtyReplyRefs []string
	var dirtyRelayHintPubkeys []string
	var dirtyProfilePubkeys []string
	var dirtyReplyStatNoteIDs []string
	var deletedReplySidecarKeys []string
	saved, err := func() (int, error) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		now := time.Now().Unix()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback() }()
		var stmts saveEventsStmts
		defer stmts.close()
		var searchableIDs []string
		saved := 0
		for _, item := range prepared {
			if item.knownDB {
				if item.event.RelayURL != "" {
					stmt, err := stmts.relayEventStmt(ctx, tx)
					if err != nil {
						return saved, err
					}
					if _, err := stmt.ExecContext(ctx, item.event.ID, item.event.RelayURL, now, now); err != nil {
						return saved, err
					}
				}
				continue
			}
			inserted, referenced, deletedIDs, err := s.savePreparedEventTx(ctx, tx, &stmts, item.event, item.raw, now)
			if err != nil {
				return saved, err
			}
			if inserted {
				saved++
				if isSearchIndexedKind(item.event.Kind) {
					searchableIDs = append(searchableIDs, item.event.ID)
				}
				dirtyReplyRefs = append(dirtyReplyRefs, referenced...)
				if len(deletedIDs) > 0 {
					deletedReplySidecarKeys = append(deletedReplySidecarKeys, deletedIDs...)
				} else if isThreadingNoteKind(item.event.Kind) {
					dirtyReplyStatNoteIDs = append(dirtyReplyStatNoteIDs, immediateReplyStatNoteIDs(item.event)...)
				} else if item.event.Kind == nostrx.KindRelayListMetadata {
					dirtyRelayHintPubkeys = append(dirtyRelayHintPubkeys, item.event.PubKey)
				} else if item.event.Kind == nostrx.KindProfileMetadata {
					dirtyProfilePubkeys = append(dirtyProfilePubkeys, item.event.PubKey)
				}
			}
		}
		if err := indexSavedNotesTx(ctx, tx, searchableIDs); err != nil {
			return saved, err
		}
		if err := tx.Commit(); err != nil {
			return saved, err
		}
		return saved, nil
	}()
	if err != nil {
		return saved, err
	}
	if len(dirtyReplyRefs) > 0 {
		s.queueDirtyReplyStats(dirtyReplyRefs)
	}
	if saved > 0 {
		if s.sidecar != nil {
			s.sidecar.invalidateRelayKeys(dirtyRelayHintPubkeys)
			s.sidecar.invalidateProfileKeys(dirtyProfilePubkeys)
			s.sidecar.invalidateReplyKeys(dirtyReplyStatNoteIDs)
			s.sidecar.invalidateReplyKeys(deletedReplySidecarKeys)
		}
		s.syncRelayHintsBestEffort(ctx, dirtyRelayHintPubkeys)
		s.syncProfileSummariesBestEffort(ctx, dirtyProfilePubkeys)
		s.syncReplyStatsBestEffort(ctx, dirtyReplyStatNoteIDs)
		s.maybePruneAsync()
	}
	return saved, nil
}

// isSearchIndexedKind reports whether events of kind get a row in events_fts.
// The delete and update triggers in migrate.go use the same kinds.
func isSearchIndexedKind(kind int) bool {
	return kind == nostrx.KindTextNote || kind == nostrx.KindRepost
}

// indexSavedNotesTx adds the batch's newly inserted notes to events_fts. ids
// must already be limited to isSearchIndexedKind events. It runs once, as the
// last write of the transaction, in place of a per-row insert trigger: FTS5
// writes its pending entries to disk whenever a statement opens a savepoint
// (the tag and relay upserts both do), so indexing row by row costs one index
// segment per event instead of one per batch.
//
// The rows are read back from events, so a note that a deletion in the same
// batch removed is not indexed.
func indexSavedNotesTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	const chunkSize = 500
	for start := 0; start < len(ids); start += chunkSize {
		chunk := ids[start:min(start+chunkSize, len(ids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if _, err := tx.ExecContext(ctx, indexSavedNotesQuery(len(chunk)), args...); err != nil {
			return err
		}
	}
	return nil
}

// indexSavedNotesQuery returns the statement that indexes n notes by event id.
//
//   - The primary key is the only filter. Adding `kind IN (...)` makes SQLite
//     pick a kind index and walk every stored note for each batch.
//   - ORDER BY rowid: FTS5 also flushes when it is handed a rowid lower than
//     the previous one.
//   - OR IGNORE keeps the save working if an older binary sharing this
//     database re-created the insert trigger and already indexed the row.
func indexSavedNotesQuery(n int) string {
	return fmt.Sprintf(`INSERT OR IGNORE INTO events_fts(rowid, content)
		SELECT rowid, content FROM events
		WHERE id IN (%s)
		ORDER BY rowid`, placeholders(n))
}

func immediateReplyStatNoteIDs(event nostrx.Event) []string {
	if !isThreadingNoteKind(event.Kind) || event.ID == "" {
		return nil
	}
	out := []string{event.ID}
	rootID, parentID := noteRootParent(event)
	if rootID != "" && rootID != event.ID {
		out = append(out, rootID)
	}
	if parentID != "" && parentID != event.ID && parentID != rootID {
		out = append(out, parentID)
	}
	return out
}

func compareReplaceableOrder(createdAtA int64, idA string, createdAtB int64, idB string) int {
	switch {
	case createdAtA > createdAtB:
		return 1
	case createdAtA < createdAtB:
		return -1
	case idA > idB:
		return 1
	case idA < idB:
		return -1
	default:
		return 0
	}
}

func latestReplaceableSlotTx(ctx context.Context, tx *sql.Tx, pubkey string, kind int) (string, int64, error) {
	var id string
	var createdAt int64
	err := tx.QueryRowContext(ctx, `SELECT id, created_at FROM events
		WHERE pubkey = ? AND kind = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`, pubkey, kind).Scan(&id, &createdAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, nil
		}
		return "", 0, err
	}
	return id, createdAt, nil
}

func (s *Store) savePreparedEventTx(ctx context.Context, tx *sql.Tx, stmts *saveEventsStmts, event nostrx.Event, raw string, now int64) (bool, []string, []string, error) {
	if event.ID == "" {
		return false, nil, nil, errors.New("event id is required")
	}
	var referenced []string
	if !s.replaceableHistory && nostrx.IsReplaceablePruneSlotKind(event.Kind) {
		latestID, latestCreatedAt, err := latestReplaceableSlotTx(ctx, tx, event.PubKey, event.Kind)
		if err != nil {
			return false, nil, nil, err
		}
		if latestID != "" && latestID != event.ID && compareReplaceableOrder(latestCreatedAt, latestID, event.CreatedAt, event.ID) >= 0 {
			return false, nil, nil, nil
		}
	}
	eventStmt, err := stmts.eventStmt(ctx, tx)
	if err != nil {
		return false, nil, nil, err
	}
	result, err := eventStmt.ExecContext(ctx,
		event.ID, event.PubKey, event.CreatedAt, event.Kind, event.Content, event.Sig, raw, now, now)
	if err != nil {
		return false, nil, nil, err
	}
	inserted := true
	if rowsAffected, rowsErr := result.RowsAffected(); rowsErr == nil {
		inserted = rowsAffected > 0
	}
	var deletedIDs []string
	if inserted {
		if storesTagRows(event.Kind) && len(event.Tags) > 0 {
			tagStmt, err := stmts.tagStmt(ctx, tx)
			if err != nil {
				return false, nil, nil, err
			}
			for idx, tag := range event.Tags {
				if len(tag) < 2 {
					continue
				}
				extra := ""
				if len(tag) > 2 {
					encoded, _ := json.Marshal(tag[2:])
					extra = string(encoded)
				}
				if _, err := tagStmt.ExecContext(ctx, event.ID, idx, tag[0], tag[1], extra); err != nil {
					return false, nil, nil, err
				}
			}
		}
		if event.Kind == nostrx.KindEventDeletion {
			var deletionDirty []string
			deletedIDs, deletionDirty, err = applyEventDeletionTx(ctx, tx, event)
			if err != nil {
				return false, nil, nil, err
			}
			if len(deletionDirty) > 0 {
				referenced = append(referenced, deletionDirty...)
			}
		} else if err := s.projectEventTx(ctx, tx, stmts, event, now); err != nil {
			return false, nil, nil, err
		}
		if !s.replaceableHistory && nostrx.IsReplaceablePruneSlotKind(event.Kind) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM relay_events WHERE event_id IN (
				SELECT id FROM events WHERE pubkey = ? AND kind = ? AND id != ?
			)`,
				event.PubKey, event.Kind, event.ID,
			); err != nil {
				return false, nil, nil, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE pubkey = ? AND kind = ? AND id != ?`,
				event.PubKey, event.Kind, event.ID,
			); err != nil {
				return false, nil, nil, err
			}
		}
		if isThreadingNoteKind(event.Kind) {
			referenced = noteReferenceIDs(event)
		}
	}
	if event.RelayURL != "" {
		relayStmt, err := stmts.relayEventStmt(ctx, tx)
		if err != nil {
			return false, nil, nil, err
		}
		_, err = relayStmt.ExecContext(ctx, event.ID, event.RelayURL, now, now)
		if err != nil {
			return false, nil, nil, err
		}
	}
	return inserted, referenced, deletedIDs, nil
}

func (s *Store) MarkCacheEvent(ctx context.Context, scope, key, eventID string) error {
	if scope == "" || key == "" || eventID == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO cache_events(scope, cache_key, event_id, seen_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(scope, cache_key, event_id) DO UPDATE SET seen_at = excluded.seen_at`,
		scope, key, eventID, time.Now().Unix())
	return err
}

func (s *Store) GetEvent(ctx context.Context, id string) (*nostrx.Event, error) {
	id = nostrx.CanonicalHex64(id)
	if id == "" {
		return nil, nil
	}
	row := s.db.QueryRowContext(ctx, `SELECT raw_json FROM events WHERE id = ?`, id)
	var raw string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	s.touchEventAccess(ctx, []string{id})
	return decodeEvent(raw)
}

const eventAccessTouchMinInterval = 60 // seconds between last_accessed_at writes per event

func (s *Store) touchEventAccess(ctx context.Context, ids []string) {
	if s == nil || s.db == nil || len(ids) == 0 {
		return
	}
	// Access timestamps are best-effort retention hints. Do not let them queue
	// behind crawler or snapshot writes and add SQLite's busy timeout to an
	// otherwise read-only request path.
	if !s.writeMu.TryLock() {
		return
	}
	defer s.writeMu.Unlock()
	keys := uniqueNonEmpty(ids)
	if len(keys) == 0 {
		return
	}
	now := time.Now().Unix()
	cutoff := now - eventAccessTouchMinInterval
	query := fmt.Sprintf(`UPDATE events SET last_accessed_at = ? WHERE id IN (%s) AND last_accessed_at < ?`,
		placeholders(len(keys)))
	args := make([]any, 0, len(keys)+2)
	args = append(args, now)
	for _, id := range keys {
		args = append(args, id)
	}
	args = append(args, cutoff)
	_, _ = s.db.ExecContext(ctx, query, args...)
}

func (s *Store) GetEvents(ctx context.Context, ids []string) (map[string]*nostrx.Event, error) {
	out := make(map[string]*nostrx.Event, len(ids))
	keys := uniqueNonEmpty(ids)
	if len(keys) == 0 {
		return out, nil
	}
	query := fmt.Sprintf(`SELECT raw_json FROM events WHERE id IN (%s)`, placeholders(len(keys)))
	args := make([]any, 0, len(keys))
	for _, id := range keys {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		event, err := decodeEvent(raw)
		if err != nil {
			return nil, err
		}
		out[event.ID] = event
	}
	if len(out) > 0 {
		touchIDs := make([]string, 0, len(out))
		for id := range out {
			touchIDs = append(touchIDs, id)
		}
		s.touchEventAccess(ctx, touchIDs)
	}
	return out, rows.Err()
}

func (s *Store) EventSummariesByIDs(ctx context.Context, ids []string) (map[string]*nostrx.Event, error) {
	out := make(map[string]*nostrx.Event, len(ids))
	keys := uniqueNonEmpty(ids)
	if len(keys) == 0 {
		return out, nil
	}
	query := fmt.Sprintf(`SELECT id, pubkey, created_at, kind, content FROM events WHERE id IN (%s)`, placeholders(len(keys)))
	args := make([]any, 0, len(keys))
	for _, id := range keys {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var event nostrx.Event
		if err := rows.Scan(&event.ID, &event.PubKey, &event.CreatedAt, &event.Kind, &event.Content); err != nil {
			return nil, err
		}
		copyEvent := event
		out[event.ID] = &copyEvent
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		touchIDs := make([]string, 0, len(out))
		for id := range out {
			touchIDs = append(touchIDs, id)
		}
		s.touchEventAccess(ctx, touchIDs)
	}
	return out, nil
}

func (s *Store) RelaySources(ctx context.Context, eventID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT relay_url FROM relay_events WHERE event_id = ? ORDER BY relay_url`, eventID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var relays []string
	for rows.Next() {
		var relay string
		if err := rows.Scan(&relay); err != nil {
			return nil, err
		}
		relays = append(relays, relay)
	}
	return relays, rows.Err()
}

func (s *Store) LatestReplaceable(ctx context.Context, pubkey string, kind int) (*nostrx.Event, error) {
	row := s.db.QueryRowContext(ctx, `SELECT raw_json FROM events WHERE pubkey = ? AND kind = ? ORDER BY created_at DESC, id DESC LIMIT 1`, pubkey, kind)
	var raw string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	event, err := decodeEvent(raw)
	if err == nil {
		s.touchEventAccess(ctx, []string{event.ID})
	}
	return event, err
}

// RecentByKinds returns the most recent events of the given kinds created
// within [since, before). Both bounds are optional (0 disables). Results are
// ordered newest-first with (created_at, id) tuple paging.
func (s *Store) RecentByKinds(ctx context.Context, kinds []int, since int64, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	if before <= 0 {
		before = time.Now().Unix() + 1
	}
	query := fmt.Sprintf(`SELECT raw_json FROM events
		WHERE kind IN (%s)
		AND (created_at < ? OR (created_at = ? AND id < ?))
		AND created_at >= ?
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(kinds)))
	args := make([]any, 0, len(kinds)+4)
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, before, before, beforeID, since, limit)
	return s.queryEvents(ctx, query, args...)
}

func (s *Store) RecentSummariesByKinds(ctx context.Context, kinds []int, since int64, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	if before <= 0 {
		before = time.Now().Unix() + 1
	}
	query := fmt.Sprintf(`SELECT id, pubkey, created_at, kind, content FROM events
		WHERE kind IN (%s)
		AND (created_at < ? OR (created_at = ? AND id < ?))
		AND created_at >= ?
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(kinds)))
	args := make([]any, 0, len(kinds)+5)
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, before, before, beforeID, since, limit)
	return s.queryEventSummaries(ctx, query, args...)
}

// PruneEvents keeps at most `max` events in the store. Events are removed
// oldest-first by insertion time (FIFO) or least-recently accessed (LRU),
// depending on SetRetentionPolicy. Returns the number of events deleted.
func (s *Store) PruneEvents(ctx context.Context, max int) (int64, error) {
	return s.pruneEvents(ctx, max, true)
}

// pruneEvents is the common count and byte-budget eviction primitive. Normal
// retention protects active pins and the newest replaceable event in each
// slot. A hard byte budget may make a second pass with protect=false after it
// has reclaimed pages and established that protected cache rows are all that
// keep the database over the user-selected limit.
func (s *Store) pruneEvents(ctx context.Context, max int, protect bool) (int64, error) {
	if max <= 0 {
		return 0, nil
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&total); err != nil {
		return 0, err
	}
	excess := total - int64(max)
	if excess <= 0 {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	orderBy := s.pruneOrderByClause()
	protections := ""
	if protect {
		protections = `
		WHERE NOT EXISTS (
			SELECT 1 FROM event_pins ep WHERE ep.event_id = events.id AND ep.expires_at > unixepoch()
		)
		AND NOT (
			events.kind IN (0, 3, 10002)
			AND events.id = (
				SELECT newest.id FROM events newest
				WHERE newest.pubkey = events.pubkey AND newest.kind = events.kind
				ORDER BY newest.created_at DESC, newest.id DESC LIMIT 1
			)
		)`
	}
	result, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM events WHERE id IN (
		SELECT id FROM events
		%s
		ORDER BY %s LIMIT ?
)`, protections, orderBy), excess)
	if err != nil {
		return 0, err
	}
	if err := s.pruneOrphanProjectionRowsTx(ctx, tx); err != nil {
		return 0, err
	}
	deleted, _ := result.RowsAffected()
	if deleted > 0 {
		if err := invalidateFeedSnapshotsTx(ctx, tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if deleted > 0 && s.sidecar != nil {
		if protect {
			// Normal retention preserves the canonical profile and relay-list
			// revisions, so only reply projections can become stale.
			s.sidecar.purgeReply()
		} else {
			// Hard byte-budget fallback can remove those protected revisions;
			// purge every read-through projection cache with its SQLite rows.
			s.sidecar.purgeAll()
		}
	}
	if deleted > 0 {
		// Return freed pages to the OS where possible. This is a no-op on
		// older DBs that were not created with auto_vacuum=INCREMENTAL; the
		// daily VACUUM ticker covers those.
		if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`); err != nil {
			slog.Debug("incremental vacuum after prune failed", "err", err)
		}
	}
	return deleted, nil
}

func estimateDiskPruneKeepEvents(totalEvents, currentBytes, totalBytes int64, targetPercent int) int {
	if totalEvents <= 0 || currentBytes <= 0 || totalBytes <= 0 || targetPercent <= 0 {
		return 0
	}
	targetBytes := totalBytes * int64(targetPercent) / 100
	if targetBytes <= 0 {
		return 0
	}
	if currentBytes <= targetBytes {
		return int(totalEvents)
	}
	keep := int64(float64(totalEvents) * (float64(targetBytes) / float64(currentBytes)))
	if keep >= totalEvents {
		keep = totalEvents - 1
	}
	if keep < 1 {
		keep = 1
	}
	return int(keep)
}

func estimateBytePruneKeepEvents(totalEvents, currentBytes, targetBytes int64) int {
	if totalEvents <= 0 || currentBytes <= 0 || targetBytes <= 0 {
		return 0
	}
	if currentBytes <= targetBytes {
		return int(totalEvents)
	}
	keep := totalEvents * targetBytes / currentBytes
	if keep >= totalEvents {
		keep = totalEvents - 1
	}
	if keep < 1 {
		keep = 1
	}
	return int(keep)
}

// PruneEventsToByteTarget deletes cold events and reclaims their SQLite pages
// in the same maintenance run. Measuring only the physical file after DELETE
// is not sufficient: on older databases it stays unchanged until VACUUM and
// used to make every subsequent write launch another prune against the same
// apparent overflow.
func (s *Store) PruneEventsToByteTarget(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	maxBytes, targetBytes := s.DiskByteRetentionPolicy()
	if maxBytes <= 0 {
		return 0, nil
	}
	currentBytes := DBFileBytes(s.dbPath)
	if currentBytes < maxBytes {
		return 0, nil
	}
	// The WAL and already-free database pages are reclaimable without evicting
	// any live cache entry. Account for those first so a checkpoint-sized burst
	// cannot make the LRU discard useful events unnecessarily.
	if err := s.ReclaimFreePages(ctx); err != nil {
		return 0, err
	}
	currentBytes = DBFileBytes(s.dbPath)
	if currentBytes < maxBytes {
		return 0, nil
	}

	const maxPasses = 8
	var deletedTotal int64
	for pass := 0; pass < maxPasses && currentBytes >= maxBytes; pass++ {
		var totalEvents int64
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&totalEvents); err != nil {
			return deletedTotal, err
		}
		keep := estimateBytePruneKeepEvents(totalEvents, currentBytes, targetBytes)
		if keep >= int(totalEvents) {
			break
		}
		slog.Warn("db byte budget prune",
			"db_bytes", currentBytes,
			"threshold_bytes", maxBytes,
			"target_bytes", targetBytes,
			"events", totalEvents,
			"keep_events", keep,
			"pass", pass+1,
		)

		deleted, err := s.pruneEvents(ctx, keep, pass == 0)
		if err != nil {
			return deletedTotal, err
		}
		// If the first pass consisted entirely of protected replaceable or
		// pinned cache rows, the byte limit still takes precedence.
		if deleted == 0 && pass == 0 {
			deleted, err = s.pruneEvents(ctx, keep, false)
			if err != nil {
				return deletedTotal, err
			}
		}
		if deleted == 0 {
			break
		}
		deletedTotal += deleted

		// New databases use incremental auto-vacuum; older databases may not.
		// Checkpoint first so WAL bytes and freed main-file pages are both
		// reflected in the next measurement.
		reclaimErr := s.ReclaimFreePages(ctx)
		currentBytes = DBFileBytes(s.dbPath)
		if currentBytes >= maxBytes {
			// A full VACUUM is the compatibility path for databases created
			// before auto_vacuum=INCREMENTAL. Doing it here prevents repeated
			// write-triggered DELETE passes from evicting the whole cache while
			// the physical file remains unchanged.
			if err := s.VacuumFull(ctx); err != nil {
				if reclaimErr != nil {
					return deletedTotal, fmt.Errorf("reclaim free pages: %v; vacuum: %w", reclaimErr, err)
				}
				return deletedTotal, err
			}
			currentBytes = DBFileBytes(s.dbPath)
		} else if reclaimErr != nil {
			return deletedTotal, reclaimErr
		}
	}

	if currentBytes >= maxBytes {
		return deletedTotal, fmt.Errorf("sqlite cache remains over byte budget after pruning: %d >= %d", currentBytes, maxBytes)
	}
	if deletedTotal > 0 {
		slog.Info("db byte budget satisfied", "db_bytes", currentBytes, "threshold_bytes", maxBytes, "deleted_events", deletedTotal)
	}
	return deletedTotal, nil
}

// PruneEventsToDiskTarget deletes least-recently-used or oldest events until
// the row count is estimated to fit the configured SQLite file disk budget.
// SQLite will not return freed pages to the filesystem until incremental or
// full vacuum runs, so this method creates the space that vacuum can reclaim.
func (s *Store) PruneEventsToDiskTarget(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil || s.diskPrunePercent <= 0 {
		return 0, nil
	}
	currentBytes, totalBytes, usedPercent, ok := DBFileUsage(s.dbPath)
	if !ok || usedPercent < float64(s.diskPrunePercent) {
		return 0, nil
	}
	var totalEvents int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&totalEvents); err != nil {
		return 0, err
	}
	keep := estimateDiskPruneKeepEvents(totalEvents, currentBytes, totalBytes, s.diskPruneTargetPercent)
	if keep >= int(totalEvents) {
		return 0, nil
	}
	slog.Warn(
		"db disk budget prune",
		"db_bytes", currentBytes,
		"disk_bytes", totalBytes,
		"used_percent", usedPercent,
		"threshold_percent", s.diskPrunePercent,
		"target_percent", s.diskPruneTargetPercent,
		"events", totalEvents,
		"keep_events", keep,
	)
	return s.PruneEvents(ctx, keep)
}

func (s *Store) RecentByAuthors(ctx context.Context, authors []string, kinds []int, before int64, limit int) ([]nostrx.Event, error) {
	return s.RecentByAuthorsCursor(ctx, authors, kinds, before, "", limit)
}

func (s *Store) RecentByAuthorsCursor(ctx context.Context, authors []string, kinds []int, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	if len(authors) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	if before <= 0 {
		before = time.Now().Unix() + 1
	}
	query := fmt.Sprintf(`SELECT raw_json FROM events
		WHERE pubkey IN (%s) AND kind IN (%s)
		AND (created_at < ? OR (created_at = ? AND id < ?))
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(authors)), placeholders(len(kinds)))
	args := make([]any, 0, len(authors)+len(kinds)+2)
	for _, author := range authors {
		args = append(args, author)
	}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, before, before, beforeID, limit)
	return s.queryEvents(ctx, query, args...)
}

func (s *Store) RecentSummariesByAuthorsCursor(ctx context.Context, authors []string, kinds []int, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	authors = uniqueNonEmpty(authors)
	if len(authors) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	if before <= 0 {
		before = time.Now().Unix() + 1
	}
	if len(authors) <= maxAuthorsRecentSummariesIN {
		return s.recentSummariesByAuthorsCursorOnce(ctx, authors, kinds, before, beforeID, limit)
	}
	var merged []nostrx.Event
	for i := 0; i < len(authors); i += maxAuthorsRecentSummariesIN {
		j := i + maxAuthorsRecentSummariesIN
		if j > len(authors) {
			j = len(authors)
		}
		part, err := s.recentSummariesByAuthorsCursorOnce(ctx, authors[i:j], kinds, before, beforeID, limit)
		if err != nil {
			return nil, err
		}
		merged = append(merged, part...)
	}
	sort.SliceStable(merged, func(a, b int) bool {
		if merged[a].CreatedAt != merged[b].CreatedAt {
			return merged[a].CreatedAt > merged[b].CreatedAt
		}
		return merged[a].ID > merged[b].ID
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

func (s *Store) recentSummariesByAuthorsCursorOnce(ctx context.Context, authors []string, kinds []int, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	if len(authors) == 0 {
		return nil, nil
	}
	query := fmt.Sprintf(`SELECT id, pubkey, created_at, kind, content FROM events
		WHERE pubkey IN (%s) AND kind IN (%s)
		AND (created_at < ? OR (created_at = ? AND id < ?))
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(authors)), placeholders(len(kinds)))
	args := authorKindCursorArgs(authors, kinds, before, beforeID, limit)
	return s.queryEventSummaries(ctx, query, args...)
}

func (s *Store) NewerSummariesByKinds(ctx context.Context, kinds []int, since int64, sinceID string, limit int) ([]nostrx.Event, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	query := fmt.Sprintf(`SELECT id, pubkey, created_at, kind, content FROM events
		WHERE kind IN (%s)
		AND (created_at > ? OR (created_at = ? AND id > ?))
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(kinds)))
	args := kindCursorArgs(kinds, since, sinceID, limit)
	return s.queryEventSummaries(ctx, query, args...)
}

func (s *Store) NewerByAuthorsCursor(ctx context.Context, authors []string, kinds []int, since int64, sinceID string, limit int) ([]nostrx.Event, error) {
	if len(authors) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	query := fmt.Sprintf(`SELECT raw_json FROM events
		WHERE pubkey IN (%s) AND kind IN (%s)
		AND (created_at > ? OR (created_at = ? AND id > ?))
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(authors)), placeholders(len(kinds)))
	args := make([]any, 0, len(authors)+len(kinds)+4)
	for _, author := range authors {
		args = append(args, author)
	}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, since, since, sinceID, limit)
	return s.queryEvents(ctx, query, args...)
}

func (s *Store) NewerSummariesByAuthorsCursor(ctx context.Context, authors []string, kinds []int, since int64, sinceID string, limit int) ([]nostrx.Event, error) {
	if len(authors) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	query := fmt.Sprintf(`SELECT id, pubkey, created_at, kind, content FROM events
		WHERE pubkey IN (%s) AND kind IN (%s)
		AND (created_at > ? OR (created_at = ? AND id > ?))
		ORDER BY created_at DESC, id DESC LIMIT ?`, placeholders(len(authors)), placeholders(len(kinds)))
	args := authorKindCursorArgs(authors, kinds, since, sinceID, limit)
	return s.queryEventSummaries(ctx, query, args...)
}

func (s *Store) RecentByCacheCursor(ctx context.Context, scope, key string, authors []string, kinds []int, before int64, beforeID string, limit int) ([]nostrx.Event, error) {
	if scope == "" || key == "" || len(authors) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > nostrx.MaxRelayQueryLimit {
		limit = nostrx.DefaultRelayQueryLimit
	}
	if before <= 0 {
		before = time.Now().Unix() + 1
	}
	query := fmt.Sprintf(`SELECT e.raw_json FROM events e
		JOIN cache_events ce ON ce.event_id = e.id
		WHERE ce.scope = ? AND ce.cache_key = ?
		AND e.pubkey IN (%s) AND e.kind IN (%s)
		AND (e.created_at < ? OR (e.created_at = ? AND e.id < ?))
		ORDER BY e.created_at DESC, e.id DESC LIMIT ?`, placeholders(len(authors)), placeholders(len(kinds)))
	args := make([]any, 0, 2+len(authors)+len(kinds)+4)
	args = append(args, scope, key)
	for _, author := range authors {
		args = append(args, author)
	}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, before, before, beforeID, limit)
	return s.queryEvents(ctx, query, args...)
}

func (s *Store) RepliesTo(ctx context.Context, eventID string, limit int) ([]nostrx.Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	return s.queryEvents(ctx, `SELECT e.raw_json FROM events e
		JOIN tags t ON t.event_id = e.id
		WHERE t.name = 'e' AND t.value = ? AND e.kind IN (1, 1111)
		ORDER BY e.created_at ASC, e.id ASC LIMIT ?`, eventID, limit)
}

func (s *Store) ReplyCounts(ctx context.Context, eventIDs []string) (map[string]int, error) {
	counts := make(map[string]int, len(eventIDs))
	if len(eventIDs) == 0 {
		return counts, nil
	}

	seen := make(map[string]bool, len(eventIDs))
	ids := make([]string, 0, len(eventIDs))
	for _, id := range eventIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		counts[id] = 0
	}
	if len(ids) == 0 {
		return counts, nil
	}

	query := fmt.Sprintf(`SELECT t.value, COUNT(DISTINCT e.id) FROM tags t
		JOIN events e ON e.id = t.event_id
		WHERE t.name = 'e' AND t.value IN (%s) AND e.kind IN (1, 1111)
		GROUP BY t.value`, placeholders(len(ids)))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

func (s *Store) LatestReplaceableByPubkeys(ctx context.Context, pubkeys []string, kind int) (map[string]*nostrx.Event, error) {
	out := make(map[string]*nostrx.Event, len(pubkeys))
	if len(pubkeys) == 0 {
		return out, nil
	}
	seen := make(map[string]bool, len(pubkeys))
	keys := make([]string, 0, len(pubkeys))
	for _, pubkey := range pubkeys {
		if pubkey == "" || seen[pubkey] {
			continue
		}
		seen[pubkey] = true
		keys = append(keys, pubkey)
	}
	if len(keys) == 0 {
		return out, nil
	}

	query := fmt.Sprintf(`SELECT pubkey, raw_json FROM events
		WHERE kind = ? AND pubkey IN (%s)
		ORDER BY pubkey ASC, created_at DESC, id DESC`, placeholders(len(keys)))
	args := make([]any, 0, len(keys)+1)
	args = append(args, kind)
	for _, pubkey := range keys {
		args = append(args, pubkey)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var pubkey string
		var raw string
		if err := rows.Scan(&pubkey, &raw); err != nil {
			return nil, err
		}
		if _, exists := out[pubkey]; exists {
			continue
		}
		event, err := decodeEvent(raw)
		if err != nil {
			return nil, err
		}
		out[pubkey] = event
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		ids := make([]string, 0, len(out))
		for _, event := range out {
			ids = append(ids, event.ID)
		}
		s.touchEventAccess(ctx, ids)
	}
	return out, nil
}

func (s *Store) LatestReplaceablesByKind(ctx context.Context, kind int) ([]nostrx.Event, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT pubkey, raw_json FROM events WHERE kind = ? ORDER BY pubkey ASC, created_at DESC, id DESC`, kind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]nostrx.Event, 0, 128)
	seen := make(map[string]struct{})
	for rows.Next() {
		var pubkey string
		var raw string
		if err := rows.Scan(&pubkey, &raw); err != nil {
			return nil, err
		}
		if _, ok := seen[pubkey]; ok {
			continue
		}
		seen[pubkey] = struct{}{}
		event, err := decodeEvent(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, *event)
	}
	return out, rows.Err()
}

func (s *Store) Stats(ctx context.Context) (CacheStats, error) {
	var stats CacheStats
	queries := []struct {
		value *int64
		sql   string
	}{
		{&stats.Events, `SELECT COUNT(*) FROM events`},
		{&stats.Tags, `SELECT COUNT(*) FROM tags`},
		{&stats.RelayEvents, `SELECT COUNT(*) FROM relay_events`},
		{&stats.Relays, `SELECT COUNT(*) FROM relay_status`},
	}
	for _, query := range queries {
		if err := s.db.QueryRowContext(ctx, query.sql).Scan(query.value); err != nil {
			return CacheStats{}, err
		}
	}
	return stats, nil
}

func (s *Store) queueDirtyReplyStats(noteIDs []string) {
	if len(noteIDs) == 0 {
		return
	}
	s.dirtyRepliesMu.Lock()
	for _, noteID := range noteIDs {
		if noteID == "" {
			continue
		}
		s.dirtyReplies[noteID] = struct{}{}
	}
	s.dirtyRepliesMu.Unlock()
}

func (s *Store) takeDirtyReplyStats(limit int) []string {
	if limit <= 0 {
		limit = 128
	}
	s.dirtyRepliesMu.Lock()
	defer s.dirtyRepliesMu.Unlock()
	if len(s.dirtyReplies) == 0 {
		return nil
	}
	out := make([]string, 0, min(limit, len(s.dirtyReplies)))
	for noteID := range s.dirtyReplies {
		out = append(out, noteID)
		delete(s.dirtyReplies, noteID)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Store) recomputeDirtyReplyStats() {
	ids := s.takeDirtyReplyStats(32)
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(s.bgCtx, 4*time.Second)
	defer cancel()
	type replyStatUpdate struct {
		noteID      string
		direct      int
		descendants int
		lastReplyAt int64
	}
	updates := make([]replyStatUpdate, 0, len(ids))
	retry := make([]string, 0, len(ids))
	for _, noteID := range ids {
		directReplies, err := s.countDirectReplies(ctx, noteID)
		if err != nil {
			retry = append(retry, noteID)
			continue
		}
		descendantReplies, lastReplyAt, err := s.descendantStats(ctx, noteID)
		if err != nil {
			retry = append(retry, noteID)
			continue
		}
		updates = append(updates, replyStatUpdate{
			noteID:      noteID,
			direct:      directReplies,
			descendants: descendantReplies,
			lastReplyAt: lastReplyAt,
		})
	}
	if len(retry) > 0 {
		s.queueDirtyReplyStats(retry)
		retry = retry[:0]
	}
	if len(updates) == 0 {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		for _, update := range updates {
			retry = append(retry, update.noteID)
		}
		s.queueDirtyReplyStats(retry)
		return
	}
	defer func() { _ = tx.Rollback() }()
	for _, update := range updates {
		if err := applyReplyStatUpdateTx(ctx, tx, update.noteID, update.direct, update.descendants, update.lastReplyAt); err != nil {
			retry = append(retry, update.noteID)
		}
	}
	if err := tx.Commit(); err != nil {
		retry = retry[:0]
		for _, update := range updates {
			retry = append(retry, update.noteID)
		}
	} else {
		noteIDs := make([]string, 0, len(updates))
		for _, update := range updates {
			noteIDs = append(noteIDs, update.noteID)
		}
		s.syncReplyStatsBestEffort(ctx, noteIDs)
	}
	if len(retry) > 0 {
		s.queueDirtyReplyStats(retry)
	}
}

// RequestPruneAsync schedules retention/disk-budget pruning through the same
// tracked, single-flight gate used by normal write-triggered pruning.
func (s *Store) RequestPruneAsync() {
	s.requestPruneAsync(true)
}

func (s *Store) maybePruneAsync() {
	s.requestPruneAsync(false)
}

func (s *Store) requestPruneAsync(force bool) {
	maxBytes, _ := s.DiskByteRetentionPolicy()
	if s.retentionMax <= 0 && s.diskPrunePercent <= 0 && maxBytes <= 0 {
		return
	}
	interval := s.pruneEvery
	if interval <= 0 {
		interval = 1000
	}
	writes := s.writeCount.Add(1)
	// The first post-start write should reconcile any preexisting overflow
	// (e.g. after enabling retention on an already-large DB). After that we
	// fall back to the regular periodic cadence to avoid counting on every save.
	if !force && writes != 1 && writes%interval != 0 {
		// A fixed byte budget is a hard trigger: check it after each successful
		// write batch so a busy desktop does not wait for the periodic cadence.
		if maxBytes <= 0 || DBFileBytes(s.dbPath) < maxBytes {
			return
		}
	}
	if !s.pruning.CompareAndSwap(false, true) {
		return
	}
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		defer s.pruning.Store(false)
		ctx, cancel := context.WithTimeout(s.bgCtx, pruneTimeout())
		defer cancel()
		if s.diskPrunePercent > 0 {
			if deleted, err := s.PruneEventsToDiskTarget(ctx); err != nil {
				slog.Warn("periodic disk budget prune failed", "err", err)
			} else if deleted > 0 {
				slog.Info("periodic disk budget prune complete", "deleted_events", deleted)
			}
		}
		maxBytes, _ := s.DiskByteRetentionPolicy()
		if maxBytes > 0 {
			if deleted, err := s.PruneEventsToByteTarget(ctx); err != nil {
				slog.Warn("periodic byte budget prune failed", "err", err)
			} else if deleted > 0 {
				slog.Info("periodic byte budget prune complete", "deleted_events", deleted)
			}
		}
		if s.retentionMax > 0 {
			if _, err := s.PruneEvents(ctx, s.retentionMax); err != nil {
				slog.Debug("periodic prune failed", "err", err)
			}
		}
		if deleted, err := s.sweepStaleTags(ctx, tagSweepWindowRows, tagSweepMaxWindows); err != nil {
			slog.Warn("stale tag sweep failed", "deleted_tags", deleted, "err", err)
		} else if deleted > 0 {
			slog.Info("stale tag sweep complete", "deleted_tags", deleted)
		}
	}()
}

// DeleteEventsForTesting removes events by id (tags cascade on FK). note_links
// rows are not removed; used by integration tests where reply edges exist before
// bodies are refetched from relays.
func (s *Store) DeleteEventsForTesting(ctx context.Context, noteIDs []string) error {
	if s == nil || s.db == nil {
		return nil
	}
	ids := uniqueNonEmpty(noteIDs)
	if len(ids) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ph := placeholders(len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE id IN (`+ph+`)`, args...)
	if err != nil {
		return err
	}
	if deleted, _ := result.RowsAffected(); deleted > 0 {
		return s.invalidateFeedSnapshotsLocked(ctx)
	}
	return nil
}

func (s *Store) DBStats() sql.DBStats {
	if s == nil || s.db == nil {
		return sql.DBStats{}
	}
	return s.db.Stats()
}

func (s *Store) DirtyReplyStatsPending() int {
	s.dirtyRepliesMu.Lock()
	defer s.dirtyRepliesMu.Unlock()
	return len(s.dirtyReplies)
}
