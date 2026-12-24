package nostrx

import (
	"encoding/hex"
	"fmt"
	"testing"

	fnostr "fiatjaf.com/nostr"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// The tests in this file exercise signature verification itself: every forged
// event keeps an id that matches its payload, so the id check passes and only
// the signature check can reject it. They run against whichever backend the
// build selects (pure Go by default, the C libsecp256k1 under the libsecp256k1
// build tag) and compare its answers with btcec's, so the two cannot disagree
// unnoticed.

func signedNote(t *testing.T, secret fnostr.SecretKey, content string) fnostr.Event {
	t.Helper()
	ev := fnostr.Event{
		CreatedAt: fnostr.Now(),
		Kind:      fnostr.Kind(KindTextNote),
		Tags:      fnostr.Tags{},
		Content:   content,
	}
	if err := ev.Sign(secret); err != nil {
		t.Fatalf("Sign() error = %v", err)
	}
	return ev
}

// btcecVerifies is the pure-Go reference answer for an event's signature.
func btcecVerifies(ev fnostr.Event) bool {
	pubkey, err := schnorr.ParsePubKey(ev.PubKey[:])
	if err != nil {
		return false
	}
	sig, err := schnorr.ParseSignature(ev.Sig[:])
	if err != nil {
		return false
	}
	id := ev.GetID()
	return sig.Verify(id[:], pubkey)
}

func TestSignatureBackendAcceptsValidSignatures(t *testing.T) {
	for i := range 16 {
		ev := signedNote(t, fnostr.Generate(), fmt.Sprintf("note %d", i))
		if !ev.CheckID() || !ev.VerifySignature() {
			t.Fatalf("event %d signed by this build did not verify", i)
		}
		if !btcecVerifies(ev) {
			t.Fatalf("event %d signed by this build is rejected by btcec", i)
		}
		if err := ValidateSignedEvent(FromExternalEvent(ev)); err != nil {
			t.Fatalf("ValidateSignedEvent() error = %v", err)
		}
	}
}

func TestSignatureBackendAcceptsBtcecSignatures(t *testing.T) {
	for i := range 16 {
		secret := fnostr.Generate()
		ev := fnostr.Event{
			PubKey:    secret.Public(),
			CreatedAt: fnostr.Now(),
			Kind:      fnostr.Kind(KindTextNote),
			Tags:      fnostr.Tags{},
			Content:   fmt.Sprintf("signed by btcec %d", i),
		}
		ev.SetID()
		key, _ := btcec.PrivKeyFromBytes(secret[:])
		sig, err := schnorr.Sign(key, ev.ID[:])
		if err != nil {
			t.Fatal(err)
		}
		copy(ev.Sig[:], sig.Serialize())
		if !ev.VerifySignature() {
			t.Fatalf("event %d signed by btcec did not verify", i)
		}
	}
}

func TestSignatureBackendRejectsForgedSignatures(t *testing.T) {
	author := fnostr.Generate()
	original := signedNote(t, author, "original")
	sibling := signedNote(t, author, "another note by the same author")
	// An x coordinate with no point on the curve (BIP-340 test vector 5).
	offCurve, err := hex.DecodeString("eefdea4cdb677750a420fee807eacf21eb9898ae79b9768766e4faa04a2d4a34")
	if err != nil {
		t.Fatal(err)
	}

	const badSignature = "event signature verification failed"
	forgeries := []struct {
		name    string
		forge   func(ev *fnostr.Event)
		wantErr string
	}{
		{"bit flipped in r", func(ev *fnostr.Event) { ev.Sig[3] ^= 0x01 }, badSignature},
		{"bit flipped in s", func(ev *fnostr.Event) { ev.Sig[40] ^= 0x01 }, badSignature},
		{"signature of another note", func(ev *fnostr.Event) { ev.Sig = sibling.Sig }, badSignature},
		{"all-zero signature", func(ev *fnostr.Event) { ev.Sig = [64]byte{} }, badSignature},
		{"s above the group order", func(ev *fnostr.Event) { copy(ev.Sig[32:], fullBytes(32)) }, badSignature},
		{"r above the field prime", func(ev *fnostr.Event) { copy(ev.Sig[:32], fullBytes(32)) }, badSignature},
		{"claimed by another author", func(ev *fnostr.Event) { ev.PubKey = fnostr.Generate().Public(); ev.SetID() }, badSignature},
		{"content changed and id redone", func(ev *fnostr.Event) { ev.Content = "rewritten"; ev.SetID() }, badSignature},
		// Converting the event for publishing rejects this key before any signature check.
		{"author key not on the curve", func(ev *fnostr.Event) { copy(ev.PubKey[:], offCurve); ev.SetID() }, "invalid event pubkey"},
	}
	for _, forgery := range forgeries {
		t.Run(forgery.name, func(t *testing.T) {
			ev := original
			forgery.forge(&ev)
			if !ev.CheckID() {
				t.Fatal("forged event must keep a matching id so the signature check decides")
			}
			if ev.VerifySignature() {
				t.Fatal("VerifySignature() accepted a forged signature")
			}
			if btcecVerifies(ev) {
				t.Fatal("btcec accepted a forged signature")
			}
			err := ValidateSignedEvent(FromExternalEvent(ev))
			if err == nil || err.Error() != forgery.wantErr {
				t.Fatalf("ValidateSignedEvent() error = %v, want %q", err, forgery.wantErr)
			}
			if _, ok := validatedRelayEvent("wss://relay.example", ev); ok {
				t.Fatal("relay ingest accepted a forged signature")
			}
		})
	}
}

func fullBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = 0xff
	}
	return out
}
