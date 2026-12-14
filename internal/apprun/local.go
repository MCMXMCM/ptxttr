package apprun

import (
	"os"
	"strconv"

	"ptxt-nstr/internal/store"
)

// ApplyLocalDefaults sets shared single-user cache and worker budgets before
// config.Load. Each entry point chooses its own data directory and transport.
func ApplyLocalDefaults() {
	defaults := map[string]string{
		"PTXT_EVENT_RETENTION":                          "0",
		"PTXT_RETENTION_BY_ACCESS":                      "true",
		"PTXT_DB_MAX_BYTES":                             strconv.FormatInt(store.DefaultCacheMaxBytes, 10),
		"PTXT_DB_PRUNE_TARGET_BYTES":                    strconv.FormatInt(store.DefaultCacheMaxBytes*9/10, 10),
		"PTXT_DB_MAX_DISK_PERCENT":                      "0",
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
	}
	for key, value := range defaults {
		if _, ok := os.LookupEnv(key); !ok {
			_ = os.Setenv(key, value)
		}
	}
}
