package httpx

import (
	"testing"

	"ptxt-nstr/internal/nostrx"
)

func TestPublishLike(t *testing.T) {
	srv, st := mutationTestServer(t)
	relay := mutationRelayServer(t, true, "saved")
	defer relay.Close()
	ctx := t.Context()
	note := signedMutationEvent(t, nostrx.KindTextNote, "hello", nil)
	if err := st.SaveEvent(ctx, note); err != nil {
		t.Fatal(err)
	}
	tags := [][]string{{"e", note.ID, "", note.PubKey}, {"p", note.PubKey}, {"k", "1"}}
	like := signedMutationEvent(t, nostrx.KindReaction, "+", tags)
	v := Viewer{Pubkey: like.PubKey, Relays: []string{wsURL(relay.URL)}}
	if _, err := srv.PublishLike(ctx, Viewer{Pubkey: note.PubKey}, like, nil); err == nil {
		t.Fatal("accepted a different signer")
	}
	wrong := signedMutationEvent(t, nostrx.KindReaction, "+", [][]string{{"e", note.ID}, {"p", like.PubKey}})
	if _, err := srv.PublishLike(ctx, Viewer{Pubkey: wrong.PubKey}, wrong, nil); err == nil {
		t.Fatal("accepted incorrect author tag")
	}
	result, err := srv.PublishLike(ctx, v, like, nil)
	if err != nil || result.AcceptedCount() != 1 {
		t.Fatalf("publish: %+v, %v", result, err)
	}
	stats, votes, err := st.ReactionStatsByNoteIDs(ctx, []string{note.ID}, like.PubKey)
	if err != nil || stats[note.ID].Up != 1 || votes[note.ID] != "+" {
		t.Fatalf("saved like: %v %v %v", stats, votes, err)
	}
}
