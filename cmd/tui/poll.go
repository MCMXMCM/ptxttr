package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

type poll struct {
	multiple bool
	ends     int64
	options  []pollOption
}

type pollOption struct{ id, label string }

func parsePoll(e nostrx.Event) *poll {
	p := &poll{multiple: strings.EqualFold(e.FirstTagValue("polltype"), "multiplechoice")}
	if end, err := strconv.ParseInt(e.FirstTagValue("endsAt"), 10, 64); err == nil && end > 0 {
		p.ends = end
	}
	seen := map[string]bool{}
	for _, t := range e.Tags {
		if len(t) < 3 || t[0] != "option" {
			continue
		}
		id, label := strings.TrimSpace(t[1]), singleLine(t[2])
		if id == "" || label == "" || seen[id] {
			continue
		}
		seen[id] = true
		p.options = append(p.options, pollOption{id, label})
	}
	return p
}

type activity struct {
	counts map[string]int
	mine   map[string]bool
	voters int
	sats   int64
}

func (d *document) activityTargets(r route) {
	d.polls = make(map[string]*poll)
	track := func(it item) {
		if it.poll != nil && len(d.activityIDs) < 50 && d.polls[it.event.ID] == nil {
			if !slices.Contains(d.activityIDs, it.event.ID) {
				d.activityIDs = append(d.activityIDs, it.event.ID)
			}
			d.polls[it.event.ID] = it.poll
		}
	}
	if r.screen == conversation {
		d.activityIDs = append(d.activityIDs, r.key)
	}
	visit := func(it item) {
		track(it)
		for _, ref := range it.refs {
			track(ref)
		}
	}
	if d.discussion != nil {
		for _, b := range d.discussion.branches {
			visit(b.note)
		}
	} else {
		for _, it := range d.items {
			visit(it)
		}
	}
}

func (d *document) tally(events []nostrx.Event, viewer string) {
	d.activity = map[string]activity{}
	type voteKey struct{ poll, author string }
	latest := map[voteKey]nostrx.Event{}
	for _, e := range events {
		id := nostrx.CanonicalHex64(e.FirstTagValue("e"))
		switch e.Kind {
		case nostrx.KindPollResponse:
			p := d.polls[id]
			if p == nil || e.PubKey == "" || p.ends > 0 && e.CreatedAt > p.ends {
				continue
			}
			k := voteKey{id, e.PubKey}
			if cur, ok := latest[k]; !ok || e.CreatedAt > cur.CreatedAt || e.CreatedAt == cur.CreatedAt && e.ID < cur.ID {
				latest[k] = e
			}
		case nostrx.KindZapReceipt:
			amount := e.FirstTagValue("amount")
			if amount == "" {
				var description nostrx.Event
				if json.Unmarshal([]byte(e.FirstTagValue("description")), &description) == nil {
					amount = description.FirstTagValue("amount")
				}
			}
			if msat, err := strconv.ParseInt(amount, 10, 64); err == nil && msat >= 1000 {
				a := d.activity[id]
				if msat/1000 <= (1<<63-1)-a.sats {
					a.sats += msat / 1000
				}
				d.activity[id] = a
			}
		}
	}
	for k, e := range latest {
		a := d.activity[k.poll]
		if a.counts == nil {
			a.counts = map[string]int{}
		}
		p := d.polls[k.poll]
		selected := map[string]bool{}
		for _, tag := range e.Tags {
			if len(tag) < 2 || tag[0] != "response" {
				continue
			}
			id := strings.TrimSpace(tag[1])
			if !selected[id] && slices.ContainsFunc(p.options, func(o pollOption) bool { return o.id == id }) {
				a.counts[id]++
				selected[id] = true
			}
			if !p.multiple {
				break
			}
		}
		if len(selected) > 0 {
			a.voters++
		}
		if k.author == viewer {
			a.mine = selected
		}
		d.activity[k.poll] = a
	}
}

type activityLoaded struct {
	request int
	events  []nostrx.Event
}

func (m *model) refreshActivity() tea.Cmd {
	fetch, ids := m.fetchActivity, m.current.activityIDs
	if fetch == nil || len(ids) == 0 || m.cancel == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(m.ctx, 7*time.Second)
	m.cancelActivity = cancel
	v, request := m.viewer, m.request
	return func() tea.Msg {
		defer cancel()
		events := fetch(ctx, v, ids, true)
		if len(events) == 0 {
			return nil
		}
		return activityLoaded{request, events}
	}
}

func (m *model) drawPoll(it item, w int, left string, p palette) {
	q := it.poll
	if q == nil {
		return
	}
	a := m.current.activity[it.event.ID]
	title := "[poll] single choice"
	if q.multiple {
		title = "[poll] multiple choice"
	}
	if q.ends > 0 {
		if q.ends < time.Now().Unix() {
			title += " · closed"
		} else {
			title += " · ends " + time.Unix(q.ends, 0).Format("Jan 2 15:04")
		}
	}
	m.lines = append(m.lines, left+p.accent.Render(ansi.Truncate(title, w, "…")))
	for _, opt := range q.options {
		mark := "  "
		if a.mine[opt.id] {
			mark = "* "
		}
		count := a.counts[opt.id]
		right := ""
		if a.voters > 0 {
			right = fmt.Sprintf(" %d", count)
			if w >= 32 {
				n := (count*10 + a.voters/2) / a.voters
				right = " " + p.highlight.Render(strings.Repeat("━", n)) + p.rail.Render(strings.Repeat("─", 10-n)) + right
			}
		}
		room := max(1, w-ansi.StringWidth(right)-2)
		lines := strings.Split(ansi.Hardwrap(opt.label, room, true), "\n")
		for i, line := range lines {
			if i == 0 {
				m.lines = append(m.lines, left+mark+padRight(line, room)+right)
			} else {
				m.lines = append(m.lines, left+"  "+line)
			}
		}
	}
	summary := countLabel(a.voters, "known voter", "known voters")
	if len(q.options) == 0 {
		summary = "Options unavailable"
	} else if len(a.mine) > 0 {
		summary += " · * your vote"
	}
	m.lines = append(m.lines, left+p.muted.Render(ansi.Truncate(summary, w, "…")))
}

type activityReader func(context.Context, httpx.Viewer, []string, bool) []nostrx.Event
