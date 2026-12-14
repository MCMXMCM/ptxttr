package httpx

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"ptxt-nstr/internal/nostrx"
)

// seedFollowListMaterialized returns nil when the seed has at least one follow
// in the store (graph-backed projection or kind-3 tags).
func (s *Server) seedFollowListMaterialized(ctx context.Context, seedPubkey string) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("gigi seed bootstrap: missing store")
	}
	follows, err := s.store.FollowingPubkeys(ctx, seedPubkey, 1)
	if err != nil {
		return fmt.Errorf("gigi seed bootstrap: following query: %w", err)
	}
	if len(follows) > 0 {
		return nil
	}
	ev, err := s.store.LatestReplaceable(ctx, seedPubkey, nostrx.KindFollowList)
	if err != nil {
		return fmt.Errorf("gigi seed bootstrap: latest kind-3: %w", err)
	}
	if ev == nil {
		return fmt.Errorf("gigi seed bootstrap: follow list not in store for seed")
	}
	if len(nostrx.FollowPubkeys(ev)) == 0 {
		return fmt.Errorf("gigi seed bootstrap: empty follow list for seed")
	}
	return nil
}

func loggedOutWOTSeedNPubs() []string {
	return []string{
		defaultLoggedOutWOTSeedNPub,
	}
}

// runClientModeSeedGraphBootstrap one-shot fetches kind-0/kind-3 for default
// logged-out WoT seeds without enqueueing note crawlers or guest feed warms.
func (s *Server) runClientModeSeedGraphBootstrap() {
	if s == nil || s.store == nil || s.nostr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	seeds := loggedOutWOTSeedNPubs()
	for _, npub := range seeds {
		pk, err := nostrx.DecodeIdentifier(npub)
		if err != nil || pk == "" {
			continue
		}
		s.refreshAuthor(ctx, pk, nil)
	}
	if pk, err := nostrx.DecodeIdentifier(defaultLoggedOutWOTSeedNPub); err == nil && pk != "" {
		if err := s.refreshDefaultLoggedOutAuthorMemberships(ctx); err != nil {
			slog.Warn("client-mode guest membership cache refresh failed", "err", err)
		}
	}
	slog.Info("client-mode seed graph bootstrap complete", "seeds", len(seeds))
}
