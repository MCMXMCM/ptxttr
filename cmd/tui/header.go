package main

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/nostrx"
)

const (
	navigationRow = 2                 // the two account and view rows sit above the menu
	contentTop    = navigationRow + 2 // menu and divider
	footerRows    = 2
)

type viewerNameLoaded struct{ key, name string }

func viewerDisplayName(profile nostrx.Profile) string {
	if name := singleLine(profile.Display); name != "" {
		return name
	}
	return singleLine(profile.Name)
}

// This lookup belongs to the session, independent of which page is open.
// A cold feed can deliver the viewer's metadata after the first paint.
func (m *model) loadViewerName() tea.Cmd {
	key, lookup := m.viewer.Pubkey, m.lookupViewer
	if key == "" || lookup == nil || time.Now().Before(m.nextViewerLookup) {
		return nil
	}
	delay := time.Minute
	if m.viewerName == "" {
		delay = 15 * time.Second
	}
	m.nextViewerLookup = time.Now().Add(delay)
	ctx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		profile := lookup(ctx, key)
		if ctx.Err() != nil || profile.PubKey != key {
			return nil
		}
		name := viewerDisplayName(profile)
		if name == "" {
			return nil
		}
		return viewerNameLoaded{key, name}
	}
}

func (m *model) accountStatus(width int) string {
	mode, detail := "read only", "s sign in"
	if m.signer != nil {
		mode, detail = "signing", "Ctrl+k save"
		if m.keySaved {
			detail = "saved"
		}
	}
	parts := []string{detail}
	if m.media.enabled {
		parts = append(parts, "images")
	}
	for _, part := range parts {
		if ansi.StringWidth(mode+" · "+part) <= width {
			mode += " · " + part
		}
	}
	return mode
}

func compactNPub(key string, width int) string {
	npub := nostrx.EncodeNPub(key)
	if width < 9 {
		return ansi.Truncate(npub, max(1, width), "…")
	}
	if len(npub) <= width {
		return npub
	}
	// Keep both ends recognizable when two accounts share a prefix.
	suffix := min(6, width/3)
	return npub[:width-suffix-1] + "…" + npub[len(npub)-suffix:]
}

func (m *model) header(p palette) (string, string) {
	w := m.columns()
	accountWidth := min(24, max(12, w/3))
	leftWidth := w - accountWidth - 2
	var tabTitle, views string
	if m.current.screen == conversation {
		tabTitle = p.author.Render("Tab") + p.muted.Render(" to switch")
		views = p.accent.Render("[Thread]") + p.muted.Render("  Tree")
		if m.current.tree {
			views = p.muted.Render("Thread  ") + p.accent.Render("[Tree]")
		}
		// On narrow terminals reserve the left column for the view switch.
		viewWidth := ansi.StringWidth(views)
		if w < 46 {
			leftWidth = 0
			accountWidth = min(accountWidth, w-viewWidth-2)
		} else {
			leftWidth = min((w-viewWidth)/2, leftWidth-viewWidth-2) - 2
			tabTitle = "  " + tabTitle
			views = "  " + views
		}
	}
	var top, bottom string
	if leftWidth > 0 {
		heading := p.title.Render(m.heading())
		if leftWidth >= 22 && !m.sidebar() {
			heading = p.accent.Render("ptxttr") + p.rail.Render("  /  ") + heading
		}
		top = padRight(heading, leftWidth)
		bottom = padRight(p.muted.Render(m.accountStatus(leftWidth)), leftWidth)
	}
	name := m.viewerName
	if name == "" {
		name = "My account"
	}
	name = ansi.Truncate(name, accountWidth, "…")
	npub := compactNPub(m.viewer.Pubkey, min(20, accountWidth))
	return padRight(top+tabTitle, w-ansi.StringWidth(name)) + p.title.Render(name),
		padRight(bottom+views, w-ansi.StringWidth(npub)) + p.muted.Render(npub)
}
