package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/nostrx"
)

type followAction struct {
	viewer, author  string
	cancel          context.CancelFunc
	base            *nostrx.Event
	checked         time.Time
	remove, sending bool
}

type followChecked struct {
	action *followAction
	base   *nostrx.Event
	err    error
}

type followSent struct {
	action *followAction
	result nostrx.PublishResult
	err    error
}

func (f *followAction) verb() string {
	if f.remove {
		return "Unfollow"
	}
	return "Follow"
}

func (m *model) cancelFollow() {
	if f := m.follow; f != nil && !f.sending {
		f.cancel()
		m.follow = nil
	}
}

// A discussion follows the cursor. A profile always targets its owner,
// even if the cursor is on a repost or another author's note.
func (m *model) followTarget() item {
	switch m.current.screen {
	case conversation:
		return m.selected()
	case profile:
		if len(m.current.items) > 0 {
			header := m.current.items[0]
			if header.profile != nil && header.author == m.current.key {
				return header
			}
		}
	}
	return item{}
}

func (m *model) startFollow(it item) tea.Cmd {
	if m.follow != nil || it.author == m.viewer.Pubkey || !nostrx.IsValidPubKeyHex(it.author) {
		return nil
	}
	if m.signer == nil {
		return m.showAccount()
	}
	if m.readFollows == nil || m.publishFollows == nil || m.signer.pubkey() != m.viewer.Pubkey {
		m.message = "Follow updates unavailable for this account."
		return nil
	}
	viewer, read := m.viewer, m.readFollows
	ctx, cancel := context.WithTimeout(m.ctx, 12*time.Second)
	f := &followAction{viewer: viewer.Pubkey, author: it.author, cancel: cancel}
	m.follow = f
	return func() tea.Msg {
		defer cancel()
		base, err := read(ctx, viewer)
		return followChecked{f, base, err}
	}
}

func (m *model) followChecked(msg followChecked) {
	if m.follow != msg.action {
		return
	}
	f := m.follow
	if msg.err != nil {
		m.cancelFollow()
		m.message = "Could not verify your follow list. Nothing published. Press F to retry."
		return
	}
	f.base = msg.base
	f.remove = slices.Contains(nostrx.FollowPubkeys(f.base), f.author)
	f.checked = time.Now()
	m.resetPanelGraph()
}

func (m *model) resetPanelGraph() {
	m.graph.cancel()
	if m.graph.cache != nil {
		m.graph.cache.Purge()
	}
}

// A kind-3 event replaces the entire contact list. Preserve content, relay
// hints, petnames, non-contact tags and their order byte for byte.
func signFollowChange(key *signingKey, f *followAction) (nostrx.Event, error) {
	if key == nil || key.pubkey() != f.viewer || f.viewer == f.author || !nostrx.IsValidPubKeyHex(f.author) {
		return nostrx.Event{}, errors.New("invalid follow target or account")
	}
	next := nostr.Event{Kind: nostrx.KindFollowList, CreatedAt: nostr.Now(), Tags: nostr.Tags{}}
	found := false
	if base := f.base; base != nil {
		if base.Kind != nostrx.KindFollowList || base.PubKey != f.viewer || nostrx.ValidateSignedEvent(*base) != nil {
			return nostrx.Event{}, errors.New("invalid follow list")
		}
		next.Content = base.Content
		next.CreatedAt = max(next.CreatedAt, nostr.Timestamp(base.CreatedAt+1))
		for _, tag := range base.Tags {
			if len(tag) >= 2 && tag[0] == "p" && strings.EqualFold(strings.TrimSpace(tag[1]), f.author) {
				found = true
				continue
			}
			next.Tags = append(next.Tags, nostr.Tag(slices.Clone(tag)))
		}
	}
	if found != f.remove {
		return nostrx.Event{}, errors.New("follow list changed, please retry")
	}
	if !f.remove {
		next.Tags = append(next.Tags, nostr.Tag{"p", f.author})
	}
	if err := key.sign(&next); err != nil {
		return nostrx.Event{}, err
	}
	ev := nostrx.FromExternalEvent(next)
	return ev, nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, ev)
}

