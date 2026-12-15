package httpx

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/store"
)

const maxRelayPreferenceHints = nostrx.MaxRelays * 3

type RelayInsightEntry struct {
	URL        string   `json:"url"`
	Sources    []string `json:"sources,omitempty"`
	Usage      string   `json:"usage"`
	Confidence string   `json:"confidence,omitempty"`
	Status     string   `json:"status,omitempty"`
	LastError  string   `json:"last_error,omitempty"`
}

type RelayInsight struct {
	PubKey                 string                   `json:"pubkey"`
	PublishedEventID       string                   `json:"published_event_id,omitempty"`
	PublishedCreated       int64                    `json:"published_created_at,omitempty"`
	SessionRelays          []string                 `json:"session_relays"`
	EffectiveDefaultRelays []string                 `json:"effective_default_relays"`
	PublishedRelays        []RelayInsightEntry      `json:"published_relays"`
	DiscoveredRelays       []RelayInsightEntry      `json:"discovered_relays"`
	RecommendedRelays      []RelayInsightEntry      `json:"recommended_relays"`
	ActiveOutboxRelays     []string                 `json:"active_outbox_relays"`
	OutboxGroups           []RelayInsightRouteGroup `json:"outbox_groups"`
	CachedHintAuthorCount  int                      `json:"cached_hint_author_count"`
	FeedAuthorCount        int                      `json:"feed_author_count"`
}

type RelayInsightRouteGroup struct {
	Authors []string `json:"authors"`
	Relays  []string `json:"relays"`
}

// PlanPublishRelays returns a deduplicated outbound relay list with this
// precedence: explicit caller relays, author write hints, request relays,
// author "any" hints, thread participant write/any hints, outbox seed
// relays, and finally curated healthy fallbacks.
func (s *Server) PlanPublishRelays(ctx context.Context, viewer Viewer, event nostrx.Event, requested []string) []string {
	baseRelays := viewer.Relays
	explicitRelays := nostrx.NormalizeRelayList(requested, maxRelayPreferenceHints)
	participants := s.publishParticipantPubkeys(ctx, event)

	hintKeys := append([]string{event.PubKey}, participants...)
	hints, _ := s.store.RelayHintsByUsageForPubkeys(ctx, hintKeys)
	authorHints := hints[event.PubKey]

	participantHints := make([]string, 0, len(participants)*2)
	for _, pubkey := range participants {
		set := hints[pubkey]
		// Recipients advertise the relays they read as their inbox. Prefer those
		// before generic/write hints so replies and mentions reach them.
		participantHints = append(participantHints, set.Read...)
		participantHints = append(participantHints, set.All...)
		participantHints = append(participantHints, set.Write...)
	}
	seedRelays := s.outboxSeedRelays(ctx, event.PubKey, participants, baseRelays)
	fallbackRelays := s.curatedFallbackRelays(ctx, baseRelays, hintKeys)

	merged := make([]string, 0, len(explicitRelays)+len(authorHints.Write)+len(baseRelays)+len(authorHints.All)+len(participantHints)+len(seedRelays)+len(fallbackRelays))
	for _, src := range [][]string{explicitRelays, authorHints.Write, baseRelays, authorHints.All, participantHints, seedRelays, fallbackRelays} {
		merged = append(merged, src...)
	}
	return nostrx.NormalizeRelayList(merged, nostrx.MaxRelays)
}

