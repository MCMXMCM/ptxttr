package nostrx

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	fnostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestPoolCloseDuringDial(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		if ws, err := websocket.Accept(w, r, nil); err == nil {
			defer ws.CloseNow()
			_, _, _ = ws.Read(r.Context())
		}
	}))
	defer relay.Close()
	pool := newRelayConnPool()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := pool.getOrDial(ctx, wsURL(relay.URL))
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		close(release)
		t.Fatal("relay never received a handshake")
	}
	pool.close()
	close(release)
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("closed pool returned a live connection")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked a relay dial")
	}
}

func TestCancelOneMultiplexedReadKeepsOtherSubscription(t *testing.T) {
	ev := signedTestEvent(t, KindTextNote, "still listening", nil)
	first, both := make(chan struct{}), make(chan struct{})
	var dials atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		if dials.Add(1) != 1 {
			return
		}
		var ids []string
		for {
			var frame []json.RawMessage
			if wsjson.Read(r.Context(), ws, &frame) != nil || len(frame) < 2 {
				return
			}
			var id string
			if json.Unmarshal(frame[1], &id) != nil {
				return
			}
			switch string(frame[0]) {
			case `"REQ"`:
				ids = append(ids, id)
				if len(ids) == 1 {
					close(first)
				} else if len(ids) == 2 {
					close(both)
				}
			case `"CLOSE"`:
				if len(ids) != 2 || id != ids[0] {
					return
				}
				_ = wsjson.Write(r.Context(), ws, []any{"EVENT", ids[1], ev})
				_ = wsjson.Write(r.Context(), ws, []any{"EOSE", ids[1]})
			}
		}
	}))
	defer relay.Close()
	c := NewClient(nil, 3*time.Second)
	defer c.Close()
	url := wsURL(relay.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	abandoned, stop := context.WithCancel(ctx)
	defer stop()
	query := Query{Kinds: []int{KindTextNote}, Limit: 5}
	done := make(chan error, 1)
	go func() {
		_, err := c.FetchFrom(abandoned, []string{url}, query)
		done <- err
	}()
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal("first subscription not received")
	}
	go func() {
		select {
		case <-both:
			stop()
		case <-ctx.Done():
		}
	}()
	got, err := c.FetchFrom(ctx, []string{url}, query)
	if err != nil || len(got) != 1 || got[0].ID != ev.ID || dials.Load() != 1 {
		t.Fatalf("surviving subscription: events=%v err=%v dials=%d", got, err, dials.Load())
	}
	if err := <-done; err != context.Canceled {
		t.Fatalf("abandoned subscription: %v", err)
	}
}

func TestFetchFromInvalidFirstCopyDoesNotHideValidEvent(t *testing.T) {
	valid, err := toExternalEvent(signedTestEvent(t, KindTextNote, "authentic", nil))
	if err != nil {
		t.Fatal(err)
	}
	wrongBody, wrongSig := valid, valid
	wrongBody.Content = "mismatched payload"
	wrongSig.Sig[0] ^= 1
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		var req []json.RawMessage
		if wsjson.Read(r.Context(), ws, &req) != nil || len(req) < 2 {
			return
		}
		for _, ev := range []fnostr.Event{wrongBody, wrongSig, valid, valid} {
			if wsjson.Write(r.Context(), ws, []any{"EVENT", req[1], ev}) != nil {
				return
			}
		}
		_ = wsjson.Write(r.Context(), ws, []any{"EOSE", req[1]})
		_, _, _ = ws.Read(r.Context())
	}))
	defer relay.Close()
	c := NewClient(nil, 3*time.Second)
	defer c.Close()
	got, err := c.FetchFrom(t.Context(), []string{wsURL(relay.URL)}, Query{Kinds: []int{KindTextNote}, Limit: 5})
	if err != nil || len(got) != 1 || got[0].Content != valid.Content || got[0].Sig != hex.EncodeToString(valid.Sig[:]) {
		t.Fatalf("expected only the valid copy, got %v, %v", got, err)
	}
}

