package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

type publisher func(context.Context, httpx.Viewer, nostrx.Event, nostrx.AuthSigner) (nostrx.PublishResult, error)

type composer struct {
	editor           textarea.Model
	picker           textinput.Model
	picking, discard bool
	afterDiscard     string
	parent           item
	preview          replyPreview
	files            []attachment
	status           string
	busy             bool
	retry            nostrx.Event
}

// The original scrolls independently of the editor. Keep its position when
// collapsed so reopening it while writing returns to the same passage.
type replyPreview struct {
	expanded      bool
	lines         []string
	start, height int
}

func (r *replyPreview) scroll(delta int) {
	r.start = max(0, min(r.start+delta, len(r.lines)-r.height))
}

func (r *replyPreview) scrollable() bool {
	return r.expanded && len(r.lines) > r.height
}

func (c *composer) parentText() string {
	if strings.TrimSpace(c.parent.body) != "" {
		return c.parent.body
	}
	return c.parent.event.Content
}

type attached struct {
	file attachment
	err  error
}
type sent struct {
	files  []attachment
	event  nostrx.Event
	result nostrx.PublishResult
	err    error
}

func replyTags(parent nostrx.Event) nostr.Tags {
	tags := nostr.Tags{}
	if parent.ID == "" {
		return tags
	}
	root := thread.RootID(parent)
	if root == "" || root == parent.ID {
		tags = append(tags, nostr.Tag{"e", parent.ID, "", "root", parent.PubKey})
	} else {
		tag := nostr.Tag{"e", root, "", "root"}
		for _, t := range parent.Tags {
			if len(t) >= 5 && t[0] == "e" && t[1] == root && nostrx.CanonicalHex64(t[4]) != "" {
				tag = append(tag, t[4])
				break
			}
		}
		tags = append(tags, tag, nostr.Tag{"e", parent.ID, "", "reply", parent.PubKey})
	}
	seen := map[string]bool{}
	add := func(pk string) {
		if pk = nostrx.CanonicalHex64(pk); pk != "" && !seen[pk] {
			seen[pk] = true
			tags = append(tags, nostr.Tag{"p", pk})
		}
	}
	add(parent.PubKey)
	for _, t := range parent.Tags {
		if len(t) > 1 && t[0] == "p" {
			add(t[1])
		}
	}
	return tags
}

func validateDraft(text string, files []attachment) error {
	if strings.TrimSpace(text) == "" && len(files) == 0 {
		return errors.New("write something or attach an image")
	}
	if strings.Contains(strings.ToLower(text), "nsec1") {
		return errors.New("remove the private key before publishing")
	}
	if len(text) > 64000 {
		return errors.New("note exceeds 64,000 bytes")
	}
	return nil
}

func signNote(k *signingKey, body string, parent nostrx.Event, files []attachment) (nostrx.Event, error) {
	tags := replyTags(parent)
	body = strings.TrimSpace(body)
	for _, file := range files {
		if body != "" {
			body += "\n"
		}
		body += file.uploaded
		tags = append(tags, nostr.Tag{"imeta", "url " + file.uploaded, "m " + file.mime, "x " + file.hash, "dim " + file.size})
	}
	if err := validateDraft(body, nil); err != nil {
		return nostrx.Event{}, err
	}
	ev := nostr.Event{CreatedAt: nostr.Now(), Content: body, Kind: 1, Tags: tags}
	if err := k.sign(&ev); err != nil {
		return nostrx.Event{}, errors.New("could not sign note")
	}
	note := nostrx.FromExternalEvent(ev)
	return note, nostrx.ValidateIngestEvent(nostrx.IngestFromHTTPAPI, note)
}

func (m *model) compose(reply bool) tea.Cmd {
	if m.signer == nil {
		m.message = "Read only · press s to unlock with your nsec."
		return nil
	}
	c := &composer{editor: textarea.New(), picker: textinput.New()}
	if reply {
		c.parent = m.selected().replyTarget()
		if c.parent.event.Kind != nostrx.KindTextNote || nostrx.CanonicalHex64(c.parent.event.ID) == "" {
			m.message = "Select a text note or reply first."
			return nil
		}
	}
	c.editor.Prompt = "  "
	c.editor.ShowLineNumbers = false
	c.editor.MaxHeight = 0
	c.editor.Placeholder = "Write a public note…"
	if reply {
		c.editor.Placeholder = "Write a public reply…"
	}
	c.setTheme(m.prefs.Theme)
	c.picker.Placeholder = "/path/to/image.png"
	c.picker.CharLimit = 4096
	c.picker.Prompt = "File  "
	m.draft = c
	c.resize(m.columns(), m.height)
	return c.editor.Focus()
}

func (c *composer) setTheme(theme string) {
	c.editor.SetStyles(textarea.DefaultStyles(theme != "light"))
	c.picker.SetStyles(textinput.DefaultStyles(theme != "light"))
}

