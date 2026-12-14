package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"fiatjaf.com/nostr/nip42"
	"github.com/charmbracelet/x/ansi"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/zalando/go-keyring"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

func pressKey(m *model, code rune, mod tea.KeyMod) tea.Cmd {
	_, cmd := m.Update(tea.KeyPressMsg{Code: code, Mod: mod})
	return cmd
}

func signedModel(t *testing.T) *model {
	t.Helper()
	m := newModel(t.Context(), preferences{}, nil, nil)
	m.Init()
	sk := nostr.Generate()
	raw := nip19.EncodeNsec(sk)
	m.Update(tea.PasteMsg{Content: raw})
	if strings.Contains(m.View().Content, raw[8:22]) {
		t.Fatal("sign-in exposed private key")
	}
	pressKey(m, tea.KeyEnter, 0)
	if m.signer == nil || m.viewer.Pubkey != sk.Public().Hex() || m.input.Value() != "" {
		t.Fatal("masked login failed")
	}
	m.stop()
	t.Cleanup(m.stop)
	return m
}

func TestSigningSession(t *testing.T) {
	keyring.MockInit()
	m := signedModel(t)
	if _, err := keyring.Get(keyService, keySlot); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("saved key without consent")
	}
	if _, err := parseKey(nip19.EncodeNsec(nostr.SecretKey{})); err == nil {
		t.Fatal("accepted zero key")
	}
	if _, err := settings(t.TempDir(), nip19.EncodeNsec(nostr.Generate())); err == nil {
		t.Fatal("accepted private key in public flag")
	}
	pressKey(m, 's', 0)
	if pressKey(m, 'k', tea.ModCtrl) != nil || m.confirmKey != "save" {
		t.Fatal("missing keyring confirmation")
	}
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	pressKey(m, 'l', 0)
	pressKey(m, 'c', 0)
	if m.signer != nil || m.draft != nil {
		t.Fatal("lock failed")
	}
	pressKey(m, 's', 0)
	m.Update(tea.PasteMsg{Content: nip19.EncodeNsec(nostr.Generate())})
	pressKey(m, tea.KeyEnter, 0)
	if m.signer != nil || !m.account || m.input.Value() != "" {
		t.Fatal("unlocked with mismatched key")
	}
	m.Update(pressKey(m, 'k', tea.ModCtrl)())
	if m.signer == nil || m.account || m.signer.pubkey() != m.viewer.Pubkey {
		t.Fatal("failed to unlock saved key")
	}
	pressKey(m, 's', 0)
	pressKey(m, 'x', tea.ModCtrl)
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if _, err := keyring.Get(keyService, keySlot); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("forget key failed")
	}
}

func TestSigningChangesRefreshActionsAndProtectOtherAccounts(t *testing.T) {
	keyring.MockInit()
	m := signedModel(t)
	m.width, m.height = 96, 30
	m.current.items = []item{{note: true, role: card, event: nostrx.Event{Kind: nostrx.KindTextNote}}}
	m.reflow()
	hasReply := func() bool { return strings.Contains(m.View().Content, "[y reply]") }
	if !hasReply() {
		t.Fatal("missing reply action")
	}
	pressKey(m, 's', 0)
	pressKey(m, 'x', tea.ModCtrl)
	if m.confirmKey != "" {
		t.Fatal("session-only account offered to remove a saved key")
	}
	pressKey(m, 'k', tea.ModCtrl)
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	pressKey(m, 'l', 0)
	if hasReply() {
		t.Fatal("locked note still offers reply")
	}
	m.Update(pressKey(m, 'k', tea.ModCtrl)())
	if !hasReply() {
		t.Fatal("missing reply action after unlocking")
	}
	pressKey(m, 's', 0)
	pressKey(m, 'x', tea.ModCtrl)
	// A second terminal saved a different account before confirmation.
	other := nip19.EncodeNsec(nostr.Generate())
	if err := keyring.Set(keyService, keySlot, other); err != nil {
		t.Fatal(err)
	}
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if saved, err := keyring.Get(keyService, keySlot); err != nil || saved != other || m.keySaved {
		t.Fatal("saved account changed during confirmation")
	}
}

