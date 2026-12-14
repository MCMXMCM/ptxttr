package httpx

import (
	"context"
	"maps"
	"strings"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

func (s *Server) canonicalDefaultLoggedOutRelays() []string {
	if s == nil {
		return nil
	}
	return nostrx.NormalizeRelayList(append([]string(nil), s.cfg.DefaultRelays...), nostrx.MaxRelays)
}

// canonicalDefaultLoggedOutGuestFeedRequest matches anonymous home with default
// relays, default Gigi seed, WoT enabled at the default depth, recent sort, and
// the default trending window (24h).
func (s *Server) canonicalDefaultLoggedOutGuestFeedRequest() feedRequest {
	return feedRequest{
		Pubkey:     "",
		SeedPubkey: defaultLoggedOutWOTSeedNPub,
		Cursor:     0,
		CursorID:   "",
		Limit:      30,
		Relays:     s.canonicalDefaultLoggedOutRelays(),
		Timeframe:  "",
		SortMode:   feedSortRecent,
		WoT:        webOfTrustOptions{Enabled: true, Depth: defaultLoggedOutWOTDepth},
	}
}

func (s *Server) isCanonicalDefaultLoggedOutGuestFeedRequest(req feedRequest) bool {
	if s == nil || !deferGuestLoggedOutFeedFirstPage(req) {
		return false
	}
	if !req.WoT.Enabled {
		return false
	}
	if req.WoT.Depth != defaultLoggedOutWOTDepth {
		return false
	}
	if normalizeTrendingTimeframe(req.Timeframe) != trending24h {
		return false
	}
	if !isDefaultLoggedOutSeed(req.SeedPubkey) {
		return false
	}
	if normalizeFeedSort(req.SortMode) != feedSortRecent {
		return false
	}
	want := hashStringSlice(s.canonicalDefaultLoggedOutRelays())
	got := hashStringSlice(req.Relays)
	return want == got
}

func (s *Server) feedPageDataToDefaultSeedSnapshot(req feedRequest, data *FeedPageData) *store.DefaultSeedGuestFeedSnapshot {
	if data == nil || len(data.Feed) == 0 {
		return nil
	}
	prof := make(map[string]store.DefaultSeedProfileSnap, len(data.Profiles))
	for k, p := range data.Profiles {
		prof[k] = store.DefaultSeedProfileSnap{
			PubKey:  p.PubKey,
			Name:    p.Name,
			Display: p.Display,
			About:   p.About,
			Picture: p.Picture,
			Website: p.Website,
			NIP05:   p.NIP05,
		}
	}
	snap := &store.DefaultSeedGuestFeedSnapshot{
		RelaysHash:     hashStringSlice(req.Relays),
		Feed:           append([]nostrx.Event(nil), data.Feed...),
		Profiles:       prof,
		Cursor:         data.Cursor,
		CursorID:       data.CursorID,
		HasMore:        data.HasMore,
		ComputedAtUnix: time.Now().Unix(),
	}
	if data.ReferencedEvents != nil {
		snap.ReferencedEvents = maps.Clone(data.ReferencedEvents)
	}
	if data.ReplyCounts != nil {
		snap.ReplyCounts = maps.Clone(data.ReplyCounts)
	}
	if data.ReactionTotals != nil {
		snap.ReactionTotals = maps.Clone(data.ReactionTotals)
	}
	if data.ReactionViewers != nil {
		snap.ReactionViewers = maps.Clone(data.ReactionViewers)
	}
	return snap
}

// mergePersistedDefaultSeedGuestFeedIntoShell fills feed fields from the durable
// snapshot when the in-memory guest cache missed and the request matches the
// canonical default-seed shape. We intentionally serve the last known good
// snapshot immediately even if it is stale; callers keep refresh async.
func (s *Server) mergePersistedDefaultSeedGuestFeedIntoShell(ctx context.Context, data *FeedPageData, req feedRequest) bool {
	if s == nil || s.store == nil || data == nil {
		return false
	}
	if len(data.Feed) > 0 || !deferGuestLoggedOutFeedFirstPage(req) {
		return false
	}
	if !s.isCanonicalDefaultLoggedOutGuestFeedRequest(req) {
		return false
	}
	snap, ok, err := s.store.GetDefaultSeedGuestFeedSnapshot(ctx)
	if err != nil || !ok || snap == nil || len(snap.Feed) == 0 {
		return false
	}
	if snap.RelaysHash != hashStringSlice(req.Relays) {
		return false
	}
	resolved := s.resolveRequestAuthors(ctx, req.Pubkey, req.SeedPubkey, req.Relays, req.WoT)
	if !defaultSeedGuestSnapshotReadyFromSnapshot(snap, resolved) {
		s.metrics.Add("feed.snapshot_restore_guest_canonical_skipped_partial", 1)
		return false
	}
	data.Feed = snap.Feed
	data.ReferencedEvents = snap.ReferencedEvents
	if data.ReferencedEvents == nil {
		data.ReferencedEvents = map[string]nostrx.Event{}
	}
	data.ReplyCounts = snap.ReplyCounts
	if data.ReplyCounts == nil {
		data.ReplyCounts = map[string]int{}
	}
	data.ReactionTotals = snap.ReactionTotals
	if data.ReactionTotals == nil {
		data.ReactionTotals = map[string]int{}
	}
	data.ReactionViewers = snap.ReactionViewers
	if data.ReactionViewers == nil {
		data.ReactionViewers = map[string]string{}
	}
	data.Cursor = snap.Cursor
	data.CursorID = snap.CursorID
	data.HasMore = snap.HasMore
	if data.Profiles == nil {
		data.Profiles = make(map[string]nostrx.Profile)
	}
	for pk, row := range snap.Profiles {
		if _, exists := data.Profiles[pk]; exists {
			continue
		}
		data.Profiles[pk] = nostrx.Profile{
			PubKey:  row.PubKey,
			Name:    row.Name,
			Display: row.Display,
			About:   row.About,
			Picture: row.Picture,
			Website: row.Website,
			NIP05:   row.NIP05,
		}
	}
	return true
}

func defaultSeedGuestSnapshotReadyFromSnapshot(snap *store.DefaultSeedGuestFeedSnapshot, resolved requestAuthors) bool {
	if snap == nil || len(snap.Feed) == 0 {
		return false
	}
	return defaultSeedGuestFeedAuthorsReady(snap.Feed, resolved)
}

func defaultSeedGuestFeedAuthorsReady(feed []nostrx.Event, resolved requestAuthors) bool {
	if len(feed) == 0 {
		return false
	}
	if !resolved.loggedOut || !resolved.wotEnabled {
		return false
	}
	seedViewer := strings.TrimSpace(resolved.wotViewerPubkey)
	if seedViewer == "" {
		return false
	}
	if len(resolved.allAuthors) <= 1 {
		return false
	}
	for _, event := range feed {
		if strings.TrimSpace(event.PubKey) != seedViewer {
			return true
		}
	}
	return false
}

// resetGuestFeedCacheForTest clears the in-memory guest feed TTL cache (httpx tests only).
func (s *Server) resetGuestFeedCacheForTest() {
	if s != nil && s.guestFeedCache != nil {
		s.guestFeedCache.reset()
	}
}
