package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"

	"ptxt-nstr/internal/nostrx"
)

type likeState uint8

const (
	liking likeState = iota + 1
	liked
)

type likeSent struct {
	viewer, target string
	result         nostrx.PublishResult
	err            error
}

func canLike(e nostrx.Event) bool {
	return e.Kind == nostrx.KindTextNote || e.Kind == nostrx.KindComment
}

// A saved location may predate a successful publish. Overlay the confirmation
// until its next read includes our vote. A prior downvote already counts once.
func (m *model) reaction(it item) (likeState, int) {
	target := it.replyTarget()
	if target.myReaction == "+" {
		return liked, target.reactions
	}
	state, total := m.likes[target.event.ID], target.reactions
	if state == liked && target.myReaction == "" {
		total++
	}
	return state, total
}

func (m *model) like() tea.Cmd {
	if m.signer == nil {
		m.message = "Read only · press s to unlock with your nsec."
		return nil
	}
	target := m.selected().replyTarget()
	note := target.event
	if _, err := hex.DecodeString(note.ID); err != nil || len(note.ID) != 64 || !nostrx.IsValidPubKeyHex(note.PubKey) || !canLike(note) {
		m.message = "Select a note or reply first."
		return nil
	}
	if m.publish == nil || m.signer.pubkey() != m.viewer.Pubkey {
		m.message = "Likes unavailable for this account."
		return nil
	}
	switch state, _ := m.reaction(target); state {
	case liked:
		m.message = "Already liked."
		return nil
	case liking:
		m.message = "Sending like…"
		return nil
	}
	event := nostr.Event{
		Kind: nostrx.KindReaction, CreatedAt: nostr.Now(), Content: "+",
		Tags: nostr.Tags{
			{"e", note.ID, "", note.PubKey},
			{"p", note.PubKey},
			{"k", strconv.Itoa(note.Kind)},
		},
	}
	if err := m.signer.sign(&event); err != nil {
		m.message = "Could not sign like."
		return nil
	}
	if m.likes == nil {
		m.likes = make(map[string]likeState)
	}
	m.likes[note.ID] = liking
	m.message = "Sending like…"
	if m.current.tree {
		m.reflow()
	}
	// Keep the optional relay authentication signer independent of a
	// subsequent account lock. Navigation doesn't cancel a public write.
	ctx, viewer, publish, key := m.ctx, m.viewer, m.publish, *m.signer
	signed := nostrx.FromExternalEvent(event)
	return func() tea.Msg {
		defer clear(key.secret[:])
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		result, err := publish(ctx, viewer, signed, key.sign)
		return likeSent{viewer.Pubkey, note.ID, result, err}
	}
}

func (m *model) finishLike(msg likeSent) {
	if msg.viewer != m.viewer.Pubkey || m.likes[msg.target] != liking {
		return
	}
	var status string
	if n := msg.result.AcceptedCount(); n > 0 {
		m.likes[msg.target] = liked
		status = fmt.Sprintf("Liked · %d/%d relays accepted", n, len(msg.result.Results))
		if msg.err != nil {
			status += " · local cache update failed"
		}
	} else {
		delete(m.likes, msg.target)
		status = "Like failed · press x to retry"
		if msg.err != nil {
			status = "Like failed · " + singleLine(msg.err.Error())
		}
	}
	if m.current.tree {
		m.reflow()
	}
	if !m.account && !m.searching && m.draft == nil && m.selected().replyTarget().event.ID == msg.target {
		m.message = status
	}
}