func TestSignReplies(t *testing.T) {
	a, b := &signingKey{nostr.Generate()}, &signingKey{nostr.Generate()}
	root, err := signNote(a, "First", nostrx.Event{}, nil)
	if err != nil || len(root.Tags) != 0 {
		t.Fatal("invalid root", err)
	}
	reply, err := signNote(b, "second", root, nil)
	if err != nil || thread.RootID(reply) != root.ID || reply.FirstTagValue("p") != a.pubkey() || len(reply.Tags) != 2 {
		t.Fatal("invalid direct reply", err)
	}
	nested, err := signNote(a, "third", reply, nil)
	if err != nil || thread.RootID(nested) != root.ID || thread.ParentID(root.ID, nested) != reply.ID || nested.FirstTagValue("p") != b.pubkey() || len(nested.Tags) != 4 {
		t.Fatal("invalid nested reply", err)
	}
	if err := nostrx.ValidateSignedEvent(nested); err != nil {
		t.Fatal(err)
	}
}

func TestReplyPreviewWhileEditing(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 22})
	content := "Opening paragraph\n\n" + strings.Repeat("The middle paragraph is long. ", 100) + "\n\nFinal paragraph"
	parent := nostrx.Event{ID: strings.Repeat("b", 64), PubKey: testKey, Kind: 1, Content: content}
	m.accept(loaded{id: m.request, doc: document{items: []item{timeline{}.note(parent)}}})
	pressKey(m, 'y', 0)
	frame := func() string { return ansi.Strip(m.View().Content) }
	if !strings.Contains(frame(), "Ctrl+o expand") || !strings.Contains(frame(), "Opening paragraph") || strings.Contains(frame(), "Final paragraph") {
		t.Fatal("reply must start with one line of context")
	}
	m.Update(tea.PasteMsg{Content: "My draft."})
	pressKey(m, tea.KeyLeft, 0)
	c := m.draft
	normalHeight := c.editor.Height()
	pressKey(m, 'o', tea.ModCtrl)
	if !c.preview.scrollable() || !strings.Contains(frame(), "Ctrl+o collapse") || c.editor.Height() >= normalHeight {
		t.Fatal("did not expand the parent above the draft")
	}
	m.Update(tea.MouseWheelMsg{X: m.bodyLeft() + 1, Y: 2, Button: tea.MouseWheelDown})
	if c.preview.start == 0 {
		t.Fatal("mouse wheel did not scroll the original")
	}
	pressKey(m, tea.KeyPgUp, 0)
	if c.preview.start != 0 {
		t.Fatal("did not return to the first paragraph")
	}
	for range 8 {
		pressKey(m, tea.KeyPgDown, 0)
	}
	if !strings.Contains(frame(), "Final paragraph") || !strings.Contains(frame(), "My draft") {
		t.Fatal("last paragraph or draft not visible")
	}
	m.Update(tea.PasteMsg{Content: " here"})
	pressKey(m, 'o', tea.ModCtrl)
	if c.editor.Value() != "My draft here." || c.editor.Height() != normalHeight || strings.Contains(frame(), "Final paragraph") {
		t.Fatal("toggle moved the cursor, changed the draft or failed to collapse")
	}
	pressKey(m, 'o', tea.ModCtrl)
	if !strings.Contains(frame(), "Final paragraph") {
		t.Fatal("lost reading position after reopening")
	}
	c.files = make([]attachment, 4)
	for _, w := range []int{28, 40, 80, 144} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 10})
		if !strings.Contains(frame(), "Final paragraph") || !strings.Contains(frame(), "My draft") || !strings.Contains(frame(), "send") && !strings.Contains(frame(), "publish") {
			t.Fatalf("context, editor or actions clipped at %d: %s", w, frame())
		}
	}
	if c.parent.event.ID != parent.ID || len(c.files) != 4 {
		t.Fatal("resize changed the reply target or attachments")
	}
}

func TestReplyPreviewBeyondFeedLimits(t *testing.T) {
	m := signedModel(t)
	defer m.lock()
	parent := nostrx.Event{ID: strings.Repeat("b", 64), PubKey: testKey, Kind: 1,
		Content: strings.Repeat("Long text with wide characters 世界 and line breaks.\n", 650) + "Last line"}
	m.accept(loaded{id: m.request, doc: document{items: []item{timeline{}.note(parent)}}})
	pressKey(m, 'y', 0)
	pressKey(m, 'o', tea.ModCtrl)
	for range 100 {
		pressKey(m, tea.KeyPgDown, 0)
	}
	if !strings.Contains(m.View().Content, "Last line") {
		t.Fatal("original was truncated by the feed's wrapping limits")
	}
	pressKey(m, tea.KeyEscape, 0)
	pressKey(m, 'c', 0)
	pressKey(m, 'o', tea.ModCtrl)
	if m.draft.preview.expanded || strings.Contains(m.View().Content, "Ctrl+o") {
		t.Fatal("new note unexpectedly has a reply preview")
	}
}

