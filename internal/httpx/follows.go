package httpx

import (
	"context"
	"errors"

	"ptxt-nstr/internal/nostrx"
)

// Contacts are not message recipients. Use only the viewer's write hints
// and configured relays, never the inboxes of everyone on their list.
func (s *Server) followRelays(ctx context.Context, v Viewer) []string {
	writes, _ := s.store.RelayHintsForPubkeyByUsage(ctx, v.Pubkey, nostrx.RelayUsageWrite)
	return nostrx.NormalizeRelayList(append(append(writes, v.Relays...), s.cfg.DefaultRelays...), nostrx.MaxRelays)
}

func (s *Server) FollowListForWrite(ctx context.Context, v Viewer) (*nostrx.Event, error) {
	if !nostrx.IsValidPubKeyHex(v.Pubkey) || s.nostr == nil {
		return nil, errors.New("follow list unavailable")
	}
	remote, err := s.nostr.ReadFollowList(ctx, s.followRelays(ctx, v), v.Pubkey)
	if err != nil {
		return nil, err
	}
	local, err := s.store.LatestReplaceable(ctx, v.Pubkey, nostrx.KindFollowList)
	if err != nil {
		return nil, err
	}
	if local != nil {
		if local.PubKey != v.Pubkey || local.Kind != nostrx.KindFollowList || nostrx.ValidateSignedEvent(*local) != nil {
			return nil, errors.New("could not validate the saved follow list")
		}
		// Include a just-published change even if a relay has not caught up.
		if remote == nil || local.CreatedAt > remote.CreatedAt || (local.CreatedAt == remote.CreatedAt && local.ID <= remote.ID) {
			return local, nil
		}
	}
	if remote == nil {
		n, _, err := s.store.FollowCounts(ctx, v.Pubkey)
		if err != nil || n != 0 {
			return nil, errors.New("missing original event for cached contacts")
		}
		return nil, nil
	}
	if err := s.store.SaveEvent(ctx, *remote); err != nil {
		return nil, err
	}
	s.invalidateResolvedAuthorsForEvents([]nostrx.Event{*remote})
	return remote, nil
}

// Check the base again after the confirmation prompt. Never silently replace
// another client's update that arrived while the user was deciding.
func (s *Server) PublishFollowList(ctx context.Context, v Viewer, previousID string, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
	if ev.Kind != nostrx.KindFollowList || ev.PubKey != v.Pubkey {
		return nostrx.PublishResult{}, errors.New("follow list does not match the active account")
	}
	if err := nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, ev); err != nil {
		return nostrx.PublishResult{}, err
	}
	current, err := s.store.LatestReplaceable(ctx, v.Pubkey, nostrx.KindFollowList)
	if err != nil {
		return nostrx.PublishResult{}, err
	}
	if current == nil && previousID != "" || current != nil && (current.ID != previousID || ev.CreatedAt <= current.CreatedAt) {
		return nostrx.PublishResult{}, errors.New("follow list changed, press F to review again")
	}
	return s.publishSigned(ctx, s.followRelays(ctx, v), ev, auth)
}
