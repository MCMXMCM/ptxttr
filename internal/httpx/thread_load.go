package httpx

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

// Thread opens an in-process conversation. Only a missing selected event
// warrants a foreground network lookup. The rest of the view comes from SQLite.
func (s *Server) Thread(ctx context.Context, viewer Viewer, id string, page Page) ThreadRenderResult {
	id = thread.NormalizeHexEventID(id)
	opts := threadOptions{id: id, selectedID: id, page: page, fragment: "hydrate", localFirst: true}
	if page != (Page{}) {
		opts.fragment = "replies"
	}
	return s.loadThread(ctx, viewer, opts).ThreadRenderResult
}

type threadOptions struct {
	id, selectedID, treeNoteID            string
	fragment, telemetryID                 string
	page                                  Page
	localFirst                            bool
	deferTrust, openArticle, guestPreview bool
}

// A cacheable guest preview only needs the root and lookup table. It has a
// smaller reply budget than the full application view.
type threadPreview struct {
	root       *nostrx.Event
	parentID   string
	resolve    func(string) *nostrx.Event
	membership authorMembership
}

type threadLoad struct {
	ThreadRenderResult
	selected         *nostrx.Event
	preview          *threadPreview
	loggedOut, shell bool
	projection       threadProjectionState
	cacheTime        time.Duration
}