func TestComposerFailureAndRetry(t *testing.T) {
	m := signedModel(t)
	key := &signingKey{nostr.Generate()}
	root, _ := signNote(key, "target", nostrx.Event{}, nil)
	m.accept(loaded{id: m.request, doc: document{items: []item{timeline{}.note(root)}}})
	pressKey(m, 'y', 0)
	if m.draft == nil || !strings.Contains(m.View().Content, "target") {
		t.Fatal("reply target hidden")
	}
	m.Update(tea.PasteMsg{Content: "first\nsecond"})
	pressKey(m, tea.KeyEscape, 0)
	pressKey(m, tea.KeyEscape, 0)
	if m.draft == nil || m.draft.discard {
		t.Fatal("discard cancelled")
	}
	count := 0
	var first string
	m.publish = func(_ context.Context, v httpx.Viewer, ev nostrx.Event, _ nostrx.AuthSigner) (nostrx.PublishResult, error) {
		count++
		if v.Pubkey != ev.PubKey || thread.RootID(ev) != root.ID || ev.Content != "first\nsecond" {
			t.Fatal("wrong draft or reply")
		}
		if count == 1 {
			first = ev.ID
			return nostrx.PublishResult{}, errors.New("relay offline")
		}
		if ev.ID != first {
			t.Fatal("retry created duplicate event")
		}
		return nostrx.PublishResult{Results: []nostrx.PublishRelayResult{{Accepted: true}, {Accepted: false}}}, nil
	}
	cmd := pressKey(m, 's', tea.ModCtrl)
	if cmd == nil || pressKey(m, 's', tea.ModCtrl) != nil {
		t.Fatal("publish missing or doubled")
	}
	m.Update(cmd())
	if m.draft == nil || !strings.Contains(m.View().Content, "relay offline") {
		t.Fatal("failure lost draft")
	}
	m.Update(pressKey(m, 's', tea.ModCtrl)())
	if m.draft != nil || m.current.key != first || !strings.Contains(m.View().Content, "1/2 relays") {
		t.Fatal("acceptance missing")
	}
	pressKey(m, 'c', 0)
	m.Update(tea.PasteMsg{Content: "oops " + nip19.EncodeNsec(nostr.Generate())})
	if pressKey(m, 's', tea.ModCtrl) != nil || count != 2 {
		t.Fatal("attempted to publish private key")
	}
}

