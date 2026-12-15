package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

func TestLikeSelectedReply(t *testing.T) {
	m := signedModel(t)
	thread := sampleDiscussion(t, 2, 0, 1)
	thread.ReactionTotals = map[string]int{thread.SelectedID: 3}
	m.current.route = route{screen: conversation, key: thread.SelectedID}
	m.accept(loaded{id: m.request, doc: threadDocument(thread)})
	want := m.selected().event
	if want.ID != thread.SelectedID || !strings.Contains(ansi.Strip(m.View().Content), "[x Like]") {
		t.Fatal("reply has no Like action")
	}
	m.publish = func(_ context.Context, v httpx.Viewer, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
		if ev.Kind != nostrx.KindReaction || ev.Content != "+" || ev.PubKey != v.Pubkey ||
			nostrx.ReactionLastETagID(ev) != want.ID || ev.FirstTagValue("p") != want.PubKey ||
			ev.FirstTagValue("k") != "1" || nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, ev) != nil {
			t.Fatal("invalid signed NIP-25 like")
		}
		var challenge nostr.Event
		if err := auth(&challenge); err != nil || challenge.PubKey.Hex() != v.Pubkey {
			t.Fatal("missing relay signer")
		}
		return nostrx.PublishResult{Results: []nostrx.PublishRelayResult{{Accepted: true}, {}}}, nil
	}
	send := pressKey(m, 'x', 0)
	if send == nil || pressKey(m, 'x', 0) != nil {
		t.Fatal("must send exactly once")
	}
	m.Update(send())
	if pressKey(m, 'x', 0) != nil || !strings.Contains(ansi.Strip(m.View().Content), "♥ 4") {
		t.Fatal("like was lost or counted twice")
	}
	m.key("tab")
	if !strings.Contains(ansi.Strip(m.View().Content), "[Liked]") {
		t.Fatal("tree did not retain the reaction")
	}
	thread.ReactionViewers = map[string]string{want.ID: "+"}
	thread.ReactionTotals[want.ID] = 4
	m.accept(loaded{id: m.request, doc: threadDocument(thread)})
	m.likes = nil // simulate a later session reading the saved reaction
	if state, total := m.reaction(m.selected()); state != liked || total != 4 || m.key("x") != nil {
		t.Fatal("did not respect the saved viewer vote")
	}
}

func TestLikeRepostAndRetry(t *testing.T) {
	m := signedModel(t)
	source := nostrx.Event{ID: testKey, PubKey: strings.Repeat("b", 64), Kind: nostrx.KindTextNote}
	repost := nostrx.Event{ID: strings.Repeat("c", 64), PubKey: m.viewer.Pubkey, Kind: nostrx.KindRepost, Tags: [][]string{{"e", source.ID}}}
	tl := timeline{refs: map[string]nostrx.Event{source.ID: source}}
	m.accept(loaded{id: m.request, doc: document{items: tl.list([]nostrx.Event{repost, source})}})
	attempts := 0
	m.publish = func(_ context.Context, _ httpx.Viewer, ev nostrx.Event, _ nostrx.AuthSigner) (nostrx.PublishResult, error) {
		if nostrx.ReactionLastETagID(ev) != source.ID || ev.FirstTagValue("p") != source.PubKey {
			t.Fatal("reacted to repost wrapper")
		}
		attempts++
		if attempts == 1 {
			return nostrx.PublishResult{}, errors.New("offline")
		}
		return nostrx.PublishResult{Results: []nostrx.PublishRelayResult{{Accepted: true}}}, nil
	}
	m.Update(m.key("x")())
	if !strings.Contains(m.message, "offline") || len(m.likes) != 0 {
		t.Fatal("unconfirmed like counted")
	}
	retry := m.key("x")
	m.key("j")
	m.Update(retry())
	if m.key("x") != nil || attempts != 2 {
		t.Fatal("original and repost must share one vote")
	}
	m.lock()
	m.likes = nil
	if m.key("x") != nil || !strings.Contains(m.message, "Read only") {
		t.Fatal("locked session attempted a public write")
	}
}