func TestClientReusesPersistentRelayConnection(t *testing.T) {
	var dials atomic.Int32
	ev := signedTestEvent(t, KindTextNote, "pooled event", nil)
	extEv, err := toExternalEvent(ev)
	if err != nil {
		t.Fatal(err)
	}

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
		for {
			_, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var env []json.RawMessage
			if json.Unmarshal(msg, &env) != nil || len(env) < 2 {
				continue
			}
			var typ, subID string
			if json.Unmarshal(env[0], &typ) != nil || json.Unmarshal(env[1], &subID) != nil {
				continue
			}
			if typ == "REQ" {
				out, _ := json.Marshal([]any{"EVENT", subID, extEv})
				_ = conn.Write(r.Context(), websocket.MessageText, out)
				eose, _ := json.Marshal([]any{"EOSE", subID})
				_ = conn.Write(r.Context(), websocket.MessageText, eose)
			}
		}
	}))
	defer relay.Close()

	c := NewClient(nil, 3*time.Second)
	defer c.Close()

	url := wsURL(relay.URL)
	for i := range 5 {
		got, err := c.FetchFrom(context.Background(), []string{url}, Query{
			Authors: []string{ev.PubKey},
			Kinds:   []int{KindTextNote},
			Limit:   5,
		})
		if err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if len(got) != 1 || got[0].ID != ev.ID {
			t.Fatalf("fetch %d: unexpected events %#v", i, got)
		}
	}
	if gotDials := dials.Load(); gotDials != 1 {
		t.Fatalf("expected 1 persistent dial across 5 queries, got %d", gotDials)
	}
}

func TestClientRetriesWhenPooledConnectionClosesBetweenQueries(t *testing.T) {
	var dials atomic.Int32
	ev := signedTestEvent(t, KindTextNote, "oneshot event", nil)
	extEv, err := toExternalEvent(ev)
	if err != nil {
		t.Fatal(err)
	}

	// One-shot relay: serves one REQ and immediately closes the WebSocket.
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "oneshot") }()
		_, msg, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var env []json.RawMessage
		if json.Unmarshal(msg, &env) != nil || len(env) < 2 {
			return
		}
		var subID string
		if json.Unmarshal(env[1], &subID) != nil {
			return
		}
		out, _ := json.Marshal([]any{"EVENT", subID, extEv})
		_ = conn.Write(r.Context(), websocket.MessageText, out)
		eose, _ := json.Marshal([]any{"EOSE", subID})
		_ = conn.Write(r.Context(), websocket.MessageText, eose)
	}))
	defer relay.Close()

	c := NewClient(nil, 3*time.Second)
	defer c.Close()

	url := wsURL(relay.URL)
	for i := range 3 {
		got, err := c.FetchFrom(context.Background(), []string{url}, Query{
			Authors: []string{ev.PubKey},
			Kinds:   []int{KindTextNote},
			Limit:   5,
		})
		if err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if len(got) != 1 || got[0].ID != ev.ID {
			t.Fatalf("fetch %d: unexpected events %#v", i, got)
		}
	}
	if gotDials := dials.Load(); gotDials != 3 {
		t.Fatalf("expected 3 redials against one-shot relay, got %d", gotDials)
	}
}

func TestValidatedRelayEventWithKnownStillRejectsTamperedContent(t *testing.T) {
	ev := signedTestEvent(t, KindTextNote, "authentic", nil)
	ext, err := toExternalEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]string{ev.ID: ev.Sig}

	if got, ok := validatedRelayEventWithKnown("wss://relay.example", ext, known); !ok || got.ID != ev.ID {
		t.Fatalf("expected known valid event to pass: ok=%v got=%#v", ok, got)
	}

	// Tamper with content while keeping the same ID and Sig: CheckID MUST reject.
	tampered := ext
	tampered.Content = "forged"
	if _, ok := validatedRelayEventWithKnown("wss://relay.example", tampered, known); ok {
		t.Fatal("tampered event with known ID should be rejected by CheckID")
	}

	// Known entry with mismatched/bogus signature must still run VerifySignature and fail.
	badSig := ext
	badSig.Sig[0] ^= 0xff
	knownBad := map[string]string{ev.ID: hex.EncodeToString(ext.Sig[:])}
	if _, ok := validatedRelayEventWithKnown("wss://relay.example", badSig, knownBad); ok {
		t.Fatal("event with corrupted signature should fail VerifySignature")
	}
	var zero fnostr.Event
	if _, ok := validatedRelayEventWithKnown("wss://relay.example", zero, known); ok {
		t.Fatal("zero event must be rejected")
	}
}
