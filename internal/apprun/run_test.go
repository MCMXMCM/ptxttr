package apprun

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/store"
)

func TestApplySavedDesktopCacheLimitOverridesPackagedDefault(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "cache-limit.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	const saved = int64(4 * 1024 * 1024 * 1024)
	if err := st.SetAppMeta(ctx, store.AppMetaKeyCacheMaxBytes, "4294967296"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		DesktopMode:        true,
		DBMaxBytes:         store.DefaultCacheMaxBytes,
		DBPruneTargetBytes: store.DefaultCacheMaxBytes * 9 / 10,
	}

	applySavedDesktopCacheLimit(ctx, &cfg, st)

	if cfg.DBMaxBytes != saved || cfg.DBPruneTargetBytes != saved*9/10 {
		t.Fatalf("cache policy = (%d, %d), want (%d, %d)", cfg.DBMaxBytes, cfg.DBPruneTargetBytes, saved, saved*9/10)
	}
	if !cfg.RetentionByAccess {
		t.Fatal("saved desktop cache limit did not enable LRU retention")
	}
}

func TestApplySavedDesktopCacheLimitDoesNotAffectHostedServer(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "cache-limit.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetAppMeta(ctx, store.AppMetaKeyCacheMaxBytes, "4294967296"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DBMaxBytes: 123, DBPruneTargetBytes: 100}

	applySavedDesktopCacheLimit(ctx, &cfg, st)

	if cfg.DBMaxBytes != 123 || cfg.DBPruneTargetBytes != 100 {
		t.Fatalf("hosted cache policy changed to (%d, %d)", cfg.DBMaxBytes, cfg.DBPruneTargetBytes)
	}
}

func TestApplyTUIDefaultsSetsTightMemoryBudgetsWithoutOverridingExplicitEnv(t *testing.T) {
	keys := []string{
		"PTXT_MEMORY_LIMIT_BYTES",
		"PTXT_SQLITE_MAX_OPEN_CONNS",
		"PTXT_SQLITE_MAX_IDLE_CONNS",
		"PTXT_SQLITE_CACHE_KIB",
		"PTXT_SQLITE_MMAP_BYTES",
		"PTXT_SQLITE_TEMP_STORE",
		"PTXT_REPLACEABLE_HISTORY",
		"PTXT_RELAY_WS_COMPRESSION",
		"PTXT_SQLITE_CONN_MAX_IDLE_TIME",
		"PTXT_SIDECAR_LRU_SIZE",
		"PTXT_INGEST_VERIFY_PARALLEL",
		"PTXT_DB_MAX_BYTES",
		"PTXT_DB_PRUNE_TARGET_BYTES",
		"PTXT_VIEWER_CRAWLER_INTERVAL",
		"PTXT_VIEWER_CRAWLER_REDUCED_INTERVAL",
		"PTXT_VIEWER_CRAWLER_REPLY_WARM_LIMIT",
		"PTXT_HYDRATION_SWEEP_INTERVAL",
		"PTXT_HYDRATION_NOTE_REPLIES_BATCH",
		"PTXT_WARM_QUEUE_CAPACITY",
	}
	for _, key := range keys {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	t.Setenv("PTXT_SQLITE_CACHE_KIB", "2048")

	ApplyTUIDefaults()

	if got := os.Getenv("PTXT_SQLITE_CACHE_KIB"); got != "2048" {
		t.Fatalf("explicit env override clobbered: got %q, want 2048", got)
	}
	if got := os.Getenv("PTXT_SQLITE_MAX_OPEN_CONNS"); got != "2" {
		t.Fatalf("PTXT_SQLITE_MAX_OPEN_CONNS = %q, want 2", got)
	}
	if got := os.Getenv("PTXT_SQLITE_MMAP_BYTES"); got != "0" {
		t.Fatalf("PTXT_SQLITE_MMAP_BYTES = %q, want 0", got)
	}
	if got := os.Getenv("PTXT_SQLITE_TEMP_STORE"); got != "FILE" {
		t.Fatalf("PTXT_SQLITE_TEMP_STORE = %q, want FILE", got)
	}
	if got := os.Getenv("PTXT_REPLACEABLE_HISTORY"); got != "false" {
		t.Fatalf("PTXT_REPLACEABLE_HISTORY = %q, want false", got)
	}
	if got := os.Getenv("PTXT_MEMORY_LIMIT_BYTES"); got != "134217728" {
		t.Fatalf("PTXT_MEMORY_LIMIT_BYTES = %q, want 134217728", got)
	}
	if got := os.Getenv("PTXT_DB_MAX_BYTES"); got != "536870912" {
		t.Fatalf("PTXT_DB_MAX_BYTES = %q, want 536870912", got)
	}
	t.Setenv("PTXT_DB_MAX_BYTES", "2147483648")
	_ = os.Unsetenv("PTXT_DB_PRUNE_TARGET_BYTES")
	ApplyTUIDefaults()
	if got := os.Getenv("PTXT_DB_PRUNE_TARGET_BYTES"); got != "0" {
		t.Fatalf("custom cache budget inherited the smaller default prune target %q", got)
	}
}