func (c *composer) attachmentRows(h int) int {
	if len(c.files) > max(1, h-10) {
		return 1
	}
	return len(c.files)
}

func (c *composer) resize(w, h int) {
	space := max(2, h-7-c.attachmentRows(h))
	rows := 1
	if r := &c.preview; r.expanded {
		atEnd := r.start > 0 && r.start+r.height == len(r.lines)
		// Wrap the complete text once per layout change, without feed limits.
		text := strings.TrimSpace(clean(c.parentText()))
		r.lines = strings.Split(ansi.Wrap(text, max(1, w-2), ""), "\n")
		keepEditing := min(6, max(1, space/4))
		r.height = min(len(r.lines), space-keepEditing)
		r.start = min(r.start, len(r.lines)-r.height)
		if atEnd {
			r.start = len(r.lines) - r.height
		}
		rows = r.height
	}
	c.editor.SetWidth(max(8, w-1))
	c.editor.SetHeight(space - rows)
	c.picker.SetWidth(max(1, w-7))
}

func (c *composer) requestDiscard(next string) {
	c.discard = true
	c.afterDiscard = next
	c.status = "Discard draft? Enter discards · Esc keeps editing"
}

func (m *model) edit(msg tea.Msg) tea.Cmd {
	c := m.draft
	if c.busy {
		return nil
	}
	if wheel, ok := msg.(tea.MouseWheelMsg); ok && !c.discard && !c.picking && c.preview.scrollable() {
		x := wheel.X - m.bodyLeft()
		if x >= 0 && x < m.columns() && wheel.Y >= 1 && wheel.Y <= c.preview.height {
			switch wheel.Button {
			case tea.MouseWheelUp:
				c.preview.scroll(-3)
			case tea.MouseWheelDown:
				c.preview.scroll(3)
			}
			return nil
		}
	}
	if key, ok := msg.(tea.KeyPressMsg); ok {
		k := key.String()
		switch {
		case c.discard:
			next := c.afterDiscard
			c.afterDiscard = ""
			c.discard = false
			c.status = ""
			if k == "enter" {
				m.draft = nil
				if next != "" {
					return m.key(next)
				}
			}
			return nil
		case c.picking:
			switch k {
			case "esc":
				c.picking = false
				c.status = ""
				c.picker.Blur()
				return c.editor.Focus()
			case "enter":
				path := c.picker.Value()
				c.busy = true
				c.status = "Checking image…"
				return func() tea.Msg { file, err := readAttachment(path); return attached{file, err} }
			}
		default:
			switch k {
			case "ctrl+o":
				if c.parent.event.ID != "" {
					c.preview.expanded = !c.preview.expanded
					c.resize(m.columns(), m.height)
					return nil
				}
			case "pgup", "pgdown":
				if c.preview.scrollable() {
					step := max(1, c.preview.height-1)
					if k == "pgup" {
						step = -step
					}
					c.preview.scroll(step)
					return nil
				}
			case "esc":
				if c.editor.Value() == "" && len(c.files) == 0 {
					m.draft = nil
					return nil
				}
				c.requestDiscard("")
				return nil
			case "ctrl+u":
				if len(c.files) >= 4 {
					c.status = "Up to four images per note."
					return nil
				}
				c.editor.Blur()
				c.picker.Reset()
				c.picking = true
				c.status = ""
				return c.picker.Focus()
			case "ctrl+x":
				if len(c.files) > 0 {
					c.files[len(c.files)-1] = attachment{}
					c.files = c.files[:len(c.files)-1]
					c.retry = nostrx.Event{}
					c.resize(m.columns(), m.height)
				}
				c.status = ""
				return nil
			case "ctrl+s":
				return m.sendDraft()
			}
		}
	}
	if c.discard {
		return nil
	}
	var cmd tea.Cmd
	if c.picking {
		c.picker, cmd = c.picker.Update(msg)
	} else {
		before := c.editor.Value()
		c.editor, cmd = c.editor.Update(msg)
		if c.editor.Value() != before {
			c.status = ""
			c.retry = nostrx.Event{}
		}
	}
	return cmd
}

func (m *model) onAttached(msg attached) tea.Cmd {
	c := m.draft
	c.busy = false
	if msg.err != nil {
		c.status = msg.err.Error()
		return nil
	}
	for _, a := range c.files {
		if a.hash == msg.file.hash {
			c.status = "Already attached."
			return nil
		}
	}
	c.files = append(c.files, msg.file)
	c.retry = nostrx.Event{}
	c.picking = false
	c.picker.Blur()
	c.picker.Reset()
	c.status = ""
	c.resize(m.columns(), m.height)
	return c.editor.Focus()
}

