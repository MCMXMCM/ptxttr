package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

const (
	avatarColumns  = 3
	noteSide       = "┆"
	replyConnector = " " + noteSide
)

func avatarURL(p nostrx.Profile) string {
	raw := strings.TrimSpace(p.Picture)
	if strings.HasPrefix(raw, "https://") && validLink(raw) {
		return raw
	}
	return ""
}

func initial(it item) string {
	if strings.HasPrefix(it.title, "npub1") || it.title == "" {
		return "@"
	}
	for _, r := range it.title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			s := string(unicode.ToUpper(r))
			if ansi.StringWidth(s) == 1 {
				return s
			}
			break
		}
	}
	return "@"
}

func age(ts int64) string {
	if ts == 0 {
		return ""
	}
	mins := int(time.Since(time.Unix(ts, 0)) / time.Minute)
	switch {
	case mins < 1:
		return "now"
	case mins < 60:
		return strconv.Itoa(mins) + "m"
	case mins < 24*60:
		return strconv.Itoa(mins/60) + "h"
	case mins < 30*24*60:
		return strconv.Itoa(mins/1440) + "d"
	case mins < 365*24*60:
		return strconv.Itoa(mins/(30*1440)) + "mo"
	default:
		return strconv.Itoa(mins/(365*1440)) + "y"
	}
}

// Columns are relative to the left edge of the centered page.
// The same coordinates place text fallbacks, terminal images and mouse hits.
func (m *model) avatar(it item, x, height int, p palette) string {
	if m.media.enabled && it.avatar != "" {
		m.media.slots = append(m.media.slots, pictureSlot{raw: it.avatar, avatar: true, row: len(m.lines), x: x, width: avatarColumns, height: height})
	}
	return p.accent.Render("[" + initial(it) + "]")
}

func padRight(text string, w int) string {
	text = ansi.Truncate(text, max(1, w), "…")
	return text + strings.Repeat(" ", max(0, w-ansi.StringWidth(text)))
}

func (m *model) authorLine(it item, p palette, w int) string {
	when := age(it.event.CreatedAt)
	if when != "" {
		when = " · " + when
	}
	label := p.author
	if it.role == focusReply || it.role == treeNote && it.event.ID == m.current.key {
		label = label.Underline(true)
	}
	return label.Render(ansi.Truncate(singleLine(it.title), max(1, w-ansi.StringWidth(when)), "…")) + p.muted.Render(when)
}

// rails marks which ancestors have later siblings. The parent column
// bends into the avatar center on the header, then stops for the last child.
// Keep the nearest levels on narrow screens instead of letting the text
// collapse into a single column.
func treeGutter(it item, w int, children bool) (head, body string) {
	step := 4
	if w < 56 {
		step = 3
	}
	levels := min(it.depth, max(1, (w-20)/step))
	cut := it.depth - levels
	top := []rune(strings.Repeat(" ", levels*step))
	tail := []rune(strings.Repeat(" ", len(top)+avatarColumns+1))
	if cut > 0 {
		top[0] = '…'
	}
	for i := 0; i < levels; i++ {
		x := i*step + 1
		more := it.rails&(1<<(cut+i)) != 0
		if more {
			top[x] = '│'
			tail[x] = '│'
		}
		if i == levels-1 {
			if more {
				top[x] = '├'
			} else {
				top[x] = '└'
			}
			for j := x + 1; j < len(top); j++ {
				top[j] = '─'
			}
		}
	}
	if children {
		tail[len(top)+1] = '│'
	}
	return string(top), string(tail)
}

func (m *model) noteBody(it item, w int, limit int) ([]string, bool) {
	text := clean(it.body)
	if text == "" && !m.media.enabled && len(it.pictures) > 0 {
		text = "[v view] · " + countLabel(len(it.pictures), "image", "images")
	}
	if strings.TrimSpace(text) == "" && (len(it.refs) > 0 || it.poll != nil) {
		return nil, false
	}
	if m.media.enabled && len(it.pictures) > 0 {
		for _, raw := range it.pictures {
			text = strings.ReplaceAll(text, raw, "")
		}
		if strings.TrimSpace(text) == "" {
			return nil, false
		}
	}
	lines := httpx.ASCIITextLines(text, w)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		// The shared ASCII wrapper counts runes in some cases. Respect terminal
		// cell widths for wide characters and grapheme clusters as well.
		if ansi.StringWidth(line) > w {
			out = append(out, strings.Split(ansi.Hardwrap(line, w, true), "\n")...)
		} else {
			out = append(out, line)
		}
		if limit > 0 && len(out) > limit {
			out = out[:limit]
			out[limit-1] = ansi.Truncate(out[limit-1], w-1, "") + "…"
			return out, true
		}
	}
	return out, false
}

