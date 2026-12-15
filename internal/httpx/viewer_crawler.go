package httpx

import (
	"context"
	"log/slog"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

const (
	knownViewerHydrationFailBackoff    = 45 * time.Second
	knownViewerHydrationSuccessBackoff = 30 * time.Second
	defaultViewerCrawlerAuthorLimit    = 80
	defaultViewerCrawlerGraphLimit     = 80
	viewerCrawlerRelayHintLimit        = 80
)

func (s *Server) runViewerCrawler() {
	if s == nil || s.store == nil || !s.cfg.ViewerCrawlerEnabled {
		return
	}
	interval := s.cfg.ViewerCrawlerInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	for {
		s.tryRunMaintenanceWork(maintenanceLaneViewer, func() {
			s.runWithRelayWriteBudget(s.ctx, "crawler.viewer", s.crawlViewerTick)
		})
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (s *Server) crawlViewerTick() {
	s.metrics.Add("crawler.viewer.tick", 1)
	defer s.observe("crawler.viewer.tick_ms", time.Now())
	batchSize := s.cfg.ViewerCrawlerBatch
	if batchSize <= 0 {
		batchSize = 8
	}
	maxFail := s.cfg.ViewerCrawlerMaxFailCount
	if maxFail <= 0 {
		maxFail = 12
	}
	targets, err := s.store.StaleKnownViewerBatch(s.ctx, time.Now().Unix(), batchSize, maxFail)
	if err != nil {
		slog.Debug("viewer crawler stale batch failed", "err", err)
		s.metrics.Add("crawler.viewer.query_error", 1)
		return
	}
	if len(targets) == 0 {
		s.metrics.Add("crawler.viewer.skipped", 1)
		return
	}

	graphLimit := defaultViewerCrawlerGraphLimit
	if s.inProcess {
		graphLimit = 40
	}
	timeout := viewerCrawlerPerTickTimeout(s.cfg.RequestTimeout, len(targets)*(graphLimit+1))
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()

	fetchLimit := s.cfg.ViewerCrawlerFetchLimit
	if fetchLimit <= 0 {
		fetchLimit = 60
	}
	var noteSince int64
	if lb := s.cfg.ViewerCrawlerAuthorNoteLookback; lb > 0 {
		noteSince = time.Now().Add(-lb).Unix()
	}
	replyWarmLimit := s.cfg.ViewerCrawlerReplyWarmLimit
	if replyWarmLimit <= 0 {
		replyWarmLimit = 24
	}
	if s.inProcess && replyWarmLimit > 12 {
		replyWarmLimit = 12
	}

	var refreshEvents int64
	for _, target := range targets {
		if target.EntityID == "" {
			continue
		}
		viewer := target.EntityID
		if ctx.Err() != nil {
			break
		}
		if s.desktopBackgroundMode() == desktopBackgroundReduced {
			s.crawlViewerReduced(ctx, viewer, fetchLimit, noteSince)
			continue
		}

		// Direct follows stay hot continuously. Deeper graph owners and their note
		// cohorts are admitted on durable tier-specific intervals (skipped for the
		// in-process terminal reader, which only browses direct follows).
		directMetadataTTL := positiveDuration(s.cfg.ViewerCrawlerDirectMetadataInterval, 15*time.Minute)
		s.refreshAuthorWithTTL(ctx, viewer, nil, directMetadataTTL)
		directAuthors, graphErr := s.viewerCrawlerAuthors(ctx, viewer, 1, true)
		if graphErr != nil || len(directAuthors) == 0 {
			_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, false, knownViewerHydrationFailBackoff)
			s.metrics.Add("crawler.viewer.refresh_error", 1)
			continue
		}
		noteAuthors := append([]string(nil), directAuthors...)
		refreshDepth := 0
		if !s.inProcess {
			if s.store.ShouldRefresh(ctx, "viewer_graph_d2", viewer, positiveDuration(s.cfg.ViewerCrawlerDegreeTwoInterval, 5*time.Minute)) {
				refreshDepth = 1
				if degreeTwo, err := s.viewerCrawlerAuthors(ctx, viewer, 2, true); err == nil {
					noteAuthors = append(noteAuthors, degreeTwo...)
				}
			}
			if s.store.ShouldRefresh(ctx, "viewer_graph_d3", viewer, positiveDuration(s.cfg.ViewerCrawlerDegreeThreeInterval, 30*time.Minute)) {
				refreshDepth = 2
				if degreeThree, err := s.viewerCrawlerAuthors(ctx, viewer, store.MaxDepth, true); err == nil {
					noteAuthors = append(noteAuthors, degreeThree...)
				}
			}
		}
		directOwners, graphErr := s.viewerCrawlerAuthors(ctx, viewer, 1, false)
		if graphErr != nil {
			_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, false, knownViewerHydrationFailBackoff)
			s.metrics.Add("crawler.viewer.refresh_error", 1)
			continue
		}
		selectedDirectOwners := rotateViewerCrawlerAuthors(directOwners, graphLimit, s.viewerGraphCursor.Add(1))
		s.refreshAuthorsBatchWithTTL(ctx, selectedDirectOwners, nil, directMetadataTTL)
		metadataRefreshes := len(selectedDirectOwners)
		if !s.inProcess {
			degreeTwoOwners := []string(nil)
			degreeTwoMetadataTTL := positiveDuration(s.cfg.ViewerCrawlerDegreeTwoMetadataInterval, 6*time.Hour)
			if s.store.ShouldRefresh(ctx, "viewer_graph_meta_d2", viewer, degreeTwoMetadataTTL) {
				if owners, err := s.viewerCrawlerAuthors(ctx, viewer, 2, false); err == nil {
					degreeTwoOwners = excludingStrings(owners, directOwners)
					selected := rotateViewerCrawlerAuthors(degreeTwoOwners, graphLimit, s.viewerGraphCursor.Add(1))
					s.refreshAuthorsBatchWithTTL(ctx, selected, nil, degreeTwoMetadataTTL)
					metadataRefreshes += len(selected)
					s.store.MarkRefreshed(ctx, "viewer_graph_meta_d2", viewer)
				}
			}
			degreeThreeMetadataTTL := positiveDuration(s.cfg.ViewerCrawlerDegreeThreeMetadataInterval, 24*time.Hour)
			if s.store.ShouldRefresh(ctx, "viewer_graph_meta_d3", viewer, degreeThreeMetadataTTL) {
				if owners, err := s.viewerCrawlerAuthors(ctx, viewer, store.MaxDepth, false); err == nil {
					shallower, _ := s.viewerCrawlerAuthors(ctx, viewer, 2, false)
					selected := rotateViewerCrawlerAuthors(excludingStrings(owners, shallower), graphLimit, s.viewerGraphCursor.Add(1))
					s.refreshAuthorsBatchWithTTL(ctx, selected, nil, degreeThreeMetadataTTL)
					metadataRefreshes += len(selected)
					s.store.MarkRefreshed(ctx, "viewer_graph_meta_d3", viewer)
				}
			}
		}
		s.metrics.Add("crawler.viewer.graph_authors", int64(metadataRefreshes))

		noteAuthors = uniqueNonEmptyStrings(noteAuthors)
		authorLimit := defaultViewerCrawlerAuthorLimit
		if s.inProcess {
			authorLimit = 40
		}
		selectedAuthors := rotateViewerCrawlerAuthors(noteAuthors, authorLimit, s.viewerNoteCursor.Add(1))
		s.metrics.Add("crawler.viewer.cohort_authors", int64(len(noteAuthors)))
		s.metrics.Add("crawler.viewer.note_authors", int64(len(selectedAuthors)))

		s.refreshViewerCrawlerRelayHints(ctx, selectedAuthors, nil)
		relays := s.filterCrawlerRelays(s.outboxSeedRelays(ctx, viewer, selectedAuthors, nil))
		if len(relays) == 0 {
			relays = s.crawlRelays(nil)
		}
		n := s.refreshRecent(ctx, viewer, selectedAuthors, 0, fetchLimit, relays, noteSince)
		if n > 0 {
			refreshEvents += int64(n)
		}

		recent, qerr := s.store.RecentSummariesByAuthorsCursor(ctx, selectedAuthors, noteTimelineKinds, 0, "", replyWarmLimit)
		if qerr == nil && len(recent) > 0 {
			s.warmThreadsFromRecentSummaries(viewer, relays, recent, replyWarmLimit)
		}

		// A valid empty relay response is still a successful crawl. The graph and
		// routing data were refreshed even when nobody in this slice posted notes.
		success := ctx.Err() == nil && qerr == nil
		if !success {
			_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, false, knownViewerHydrationFailBackoff)
			s.metrics.Add("crawler.viewer.refresh_error", 1)
			continue
		}
		if refreshDepth >= 1 {
			s.store.MarkRefreshed(ctx, "viewer_graph_d2", viewer)
		}
		if refreshDepth >= 2 {
			s.store.MarkRefreshed(ctx, "viewer_graph_d3", viewer)
		}
		s.scheduleFeedSnapshotPersonalizedRebuild(feedRequest{
			Pubkey:   viewer,
			Relays:   relays,
			Limit:    30,
			SortMode: feedSortRecent,
			WoT:      webOfTrustOptions{Enabled: true, Depth: store.MaxDepth},
		})
		_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, true, knownViewerHydrationSuccessBackoff)
	}
	s.metrics.Add("crawler.viewer.refresh_events", refreshEvents)
}

