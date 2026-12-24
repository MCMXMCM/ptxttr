package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"modernc.org/sqlite"
)

// connHookOnce guards a single registration of the package-level connection
// hook. database/sql opens new pool connections lazily under contention; without
// this hook, modernc.org/sqlite gives each new connection SQLite defaults
// (busy_timeout=0, synchronous=FULL, foreign_keys=OFF, etc.), so PRAGMAs run
// once during migrate would only affect that single migrate-time connection.
var connHookOnce sync.Once

// defaultWALAutoCheckpointPages is the WAL size, in pages, at which SQLite
// checkpoints on its own. PTXT_SQLITE_WAL_AUTOCHECKPOINT_PAGES overrides it.
const defaultWALAutoCheckpointPages = 4000

func sqliteTempStorePragma() string {
	switch strings.ToUpper(strings.TrimSpace(os.Getenv("PTXT_SQLITE_TEMP_STORE"))) {
	case "FILE", "1":
		return "FILE"
	case "DEFAULT", "0":
		return "DEFAULT"
	default:
		return "MEMORY"
	}
}

// perConnectionPragmas returns the PRAGMAs that must be set on every pooled
// SQLite connection. Database-wide settings (journal_mode=WAL,
// auto_vacuum=INCREMENTAL) are intentionally left in migrate.
//
// Env values are read on every connection so operators can tune the live
// process by editing the env and forcing a pool reconnect (e.g. via
// PTXT_SQLITE_MAX_OPEN_CONNS churn) without restarting.
func perConnectionPragmas() []string {
	cacheKiB := positiveIntEnv("PTXT_SQLITE_CACHE_KIB", 32768)
	mmapBytes := nonNegativeInt64Env("PTXT_SQLITE_MMAP_BYTES", 134217728)
	// Checkpoints are where synchronous=NORMAL pays for fsync and for copying
	// WAL pages into the main file, so their frequency sets a floor under
	// ingest cost: saving a batch of notes measured about 17% faster at 4000
	// pages than at 800. The price is a WAL that grows to roughly 16 MiB
	// (4000 x 4 KiB pages) between checkpoints instead of about 3 MiB.
	walAutoCheckpointPages := positiveIntEnv("PTXT_SQLITE_WAL_AUTOCHECKPOINT_PAGES", defaultWALAutoCheckpointPages)
	busyTimeoutMS := positiveIntEnv("PTXT_SQLITE_BUSY_TIMEOUT_MS", 5000)
	return []string{
		`PRAGMA foreign_keys=ON`,
		`PRAGMA synchronous=NORMAL`,
		fmt.Sprintf(`PRAGMA cache_size=-%d`, cacheKiB),
		fmt.Sprintf(`PRAGMA temp_store=%s`, sqliteTempStorePragma()),
		fmt.Sprintf(`PRAGMA mmap_size=%d`, mmapBytes),
		fmt.Sprintf(`PRAGMA wal_autocheckpoint=%d`, walAutoCheckpointPages),
		fmt.Sprintf(`PRAGMA busy_timeout=%d`, busyTimeoutMS),
	}
}

// registerConnectionHook wires perConnectionPragmas into modernc's connection
// pipeline. Called once per process from Open via connHookOnce; the hook itself
// is package-global, so every sql.Open("sqlite", ...) in this binary (incl.
// tests) gets the same per-connection setup.
func registerConnectionHook() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		for _, stmt := range perConnectionPragmas() {
			if _, err := conn.ExecContext(context.Background(), stmt, nil); err != nil {
				return fmt.Errorf("apply %q: %w", stmt, err)
			}
		}
		return nil
	})
}
