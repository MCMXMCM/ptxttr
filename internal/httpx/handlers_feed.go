package httpx

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"ptxt-nstr/internal/nostrx"
)

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.home", time.Now())
	if r.URL.Path != "/" {
		if redirect, ok := tryNip19Redirect(strings.TrimPrefix(r.URL.Path, "/")); ok {
			if r.URL.RawQuery != "" {
				redirect += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		s.renderNotFound(w, "error_shell", ErrorPageData{
			BasePageData: s.basePageData(r, "Not found", "feed", "feed-shell"),
			ErrorPanelCopy: ErrorPanelCopy{
				Heading: "Page not found",
				Message: "There is nothing at this path.",
				Detail:  r.URL.Path,
			},
		})
		return
	}
	s.renderFeedRoute(w, r)
}

func (s *Server) renderFeedRoute(w http.ResponseWriter, r *http.Request) {
	req := s.feedRequestFromHTTP(r)
	if _, err := nostrx.DecodeIdentifier(req.Pubkey); err == nil && strings.TrimSpace(req.Pubkey) != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=600, stale-while-revalidate=3600")
	}
	fragment := r.URL.Query().Get("fragment")
	if fragment == "heading" {
		data := s.feedHeadingData(req)
		data.BasePageData = s.basePageData(r, "Nostr Feed", "feed", "feed-shell")
		s.render(w, "feed_heading", data)
		return
	}
	if fragment != "" {
		req.Cursor, _ = strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
		req.CursorID = strings.TrimSpace(r.URL.Query().Get("cursor_id"))
		data := s.feedItemsData(r.Context(), req)
		data.BasePageData = s.basePageData(r, "Nostr Feed", "feed", "feed-shell")
		setPaginationHeaders(w, data.Cursor, data.CursorID, data.HasMore)
		s.render(w, "feed_items", data)
		return
	}
	var data FeedPageData
	if s.shouldDeferGuestLoggedOutFeedFirstPage(req) {
		data = s.homeFeedShellPageData(r.Context(), req)
	} else {
		data = s.Feed(r.Context(), req)
	}
	data.BasePageData = s.basePageData(r, "Nostr Feed", "feed", "feed-shell")
	if r.URL.Path == "/" {
		data.BasePageData.OG = s.homeOG(r)
	}
	s.render(w, "home", data)
}

func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.feed", time.Now())
	s.renderFeedRoute(w, r)
}