func (m *model) confirmFollow() tea.Cmd {
	f := m.follow
	if f == nil || f.sending || f.checked.IsZero() {
		return nil
	}
	if m.followTarget().author != f.author || m.viewer.Pubkey != f.viewer || time.Since(f.checked) > 30*time.Second {
		m.cancelFollow()
		m.message = "Confirmation expired. Press F to check again."
		return nil
	}
	ev, err := signFollowChange(m.signer, f)
	if err != nil {
		m.cancelFollow()
		m.message = err.Error()
		return nil
	}
	base := ""
	if f.base != nil {
		base = f.base.ID
	}
	f.sending = true
	// Isolate this already-confirmed publish's optional NIP-42 signer from
	// later account locking while the user continues browsing.
	viewer, post, key, ctx := m.viewer, m.publishFollows, *m.signer, m.ctx
	return func() tea.Msg {
		defer clear(key.secret[:])
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		result, err := post(ctx, viewer, base, ev, key.sign)
		return followSent{f, result, err}
	}
}

func (m *model) followSent(msg followSent) tea.Cmd {
	f := msg.action
	if f != m.follow {
		return nil
	}
	m.follow = nil
	m.resetPanelGraph()
	accepted := msg.result.AcceptedCount()
	if accepted == 0 {
		m.message = "Follow update not confirmed. Press F to check again."
		if msg.err != nil {
			m.message = "Follow update failed · " + singleLine(msg.err.Error())
		}
		return nil
	}
	m.receipt = fmt.Sprintf("%sed %s · %d/%d relays accepted", f.verb(), compactNPub(f.author, 18), accepted, len(msg.result.Results))
	if msg.err != nil {
		m.receipt += " · local cache update failed"
	}
	affected := func(r route) bool {
		return r.screen == feed || r.screen == followedBy || r.screen == profile && (r.key == f.author || r.key == f.viewer)
	}
	for i := range m.back {
		if affected(m.back[i].route) {
			m.back[i].stale = true
		}
	}
	if affected(m.current.route) && !m.account && m.draft == nil {
		return m.reload()
	}
	return nil
}

func (m *model) followStatus() string {
	f := m.follow
	if f.sending {
		return "Publishing follow list…"
	}
	if f.checked.IsZero() {
		return "Checking your follow list…   Esc cancel"
	}
	target := compactNPub(f.author, 18)
	if f.base == nil {
		return "No list found. Create a new public list with " + target + "? Enter yes · Esc cancel"
	}
	name := ansi.Truncate(singleLine(m.followTarget().title), 22, "…")
	return f.verb() + " " + name + " (" + target + ")? Enter confirm · Esc cancel"
}

type followControls struct {
	label, action, prompt string
}

func (m *model) followControls(author string, data cachedConnections, p palette) followControls {
	f := m.follow
	known, following := data.ViewerKnown, data.YouFollow
	if f != nil && f.author == author && !f.checked.IsZero() {
		known, following = true, f.remove
	}
	// Keep the profile and click targets fixed while the relationship loads.
	var label string
	switch {
	case author == m.viewer.Pubkey:
		label = "Your account"
	case following && data.FollowsYou:
		label = "Mutual follow"
	case following:
		label = "Followed by you"
	case data.FollowsYou:
		label = "Follows you"
	}
	controls := followControls{label: label}
	if m.draft != nil || author == m.viewer.Pubkey {
		return controls
	}
	action := "Check follows"
	switch {
	case f != nil && f.sending:
		controls.action = p.muted.Render("Updating follows…")
		return controls
	case f != nil && f.author == author:
		controls.action = p.author.Render("Esc") + " Cancel"
		controls.prompt = p.muted.Render("Checking…")
		if !f.checked.IsZero() {
			label := "Confirm " + strings.ToLower(f.verb())
			if f.base == nil {
				label = "Create new list"
			}
			controls.prompt = p.accent.Render("Enter " + label)
		}
		return controls
	case m.signer == nil:
		action = "Sign in to manage"
	case following:
		action = "Unfollow"
	case known:
		action = "Follow"
	}
	controls.action = p.author.Render("F") + " " + p.accent.Render("[ "+action+" ]")
	return controls
}

func (m *model) renderRelationship(rows []string, author string, data cachedConnections, p palette) {
	c := m.followControls(author, data, p)
	if c.label != "" {
		rows[0] = padRight(rows[0], rightRail-rightInset-ansi.StringWidth(c.label)) + p.highlight.Render(c.label)
	}
	if c.prompt != "" {
		rows[len(rows)-2] = c.prompt
	}
	rows[len(rows)-1] = c.action
}
