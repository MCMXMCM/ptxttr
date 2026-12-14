package config

import (
	"slices"
	"testing"
	"time"
)

func TestGuestDocumentUsesSmallInstanceWorkerDefaults(t *testing.T) {
	for _, key := range []string{
		"PTXT_WARM_WORKERS", "PTXT_WARM_QUEUE_CAPACITY", "PTXT_WARM_JOB_TIMEOUT_MS",
		"PTXT_RELAY_MAX_OUTBOUND_CONNS", "PTXT_HYDRATION_NOTE_REPLIES_BATCH",
	} {
		t.Setenv(key, "")
	}
	cfg := Load()
	if cfg.WarmWorkers != 2 || cfg.WarmQueueCapacity != 128 ||
		cfg.WarmJobTimeout != 20*time.Second || cfg.RelayMaxOutboundConns != 12 || cfg.HydrationNoteRepliesBatch != 8 {
		t.Fatalf("unexpected small-instance defaults: %#v", cfg)
	}
}

func TestRelayTierDefaultsLeaveOutUnreachableNostrBand(t *testing.T) {
	for _, key := range []string{"PTXT_INDEXER_RELAYS", "PTXT_INDEXER_NIP50_RELAYS", "PTXT_TRENDING_SEARCH_RELAYS"} {
		t.Setenv(key, "")
	}
	cfg := Load()
	if want := []string{"wss://relay.primal.net"}; !slices.Equal(cfg.IndexerRelays, want) {
		t.Fatalf("IndexerRelays = %v, want %v", cfg.IndexerRelays, want)
	}
	// Search tiers only list relays that answer their queries.
	if len(cfg.IndexerNIP50Relays) != 0 {
		t.Fatalf("IndexerNIP50Relays = %v, want none by default", cfg.IndexerNIP50Relays)
	}
	if want := []string{"wss://relay.ditto.pub"}; !slices.Equal(cfg.TrendingSearchRelays, want) {
		t.Fatalf("TrendingSearchRelays = %v, want %v", cfg.TrendingSearchRelays, want)
	}
}

func TestTrafficShieldUsesSmallInstanceDefaults(t *testing.T) {
	for _, key := range []string{
		"PTXT_ANON_RATE_BURST", "PTXT_ANON_RATE_PER_SEC",
		"PTXT_BOT_RATE_BURST", "PTXT_BOT_RATE_PER_SEC",
	} {
		t.Setenv(key, "")
	}
	cfg := Load()
	if cfg.AnonymousRateBurst != 30 || cfg.AnonymousRatePerSec != 2 ||
		cfg.BotRateBurst != 6 || cfg.BotRatePerSec != 0.1 {
		t.Fatalf("unexpected traffic shield defaults: %#v", cfg)
	}
}

func TestDurationEnvFallsBackForInvalidValues(t *testing.T) {
	t.Setenv("PTXT_TEST_TIMEOUT", "not-a-number")
	if got := durationEnv("PTXT_TEST_TIMEOUT", 1500*time.Millisecond); got != 1500*time.Millisecond {
		t.Fatalf("durationEnv invalid = %s, want fallback", got)
	}
	t.Setenv("PTXT_TEST_TIMEOUT", "0")
	if got := durationEnv("PTXT_TEST_TIMEOUT", 1500*time.Millisecond); got != 1500*time.Millisecond {
		t.Fatalf("durationEnv zero = %s, want fallback", got)
	}
}

func TestDurationEnvParsesMilliseconds(t *testing.T) {
	t.Setenv("PTXT_TEST_TIMEOUT", "2500")
	if got := durationEnv("PTXT_TEST_TIMEOUT", time.Second); got != 2500*time.Millisecond {
		t.Fatalf("durationEnv = %s, want 2500ms", got)
	}
}

func TestBoolEnvParsesKnownValues(t *testing.T) {
	t.Setenv("PTXT_TEST_BOOL", "yes")
	if !boolEnv("PTXT_TEST_BOOL", false) {
		t.Fatal("boolEnv yes = false, want true")
	}
	t.Setenv("PTXT_TEST_BOOL", "off")
	if boolEnv("PTXT_TEST_BOOL", true) {
		t.Fatal("boolEnv off = true, want false")
	}
	t.Setenv("PTXT_TEST_BOOL", "maybe")
	if !boolEnv("PTXT_TEST_BOOL", true) {
		t.Fatal("boolEnv unknown did not use fallback")
	}
}

func TestIntEnvFallsBackForInvalidValues(t *testing.T) {
	t.Setenv("PTXT_TEST_INT", "not-a-number")
	if got := intEnv("PTXT_TEST_INT", 42); got != 42 {
		t.Fatalf("intEnv invalid = %d, want fallback", got)
	}
	t.Setenv("PTXT_TEST_INT", "123")
	if got := intEnv("PTXT_TEST_INT", 42); got != 123 {
		t.Fatalf("intEnv = %d, want 123", got)
	}
}

