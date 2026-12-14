package nostrx

import (
	"context"
	"errors"
)

// ReadFollowList asks each write relay directly, without a read cache or
// negentropy. Only completed, empty subscriptions establish a first list.
func (c *Client) ReadFollowList(ctx context.Context, relays []string, pubkey string) (*Event, error) {
	relays = NormalizeRelayList(relays, MaxRelays)
	if len(relays) == 0 {
		return nil, errors.New("no follow list relays configured")
	}
	filter, err := nostrFilterFromQueryCore(Query{Authors: []string{pubkey}, Kinds: []int{KindFollowList}, Limit: 3})
	if err != nil {
		return nil, err
	}
	read, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	type response struct {
		events []Event
		err    error
	}
	results := make(chan response, len(relays))
	for _, url := range relays {
		go func() {
			events, err := c.fetchRelayBatch(read, url, filter, filter.Limit, true)
			results <- response{events, err}
		}()
	}
	var latest *Event
	incomplete := false
	for range relays {
		r := <-results
		if r.err != nil {
			incomplete = true
			continue
		}
		for _, ev := range r.events {
			if ev.PubKey != pubkey || ev.Kind != KindFollowList {
				incomplete = true
				continue
			}
			if latest == nil || ev.CreatedAt > latest.CreatedAt || (ev.CreatedAt == latest.CreatedAt && ev.ID < latest.ID) {
				latest = &ev
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if latest == nil && incomplete {
		return nil, errors.New("could not verify the current follow list")
	}
	return latest, nil
}
