package httpx

import (
	"context"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

// Viewer holds read preferences, never credentials. Relays is the effective
// list, including any defaults chosen by the caller.
type Viewer struct {
	Pubkey, SeedPubkey string
	Relays             []string
	WoT                WebOfTrust
}

// Page is a keyset cursor. Pass both fields back unchanged for the next page.
type Page struct {
	Cursor   int64
	CursorID string
}

type ProfileQuery struct {
	Page
	FetchMissing                 bool // request kind-0 metadata on a cold profile lookup
	Section                      string
	Following, Followers         string
	FollowingPage, FollowersPage int
}

type SearchQuery struct {
	Page
	Text, Mode, Scope string
}

func (v Viewer) Timeline(page Page) FeedRequest {
	return FeedRequest{
		Pubkey: v.Pubkey, SeedPubkey: v.SeedPubkey, WoT: v.WoT, Relays: v.Relays,
		Cursor: page.Cursor, CursorID: page.CursorID, SortMode: feedSortRecent, Timeframe: trending24h,
	}
}

func (s *Server) Feed(ctx context.Context, req FeedRequest) FeedPageData {
	if req.Limit <= 0 {
		req.Limit = 30
	}
	return s.feedData(ctx, req)
}

// RecentFeed skips the web starter snapshot and sidebar. This lets a local
// reader poll for newly ingested notes even while a snapshot is still fresh.
func (s *Server) RecentFeed(ctx context.Context, v Viewer, page Page) FeedPageData {
	req := v.Timeline(page)
	req.Limit = 30
	resolved := s.resolveRequestAuthors(ctx, req.Pubkey, req.SeedPubkey, req.Relays, req.WoT)
	data := s.feedPageDataExResolved(ctx, req, false, feedPageDataOptions{}, resolved)
	if page == (Page{}) || len(data.Feed) != 0 || resolved.loggedOut {
		return data
	}
	// At the edge of the cache the read above starts an asynchronous relay
	// backfill. Wait for that page only, never on the initial screen.
	key := feedRefreshKey(feedCacheKeyForResolved(resolved), page.Cursor, page.CursorID)
	s.refreshMu.Lock()
	done := s.inFlight["feed:"+key]
	s.refreshMu.Unlock()
	if done != nil {
		select {
		case <-ctx.Done():
			return data
		case <-done:
		}
	}
	// The backfill may also have completed before we checked inFlight.
	// Avoid starting another relay fetch for an exhausted timeline.
	if !resolved.wotEnabled {
		rows, _ := s.store.RecentSummariesByAuthorsCursor(ctx, resolved.authors, noteTimelineKinds, page.Cursor, page.CursorID, 1)
		if len(rows) == 0 {
			return data
		}
	}
	return s.feedPageDataExResolved(ctx, req, false, feedPageDataOptions{}, resolved)
}

// TrendingFeed uses the ranked feed's cursor instead of the small web sidebar
// list. Keep the same global or web-of-trust scope as Trending.
func (s *Server) TrendingFeed(ctx context.Context, v Viewer, page Page) FeedPageData {
	req := v.Timeline(page)
	req.Limit, req.SortMode = 30, feedSortTrend24h
	return s.feedPageDataEx(ctx, req, false, feedPageDataOptions{trendingList: true})
}

// CachedProfile reads public metadata without starting a relay or NIP-05
// request. The feed already schedules the viewer's metadata refresh.
func (s *Server) CachedProfile(ctx context.Context, pubkey string) nostrx.Profile {
	return s.profilesFromStore(ctx, []string{pubkey})[pubkey]
}

// ViewerProfile runs separately from page loads. A mixed author query can
// return follows and relay hints without ever returning the kind-0 record.
func (s *Server) ViewerProfile(ctx context.Context, key string) nostrx.Profile {
	if !nostrx.IsValidPubKeyHex(key) {
		return nostrx.Profile{}
	}
	p := s.CachedProfile(ctx, key)
	if p.EventID != "" || !s.allowLegacyRelayBackend() {
		return p
	}
	hints, _ := s.store.RelayHintsForPubkeyByUsage(ctx, key, nostrx.RelayUsageWrite)
	relays := append(hints, s.cfg.MetadataRelays...)
	s.hydrateContactProfiles(ctx, []string{key}, relays)
	return s.CachedProfile(ctx, key)
}

func (s *Server) Reads(ctx context.Context, req FeedRequest) ReadsPageData {
	return s.readsData(ctx, req, req.Timeframe)
}

func (s *Server) Read(ctx context.Context, v Viewer, id string) (ReadDetailPageData, bool) {
	event := s.eventByIDEx(ctx, id, v.Relays, true)
	if event == nil || event.Kind != nostrx.KindLongForm {
		return ReadDetailPageData{}, false
	}
	return s.readDetailData(ctx, *event, v.Relays, true), true
}

func (s *Server) Bookmarks(ctx context.Context, v Viewer) BookmarksPageData {
	return s.bookmarksData(ctx, v.Pubkey, v.Relays)
}

func (s *Server) Notifications(ctx context.Context, v Viewer, page Page, refresh bool) NotificationsPageData {
	return s.notificationsData(ctx, v.Pubkey, v.SeedPubkey, v.Relays, page.Cursor, page.CursorID, refresh, v.WoT)
}

func (s *Server) Tag(ctx context.Context, req TagRequest) TagPageData {
	if req.Limit <= 0 {
		req.Limit = 30
	}
	return s.tagData(ctx, s.newTagPlan(ctx, req))
}

func (s *Server) Trending(ctx context.Context, req FeedRequest) FeedPageData {
	timeframe := normalizeTrendingTimeframe(req.Timeframe)
	resolved := s.resolveRequestAuthors(ctx, req.Pubkey, req.SeedPubkey, req.Relays, req.WoT)
	trendCohort, trendAuthors := resolved.trendingScope()
	trending := s.trendingData(ctx, timeframe, trendCohort, trendAuthors, req.Relays, false)
	events := make([]nostrx.Event, 0, len(trending))
	for _, item := range trending {
		events = append(events, item.Event)
	}
	events = s.hydrateTimelineEvents(ctx, events)
	for i := range trending {
		trending[i].Event = events[i]
	}
	refs, combined := s.referencedHydrationFromStore(ctx, events)
	data := FeedPageData{
		Trending:          trending,
		TrendingTimeframe: timeframe,
		Profiles:          s.profilesFor(ctx, combined),
		ReferencedEvents:  refs,
		ReplyCounts:       s.replyCounts(ctx, combined),
	}
	viewerPub, _ := s.resolveViewer(req.Pubkey, req.Relays)
	data.ReactionTotals, data.ReactionViewers = s.reactionMapsForEvents(ctx, combined, viewerPub)
	return data
}

func (s *Server) Relays(ctx context.Context, v Viewer, sessionRelays []string) RelayInsight {
	if !s.shareServerMode() && s.store.ShouldRefresh(ctx, "author", v.Pubkey, 10*time.Minute) {
		s.refreshAuthor(ctx, v.Pubkey, v.Relays)
	}
	return s.buildRelayInsight(ctx, v.Pubkey, v.Relays, sessionRelays)
}

type AuthorConnections struct {
	store.FollowRelationship
	Following, Followers int
	FollowedBy           []nostrx.Profile
	Total                int
}

// CachedConnections reads only local public follow lists and names. Looking
// at a note must not trigger a relay query for the viewer's social graph.
func (s *Server) CachedConnections(ctx context.Context, viewer, author string, limit, offset int) (AuthorConnections, error) {
	var result AuthorConnections
	var err error
	result.Following, result.Followers, err = s.store.FollowCounts(ctx, author)
	if err == nil {
		result.FollowRelationship, err = s.store.FollowRelationship(ctx, viewer, author)
	}
	if err == nil {
		result.FollowedBy, result.Total, err = s.store.FollowedBy(ctx, viewer, author, limit, offset)
	}
	return result, err
}

// ProfileConnections returns a page of the same local graph used by the
// web profile. Fetch contact metadata in the background, without waiting
// for a timeline or for a NIP-05 lookup to finish.
func (s *Server) ProfileConnections(ctx context.Context, v Viewer, pubkey string, query ProfileQuery) UserPageData {
	data := UserPageData{Profile: s.profile(ctx, pubkey), UserRelays: s.userRelays(ctx, pubkey)}
	if following, followers, err := s.store.FollowCounts(ctx, pubkey); err == nil {
		data.FollowingList.CachedTotal = following
		data.FollowersList.CachedTotal = followers
	}
	var ids []string
	if query.Section == "following" {
		data.FollowingList = s.followingList(ctx, pubkey, query.Following, query.FollowingPage)
		ids = data.FollowingList.Items
	} else {
		data.FollowersList = s.followersList(ctx, pubkey, query.Followers, query.FollowersPage)
		ids = data.FollowersList.Items
	}
	data.ContactProfiles = s.contactProfiles(ctx, ids, s.authorMetadataRelays(ctx, pubkey, v.Relays))
	return data
}

// RefreshProfileConnections shares the desktop graph fetch. A reverse
// tag query can only establish known followers, never a global total.
func (s *Server) RefreshProfileConnections(ctx context.Context, v Viewer, pubkey string) {
	if !nostrx.IsValidPubKeyHex(pubkey) {
		return
	}
	s.refreshFollowGraph(ctx, pubkey, s.authorMetadataRelays(ctx, pubkey, v.Relays))
}

func (s *Server) refreshFollowGraph(ctx context.Context, pubkey string, relays []string) {
	if s.nostr != nil && len(relays) > 0 {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		type followFetchResult struct {
			events []nostrx.Event
			err    error
		}
		results := make(chan followFetchResult, 2)
		go func() {
			events, err := s.nostr.FetchFrom(ctx, relays, nostrx.Query{
				Authors: []string{pubkey}, Kinds: []int{nostrx.KindFollowList}, Limit: 3,
			})
			results <- followFetchResult{events: events, err: err}
		}()
		go func() {
			events, err := s.nostr.FetchFrom(ctx, relays, nostrx.Query{
				Kinds: []int{nostrx.KindFollowList},
				Tags:  map[string][]string{"p": {pubkey}},
				Limit: nostrx.MaxRelayQueryLimit,
			})
			results <- followFetchResult{events: events, err: err}
		}()
		var fetched []nostrx.Event
		for range 2 {
			result := <-results
			if result.err == nil {
				fetched = append(fetched, result.events...)
			}
		}
		cancel()
		if len(fetched) > 0 {
			persistCtx, persistCancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, err := s.store.SaveEvents(persistCtx, fetched)
			if err == nil {
				s.invalidateResolvedAuthorsForEvents(fetched)
			}
			persistCancel()
		}
	}
}

// NoteActivity is called once from the cache and again from an independent
// background command. Only use configured read relays for these requests.
func (s *Server) NoteActivity(ctx context.Context, v Viewer, ids []string, refresh bool) []nostrx.Event {
	if len(ids) == 0 {
		return nil
	}
	if refresh && s.allowLegacyRelayBackend() && s.nostr != nil {
		var stale []string
		for _, id := range ids {
			if s.store.ShouldRefresh(ctx, "reader.activity", id, time.Minute) {
				stale = append(stale, id)
			}
		}
		if len(stale) == 0 || len(v.Relays) == 0 {
			return nil
		}
		events, err := s.nostr.FetchFrom(ctx, v.Relays, nostrx.Query{Kinds: []int{nostrx.KindPollResponse, nostrx.KindZapReceipt}, Tags: map[string][]string{"e": stale}, Limit: nostrx.MaxRelayQueryLimit})
		if err != nil {
			return nil
		}
		if _, err = s.store.SaveEvents(ctx, events); err != nil {
			return nil
		}
		for _, id := range stale {
			s.store.MarkRefreshed(ctx, "reader.activity", id)
		}
		if len(events) == 0 {
			return nil
		}
	}
	events, _ := s.store.TaggedActivity(ctx, ids)
	return events
}