// Exercise the actual in-process publisher, NIP-42 handshake and SQLite
// persistence. Both attempts must carry the exact same signed note.
func TestPublishAuthenticatedNote(t *testing.T) {
	k := &signingKey{nostr.Generate()}
	note, err := signNote(k, "local only", nostrx.Event{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		for i, typ := range []string{"EVENT", "AUTH", "EVENT"} {
			var frame []json.RawMessage
			if wsjson.Read(ctx, ws, &frame) != nil || len(frame) != 2 || string(frame[0]) != "\""+typ+"\"" {
				t.Error("unexpected frame", i)
				return
			}
			var ev nostr.Event
			if json.Unmarshal(frame[1], &ev) != nil || !ev.CheckID() || !ev.VerifySignature() || ev.PubKey.Hex() != note.PubKey {
				t.Error("signature failed")
				return
			}
			if typ == "AUTH" {
				if _, err := nip42.ValidateAuthEvent(ev, "local", "ws://"+r.Host); err != nil {
					t.Error(err)
					return
				}
			} else if ev.ID.Hex() != note.ID {
				t.Error("changed event")
				return
			}
			if i == 0 {
				wsjson.Write(ctx, ws, []any{"AUTH", "local"})
				wsjson.Write(ctx, ws, []any{"OK", ev.ID.Hex(), false, "auth-required: local test"})
				continue
			}
			wsjson.Write(ctx, ws, []any{"OK", ev.ID.Hex(), true, ""})
		}
		ws.Read(ctx)
	}))
	defer server.Close()
	v := httpx.Viewer{Pubkey: k.pubkey(), Relays: []string{"ws" + strings.TrimPrefix(server.URL, "http")}}
	core, err := apprun.StartCore(t.Context(), config.Config{DBPath: filepath.Join(t.TempDir(), "test.sqlite"), RequestTimeout: 5 * time.Second, DiskPressurePercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	other := v
	other.Pubkey = testKey
	if _, err := core.App.PublishNote(t.Context(), other, note, k.sign); err == nil {
		t.Fatal("wrong account published")
	}
	result, err := core.App.PublishNote(t.Context(), v, note, k.sign)
	if err != nil || result.AcceptedCount() != 1 || len(result.Results) != 1 {
		t.Fatalf("publish %v %v", result, err)
	}
	stored, err := core.Store.GetEvent(t.Context(), note.ID)
	if err != nil || stored == nil || stored.Content != note.Content {
		t.Fatal("accepted event not in cache", err)
	}
}

func TestPrivatePasteOutsideLoginAndNarrowEditor(t *testing.T) {
	m := signedModel(t)
	private := nip19.EncodeNsec(nostr.Generate())
	pressKey(m, '/', 0)
	m.Update(tea.PasteMsg{Content: private})
	if m.input.Value() != "" || strings.Contains(m.View().Content, private) {
		t.Fatal("private key pasted into search")
	}
	pressKey(m, tea.KeyEscape, 0)
	pressKey(m, 'c', 0)
	m.Update(tea.PasteMsg{Content: "first line\nsecond line"})
	m.Update(tea.PasteMsg{Content: private})
	if strings.Contains(m.draft.editor.Value(), private) {
		t.Fatal("private key pasted into compose")
	}
	m.draft.files = make([]attachment, 4)
	for _, w := range []int{28, 40, 80} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 10})
		frame := m.View().Content
		if strings.Count(frame, "\n") > 9 || (!strings.Contains(frame, "^S") && !strings.Contains(frame, "Ctrl+s")) {
			t.Error("publish controls clipped")
		}
	}
}

func TestKeyringShortcutFromFeedAndFreshLogin(t *testing.T) {
	keyring.MockInit()
	m := signedModel(t)
	pub := m.viewer.Pubkey
	// Loading the first page used to erase the only indication that this
	// was a temporary session, and Ctrl+k did nothing outside Account.
	m.accept(loaded{id: m.request})
	if !strings.Contains(m.View().Content, "Ctrl+k save") {
		t.Fatal("no save affordance after login")
	}
	pressKey(m, 'k', tea.ModCtrl)
	if !m.account || m.confirmKey != "save" {
		t.Fatal("feed Ctrl+k failed to offer keyring save")
	}
	pressKey(m, tea.KeyEscape, 0)
	if _, err := keyring.Get(keyService, keySlot); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("escape saved the key")
	}
	pressKey(m, 'k', tea.ModCtrl)
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if !m.keySaved || !strings.Contains(m.message, "verified") {
		t.Fatal("save not confirmed")
	}
	fresh := newModel(t.Context(), preferences{}, nil, nil)
	defer fresh.stop()
	fresh.Init()
	fresh.Update(pressKey(fresh, 'k', tea.ModCtrl)())
	if fresh.viewer.Pubkey != pub || fresh.signer == nil || !fresh.keySaved {
		t.Fatal("restart failed to recover saved signing session")
	}
}

func TestKeyringShortcutWithTypedKeyAndMissingKey(t *testing.T) {
	keyring.MockInit()
	m := newModel(t.Context(), preferences{}, nil, nil)
	defer m.stop()
	m.Init()
	m.Update(pressKey(m, 'k', tea.ModCtrl)())
	if m.signer != nil || !strings.Contains(m.message, "Ctrl+k") {
		t.Fatal("missing key feedback")
	}
	k := nostr.Generate()
	m.Update(tea.PasteMsg{Content: nip19.EncodeNsec(k)})
	pressKey(m, 'k', tea.ModCtrl)
	if m.signer == nil || m.viewer.Pubkey != k.Public().Hex() || m.confirmKey != "save" {
		t.Fatal("typed key discarded on Ctrl+k")
	}
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if !m.keySaved {
		t.Fatal("direct save failed")
	}
}