// feedRequestFromHTTP extracts the common feed parameters from the request.
// The viewer identity comes from the X-Ptxt-Viewer header (with `?pubkey=`
// fallback); cursors are left zero so callers can fill those in per route loader.
func (s *Server) feedRequestFromHTTP(r *http.Request) feedRequest {
	pubkey := viewerFromRequest(r)
	seedPubkey := seedPubkeyFromRequest(r)
	_, wotRaw := wotEnabledFromRequest(r)
	_, wotDepthRaw := wotDepthFromRequest(r)
	wot := buildWebOfTrust(wotRaw, wotDepthRaw)
	loggedOut := strings.TrimSpace(pubkey) == ""
	if !loggedOut {
		_, err := nostrx.DecodeIdentifier(pubkey)
		loggedOut = err != nil
	}
	if loggedOut {
		// Anonymous feeds always use the canonical Gigi seed. Hosted requests
		// stay fixed at one hop for shared-cache/resource control; desktop keeps
		// the user's selected depth because all graph work and storage are local.
		wot.Enabled = true
		if s.runtimeCapabilities().HostedGuestAdmission {
			wot.Depth = defaultLoggedOutWOTDepth
		}
		seedPubkey = defaultLoggedOutWOTSeedNPub
	}
	return feedRequest{
		Pubkey:     pubkey,
		SeedPubkey: seedPubkey,
		Limit:      30,
		Relays:     s.requestRelays(r),
		Timeframe:  normalizeTrendingTimeframe(feedTrendingTfFromRequest(r)),
		SortMode:   feedSortForPubkey(pubkey, feedSortFromRequest(r)),
		WoT:        wot,
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	s.renderAppShell(w, r, "Login", "login")
}

func (s *Server) handleReads(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.reads", time.Now())
	req := s.readsRequestFromHTTP(r)
	data := s.Reads(r.Context(), req)
	data.BasePageData = s.basePageData(r, "Reads", "reads", "feed-shell")
	if s.runtimeCapabilities().HostedGuestAdmission {
		setAnonymousRouteCache(w, r)
	}
	if r.URL.Query().Get("fragment") != "" {
		setPaginationHeaders(w, data.Cursor, data.CursorID, data.HasMore)
		s.render(w, "reads_items", data)
		return
	}
	s.render(w, "reads", data)
}

func (s *Server) handleRead(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/reads/")
	if id == "" || strings.Contains(id, "/") {
		s.renderReadNotFound(w, r, "Not found", "That read URL is not valid.")
		return
	}
	data, ok := s.Read(r.Context(), s.viewer(r), id)
	if !ok {
		s.renderReadNotFound(w, r, "Read not found", "No long-form note with this id was found in the local cache or on the relays you selected.")
		return
	}
	data.BasePageData = s.basePageData(r, data.Read.Title, "reads", "feed-shell")
	if s.runtimeCapabilities().HostedGuestAdmission {
		setAnonymousRouteCache(w, r)
	}
	s.render(w, "read", data)
}

func (s *Server) renderReadNotFound(w http.ResponseWriter, r *http.Request, heading, message string) {
	s.renderNotFound(w, "error_shell", ErrorPageData{
		BasePageData: s.basePageData(r, "Read", "reads", "feed-shell"),
		ErrorPanelCopy: ErrorPanelCopy{
			Heading:          heading,
			Message:          message,
			MainSectionClass: "feed-column reads-column read-detail-column route-error-column",
			ShowReadsBack:    true,
		},
	})
}

func (s *Server) handleBookmarks(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.bookmarks", time.Now())
	pubkey := normalizedViewerPubkey(viewerFromRequest(r))
	if pubkey != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=600, stale-while-revalidate=3600")
	}
	relays := s.requestRelays(r)
	if isBotLikeRequest(r) {
		relays = nil
	}
	data := s.Bookmarks(r.Context(), Viewer{Pubkey: pubkey, Relays: relays})
	data.BasePageData = s.basePageData(r, "Bookmarks", "bookmarks", "feed-shell")
	if r.URL.Query().Get("fragment") != "" {
		s.render(w, "bookmarks_items", data)
		return
	}
	s.render(w, "bookmarks", data)
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.notifications", time.Now())
	pubkey := normalizedViewerPubkey(viewerFromRequest(r))
	if pubkey != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=600, stale-while-revalidate=3600")
	}
	v := s.viewer(r)
	v.Pubkey = pubkey
	refresh := pubkey != "" && !isBotLikeRequest(r)
	if !refresh {
		v.Relays = nil
	}
	data := s.Notifications(r.Context(), v, pageFromHTTP(r), refresh)
	data.BasePageData = s.basePageData(r, "Notifications", "notifications", "feed-shell")
	if r.URL.Query().Get("fragment") != "" {
		setPaginationHeaders(w, data.Cursor, data.CursorID, data.HasMore)
		s.render(w, "notifications_items", data)
		return
	}
	s.render(w, "notifications", data)
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	data := AboutPageData{
		BasePageData: s.basePageData(r, "About", "about", "feed-shell"),
	}
	s.render(w, "about", data)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	s.renderAppShell(w, r, "Settings", "settings")
}

func (s *Server) handleEditProfile(w http.ResponseWriter, r *http.Request) {
	s.renderAppShell(w, r, "Edit profile", "settings")
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	defer s.observe("handler.search", time.Now())
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	q := r.URL.Query()
	data := s.Search(r.Context(), s.viewer(r), SearchQuery{
		Page: pageFromHTTP(r), Text: q.Get("q"), Mode: q.Get("mode"), Scope: q.Get("scope"),
	})
	data.BasePageData = s.basePageData(r, "Search", "search", "feed-shell")
	if data.Mode != searchModeUsers {
		data.ScopeAllURL = searchScopeURL(r, searchScopeAll)
		data.ScopeNetworkURL = searchScopeURL(r, searchScopeNetwork)
	}
	if r.URL.Query().Get("fragment") != "" {
		setPaginationHeaders(w, data.Cursor, data.CursorID, data.HasMore)
		if data.Mode == searchModeUsers {
			s.render(w, "search_user_items", data)
		} else {
			s.render(w, "search_note_items", data)
		}
		return
	}
	s.render(w, "search", data)
}

func (s *Server) handleTrending(w http.ResponseWriter, r *http.Request) {
	data := s.Trending(r.Context(), s.feedRequestFromHTTP(r))
	s.render(w, "trending_list", data)
}

func (s *Server) handleRelays(w http.ResponseWriter, r *http.Request) {
	s.renderAppShell(w, r, "Relays", "relays")
}

func normalizedViewerPubkey(raw string) string {
	pubkey, err := nostrx.DecodeIdentifier(raw)
	if err != nil {
		return ""
	}
	return pubkey
}