func (s *Server) crawlViewerReduced(ctx context.Context, viewer string, fetchLimit int, noteSince int64) {
	authors, err := s.viewerCrawlerAuthors(ctx, viewer, 1, true)
	if err != nil || len(authors) == 0 {
		_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, false, knownViewerHydrationFailBackoff)
		return
	}
	authors = rotateViewerCrawlerAuthors(authors, defaultViewerCrawlerAuthorLimit, s.viewerNoteCursor.Add(1))
	relays := s.filterCrawlerRelays(s.outboxSeedRelays(ctx, viewer, authors, nil))
	if len(relays) == 0 {
		relays = s.crawlRelays(nil)
	}
	result := s.refreshRecent(ctx, viewer, authors, 0, fetchLimit, relays, noteSince)
	if ctx.Err() != nil || result < 0 {
		_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, false, knownViewerHydrationFailBackoff)
		s.metrics.Add("crawler.viewer.reduced_error", 1)
		return
	}
	_ = s.store.MarkHydrationAttempt(ctx, store.EntityTypeKnownViewer, viewer, true, positiveDuration(s.cfg.ViewerCrawlerReducedInterval, 5*time.Minute))
	s.metrics.Add("crawler.viewer.reduced_events", int64(result))
}

func positiveDuration(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return fallback
}

