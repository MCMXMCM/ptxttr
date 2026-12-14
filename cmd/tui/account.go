package main

import (
	"errors"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/zalando/go-keyring"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

// Keep signing state out of preferences, history, relay clients and SQLite.
type signingKey struct{ secret nostr.SecretKey }

func parseKey(value string) (*signingKey, error) {
	invalid := errors.New("Enter a valid nsec private key.")
	if len(value) != 63 {
		return nil, invalid
	}
	prefix, decoded, err := nip19.Decode(value)
	sk, ok := decoded.(nostr.SecretKey)
	var scalar btcec.ModNScalar
	defer scalar.Zero()
	if err != nil || prefix != "nsec" || !ok || scalar.SetByteSlice(sk[:]) || scalar.IsZero() {
		return nil, invalid
	}
	return &signingKey{secret: sk}, nil
}
func (k *signingKey) pubkey() string             { return k.secret.Public().Hex() }
func (k *signingKey) sign(ev *nostr.Event) error { return ev.Sign(k.secret) }
func (m *model) lock() {
	if m.signer != nil {
		clear(m.signer.secret[:])
		m.signer = nil
		m.keySaved = false
	}
}

func (m *model) loginKey(k *signingKey) tea.Cmd {
	first := m.viewer.Pubkey == ""
	if !first && k.pubkey() != m.viewer.Pubkey {
		clear(k.secret[:])
		m.message = "This key belongs to a different npub."
		return nil
	}
	m.signer = k
	m.keySaved = false
	m.viewer.Pubkey = k.pubkey()
	m.account = false
	m.input.Reset()
	m.input.Blur()
	m.message = "Signing for this session · Ctrl+k to save in the OS keyring."
	if first {
		return m.startSession()
	}
	m.reflow()
	return nil
}

const keyService = "com.ptxttr.tui"
const keySlot = "default"

type keyResult struct {
	key     *signingKey
	message string
	saved   bool
}

func (m *model) keychain(action string) tea.Cmd {
	m.keyBusy = true
	m.confirmKey = ""
	m.message = "Waiting for the OS keyring…"
	k := m.signer
	return func() tea.Msg {
		fail := keyResult{message: "Keyring unavailable or access denied. Session unchanged."}
		switch action {
		case "save":
			if err := keyring.Set(keyService, keySlot, nip19.EncodeNsec(k.secret)); err != nil {
				return fail
			}
			raw, err := keyring.Get(keyService, keySlot)
			if err != nil || raw != nip19.EncodeNsec(k.secret) {
				return keyResult{message: "Could not verify the saved key. Keep your backup and try again."}
			}
			return keyResult{saved: true, message: "Saved and verified. Ctrl+k at sign-in restores this account."}
		case "forget":
			raw, err := keyring.Get(keyService, keySlot)
			if err != nil {
				return fail
			}
			if raw != nip19.EncodeNsec(k.secret) {
				return keyResult{message: "The saved account changed. Nothing was removed."}
			}
			if err := keyring.Delete(keyService, keySlot); err != nil {
				return fail
			}
			return keyResult{message: "Saved key removed. This session is still unlocked."}
		default:
			raw, err := keyring.Get(keyService, keySlot)
			if errors.Is(err, keyring.ErrNotFound) {
				return keyResult{message: "No TUI key saved. Enter your nsec here, then press Ctrl+k to save it."}
			}
			if err != nil {
				return fail
			}
			saved, err := parseKey(raw)
			if err != nil {
				return fail
			}
			return keyResult{key: saved, saved: true}
		}
	}
}

func (m *model) accountKey(key string) tea.Cmd {
	if key == "esc" {
		m.account = false
		m.input.Reset()
		m.input.Blur()
		m.message = ""
		m.confirmKey = ""
		return nil
	}
	if m.signer == nil {
		switch key {
		case "ctrl+k":
			return m.keyShortcut()
		case "enter":
			return m.submit()
		}
		return nil
	}
	if m.confirmKey != "" {
		if key == "enter" {
			return m.keychain(m.confirmKey)
		}
		m.confirmKey = ""
		m.message = ""
		return nil
	}
	switch key {
	case "l":
		m.lock()
		m.account = false
		m.reflow()
		m.message = "Locked · read only"
	case "ctrl+k":
		if m.keySaved {
			m.message = "This account is saved. Ctrl+k at sign-in restores it."
			return nil
		}
		m.confirmKey = "save"
		m.message = "Save this nsec, replacing any saved TUI key? Enter confirms."
	case "ctrl+x":
		if !m.keySaved {
			m.message = "This session has no saved key to remove."
			return nil
		}
		m.confirmKey = "forget"
		m.message = "Remove the saved TUI key? Keep a backup. Enter confirms."
	}
	return nil
}

// Ctrl+k is available both at the masked prompt and while browsing.
// Never throw away a key the user just typed in order to load a saved one.
func (m *model) keyShortcut() tea.Cmd {
	if m.signer != nil {
		m.showAccount()
		return m.accountKey("ctrl+k")
	}
	if m.viewer.Pubkey != "" && !m.account {
		m.showAccount()
	}
	if strings.TrimSpace(m.input.Value()) != "" {
		key, err := parseKey(strings.TrimSpace(m.input.Value()))
		if err != nil {
			m.message = "Enter an nsec to save it, or clear the input to load a saved key."
			return nil
		}
		cmd := m.loginKey(key)
		if m.signer != nil {
			m.showAccount()
			m.accountKey("ctrl+k")
		}
		return cmd
	}
	return m.keychain("load")
}

func (m *model) showAccount() tea.Cmd {
	m.account = true
	m.message = ""
	if m.signer != nil {
		return nil
	}
	m.input.Reset()
	m.input.SetWidth(max(1, m.columns()-5))
	m.input.Placeholder = "nsec1…"
	m.input.EchoMode = textinput.EchoPassword
	return m.input.Focus()
}

func (m *model) login(p palette) []string {
	w := m.columns()
	title, info, keys := "Sign in", "Public npub to read, or private nsec to write. Input is masked. Keys stay in memory unless you save one.", "Enter sign in    Ctrl+k save or load key    Esc quit"
	if m.account {
		title = "Unlock signing"
		info = "Enter the nsec for " + nostrx.EncodeNPub(m.viewer.Pubkey)
		keys = "Enter unlock    Ctrl+k save or load key    Esc back"
		if m.signer != nil {
			title = "Signing · session only"
			if m.keySaved {
				title = "Signing · saved in OS keyring"
			}
			info = nostrx.EncodeNPub(m.viewer.Pubkey)
			keys = "l lock    Ctrl+k save to OS keyring    Esc back"
			if m.keySaved {
				keys = "l lock    Ctrl+x forget saved key    Esc back"
			}
			if m.confirmKey != "" {
				keys = "Enter confirm    Esc cancel"
			}
		}
	}
	lines := []string{p.accent.Render("Plain Text Nostr") + "   /   " + title, p.muted.Render(strings.Repeat("─", w))}
	if m.sidebar() {
		lines[0] = p.title.Render(title)
	}
	if m.account && m.viewerName != "" {
		lines = append(lines, p.title.Render(ansi.Truncate(m.viewerName, w, "…")))
	}
	lines = append(lines, httpx.ASCIITextLines(info, w)...)
	if m.signer == nil {
		lines = append(lines, m.input.View())
	}
	if m.message != "" {
		lines = append(lines, httpx.ASCIITextLines(singleLine(m.message), w)...)
	}
	for _, line := range httpx.ASCIITextLines(keys, w) {
		lines = append(lines, p.muted.Render(line))
	}
	return append(make([]string, max(0, (m.height-len(lines))/2)), lines...)
}