func (m *model) drawTreeNote(it item, p palette) {
	w := m.columns()
	descendants := m.current.discussion.branches[it.branch].end - it.branch - 1
	head, body := treeGutter(it, w, descendants > 0 && !it.folded)
	x := ansi.StringWidth(head)
	textX := ansi.StringWidth(body)
	width := w - textX
	action := ""
	if descendants > 0 {
		action = "  [−]"
		if it.folded {
			action = fmt.Sprintf("  [+%d]", descendants)
		}
	}
	// Leave room for the active row's dashes even with a long display name.
	header := p.rail.Render(head) + m.avatar(it, x, 1, p) + " " + m.authorLine(it, p, width-ansi.StringWidth(action)-4) + p.accent.Render(action)
	m.lines = append(m.lines, header)
	if !it.folded {
		prefix := p.rail.Render(body)
		lines, _ := m.noteBody(it, width, 0)
		for _, line := range lines {
			m.lines = append(m.lines, prefix+line)
		}
		m.drawPoll(it, width, prefix, p)
		m.notePicture(it, textX, width, prefix, p)
		m.drawReferences(it, textX, width, prefix, p)
		if actions := m.noteActions(it); actions != "" {
			m.lines = append(m.lines, prefix+p.author.Render(ansi.Truncate(actions, width, "")))
		}
	}
	// Connect across the blank line too. It belongs to the preceding node.
	m.lines = append(m.lines, p.rail.Render(strings.TrimRight(body, " ")))
}

func footerHints(it item, more bool) string {
	left := ""
	if more {
		left += " more "
	}
	if len(it.urls) > 0 {
		left += " [o links] "
	}
	return left
}

func (m *model) noteActions(it item) string {
	target := it.replyTarget().event
	if m.signer == nil || !canLike(target) {
		return ""
	}
	action := "[x Like]"
	switch state, _ := m.reaction(it); state {
	case liking:
		action = "[Sending…]"
	case liked:
		action = "[Liked]"
	}
	if target.Kind == nostrx.KindTextNote {
		action += " [y reply]"
	}
	return action
}

func (m *model) footer(it item, p palette, border lipgloss.Style, w int, left string, boxed bool) string {
	right := ""
	if state, total := m.reaction(it); total > 0 {
		mark := "♡"
		if state == liked {
			mark = "♥"
		}
		left = " " + mark + " " + strconv.Itoa(total) + " " + left
	}
	if sats := m.current.activity[it.event.ID].sats; sats > 0 {
		left += fmt.Sprintf(" ⚡ %d sats reported ", sats)
	}
	if it.replies > 0 {
		right = " " + countLabel(it.replies, "reply", "replies") + " "
	}
	if actions := m.noteActions(it); actions != "" {
		if ansi.StringWidth(right+actions)+2 > w-3 {
			right = ""
		}
		right += " " + actions + " "
	}
	if ansi.StringWidth(left+right) > w-3 {
		left = ""
	}
	if ansi.StringWidth(right) > w-3 {
		right = " " + countLabel(it.replies, "reply", "replies") + " "
	}
	if ansi.StringWidth(right) > w-3 {
		right = ""
	}
	end := "--"
	if boxed {
		end = "-┘"
	}
	rule := strings.Repeat("-", max(0, w-ansi.StringWidth(left+right)-2))
	return p.muted.Render(left) + border.Render(rule) + p.author.Render(right) + border.Render(end)
}

func (m *model) replyRail(i int) string {
	items := m.current.items
	if m.current.screen == conversation && i+1 < len(items) && (items[i+1].role != otherReply || items[i].role == otherReply) {
		return replyConnector
	}
	return "  "
}

// Cache the wrapped content and image positions. Keep the frame separate so
// moving the selection only repaints visible rows, without rewrapping a thread.
func (m *model) drawLinearNote(i int, it item, p palette) {
	w := m.columns()
	if it.role == otherReply && i > 0 && m.current.items[i-1].role != otherReply {
		m.lines[len(m.lines)-1] = p.muted.Render("  Other replies to the original post")
	}
	rail := p.rail.Render(m.replyRail(i))
	avatarX, textX, inset := 0, 4, 0
	spacer, left := rail, rail+"  "
	switch it.role {
	case card:
		avatarX, textX, inset = 2, 2, 2
		spacer, left = "", " "
	case focusReply:
		textX, inset = 3, 2
		left = rail + " "
	}
	header := m.avatar(it, avatarX, 2, p) + " "
	header += m.authorLine(it, p, w-avatarX-ansi.StringWidth(header)-4)
	m.lines = append(m.lines, header, spacer)

	width := max(1, w-textX-inset)
	limit := 0
	if m.current.screen != conversation {
		limit = 3
	}
	lines, more := m.noteBody(it, width, limit)
	for _, line := range lines {
		m.lines = append(m.lines, left+line)
	}
	m.drawPoll(it, width, left, p)
	m.notePicture(it, textX, width, left, p)
	m.drawReferences(it, textX, width, left, p)
	m.lines = append(m.lines, footerHints(it, more), rail)
}