func excludingStrings(values, excluded []string) []string {
	blocked := make(map[string]struct{}, len(excluded))
	for _, value := range excluded {
		blocked[value] = struct{}{}
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, found := blocked[value]; value == "" || found {
			continue
		}
		out = append(out, value)
	}
	return uniqueNonEmptyStrings(out)
}

// viewerCrawlerAuthors returns the locally materialized follow graph at depth.
// The viewer is optionally included for note crawling but omitted while
// refreshing graph owners because crawlViewerTick refreshes it first.
func (s *Server) viewerCrawlerAuthors(ctx context.Context, viewer string, depth int, includeViewer bool) ([]string, error) {
	if s == nil || s.store == nil || viewer == "" {
		return nil, nil
	}
	authors, err := s.store.ReachablePubkeysWithin(ctx, viewer, depth)
	if err != nil {
		return nil, err
	}
	authors = filterValidFollowPubkeys(authors)
	if includeViewer {
		authors = append(authors, viewer)
	}
	return uniqueNonEmptyStrings(authors), nil
}

func (s *Server) touchKnownViewer(ctx context.Context, pubkey string) {
	if s == nil || s.store == nil || pubkey == "" {
		return
	}
	_ = s.store.TouchKnownViewer(ctx, pubkey, 3)
	max := s.cfg.KnownViewerMax
	if max <= 0 {
		max = 512
	}
	_ = s.store.TrimKnownViewers(ctx, max)
}

const (
	viewerCrawlerTickTimeoutFloor       = 2 * time.Minute
	viewerCrawlerPerAuthorTimeoutBudget = 12 * time.Second
	viewerCrawlerTickTimeoutMax         = 10 * time.Minute
)

// viewerCrawlerPerTickTimeout returns a context budget for each viewer crawl tick.
// It is floored so viewer hydration is not cut off by the short HTTP
// request timeout used for interactive requests. When authorCount > 0, extra
// time is added so a full batch can run refreshAuthor + sync + refreshRecent
// per author without the tick context expiring mid-loop.
func viewerCrawlerPerTickTimeout(relayTimeout time.Duration, authorCount int) time.Duration {
	base := requestTimeout(relayTimeout)
	if base < viewerCrawlerTickTimeoutFloor {
		base = viewerCrawlerTickTimeoutFloor
	}
	if authorCount > 0 {
		add := time.Duration(authorCount) * viewerCrawlerPerAuthorTimeoutBudget
		base += add
	}
	if base > viewerCrawlerTickTimeoutMax {
		return viewerCrawlerTickTimeoutMax
	}
	return base
}

func rotateViewerCrawlerAuthors(authors []string, limit int, cursor uint64) []string {
	if len(authors) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = defaultViewerCrawlerAuthorLimit
	}
	if len(authors) <= limit {
		return append([]string(nil), authors...)
	}
	start := int((cursor * uint64(limit)) % uint64(len(authors)))
	out := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, authors[(start+i)%len(authors)])
	}
	return out
}

func (s *Server) refreshViewerCrawlerRelayHints(ctx context.Context, authors []string, baseRelays []string) int {
	if s == nil || s.store == nil || s.nostr == nil {
		return 0
	}
	authors = limitedStrings(uniqueNonEmptyStrings(authors), viewerCrawlerRelayHintLimit)
	if len(authors) == 0 {
		return 0
	}
	relays := s.filterCrawlerRelays(s.mergeCrawlRelayTiers(baseRelays))
	if len(relays) == 0 {
		return 0
	}
	result := s.refreshCached(ctx, "viewer_crawler_relay_hints", authorsCacheKey(authors), 5*time.Minute, relays, nostrx.Query{
		Authors: authors,
		Kinds:   []int{nostrx.KindRelayListMetadata},
		Limit:   max(20, len(authors)*2),
	})
	if result > 0 {
		s.metrics.Add("crawler.viewer.relay_hints", int64(result))
	}
	return result
}