// selectThread loads the selected note and returns whether there is remaining
// foreground relay work to do after checking the durable thread projection.
func (s *Server) selectThread(ctx context.Context, viewerPub string, relays []string, opts threadOptions, result *threadLoad) bool {
	fragment, selectedID := opts.fragment, opts.selectedID
	foregroundRelayCtx := ctx
	if fragment == "hydrate" && s.runtimeCapabilities().DesktopShell {
		var cancel context.CancelFunc
		foregroundRelayCtx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	allowThreadRelayFetch := s.allowThreadRelayFetch(viewerPub, result.loggedOut, fragment)
	if fragment == "replies" {
		s.publishThreadTelemetry(opts.telemetryID, "cache", "checking local cache for selected note", 10)
	}
	selected := s.eventFromStore(ctx, selectedID)
	if selected != nil {
		s.publishThreadTelemetry(opts.telemetryID, "cache", "selected note found in local cache", 18)
	} else {
		if allowThreadRelayFetch {
			s.publishThreadTelemetry(opts.telemetryID, "relay_fetch", "selected note missing locally; asking relays", 18)
		} else {
			s.publishThreadTelemetry(opts.telemetryID, "cache_miss", "selected note is not in local cache", 18)
		}
		selected = s.eventByIDEx(foregroundRelayCtx, selectedID, relays, allowThreadRelayFetch)
	}
	result.selected = selected
	if selected == nil {
		result.shell = fragment == "" && !result.loggedOut && !allowThreadRelayFetch
		result.Status = ThreadRenderNotFound
		return false
	}
	if fragment == "hydrate" {
		cacheStarted := time.Now()
		projectionState, _ := s.threadProjectionStatus(ctx, selected.ID)
		if opts.localFirst {
			result.projection = projectionState
			s.metrics.Add("thread.cache."+string(projectionState), 1)
			if projectionState != threadProjectionReady && allowThreadRelayFetch {
				result.Refreshing = s.enqueueInteractiveThreadMaterialization(viewerPub, selected.ID, relays)
			}
			return false
		}
		if projectionState == threadProjectionMiss && allowThreadRelayFetch && s.runtimeCapabilities().DesktopShell {
			s.metrics.Add("thread.navigation.relay_path", 1)
			s.runWithInteractiveRelayBudget(foregroundRelayCtx, "thread.navigation.foreground", func() {
				s.materializeThread(foregroundRelayCtx, viewerPub, selected.ID, relays)
			})
			projectionState, _ = s.threadProjectionStatus(ctx, selected.ID)
			// The foreground relay allowance is spent. Render the best durable
			// projection now and let the intent lane complete missing context.
			allowThreadRelayFetch = false
			if projectionState != threadProjectionReady {
				_ = s.enqueueInteractiveThreadMaterialization(viewerPub, selected.ID, relays)
			}
		}
		result.projection = projectionState
		result.cacheTime = time.Since(cacheStarted)
		s.metrics.Add("thread.cache."+string(projectionState), 1)
		if projectionState != threadProjectionMiss {
			// A locally coherent graph is immediately renderable. Relay freshness is
			// stale-while-revalidate and must not sit on the navigation request.
			allowThreadRelayFetch = false
			if projectionState == threadProjectionStale && s.runtimeCapabilities().DesktopShell {
				_ = s.enqueueInteractiveThreadMaterialization(viewerPub, selected.ID, relays)
			}
		} else if allowThreadRelayFetch {
			s.metrics.Add("thread.navigation.relay_path", 1)
		}
	}
	return allowThreadRelayFetch && !opts.localFirst
}

func (s *Server) loadThread(ctx context.Context, viewer Viewer, opts threadOptions) threadLoad {
	var result threadLoad
	id, fragment := opts.id, opts.fragment
	publishTelemetry := func(stage, message string, percent int) {
		s.publishThreadTelemetry(opts.telemetryID, stage, message, percent)
	}
	result.projection = threadProjectionMiss
	if fragment == "hydrate" {
		started := time.Now()
		defer func() {
			s.metrics.Observe("thread.hydrate."+string(result.projection), time.Since(started))
		}()
	}
	relays := viewer.Relays
	viewerPub, loggedOut := s.resolveViewer(viewer.Pubkey, relays)
	result.loggedOut = loggedOut
	allowThreadRelayFetch := s.selectThread(ctx, viewerPub, relays, opts, &result)
	selected := result.selected
	if selected == nil {
		return result
	}
	repliesPaginationFragment := fragment == "replies"
	anonymousMembership := authorMembership{}
	if loggedOut && s.runtimeCapabilities().HostedGuestAdmission {
		anonymousMembership = s.defaultLoggedOutThreadAuthorMembership(ctx)
	}
	if opts.openArticle && selected.Kind == nostrx.KindLongForm {
		return result
	}
	treeNoteID := opts.treeNoteID
	var hydrateStoreFirst bool
	threadRelays := s.threadHydrationRelays(ctx, viewerPub, nil, selected, relays)
	publishTelemetry("relays", fmt.Sprintf("using %d relay hints for thread context", len(threadRelays)), 26)
	resolvedByID := map[string]*nostrx.Event{selected.ID: selected}
	missingByID := map[string]bool{}
	var pathRoot *nostrx.Event
	if id != "" && id != selected.ID {
		if repliesPaginationFragment {
			pathRoot = s.eventFromStore(ctx, id)
		} else {
			pathRoot = s.threadContextEventByIDEx(ctx, id, threadRelays, allowThreadRelayFetch)
		}
		if pathRoot != nil {
			resolvedByID[pathRoot.ID] = pathRoot
		}
	}
	resolveEvent := func(id string) *nostrx.Event {
		id = thread.NormalizeHexEventID(id)
		if id == "" {
			return nil
		}
		if event, ok := resolvedByID[id]; ok {
			return event
		}
		if missingByID[id] {
			return nil
		}
		var event *nostrx.Event
		if repliesPaginationFragment {
			event = s.eventFromStore(ctx, id)
		} else {
			event = s.threadContextEventByIDEx(ctx, id, threadRelays, allowThreadRelayFetch)
		}
		if event == nil {
			missingByID[id] = true
			return nil
		}
		resolvedByID[id] = event
		return event
	}
	// Hydrate navigations from the feed often land on a reply before its parent
	// chain is in the store; prefetch tagged ancestors from relays first so root
	// resolution and focus mode are correct on the first response.
	if fragment == "hydrate" && allowThreadRelayFetch &&
		!s.threadHydrateStoreFirst(ctx, fragment, probableThreadRootID(*selected)) {
		earlyCandidates := collectThreadChainCandidates("", *selected, nil)
		if len(earlyCandidates) > 0 {
			publishTelemetry("ancestry", fmt.Sprintf("fetching %d tagged ancestor notes", len(earlyCandidates)), 34)
			for id, event := range s.eventsByIDEx(ctx, earlyCandidates, threadRelays, true) {
				if event != nil {
					resolvedByID[id] = event
				}
			}
		}
	}
	root, parentID := applyThreadRootAnchor(*selected, resolveEvent)
	if pathRoot != nil {
		root = pathRoot
		parentID = thread.ParentID(root.ID, *selected)
		if parentID != "" && parentID != root.ID && parentID != selected.ID {
			_ = resolveEvent(parentID)
		}
	}
	if fragment == "hydrate" {
		hydrateStoreFirst = result.projection != threadProjectionMiss || s.threadHydrateStoreFirst(ctx, fragment, root.ID)
		if hydrateStoreFirst {
			s.metrics.Add("thread.hydrate.store_first", 1)
		}
	}
	if opts.guestPreview {
		result.preview = &threadPreview{root: root, parentID: parentID, resolve: resolveEvent, membership: anonymousMembership}
		return result
	}
	threadRelays = s.threadHydrationRelays(ctx, viewerPub, root, selected, relays)
	refreshIDs := []string{root.ID, selected.ID}
	if parentID != "" && parentID != root.ID {
		refreshIDs = append(refreshIDs, parentID)
	}
	if allowThreadRelayFetch && !hydrateStoreFirst {
		publishTelemetry("warm", "warming root and selected note in the background", 42)
		s.warmThreadForViewer(viewerPub, refreshIDs, threadRelays)
	}
	cursor, cursorID := opts.page.Cursor, opts.page.CursorID
	// Initial thread renders and hydrate requests assemble the selected branch
	// first, then a bounded OP-rooted context, so deep reply navigations do not
	// depend on a shallow root/selected direct-reply page.
	fullReplyWalk := !repliesPaginationFragment && cursor == 0 && cursorID == ""
	// Guest threads are strictly cache-only. A public hydrate request must not
	// turn into synchronous relay reads or enqueue relay context work.
	threadRepliesStoreOnly := opts.localFirst || (loggedOut && s.runtimeCapabilities().HostedGuestAdmission) || repliesPaginationFragment || hydrateStoreFirst
	if loggedOut && s.runtimeCapabilities().HostedGuestAdmission && fragment == "hydrate" {
		s.metrics.Add("thread.anonymous_hydrate.store_only", 1)
	}
	var replies []nostrx.Event
	parentByID := map[string]string{}
	var nextCursor int64
	var nextID string
	var hasMore bool
	hydrateRootChildrenIncomplete := false
	if fullReplyWalk {
		publishTelemetry("replies", "loading cached reply tree", 52)
		allowFallback := !opts.localFirst && fragment == "hydrate" && hydrateStoreFirst
		assembly := s.loadThreadAssembly(ctx, *root, *selected, threadRepliesStoreOnly, threadRelays, resolveEvent, allowFallback)
		replies = assembly.TreeReplies
		parentByID = assembly.ParentByID
		nextCursor, nextID, hasMore = assembly.NextCursor, assembly.NextCursorID, assembly.HasMore
		hydrateRootChildrenIncomplete = assembly.Incomplete
	} else {
		publishTelemetry("replies", "loading direct replies", 52)
		// Always load direct replies to the thread root so BuildSelected can place
		// the URL-selected note in the tree. When selected != root, we also need
		// direct replies to selected (focus descendants); merging both avoids an
		// empty linear list when findFocusPath fails (e.g. missing ancestor in the
		// store) while still showing the OP's top-level conversation.
		replyParents := []string{root.ID}
		replies, nextCursor, nextID, hasMore = s.threadRepliesPage(ctx, cursor, cursorID, 25, threadRepliesStoreOnly, threadRelays, replyParents...)
		if selected.ID != root.ID && cursor == 0 && cursorID == "" {
			subReplies, subNext, subNextID, subHasMore := s.threadRepliesPage(
				ctx, 0, "", 25, threadRepliesStoreOnly, threadRelays, selected.ID,
			)
			replies = mergeThreadReplyPages(replies, subReplies)
			if !hasMore && subHasMore {
				nextCursor, nextID = subNext, subNextID
			}
			hasMore = hasMore || subHasMore
		}
	}

	var mutedForThread map[string]struct{}
	var mutedLoadErr error
	if !loggedOut && viewerPub != "" {
		mutedForThread, mutedLoadErr = s.viewerMutePubkeySet(ctx, viewerPub)
		if mutedLoadErr != nil {
			// Fail-open: still show replies if mute projection cannot be read. Feeds/search
			// use filterFeedEventsByViewerMutes (fail-closed) instead to avoid briefly showing
			// muted authors when the DB is unhealthy.
			slog.Warn("thread: viewer mutes load failed", "viewer", short(viewerPub), "err", mutedLoadErr)
		} else {
			replies = s.filterEventsByViewerMutedSet(replies, mutedForThread)
		}
	}
	wot := viewer.WoT
	var resolvedWoT requestAuthors
	var wotMembership authorMembership
	if loggedOut {
		seed, _ := nostrx.DecodeIdentifier(defaultLoggedOutWOTSeedNPub)
		resolvedWoT = requestAuthors{
			userPubkey:      viewerPub,
			wotViewerPubkey: seed,
			loggedOut:       true,
			wotEnabled:      true,
			seedWOTEnabled:  true,
		}
		// The guest scope is already a membership; sorting it back into an
		// author list only to hash it again cost more than the render.
		wotMembership = anonymousMembership
	} else if opts.deferTrust || (opts.localFirst && !wot.Enabled) {
		if wot.Enabled {
			publishTelemetry("authors", "deferring trust filtering until after thread render", 62)
		} else {
			publishTelemetry("authors", "skipping trust filtering for this thread", 62)
		}
		resolvedWoT = requestAuthors{
			userPubkey: viewerPub,
			loggedOut:  loggedOut,
			wotEnabled: wot.Enabled,
		}
	} else {
		publishTelemetry("authors", "checking optional trust metadata", 62)
		resolvedWoT = s.resolveRequestAuthors(ctx, viewerPub, viewer.SeedPubkey, relays, wot)
	}
	if !loggedOut {
		wotMembership = newAuthorMembership(resolvedWoT.allAuthors)
	}
	applyTrust := func() threadWoTApplyResult {
		return s.applyThreadWoT(opts.deferTrust, resolvedWoT.wotEnabled, replies,
			root, selected, parentID, parentByID, wotMembership, resolveEvent)
	}
	woTApply := applyTrust()
	replies, parentByID = woTApply.Replies, woTApply.ParentByID
	var filteredReplyNodes []thread.Node
	// The store's aggregate stats include muted replies, so use direct counts
	// from the filtered tree when a viewer has mutes.
	skipStoreThreadReplyStatsMerge := mutedLoadErr == nil && len(mutedForThread) > 0
	all := append([]nostrx.Event{*root, *selected}, replies...)
	publishTelemetry("references", "hydrating quoted and reposted notes", 70)
	referenced, allWithRefs := s.threadReferencedHydration(ctx, all, threadRelays, threadRepliesStoreOnly, allowThreadRelayFetch)
	if fragment == "hydrate" && !hydrateStoreFirst && allowThreadRelayFetch {
		s.scheduleThreadHydrateContextWarm(root.ID, *selected, replies, threadRelays)
	}
	needsParticipants := fragment == "" || fragment == "participants" || fragment == "hydrate"
	needsView := fragment != "participants"
	needsReplyCounts := fragment == "" || fragment == "summary" || fragment == "tree" || fragment == "focus" || fragment == "ancestors" || fragment == "replies" || fragment == "hydrate"

	profileEvents := append([]nostrx.Event(nil), allWithRefs...)

	view := thread.View{}
	treeData := ThreadTreeData{}
	replyCounts := map[string]int{}
	hiddenReplies := 0
	totalReplyCount := 0
	selectedDepth := 0
	treeSelectedID := selected.ID
	if treeNoteID != "" {
		treeSelectedID = treeNoteID
	}
	traversalPath := []nostrx.Event{*root}
	chainCandidates := collectThreadChainCandidates(root.ID, *selected, replies)
	if len(chainCandidates) > 0 {
		var prefetched map[string]*nostrx.Event
		if fragment == "hydrate" && allowThreadRelayFetch && !hydrateStoreFirst {
			prefetched = s.eventsByIDEx(ctx, chainCandidates, threadRelays, true)
		} else {
			prefetched = s.eventsByIDFromStore(ctx, chainCandidates)
		}
		for _, candidateID := range chainCandidates {
			if prefetched[candidateID] != nil {
				resolvedByID[candidateID] = prefetched[candidateID]
			}
		}
	}
	// A newly resolved ancestor can change the root. Rebuild the full walk
	// once, applying the same mute and trust policy to the new branch.
	if fragment == "hydrate" && allowThreadRelayFetch && fullReplyWalk {
		prevRootID := root.ID
		root, parentID = applyThreadRootAnchor(*selected, resolveEvent)
		if root.ID != prevRootID {
			assembly := s.loadThreadAssembly(ctx, *root, *selected, threadRepliesStoreOnly, threadRelays, resolveEvent, hydrateStoreFirst)
			replies = s.filterEventsByViewerMutedSet(assembly.TreeReplies, mutedForThread)
			parentByID = assembly.ParentByID
			nextCursor, nextID, hasMore = assembly.NextCursor, assembly.NextCursorID, assembly.HasMore
			hydrateRootChildrenIncomplete = assembly.Incomplete
			woTApply = applyTrust()
			replies, parentByID = woTApply.Replies, woTApply.ParentByID
			all = append([]nostrx.Event{*root, *selected}, replies...)
			referenced, allWithRefs = s.threadReferencedHydration(ctx, all, threadRelays, threadRepliesStoreOnly, allowThreadRelayFetch)
			profileEvents = append([]nostrx.Event(nil), allWithRefs...)
		}
	}
	if loggedOut && s.runtimeCapabilities().HostedGuestAdmission && len(anonymousMembership.exact) > 0 {
		// Logged-out scope filtering must retain every ancestor needed to attach
		// an in-scope reply to the note it actually answers. Author-only filtering
		// drops those bridge notes and repairThreadParentMap then promotes their
		// children to the root, flattening and misrepresenting the conversation.
		guest := s.applyThreadWoT(false, true, replies, root, selected, parentID, parentByID, anonymousMembership, resolveEvent)
		guest.FilteredReplies = mergeUniqueThreadEvents(woTApply.FilteredReplies, guest.FilteredReplies)
		woTApply = guest
		replies, parentByID = guest.Replies, guest.ParentByID
	}
	filteredReplies, wotEnabled := woTApply.FilteredReplies, woTApply.Enabled
	if needsView {
		publishTelemetry("view", "building focused thread view", 78)
		// mutedForThread is nil on load error (fail-open) and when the set is empty.
		viewReplies := buildThreadViewReplies(*root, *selected, replies, resolveEvent, mutedForThread)
		viewParentByID := repairThreadParentMap(root.ID, viewReplies, parentByID)
		view = thread.BuildSelectedWithParents(*root, *selected, viewReplies, viewParentByID)
		selectedDepth = selectedDepthFromRoot(*root, *selected, view, resolveEvent)
		traversalPath = buildTraversalPath(*root, *selected, view, resolveEvent)
		// Tree view is always rooted at the thread OP (full reply tree to thread.MaxDepth);
		// URL path / hash only affects TreeSelectedID (highlight), not the subtree root.
		if fragment != "hydrate" {
			if fullReplyWalk {
				treeData = buildThreadTreeDataFromRepliesWithParents(*root, replies, repairThreadParentMap(root.ID, replies, parentByID))
			} else if !repliesPaginationFragment {
				treeData = s.buildThreadTreeData(ctx, *root, repliesPaginationFragment, threadRelays, mutedForThread)
			}
		}
		profileEvents = appendThreadProfileEvents(profileEvents, view, traversalPath)
		profileEvents = appendThreadTreeProfileEvents(profileEvents, treeData)
		totalReplyCount = view.ReplyCount
		hiddenReplies = len(view.HiddenAncestors)
		if needsReplyCounts {
			replyCounts = buildThreadDirectReplyCounts(view, all)
			if !skipStoreThreadReplyStatsMerge {
				if stats, err := s.store.ReplyStatsByNoteIDs(ctx, extractEventIDs(appendThreadTreeEvents(all, treeData))); err == nil {
					for id, stat := range stats {
						replyCounts[id] = stat.DirectReplies
						if id == root.ID {
							if stat.DirectReplies > totalReplyCount {
								totalReplyCount = stat.DirectReplies
							}
							if stat.DescendantReplies > totalReplyCount {
								totalReplyCount = stat.DescendantReplies
							}
						}
					}
				}
			}
		}
		view.ReplyCount = totalReplyCount
		if wotEnabled && len(filteredReplies) > 0 {
			filteredReplyNodes = woTApply.buildFilteredReplyNodes(view, selectedDepth, root.ID)
			profileEvents = appendUniqueThreadEvents(profileEvents, filteredReplies)
		}
	}
	if needsParticipants && len(filteredReplies) > 0 {
		profileEvents = appendUniqueThreadEvents(profileEvents, filteredReplies)
	}
	focusOtherReplyNodes := []thread.Node(nil)
	if needsView && view.FocusMode && fragment != "replies" {
		focusOtherReplyNodes = linearThreadOtherReplyNodes(view)
	}
	linearReplyNodes := []thread.Node(nil)
	if needsView {
		linearReplyNodes = linearThreadReplyNodes(view)
	}
	if allowThreadRelayFetch {
		s.warmAuthors(limitedStrings(extractPubkeys(profileEvents), maxWarmThreadProfileAuthors), threadRelays)
	}
	publishTelemetry("profiles", "loading display names and avatars", 88)
	var profiles map[string]nostrx.Profile
	if opts.localFirst {
		keys := profilePubkeys(profileEvents)
		profiles = s.profilesFromStore(ctx, keys)
		var missing []string
		for _, key := range keys {
			if contactProfileNeedsHydration(profiles[key]) {
				missing = append(missing, key)
			}
		}
		s.hydrateContactProfilesAsync(missing, relays)
	} else {
		profiles = s.profilesFor(ctx, profileEvents)
	}
	participants := []ThreadParticipant(nil)
	expandedParticipants := []ThreadParticipant(nil)
	if needsParticipants {
		participants = threadParticipants(all, profiles, 8)
		if len(filteredReplies) > 0 {
			expandedEvents := appendUniqueThreadEvents(append([]nostrx.Event(nil), all...), filteredReplies)
			expandedParticipants = threadParticipants(expandedEvents, profiles, 8)
		}
	}
	if len(referenced) > 0 {
		for id, count := range s.replyCounts(ctx, mapEvents(referenced)) {
			if _, exists := replyCounts[id]; exists {
				continue
			}
			replyCounts[id] = count
		}
	}
	reactionEvents := collectThreadNotesForReactions(view, all)
	publishTelemetry("render", "preparing thread view", 94)
	// Thread SSR is publicly cached keyed by URL only, so we must never bake
	// viewer-specific reactions in here. The client refills viewer state from
	// /api/reaction-stats in thread.js initThreadPage().
	reactionTotals, reactionViewers := s.reactionMapsForEvents(ctx, reactionEvents, "")

	selectedExpectsFocus := threadSelectedExpectsFocusView(*selected)
	threadResponseStatus := ThreadRenderReady
	if (selectedExpectsFocus && !view.FocusMode) || hydrateRootChildrenIncomplete {
		threadResponseStatus = ThreadRenderPartial
		s.metrics.Add("thread.response.partial", 1)
	}
	result.Status = threadResponseStatus
	result.Data = ThreadPageData{
		Thread:               view,
		Tree:                 treeData,
		ReferencedEvents:     referenced,
		ReplyCounts:          replyCounts,
		ReactionTotals:       reactionTotals,
		ReactionViewers:      reactionViewers,
		Profiles:             profiles,
		Participants:         participants,
		ExpandedParticipants: expandedParticipants,
		SelectedID:           selected.ID,
		TreeSelectedID:       treeSelectedID,
		SelectedDepth:        selectedDepth,
		TraversalPath:        traversalPath,
		FocusOtherReplyNodes: focusOtherReplyNodes,
		LinearReplyNodes:     linearReplyNodes,
		RootID:               root.ID,
		ParentID:             parentID,
		FocusedView:          view.FocusMode,
		SelectedExpectsFocus: selectedExpectsFocus,
		HiddenReplies:        hiddenReplies,
		ReplyCursor:          nextCursor,
		ReplyCursorID:        nextID,
		HasMore:              hasMore,
		FilteredReplies:      filteredReplies,
		FilteredReplyNodes:   filteredReplyNodes,
		WebOfTrustEnabled:    wotEnabled,
		WebOfTrustFiltered:   len(filteredReplies),
		WebOfTrustDeferred:   woTApply.Deferred,
	}
	return result
}
