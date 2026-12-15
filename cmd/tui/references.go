package main

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

// Bound the previews per note. Additional inline links remain in the text.
const maxReferences = 6

func (t timeline) note(e nostrx.Event) item {
	it := t.baseNote(e)
	repost := e.IsRepost()
	var ids []string
	add := func(raw, label string) {
		id := nostrx.CanonicalHex64(raw)
		if len(ids) >= maxReferences || len(id) != 64 || id == e.ID || slices.Contains(ids, id) {
			return
		}
		if _, err := hex.DecodeString(id); err != nil {
			return
		}
		ref := t.refs[id]
		if repost && ref.ID == "" {
			if original, ok := nostrx.ParseEmbeddedRepost(e.Content, id); ok && nostrx.ValidateSignedEvent(original) == nil {
				ref = original
			}
		}
		child := item{title: id[:10] + "…", body: "Note unavailable · e to look it up", target: route{screen: conversation, key: id}}
		if ref.ID == id {
			child = t.baseNote(ref)
		}
		child.refLabel = label
		ids = append(ids, id)
		it.refs = append(it.refs, child)
		for _, u := range child.urls {
			if len(it.urls) < 100 && !slices.Contains(it.urls, u) {
				it.urls = append(it.urls, u)
			}
		}
	}
	if repost {
		add(e.FirstTagValue("e"), "Repost")
		if len(it.refs) > 0 {
			it.target = it.refs[0].target
			it.body = ""
			it.replies = it.refs[0].replies
			it.reactions = it.refs[0].reactions
		}
		return it
	}
	for _, tag := range e.Tags {
		if len(tag) >= 2 && tag[0] == "q" {
			add(tag[1], "Quote")
		}
	}
	for _, r := range nostrx.ExtractNIP27References(e.Content) {
		if r.Event != "" {
			add(r.Event, "Mention")
		}
	}
	if len(ids) > 0 {
		it.body, _ = httpx.RewriteASCIIMentions(httpx.NoteBodyWithoutReferences(e.Content, ids), t.profiles)
	}
	return it
}

// A card never recursively expands another card. Opening it starts a new view.
func (t timeline) baseNote(e nostrx.Event) item {
	target := route{screen: conversation, key: e.ID}
	it := item{event: e, note: true, author: e.PubKey, target: target,
		title: httpx.ASCIIAuthor(65, t.profiles, e.PubKey), meta: timestamp(e.CreatedAt), replies: t.replies[e.ID], reactions: t.reactions[e.ID], myReaction: t.viewers[e.ID]}
	// Keep the profile with the note so even the first frame of a discussion
	// can show the author before the rest of the thread arrives.
	if prof, ok := t.profiles[e.PubKey]; ok {
		it.authorProfile = &prof
		it.avatar = avatarURL(prof)
	}
	if e.IsRepost() {
		it.title += " reposted"
		it.body = "Original note unavailable"
		return it
	}
	switch e.Kind {
	case nostrx.KindLongForm:
		it.target.screen = article
		it.title += " · Article"
	case nostrx.KindComment:
		it.title += " · Comment"
	case nostrx.KindHighlight:
		it.title += " · Highlight"
	case nostrx.KindPoll:
		it.poll = parsePoll(e)
	case nostrx.KindTextNote:
	default:
		it.body = fmt.Sprintf("Event kind %d · no preview", e.Kind)
		return it
	}
	it.pictures = pictureURLs(e)
	it.urls = eventLinks(e)
	it.body, _ = httpx.RewriteASCIIMentions(e.Content, t.profiles)
	if e.Kind == nostrx.KindLongForm {
		if title := singleLine(e.FirstTagValue("title")); title != "" {
			it.body = title
			if summary := singleLine(e.FirstTagValue("summary")); summary != "" {
				it.body += "\n" + summary
			}
		}
	}
	if it.body == "" {
		it.body = e.FirstTagValue("title")
	}
	if it.body == "" && it.poll == nil && len(it.pictures) == 0 {
		it.body = "(empty note)"
	}
	return it
}

func (it item) album() []string {
	out := it.pictures[:len(it.pictures):len(it.pictures)]
	for _, ref := range it.refs {
		out = append(out, ref.pictures...)
	}
	return out
}

func (it item) replyTarget() item {
	if it.event.IsRepost() && len(it.refs) > 0 {
		return it.refs[0]
	}
	return it
}

func (m *model) openReferences(it item) tea.Cmd {
	if len(it.refs) == 0 {
		m.message = "No quoted or linked notes here."
		return nil
	}
	if len(it.refs) == 1 {
		return m.navigate(it.refs[0].target)
	}
	m.push(route{screen: references})
	m.current.items = it.refs
	m.current.ready = true
	m.reflow()
	return nil
}

type refHit struct {
	first, end, x int
	target        route
	author        string
	offset        int
}

func (m *model) drawReferences(it item, x, w int, left string, p palette) {
	offset := len(it.pictures)
	for _, ref := range it.refs {
		start := len(m.lines)
		tree := it.role == treeNote || w < 26
		prefix := left + p.rail.Render("┆ ")
		inner := max(1, w-2)
		lead := p.rail.Render("┆ ")
		if !tree {
			inner -= 2
			lead = p.rail.Render("┌-")
		}
		action := " [e " + strings.ToLower(ref.refLabel) + "]"
		if w < 34 {
			action = " [e]"
		}
		authorWidth := max(1, w-ansi.StringWidth(action)-10)
		head := lead + m.avatar(ref, x+2, 1, p) + " " + m.authorLine(ref, p, authorWidth)
		remaining := w - ansi.StringWidth(head) - ansi.StringWidth(action)
		if !tree {
			head += p.rail.Render(" " + strings.Repeat("-", max(0, remaining-2)))
		}
		head += p.author.Render(action)
		if !tree {
			head += p.rail.Render("┐")
		}
		m.lines = append(m.lines, left+ansi.Truncate(head, w, "…"))
		lines, _ := m.noteBody(ref, inner, 4)
		for _, line := range lines {
			m.lines = append(m.lines, prefix+line)
		}
		m.drawPoll(ref, inner, prefix, p)
		m.notePicture(ref, x+2, inner, prefix, p)
		if !tree {
			for i := start + 1; i < len(m.lines); i++ {
				m.lines[i] = padRight(m.lines[i], ansi.StringWidth(left)+w-1) + p.rail.Render("┆")
			}
			label := ""
			if ref.replies > 0 {
				label = " " + countLabel(ref.replies, "reply", "replies") + " "
			}
			m.lines = append(m.lines, left+p.rail.Render("└"+strings.Repeat("-", max(0, w-3-ansi.StringWidth(label)))+label+"-┘"))
		}
		m.refHits = append(m.refHits, refHit{first: start, end: len(m.lines), x: x, target: ref.target, author: ref.author, offset: offset})
		offset += len(ref.pictures)
	}
}
