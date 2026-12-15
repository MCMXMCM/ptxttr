package httpx

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

var serverCloseTimeout = 5 * time.Second

// WebAssets is supplied only by the HTTP front ends. Keeping the embed
// directives outside the engine lets Go build the terminal with no web bundle.
type WebAssets struct {
	Templates, Static fs.FS
	Version           string
}

func (a WebAssets) basePath() string { return "/static/" + a.Version }

type Server struct {
	inProcess                bool
	assets                   WebAssets
	cfg                      config.Config
	store                    *store.Store
	nostr                    *nostrx.Client
	templates                *template.Template
	metrics                  *appMetrics
	warmer                   *warmQueue
	intentWarmer             *warmQueue
	avatarCache              *avatarCache
	nip05Cache               *ttlCache[nostrx.NIP05VerificationResult]
	resolvedAuthors          *resolvedAuthorsCache
	activeViewers            *activeViewers
	hydrationTouches         *hydrationTouchCache
	searchStoreCache         *ttlCache[store.SearchNotesResult]
	tagStoreCache            *ttlCache[store.SearchNotesResult]
	tagPageCache             *ttlCache[TagPageData]
	guestFeedCache           *ttlCache[FeedPageData]
	anonymousHTMLCache       *ttlCache[anonymousHTMLDocument]
	guestProfileCountsCache  *ttlCache[store.ProfileTimelineCounts]
	threadTelemetry          *threadTelemetryHub
	readsTrendingCache       *ttlCache[[]TrendingNote]
	searchLimiter            *searchLimiter
	anonymousLimiter         *searchLimiter
	anonymousOptionalLimiter *searchLimiter
	botLimiter               *searchLimiter
	viewerLimiter            *searchLimiter
	allowPrivateAvatarHosts  bool
	searchGroup              *searchStoreSingleFlight
	tagGroup                 *tagSingleFlight
	refreshMu                sync.Mutex
	inFlight                 map[string]chan struct{}
	ctx                      context.Context
	cancel                   context.CancelFunc
	backgroundWG             sync.WaitGroup
	lastRequestAt            atomic.Int64
	activeRequests           atomic.Int64
	maintenanceSeed          atomic.Bool
	maintenanceViewer        atomic.Bool
	maintenanceHydration     atomic.Bool
	maintenanceTrending      atomic.Bool
	backgroundActive         atomic.Bool
	backgroundMode           atomic.Int32
	userAsyncQueue           chan func()
	relayWriteSem            chan struct{}

	healthProbeFails  atomic.Uint32
	healthLastOK      atomic.Bool
	healthLastProbeMS atomic.Int64
	healthDegraded    atomic.Bool

	nip50Mu           sync.Mutex
	nip50FallbackAt   []time.Time
	viewerGraphCursor atomic.Uint64
	viewerNoteCursor  atomic.Uint64
	// guestSliceCache holds the decoded ready guest slice generation; see
	// currentGuestSliceView. guestSliceCacheMu serializes rebuilds.
	guestSliceCache   atomic.Pointer[guestSliceView]
	guestSliceCacheMu sync.Mutex
	// debugAnonymousAuthors keeps notes inserted through /debug/seed-note
	// reachable under the same anonymous-scope policy exercised by e2e tests.
	// The endpoint is only registered when Debug is enabled. The epoch moves
	// with each addition so cached guest memberships pick the author up.
	debugAnonymousAuthors sync.Map
	debugAnonymousEpoch   atomic.Uint64
}

// New constructs the HTTP application with the supplied web bundle.
func New(cfg config.Config, st *store.Store, nostrClient *nostrx.Client, assets WebAssets) (*Server, error) {
	if assets.Templates == nil || assets.Static == nil || assets.Version == "" {
		return nil, errors.New("missing web assets")
	}
	tmpl, err := template.New("").Funcs(templateFuncs()).ParseFS(assets.Templates, "*.html")
	if err != nil {
		return nil, err
	}
	return newServer(cfg, st, nostrClient, assets, tmpl), nil
}

// NewCore starts only the local engine and its workers. No templates are
// parsed and no listener or HTTP health check is started.
func NewCore(cfg config.Config, st *store.Store, nostrClient *nostrx.Client) *Server {
	cfg.DesktopMode, cfg.ServerMode = true, "app"
	cfg.PprofAddr, cfg.HealthProbeEnabled = "", false
	return newServer(cfg, st, nostrClient, WebAssets{}, nil)
}