func TestNonNegativeIntEnvAllowsZero(t *testing.T) {
	t.Setenv("PTXT_TEST_NON_NEGATIVE", "0")
	if got := nonNegativeIntEnv("PTXT_TEST_NON_NEGATIVE", 42); got != 0 {
		t.Fatalf("nonNegativeIntEnv zero = %d, want 0", got)
	}
	t.Setenv("PTXT_TEST_NON_NEGATIVE", "-1")
	if got := nonNegativeIntEnv("PTXT_TEST_NON_NEGATIVE", 42); got != 42 {
		t.Fatalf("nonNegativeIntEnv negative = %d, want fallback", got)
	}
}

func TestFloatEnvFallsBackForInvalidValues(t *testing.T) {
	t.Setenv("PTXT_TEST_FLOAT", "not-a-number")
	if got := floatEnv("PTXT_TEST_FLOAT", 1.5); got != 1.5 {
		t.Fatalf("floatEnv invalid = %f, want fallback", got)
	}
	t.Setenv("PTXT_TEST_FLOAT", "2.25")
	if got := floatEnv("PTXT_TEST_FLOAT", 1.5); got != 2.25 {
		t.Fatalf("floatEnv = %f, want 2.25", got)
	}
}

func TestDurationEnvDurationParsesStrings(t *testing.T) {
	t.Setenv("PTXT_TEST_WINDOW", "2h")
	if got := durationEnvDuration("PTXT_TEST_WINDOW", time.Hour); got != 2*time.Hour {
		t.Fatalf("durationEnvDuration = %s, want 2h", got)
	}
	t.Setenv("PTXT_TEST_WINDOW", "bad")
	if got := durationEnvDuration("PTXT_TEST_WINDOW", time.Hour); got != time.Hour {
		t.Fatalf("durationEnvDuration invalid = %s, want fallback", got)
	}
}

func TestSeedAuthorNoteLookbackEnv(t *testing.T) {
	t.Setenv("PTXT_SEED_LB", "720h")
	if got := seedAuthorNoteLookbackEnv("PTXT_SEED_LB", 24*time.Hour); got != 720*time.Hour {
		t.Fatalf("lookback = %s, want 720h", got)
	}
	t.Setenv("PTXT_SEED_LB", "0")
	if got := seedAuthorNoteLookbackEnv("PTXT_SEED_LB", 24*time.Hour); got != 0 {
		t.Fatalf("lookback disabled = %s, want 0", got)
	}
	t.Setenv("PTXT_SEED_LB", "")
	if got := seedAuthorNoteLookbackEnv("PTXT_SEED_LB", 24*time.Hour); got != 24*time.Hour {
		t.Fatalf("lookback empty = %s, want fallback", got)
	}
}

func TestIngestVerifyParallelEnv(t *testing.T) {
	t.Setenv("PTXT_INGEST_VERIFY_PARALLEL", "")
	if got := ingestVerifyParallelEnv(); got != 0 {
		t.Fatalf("empty = %d, want 0", got)
	}
	t.Setenv("PTXT_INGEST_VERIFY_PARALLEL", "4")
	if got := ingestVerifyParallelEnv(); got != 4 {
		t.Fatalf("4 = %d", got)
	}
	t.Setenv("PTXT_INGEST_VERIFY_PARALLEL", "99")
	if got := ingestVerifyParallelEnv(); got != 32 {
		t.Fatalf("cap = %d, want 32", got)
	}
	t.Setenv("PTXT_INGEST_VERIFY_PARALLEL", "-1")
	if got := ingestVerifyParallelEnv(); got != 0 {
		t.Fatalf("negative = %d, want 0", got)
	}
}

func TestServerModeEnvDefaultsAndCompatibility(t *testing.T) {
	t.Setenv("PTXT_SERVER_MODE", "")
	t.Setenv("PTXT_OPTIONAL_RELAY_BACKEND", "")
	t.Setenv("PTXT_SHARE_SERVER_TRANSITIONAL_FALLBACKS", "")
	cfg := Load()
	if cfg.ServerMode != ServerModeApp {
		t.Fatalf("default server mode = %q, want %q", cfg.ServerMode, ServerModeApp)
	}
	if cfg.ShareServerTransitionalFallbacks {
		t.Fatal("default share transitional fallbacks = true, want false")
	}

	t.Setenv("PTXT_OPTIONAL_RELAY_BACKEND", "1")
	cfg = Load()
	if cfg.ServerMode != ServerModeShare {
		t.Fatalf("optional relay backend compatibility mode = %q, want %q", cfg.ServerMode, ServerModeShare)
	}

	t.Setenv("PTXT_SERVER_MODE", "app")
	cfg = Load()
	if cfg.ServerMode != ServerModeApp {
		t.Fatalf("explicit app mode = %q, want %q", cfg.ServerMode, ServerModeApp)
	}

	t.Setenv("PTXT_SERVER_MODE", "share")
	cfg = Load()
	if cfg.ServerMode != ServerModeShare {
		t.Fatalf("explicit share mode = %q, want %q", cfg.ServerMode, ServerModeShare)
	}

	t.Setenv("PTXT_SHARE_SERVER_TRANSITIONAL_FALLBACKS", "0")
	cfg = Load()
	if cfg.ShareServerTransitionalFallbacks {
		t.Fatal("share transitional fallbacks override = true, want false")
	}
}
