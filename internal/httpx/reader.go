package httpx

import (
	"context"
	"time"

	"ptxt-nstr/internal/nostrx"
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
	return s.feedPageDataEx(ctx, req, false, feedPageDataOptions{})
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
	data := FeedPageData{
		Trending:          trending,
		TrendingTimeframe: timeframe,
		Profiles:          s.profilesFor(ctx, events),
	}
	viewerPub, _ := s.resolveViewer(req.Pubkey, req.Relays)
	data.ReactionTotals, data.ReactionViewers = s.reactionMapsForEvents(ctx, events, viewerPub)
	return data
}

func (s *Server) Relays(ctx context.Context, v Viewer, sessionRelays []string) RelayInsight {
	if !s.shareServerMode() && s.store.ShouldRefresh(ctx, "author", v.Pubkey, 10*time.Minute) {
		s.refreshAuthor(ctx, v.Pubkey, v.Relays)
	}
	return s.buildRelayInsight(ctx, v.Pubkey, v.Relays, sessionRelays)
}