func newServer(cfg config.Config, st *store.Store, nostrClient *nostrx.Client, assets WebAssets, tmpl *template.Template) *Server {
	userAsyncWorkers := userAsyncWorkerCount
	if cfg.DesktopMode {
		userAsyncWorkers = 1
	}
	server := &Server{
		inProcess:          tmpl == nil,
		assets:             assets,
		cfg:                cfg,
		store:              st,
		nostr:              nostrClient,
		templates:          tmpl,
		metrics:            newAppMetrics(),
		nip05Cache:         newNIP05VerificationCache(),
		resolvedAuthors:    newResolvedAuthorsCache(),
		activeViewers:      newActiveViewers(),
		hydrationTouches:   newHydrationTouchCache(hydrationTouchDebounceTTL, hydrationTouchCacheMaxLen),
		searchStoreCache:   newSearchStoreCache(),
		tagStoreCache:      newTagStoreCache(),
		tagPageCache:       newTagPageCache(),
		guestFeedCache:     newGuestFeedPageCache(),
		readsTrendingCache: newReadsTrendingCache(),
		searchGroup:        newSearchStoreSingleFlight(),
		tagGroup:           newTagSingleFlight(),
		inFlight:           make(map[string]chan struct{}),
		userAsyncQueue:     make(chan func(), userAsyncQueueCapacity),
		relayWriteSem:      make(chan struct{}, userAsyncWorkers),
	}
	if tmpl != nil {
		server.avatarCache = newAvatarCache(avatarCacheCapacity)
		server.anonymousHTMLCache = newAnonymousHTMLCache()
		server.guestProfileCountsCache = newTTLCache[store.ProfileTimelineCounts](guestProfileCountsCacheTTL, guestProfileCountsCacheMaxLen, nil)
		server.threadTelemetry = newThreadTelemetryHub()
		server.searchLimiter = newSearchLimiter(cfg.SearchRateBurst, cfg.SearchRatePerSec)
		server.anonymousLimiter = newSearchLimiter(cfg.AnonymousRateBurst, cfg.AnonymousRatePerSec)
		server.anonymousOptionalLimiter = newSearchLimiter(cfg.AnonymousRateBurst, cfg.AnonymousRatePerSec)
		server.botLimiter = newSearchLimiter(cfg.BotRateBurst, cfg.BotRatePerSec)
		server.viewerLimiter = newSearchLimiter(cfg.ViewerRateBurst, cfg.ViewerRatePerSec)
	}
	server.ctx, server.cancel = context.WithCancel(context.Background())
	server.store.SetEventRetention(cfg.EventRetention)
	server.store.SetRetentionPolicy(cfg.RetentionByAccess)
	server.store.SetDiskRetentionPolicy(cfg.DBDiskMaxPercent, cfg.DBDiskPruneTargetPercent)
	server.store.SetDiskByteRetentionPolicy(cfg.DBMaxBytes, cfg.DBPruneTargetBytes)
	if st != nil {
		st.SetSidecarMetricSink(func(name string, delta int64) {
			server.metrics.Add(name, delta)
		})
	}
	// Zero until the first HTTP request: avoids treating a brand-new server as
	// "foreground hot" for maintenance_gate (see foregroundBusy).
	server.lastRequestAt.Store(0)
	server.backgroundActive.Store(true)
	server.backgroundMode.Store(int32(desktopBackgroundForeground))
	nostrClient.SetIngestVerifyParallel(cfg.IngestVerifyParallel)
	nostrClient.SetNegentropyCache(st)
	nostrClient.SetKnownEventChecker(st)
	nostrClient.SetRelayMaxOutboundConns(cfg.RelayMaxOutboundConns)
	if !server.shareServerMode() {
		warmWorkers := cfg.WarmWorkers
		if server.runtimeCapabilities().DesktopShell {
			// Desktop has one local consumer. A single on-demand warmer keeps
			// foreground requests responsive without maintaining the hosted
			// worker pool and its large backlog.
			warmWorkers = 1
		}
		if warmWorkers <= 0 {
			warmWorkers = 2
		}
		server.warmer = newWarmQueue(server, warmWorkers, cfg.WarmQueueCapacity, false)
		if server.runtimeCapabilities().DesktopShell {
			capacity := 32
			if server.inProcess {
				capacity = 1
			}
			server.intentWarmer = newWarmQueue(server, 1, capacity, true)
		}
	}
	for range userAsyncWorkers {
		server.runBackground(server.runUserAsyncWorker)
	}
	if cfg.HydrationEnabled && server.allowLegacyRelayBackend() {
		if cfg.RebuildProjections && !server.runtimeCapabilities().DesktopShell {
			server.runBackgroundWithTimeout("projection rebuild", 30*time.Second, server.store.RebuildProjections)
		}
		server.runBackground(server.runHydrationSweeper)
		if !server.runtimeCapabilities().DesktopShell {
			server.runBackground(server.runTrendingSweeper)
			if cfg.ActiveViewerTrendingEnabled {
				server.runBackground(server.runActiveViewerTrendingHotLoop)
			}
		}
	}
	// No relays: skip bootstrap loop (tests) to avoid retry spam on sqlite.
	if server.allowLegacyRelayBackend() && !server.runtimeCapabilities().DesktopShell && (len(server.cfg.DefaultRelays) > 0 || len(server.cfg.MetadataRelays) > 0) {
		server.runBackground(server.runGuestSliceScheduler)
		server.runBackground(server.runGuestWALMonitor)
	}
	if cfg.ViewerCrawlerEnabled && server.allowLegacyRelayBackend() {
		server.runBackground(server.runViewerCrawler)
	}
	if server.shareServerMode() {
		slog.Info("share server mode: legacy relay crawlers, warmers, and signed-in SSR relay fetch disabled")
		if len(server.cfg.DefaultRelays) > 0 || len(server.cfg.MetadataRelays) > 0 {
			server.runBackground(server.runClientModeSeedGraphBootstrap)
		}
	}
	if cfg.HealthProbeEnabled {
		if base, ok := healthProbeBaseURL(cfg.Addr); ok {
			server.healthLastOK.Store(true)
			server.runBackground(func() { server.runHealthProbeLoop(base) })
		} else {
			slog.Warn("health probe enabled but listen addr not suitable for loopback probe; skipping", "addr", cfg.Addr)
		}
	}
	if cfg.PprofAddr != "" {
		server.startPprofListener(cfg.PprofAddr)
	}
	return server
}

