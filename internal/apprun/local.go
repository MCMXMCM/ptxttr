package apprun

import (
	"os"
	"runtime"
	"strconv"

	"ptxt-nstr/internal/store"
)

const (
	tuiMemoryLimitBytes int64 = 128 * 1024 * 1024
	tuiCacheMaxBytes    int64 = 512 * 1024 * 1024
	tuiCachePruneTarget       = tuiCacheMaxBytes * 9 / 10
)

func setEnvDefaults(defaults map[string]string) {
	for key, value := range defaults {
		if _, ok := os.LookupEnv(key); !ok {
			_ = os.Setenv(key, value)
		}
	}
}

func defaultLocalVerifyParallel() string {
	n := runtime.NumCPU()
	if n < 2 {
		n = 2
	}
	if n > 4 {
		n = 4
	}
	return strconv.Itoa(n)
}

// ApplyTUIDefaults sets tight memory, SQLite pool, and background-crawler
// budgets tailored for the single-user terminal client. Call before
// ApplyLocalDefaults and memlimit.ApplyDefaultFromEnv so explicit user env
// overrides always win.
func ApplyTUIDefaults() {
	pruneTarget := tuiCachePruneTarget
	if _, custom := os.LookupEnv("PTXT_DB_MAX_BYTES"); custom {
		// Let the store derive its 90% target from the user's actual limit.
		pruneTarget = 0
	}
	setEnvDefaults(map[string]string{
		"PTXT_MEMORY_LIMIT_BYTES":              strconv.FormatInt(tuiMemoryLimitBytes, 10),
		"PTXT_SQLITE_MAX_OPEN_CONNS":           "2",
		"PTXT_SQLITE_MAX_IDLE_CONNS":           "1",
		"PTXT_SQLITE_CACHE_KIB":                "4096",
		"PTXT_SQLITE_MMAP_BYTES":               "0",
		"PTXT_SQLITE_TEMP_STORE":               "FILE",
		"PTXT_SQLITE_CONN_MAX_IDLE_TIME":       "60s",
		"PTXT_SIDECAR_LRU_SIZE":                "512",
		"PTXT_REPLACEABLE_HISTORY":             "false",
		"PTXT_INGEST_VERIFY_PARALLEL":          defaultLocalVerifyParallel(),
		"PTXT_RELAY_WS_COMPRESSION":            "0",
		"PTXT_DB_MAX_BYTES":                    strconv.FormatInt(tuiCacheMaxBytes, 10),
		"PTXT_DB_PRUNE_TARGET_BYTES":           strconv.FormatInt(pruneTarget, 10),
		"PTXT_VIEWER_CRAWLER_INTERVAL":         "2m",
		"PTXT_VIEWER_CRAWLER_REDUCED_INTERVAL": "10m",
		"PTXT_VIEWER_CRAWLER_REPLY_WARM_LIMIT": "12",
		"PTXT_HYDRATION_SWEEP_INTERVAL":        "10m",
		"PTXT_HYDRATION_NOTE_REPLIES_BATCH":    "6",
		"PTXT_WARM_QUEUE_CAPACITY":             "32",
	})
}

// ApplyLocalDefaults sets shared single-user cache and worker budgets before
// config.Load. Each entry point chooses its own data directory and transport.
func ApplyLocalDefaults() {
	setEnvDefaults(map[string]string{
		"PTXT_EVENT_RETENTION":                          "0",
		"PTXT_RETENTION_BY_ACCESS":                      "true",
		"PTXT_DB_MAX_BYTES":                             strconv.FormatInt(store.DefaultCacheMaxBytes, 10),
		"PTXT_DB_PRUNE_TARGET_BYTES":                    strconv.FormatInt(store.DefaultCacheMaxBytes*9/10, 10),
		"PTXT_DB_MAX_DISK_PERCENT":                      "0",
		"PTXT_SQLITE_MAX_OPEN_CONNS":                    "4",
		"PTXT_SQLITE_MAX_IDLE_CONNS":                    "2",
		"PTXT_SQLITE_CACHE_KIB":                         "8192",
		"PTXT_SQLITE_MMAP_BYTES":                        "0",
		"PTXT_SQLITE_TEMP_STORE":                        "FILE",
		"PTXT_INGEST_VERIFY_PARALLEL":                   defaultLocalVerifyParallel(),
		"PTXT_RELAY_MAX_OUTBOUND_CONNS":                 "12",
		"PTXT_WARM_WORKERS":                             "1",
		"PTXT_WARM_QUEUE_CAPACITY":                      "64",
		"PTXT_HYDRATION_NOTE_REPLIES_BATCH":             "16",
		"PTXT_HYDRATION_ENABLED":                        "true",
		"PTXT_VIEWER_CRAWLER_ENABLED":                   "true",
		"PTXT_VIEWER_CRAWLER_INTERVAL":                  "30s",
		"PTXT_VIEWER_CRAWLER_DEGREE2_INTERVAL":          "5m",
		"PTXT_VIEWER_CRAWLER_DEGREE3_INTERVAL":          "30m",
		"PTXT_VIEWER_CRAWLER_REDUCED_INTERVAL":          "5m",
		"PTXT_VIEWER_CRAWLER_DIRECT_METADATA_INTERVAL":  "15m",
		"PTXT_VIEWER_CRAWLER_DEGREE2_METADATA_INTERVAL": "6h",
		"PTXT_VIEWER_CRAWLER_DEGREE3_METADATA_INTERVAL": "24h",
		"PTXT_VIEWER_CRAWLER_PROFILE_INTERVAL":          "6h",
		"PTXT_ACTIVE_VIEWER_TRENDING":                   "false",
		"PTXT_COALESCE_ENABLED":                         "false",
		"PTXT_COMPACT_ON_START":                         "false",
	})
}