func (s *Server) hydrateDesktopPublishParticipantRelays(ctx context.Context, viewer Viewer, event nostrx.Event) {
	if s == nil || !s.runtimeCapabilities().DesktopShell || s.nostr == nil || s.store == nil {
		return
	}
	participants := s.publishParticipantPubkeys(ctx, event)
	stale := make([]string, 0, len(participants))
	for _, pubkey := range participants {
		if s.store.ShouldRefresh(ctx, "desktop.publish-inbox", pubkey, 15*time.Minute) {
			stale = append(stale, pubkey)
		}
	}
	if len(stale) == 0 {
		return
	}
	relays := nostrx.NormalizeRelayList(append(
		append(append([]string(nil), viewer.Relays...), s.cfg.MetadataRelays...),
		s.cfg.DefaultRelays...,
	), nostrx.MaxRelays)
	if len(relays) == 0 {
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	events, err := s.nostr.FetchFrom(fetchCtx, relays, nostrx.Query{
		Authors: stale,
		Kinds:   []int{nostrx.KindRelayListMetadata},
		Limit:   nostrx.ClampRelayQueryLimit(len(stale) * 2),
	})
	cancel()
	if err != nil {
		return
	}
	if len(events) > 0 {
		persistCtx, persistCancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err = s.store.SaveEvents(persistCtx, events)
		persistCancel()
		if err != nil {
			return
		}
	}
	for _, pubkey := range stale {
		s.store.MarkRefreshed(ctx, "desktop.publish-inbox", pubkey)
	}
}

func (s *Server) desktopPublishInboxRelays(ctx context.Context, event nostrx.Event, attempted []string) []string {
	if s == nil || !s.runtimeCapabilities().DesktopShell {
		return nil
	}
	switch event.Kind {
	case nostrx.KindTextNote, nostrx.KindRepost, nostrx.KindReaction, nostrx.KindPollResponse:
	default:
		return nil
	}
	participants := s.publishParticipantPubkeys(ctx, event)
	if len(participants) == 0 {
		return nil
	}
	hints, _ := s.store.RelayHintsByUsageForPubkeys(ctx, participants)
	seen := make(map[string]bool, len(attempted))
	for _, relay := range attempted {
		seen[relay] = true
	}
	var candidates []string
	for _, pubkey := range participants {
		candidates = append(candidates, hints[pubkey].Read...)
		candidates = append(candidates, hints[pubkey].All...)
	}
	out := make([]string, 0, nostrx.MaxRelays)
	for _, relay := range nostrx.NormalizeRelayList(candidates, nostrx.MaxRelays*2) {
		if seen[relay] {
			continue
		}
		out = append(out, relay)
		if len(out) == nostrx.MaxRelays {
			break
		}
	}
	return out
}

func (s *Server) curatedFallbackRelays(ctx context.Context, requestRelays []string, relatedPubkeys []string) []string {
	statuses, _ := s.store.RelayStatuses(ctx)
	return s.curatedFallbackRelaysWithStatuses(ctx, requestRelays, relatedPubkeys, statuses)
}

func (s *Server) curatedFallbackRelaysWithStatuses(ctx context.Context, requestRelays []string, relatedPubkeys []string, statuses map[string]store.RelayStatus) []string {
	merged := make([]string, 0, len(requestRelays)+len(s.cfg.DefaultRelays)+len(s.cfg.MetadataRelays)+32)
	merged = append(merged, s.cfg.DefaultRelays...)
	merged = append(merged, s.cfg.MetadataRelays...)
	merged = append(merged, requestRelays...)
	keys := uniqueNonEmptyStrings(relatedPubkeys)
	if len(keys) > 0 {
		hints, _ := s.store.RelayHintsByUsageForPubkeys(ctx, keys)
		for _, pubkey := range keys {
			set := hints[pubkey]
			merged = append(merged, set.Write...)
			merged = append(merged, set.All...)
		}
	}
	candidates := nostrx.NormalizeRelayList(merged, maxRelayPreferenceHints*2)
	curated := make(map[string]struct{}, len(s.cfg.DefaultRelays)+len(s.cfg.MetadataRelays))
	for _, relay := range s.cfg.DefaultRelays {
		curated[relay] = struct{}{}
	}
	for _, relay := range s.cfg.MetadataRelays {
		curated[relay] = struct{}{}
	}
	out := make([]string, 0, nostrx.MaxRelays*2)
	for _, relay := range candidates {
		if _, ok := curated[relay]; ok {
			out = append(out, relay)
		} else if status, ok := statuses[relay]; ok && status.OK {
			out = append(out, relay)
		}
		if len(out) >= nostrx.MaxRelays*2 {
			break
		}
	}
	if len(out) == 0 {
		return nostrx.NormalizeRelayList(append(append([]string(nil), s.cfg.DefaultRelays...), s.cfg.MetadataRelays...), nostrx.MaxRelays)
	}
	return nostrx.NormalizeRelayList(out, nostrx.MaxRelays*2)
}

func (s *Server) publishParticipantPubkeys(ctx context.Context, event nostrx.Event) []string {
	participants := make([]string, 0, len(event.Tags)+2)
	for _, tag := range event.Tags {
		if len(tag) < 2 || tag[0] != "p" {
			continue
		}
		if normalized, err := nostrx.NormalizePubKey(tag[1]); err == nil {
			participants = append(participants, normalized)
		}
	}
	if event.Kind == nostrx.KindTextNote || event.Kind == nostrx.KindRepost {
		ids := make([]string, 0, len(event.Tags))
		for _, tag := range event.Tags {
			if len(tag) >= 2 && tag[0] == "e" {
				if v := strings.TrimSpace(tag[1]); v != "" {
					ids = append(ids, v)
				}
			}
		}
		if len(ids) > 0 {
			events := s.eventsByIDFromStore(ctx, ids)
			for _, id := range ids {
				if referenced := events[id]; referenced != nil && referenced.PubKey != "" {
					participants = append(participants, referenced.PubKey)
				}
			}
		}
	}
	return uniqueNonEmptyStrings(participants)
}

func (s *Server) buildRelayInsight(ctx context.Context, pubkey string, requestRelays []string, sessionRelays []string) RelayInsight {
	effectiveDefaultRelays := requestRelays
	if len(effectiveDefaultRelays) == 0 {
		effectiveDefaultRelays = nostrx.NormalizeRelayList(append([]string(nil), s.cfg.DefaultRelays...), nostrx.MaxRelays)
	}
	statuses, _ := s.store.RelayStatuses(ctx)
	response := RelayInsight{
		PubKey:                 pubkey,
		SessionRelays:          nostrx.NormalizeRelayList(sessionRelays, nostrx.MaxRelays),
		EffectiveDefaultRelays: nostrx.NormalizeRelayList(effectiveDefaultRelays, nostrx.MaxRelays),
		PublishedRelays:        []RelayInsightEntry{},
		DiscoveredRelays:       []RelayInsightEntry{},
		RecommendedRelays:      []RelayInsightEntry{},
		ActiveOutboxRelays:     []string{},
		OutboxGroups:           []RelayInsightRouteGroup{},
	}
	newEntry := func(url string, sources []string, usage, confidence string) RelayInsightEntry {
		status, ok := statuses[url]
		entry := RelayInsightEntry{URL: url, Sources: uniqueNonEmptyStrings(sources), Usage: usage, Confidence: confidence, Status: "unknown"}
		if ok {
			if status.OK {
				entry.Status = "ok"
			} else {
				entry.Status = "error"
			}
			entry.LastError = status.LastError
		}
		return entry
	}
	seenPublished := make(map[string]bool)
	published, _ := s.store.LatestReplaceable(ctx, pubkey, nostrx.KindRelayListMetadata)
	if published != nil {
		response.PublishedEventID = published.ID
		response.PublishedCreated = published.CreatedAt
		for _, hint := range nostrx.RelayHints(published, maxRelayPreferenceHints) {
			usage := "any"
			switch {
			case hint.Read && !hint.Write:
				usage = "read"
			case hint.Write && !hint.Read:
				usage = "write"
			}
			response.PublishedRelays = append(response.PublishedRelays, newEntry(hint.URL, []string{"published_kind10002"}, usage, "high"))
			seenPublished[hint.URL] = true
		}
	}
	discovered := make(map[string]RelayInsightEntry)
	appendDiscovered := func(relays []string, source string, confidence string, usage string) {
		for _, relay := range relays {
			if relay == "" || seenPublished[relay] {
				continue
			}
			if existing, ok := discovered[relay]; ok {
				existing.Sources = uniqueNonEmptyStrings(append(existing.Sources, source))
				if relayConfidenceRank(confidence) > relayConfidenceRank(existing.Confidence) {
					existing.Confidence = confidence
				}
				if existing.Usage == "any" && usage != "any" {
					existing.Usage = usage
				}
				discovered[relay] = existing
				continue
			}
			discovered[relay] = newEntry(relay, []string{source}, usage, confidence)
		}
	}
	if writeHints, err := s.store.RelayHintsForPubkeyByUsage(ctx, pubkey, nostrx.RelayUsageWrite); err == nil {
		appendDiscovered(writeHints, "cached_write_hint", "high", "write")
	}
	if anyHints, err := s.store.RelayHintsForPubkeyByUsage(ctx, pubkey, nostrx.RelayUsageAny); err == nil {
		appendDiscovered(anyHints, "cached_any_hint", "medium", "any")
	}
	if observed, err := s.store.ObservedRelaysForAuthors(ctx, []string{pubkey}, []int{
		nostrx.KindTextNote,
		nostrx.KindRepost,
		nostrx.KindProfileMetadata,
		nostrx.KindRelayListMetadata,
	}, 6); err == nil {
		appendDiscovered(observed[pubkey], "observed_activity", "medium", "any")
	}
	response.DiscoveredRelays = sortedRelayInsightEntries(discovered)

	for _, relay := range s.curatedFallbackRelaysWithStatuses(ctx, requestRelays, []string{pubkey}, statuses) {
		response.RecommendedRelays = append(response.RecommendedRelays, newEntry(relay, []string{"backend_recommended"}, "write", "high"))
	}
	sortRelayInsightEntries(response.RecommendedRelays)

	authors := s.following(ctx, pubkey, maxFeedAuthors)
	response.FeedAuthorCount = len(authors)
	if len(authors) > 0 {
		hintSets, _ := s.store.RelayHintsByUsageForPubkeys(ctx, authors)
		for _, author := range authors {
			if len(hintSets[author].All) > 0 {
				response.CachedHintAuthorCount++
			}
		}
		outboxGroups := s.groupAuthorsForOutbox(ctx, pubkey, authors, response.EffectiveDefaultRelays)
		for _, group := range outboxGroups {
			response.OutboxGroups = append(response.OutboxGroups, RelayInsightRouteGroup{
				Authors: append([]string(nil), group.authors...),
				Relays:  append([]string(nil), group.relays...),
			})
			response.ActiveOutboxRelays = append(response.ActiveOutboxRelays, group.relays...)
		}
		response.ActiveOutboxRelays = nostrx.NormalizeRelayList(response.ActiveOutboxRelays, nostrx.MaxRelays*2)
	}
	return response
}

func sortedRelayInsightEntries(entries map[string]RelayInsightEntry) []RelayInsightEntry {
	out := make([]RelayInsightEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry)
	}
	sortRelayInsightEntries(out)
	return out
}