// Capture a snapshot. A failed send retains the draft and any successful
// uploads. Retrying an unchanged note reuses its ID, even across a timeout.
func (m *model) sendDraft() tea.Cmd {
	c := m.draft
	if c.busy || m.signer == nil || m.publish == nil {
		return nil
	}
	body := clean(c.editor.Value())
	if err := validateDraft(body, c.files); err != nil {
		c.status = err.Error()
		return nil
	}
	c.busy = true
	c.status = "Publishing…"
	if len(c.files) > 0 {
		c.status = "Uploading and publishing…"
	}
	v, key, post, ctx := m.viewer, m.signer, m.publish, m.ctx
	server, client, parent := m.prefs.Blossom, m.media.client, c.parent.event
	result := sent{files: slices.Clone(c.files), event: c.retry}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if result.event.ID == "" {
			if result.err = uploadFiles(ctx, client, server, key, result.files); result.err != nil {
				return result
			}
			result.event, result.err = signNote(key, body, parent, result.files)
			if result.err != nil {
				return result
			}
		}
		result.result, result.err = post(ctx, v, result.event, key.sign)
		return result
	}
}

func uploadFiles(ctx context.Context, client *http.Client, server string, key *signingKey, files []attachment) error {
	for i, a := range files {
		if a.uploaded != "" {
			continue
		}
		raw, err := upload(ctx, client, server, key, a)
		if err != nil {
			return err
		}
		files[i].uploaded = raw
	}
	return nil
}

func (m *model) onSent(msg sent) tea.Cmd {
	c := m.draft
	if n := msg.result.AcceptedCount(); n > 0 {
		m.draft = nil
		m.push(route{screen: conversation, key: msg.event.ID})
		it := timeline{}.note(msg.event)
		it.target = route{}
		m.current.items = []item{it}
		m.reflow()
		m.receipt = fmt.Sprintf("Published · %d/%d relays accepted", n, len(msg.result.Results))
		if msg.err != nil {
			m.receipt += " · local cache update failed"
			return nil
		}
		return m.reload()
	}
	c.files, c.retry, c.busy = msg.files, msg.event, false
	c.status = "No relay accepted this note."
	if msg.err != nil {
		c.status = singleLine(msg.err.Error())
	}
	return nil
}

func (c *composer) replyHeader(w int, p palette) []string {
	r := &c.preview
	title := "Reply to " + singleLine(c.parent.title)
	hint := "Ctrl+o expand"
	if r.expanded {
		hint = "Ctrl+o collapse"
	}
	if r.scrollable() {
		hint = fmt.Sprintf("%d–%d/%d   PgUp/PgDn scroll   %s", r.start+1, r.start+r.height, len(r.lines), hint)
		if ansi.StringWidth(hint)+18 > w {
			hint = "PgUp/PgDn  ^O fold"
		}
	}
	if w < 36 {
		title = singleLine(c.parent.title)
	}
	header := padRight(p.accent.Render(title), w-ansi.StringWidth(hint)-1) + " " + p.author.Render(hint)
	if !r.expanded {
		return []string{header, p.muted.Render("› " + ansi.Truncate(singleLine(c.parentText()), w-2, "…"))}
	}
	lines := []string{header}
	for _, line := range r.lines[r.start : r.start+r.height] {
		lines = append(lines, p.rail.Render("┆ ")+line)
	}
	return lines
}

func (m *model) composeView(p palette) []string {
	c, w := m.draft, m.columns()
	var lines []string
	if c.parent.event.ID != "" {
		lines = c.replyHeader(w, p)
	} else {
		lines = []string{p.accent.Render("New note"), p.muted.Render("Public · " + nostrx.EncodeNPub(m.viewer.Pubkey))}
	}
	lines = append(lines, p.muted.Render(strings.Repeat("─", w)))
	lines = append(lines, strings.Split(c.editor.View(), "\n")...)
	if c.attachmentRows(m.height) < len(c.files) {
		lines = append(lines, p.accent.Render(fmt.Sprintf("%d images attached", len(c.files))))
	} else {
		for _, f := range c.files {
			label := "attached"
			if f.uploaded != "" {
				label = "uploaded"
			}
			lines = append(lines, p.accent.Render(label+" · "+f.size+" · "+f.name))
		}
	}
	detail := fmt.Sprintf("%d bytes · public", len(c.editor.Value()))
	if len(c.files) > 0 || c.picking {
		detail = "Public upload · " + m.prefs.Blossom
	}
	keys := "Ctrl+s publish   Ctrl+u attach   Ctrl+x remove last   Esc cancel"
	if w < 65 {
		keys = "^S send  ^U file  ^X remove  Esc back"
	}
	if c.picking {
		lines = append(lines, c.picker.View())
		keys = "Enter attach   Esc back"
	}
	if c.busy {
		keys = "Please wait…"
	}
	if c.discard {
		keys = "Enter discard   Esc keep"
	}
	for len(lines) < m.height-3 {
		lines = append(lines, "")
	}
	if len(lines) > m.height-3 {
		// Keep the cursor, status and controls visible in a short terminal.
		lines = append(lines[:1], lines[len(lines)-(m.height-4):]...)
	}
	return append(lines, p.muted.Render(detail), p.accent.Render(singleLine(c.status)), keys)
}