// The focused reply has an open left edge. The dashed connector at the
// avatar center belongs to the conversation, independent of selection.
func (m *model) noteLine(index, row int, p palette) string {
	it, text := m.current.items[index], m.lines[row]
	start, selected := row == m.starts[index], index == m.current.index
	boxed := it.role == card || it.role == focusReply
	w := m.columns()
	if !boxed && start && selected {
		// Borderless replies and tree nodes get only a header rule.
		return text + " " + p.highlight.Render(strings.Repeat("-", max(0, w-ansi.StringWidth(text)-1)))
	}
	if it.role == treeNote || row >= m.bottom(index) {
		return text
	}
	border := p.rail
	if selected {
		border = p.highlight
	}
	switch {
	case start:
		if !boxed {
			return text
		}
		if it.role == card {
			text = border.Render("┌-") + text
		}
		return text + " " + border.Render(strings.Repeat("-", max(0, w-ansi.StringWidth(text)-2))+"┐")
	case row == m.bottom(index)-1:
		rail := m.replyRail(index)
		stem := p.rail.Render(rail) + "  "
		if it.role == card {
			stem = border.Render("└-")
			if rail == replyConnector {
				stem = border.Render("└┬")
			}
		} else if boxed {
			stem = "  " + border.Render("-")
			if rail == replyConnector {
				stem = p.rail.Render(" ├") + border.Render("-")
			}
		}
		return stem + m.footer(it, p, border, w-ansi.StringWidth(stem), text, boxed)
	case boxed:
		side := border.Render(noteSide)
		if it.role == card {
			text = side + text
		}
		return padRight(text, w-1) + side
	}
	return text
}

// Shade only visible rows after image labels are in place. The cached text
// stays independent of selection, including when a note is taller than the view.
func (m *model) shadeSelectedNote(rows []string, p palette) {
	it := m.selected()
	if !it.note || p.selectionBG == "" {
		return
	}
	cur, w := m.current, m.columns()
	indent := 0
	if it.role == treeNote {
		// Ancestor branches to the left belong to other notes.
		head, _ := treeGutter(it, w, false)
		indent = ansi.StringWidth(head)
	}
	start := max(0, m.starts[cur.index]-cur.scroll)
	end := min(len(rows), m.bottom(cur.index)-cur.scroll)
	for row := start; row < end; row++ {
		line := padRight(rows[row], w)
		prefix := ""
		if indent > 0 {
			prefix = ansi.Cut(line, 0, indent)
			line = ansi.TruncateLeft(line, indent, "")
		}
		// Lip Gloss resets the background at the end of each styled span.
		// Restore it between spans, then reset once at the edge of the note.
		line = strings.TrimSuffix(line, ansi.ResetStyle)
		line = strings.ReplaceAll(line, ansi.ResetStyle, ansi.ResetStyle+p.selectionBG)
		rows[row] = prefix + p.selectionBG + line + ansi.ResetStyle
	}
}

func (m *model) notePicture(it item, x, w int, left string, p palette) {
	if !m.media.enabled || len(it.pictures) == 0 {
		return
	}
	h := min(18, max(5, m.rows()*3/5))
	count := min(6, len(it.pictures))
	if w < 32 {
		count = min(count, 4)
	}
	if w < 22 || h < 7 {
		count = min(count, 2)
	}
	if count > 2 {
		h = max(h, 7)
	}
	// Keep a single photo large enough to read on a wide terminal.
	if count == 1 {
		h = min(26, max(h, m.rows()*2/3))
	}
	slots := imageGrid(it.pictures[:count], x, len(m.lines), w, h)
	m.media.slots = append(m.media.slots, slots...)
	for range h {
		m.lines = append(m.lines, left+strings.Repeat(" ", w))
	}
	label := "[v expand] · " + countLabel(len(it.pictures), "image", "images")
	if len(it.pictures) > count {
		label += fmt.Sprintf(" · +%d more", len(it.pictures)-count)
	}
	m.lines = append(m.lines, left+p.muted.Render(padRight(label, w)))
}

func (m *model) profileHeading(it item, p palette) string {
	height := 1
	if m.current.connections() {
		height = 2
	}
	return m.avatar(it, 0, height, p) + " " + p.author.Render(singleLine(it.title))
}