// runBackgroundWithTimeout spawns a tracked background goroutine that calls fn
// with a context bounded by timeout, logging non-nil errors at warn level.
func (s *Server) runBackgroundWithTimeout(name string, timeout time.Duration, fn func(context.Context) error) {
	s.runBackground(func() {
		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		defer cancel()
		if err := fn(ctx); err != nil {
			slog.Warn(name+" failed", "err", err)
		}
	})
}

func (s *Server) runBackground(fn func()) {
	if s == nil {
		return
	}
	s.backgroundWG.Add(1)
	go func() {
		defer s.backgroundWG.Done()
		fn()
	}()
}

func (s *Server) Stop() {
	if s == nil || s.cancel == nil {
		return
	}
	s.cancel()
}

func (s *Server) Close() {
	if s == nil {
		return
	}
	s.Stop()
	if s.nostr != nil {
		s.nostr.Close()
	}
	done := make(chan struct{})
	go func() {
		if s.warmer != nil {
			s.warmer.close()
		}
		if s.intentWarmer != nil {
			s.intentWarmer.close()
		}
		s.backgroundWG.Wait()
		close(done)
	}()
	timeout := serverCloseTimeout
	if timeout <= 0 {
		<-done
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		slog.Warn("server background shutdown timed out; exiting with goroutines still running", "timeout", timeout, "goroutines", string(buf[:n]))
	}
}