func sortRelayInsightEntries(out []RelayInsightEntry) {
	sort.SliceStable(out, func(i, j int) bool {
		rankI := relayConfidenceRank(out[i].Confidence)
		rankJ := relayConfidenceRank(out[j].Confidence)
		if rankI == rankJ {
			return out[i].URL < out[j].URL
		}
		return rankI > rankJ
	})
}

func relayConfidenceRank(confidence string) int {
	switch strings.ToLower(strings.TrimSpace(confidence)) {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

// PublishNote sends a locally signed text note without routing a secret or a
// signer through HTTP. Report remote acceptance separately from cache failure.
func (s *Server) PublishNote(ctx context.Context, v Viewer, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
	if ev.Kind != nostrx.KindTextNote || v.Pubkey != ev.PubKey {
		return nostrx.PublishResult{}, errors.New("note does not match the active account")
	}
	if err := nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, ev); err != nil {
		return nostrx.PublishResult{}, err
	}
	return s.publishSigned(ctx, s.PlanPublishRelays(ctx, v, ev, nil), ev, auth)
}

// PublishLike checks the signed NIP-25 reaction against the cached note
// before using the same relay plan and persistence path as a public note.
func (s *Server) PublishLike(ctx context.Context, v Viewer, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
	if ev.Kind != nostrx.KindReaction || ev.Content != "+" || ev.PubKey != v.Pubkey {
		return nostrx.PublishResult{}, errors.New("expected a like from the active account")
	}
	if err := nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, ev); err != nil {
		return nostrx.PublishResult{}, err
	}
	if err := s.validateReactionPublishTarget(ctx, ev); err != nil {
		return nostrx.PublishResult{}, err
	}
	return s.publishSigned(ctx, s.PlanPublishRelays(ctx, v, ev, nil), ev, auth)
}

func (s *Server) publishSigned(ctx context.Context, relays []string, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
	result, err := s.nostr.PublishWithAuth(ctx, relays, ev, auth)
	if err != nil {
		return result, err
	}
	if result.AcceptedCount() == 0 {
		return result, errors.New(summarizeRelayFailures(result.Results))
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SaveEvent(persist, ev); err != nil {
		return result, errors.New("published, but local cache update failed")
	}
	s.invalidateResolvedAuthorsForEvents([]nostrx.Event{ev})
	return result, nil
}