func (s *Server) Handler() http.Handler {
	if s.templates == nil {
		return http.NotFoundHandler()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/static/", s.handleStaticAsset)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/", s.handleHome)
	mux.HandleFunc("/feed", s.handleFeed)
	mux.HandleFunc("/reads", s.handleReads)
	mux.HandleFunc("/reads/", s.handleRead)
	mux.HandleFunc("/bookmarks", s.handleBookmarks)
	mux.HandleFunc("/notifications", s.handleNotifications)
	mux.HandleFunc("/settings", s.handleSettings)
	mux.HandleFunc("/about", s.handleAbout)
	mux.HandleFunc("/support", s.handleSupport)
	mux.HandleFunc("/ios-plain-text-nostr", s.handleMarketing)
	mux.HandleFunc("/terms", s.handleTerms)
	mux.HandleFunc("/privacy", s.handlePrivacy)
	mux.HandleFunc("/profile/edit", s.handleEditProfile)
	mux.HandleFunc("/search", s.handleSearch)
	mux.HandleFunc("/tag/", s.handleTag)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/relays", s.handleRelays)
	mux.HandleFunc("/trending", s.handleTrending)
	mux.HandleFunc("/api/relay-info", s.handleRelayInfo)
	mux.HandleFunc("/api/guest-feed-status", s.handleGuestFeedStatus)
	mux.HandleFunc("/api/reaction-stats", s.handleReactionStats)
	mux.HandleFunc("/api/wot-authors", s.handleWoTAuthors)
	mux.HandleFunc("/api/feed-notes", s.handleFeedNotesAPI)
	mux.HandleFunc("/api/search-notes", s.handleSearchNotesAPI)
	mux.HandleFunc("/api/tag-notes", s.handleTagNotesAPI)
	mux.HandleFunc("/api/profiles", s.handleProfilesAPI)
	mux.HandleFunc("/api/thread-preview", s.handleThreadPreviewAPI)
	mux.HandleFunc("/api/thread-telemetry", s.handleThreadTelemetry)
	mux.HandleFunc("/api/outbox-plan", s.handleOutboxPlanAPI)
	mux.HandleFunc("/api/avatar-meta", s.handleAvatarMetaAPI)
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/relay-insight", s.handleRelayInsightAPI)
	mux.HandleFunc("/api/shares", s.handleCreateShare)
	if s.cfg.Debug {
		mux.HandleFunc("/debug/cache", s.handleDebugCache)
		mux.HandleFunc("/debug/metrics", s.handleDebugMetrics)
		mux.HandleFunc("/debug/runtime", s.handleDebugRuntime)
		mux.HandleFunc("/debug/event", s.handleDebugEvent)
		mux.HandleFunc("/debug/profile", s.handleDebugProfile)
		mux.HandleFunc("/debug/firehose", s.handleDebugFirehose)
		mux.HandleFunc("/debug/seed-note", s.handleDebugSeedNote)
		mux.HandleFunc("/debug/seed-thread-wot", s.handleDebugSeedThreadWoT)
	}
	// pprof + expvar live on a separate listener bound to PprofAddr (default
	// 127.0.0.1:6060) regardless of cfg.Debug so on-host triage (SSM/SSH)
	// can grab a goroutine dump or heap profile without restarting the
	// process. See pprof.go:startPprofListener.
	mux.HandleFunc("/u/", s.handleUser)
	mux.HandleFunc("/s/", s.handleSharePage)
	mux.HandleFunc("/e/", s.handleEvent)
	mux.HandleFunc("/thread/", s.handleThread)
	mux.HandleFunc("/og/share/", s.handleShareOGImage)
	mux.HandleFunc("/og/", s.handleOGImage)
	mux.HandleFunc("/services/oembed", s.handleOEmbed)
	mux.HandleFunc(avatarPathPrefix, s.handleAvatar)
	if s.runtimeCapabilities().DesktopShell {
		mux.HandleFunc("/api/thread-warm", s.handleThreadWarm)
		mux.HandleFunc(desktopActivityPath, s.handleDesktopActivity)
		mux.HandleFunc(desktopStoragePath, s.handleDesktopStorage)
		mux.HandleFunc(desktopStorageClearPath, s.handleDesktopStorageClear)
		mux.HandleFunc(desktopFollowGraphPath, s.handleDesktopFollowGraph)
		mux.HandleFunc(desktopReplaceablePath, s.handleDesktopReplaceable)
		mux.HandleFunc(desktopRelayFetchPath, s.handleDesktopRelayFetch)
	}
	if s.runtimeCapabilities().DesktopShell {
		// Loopback is a single authenticated consumer. The hosted request
		// coalescer, guest response headers, and traffic shield only add a
		// second deployment policy to the local application.
		return logging(s, withTimeout(requestTimeout(s.cfg.RequestTimeout), s.desktopLoopbackAuth(mux)))
	}
	coalesce := newCoalesceMiddleware(coalesceConfig{
		Enabled: s.cfg.CoalesceEnabled,
		Buckets: s.cfg.CoalesceBuckets,
		Timeout: s.cfg.CoalesceTimeout,
	})
	return logging(s, withTimeout(requestTimeout(s.cfg.RequestTimeout), s.trafficShield(coalesce(s.guestRouteHeaders(mux)))))
}

func (s *Server) handleStaticAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name, versioned := staticAssetName(r.URL.Path)
	if name == "" {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(s.assets.Static, name)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	if versioned {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if contentType := mime.TypeByExtension(path.Ext(name)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if r.Method == http.MethodHead {
		return
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func staticAssetName(requestPath string) (string, bool) {
	trimmed := strings.TrimPrefix(path.Clean(requestPath), "/")
	if trimmed == "" || trimmed == "." || !strings.HasPrefix(trimmed, "static/") {
		return "", false
	}
	rel := strings.TrimPrefix(trimmed, "static/")
	if rel == "" {
		return "", false
	}
	if version, rest, ok := strings.Cut(rel, "/"); ok && staticAssetVersionSegment(version) {
		return rest, true
	}
	return rel, false
}

func staticAssetVersionSegment(segment string) bool {
	// Static bundle versions are the first 12 hex characters of a SHA-256 digest.
	if len(segment) != 12 {
		return false
	}
	for _, r := range segment {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			continue
		}
		return false
	}
	return true
}

func (s *Server) recentlyActive(window time.Duration) bool {
	if s == nil {
		return true
	}
	if window <= 0 {
		window = 10 * time.Minute
	}
	last := s.lastRequestAt.Load()
	if last <= 0 {
		return true
	}
	return time.Since(time.Unix(0, last)) <= window
}
