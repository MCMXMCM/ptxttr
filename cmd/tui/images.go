package main

import (
	"context"
	"fmt"
	"image"
	"net/http"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	lru "github.com/hashicorp/golang-lru/v2"
)

type pictureSlot struct {
	raw             string
	row, height     int
	x, width, index int
	avatar, cover   bool
}
type pictureResult struct {
	raw   string
	pic   image.Image
	retry time.Time
}
type gallery struct {
	urls  []string
	index int
	grid  bool
}

type pictures struct {
	support tea.ImageSupportMsg
	enabled bool
	client  *http.Client
	cache   *lru.Cache[string, pictureResult]
	loading map[string]context.CancelFunc
	slots   []pictureSlot
	full    *gallery
}

func newPictures(enabled bool) pictures {
	cache, _ := lru.New[string, pictureResult](12)
	return pictures{enabled: enabled, client: mediaClient(), cache: cache, loading: make(map[string]context.CancelFunc)}
}

func (m *model) showPicture(urls []string) {
	if len(urls) == 0 {
		m.message = "No supported image here."
		return
	}
	m.media.full = &gallery{urls: urls}
}

func (m *model) galleryKey(key string) tea.Cmd {
	gallery := m.media.full
	switch key {
	case "[", "pgup":
		gallery.index = max(0, gallery.index-6)
	case "]", "pgdown":
		gallery.index = min(len(gallery.urls)-1, gallery.index+6)
	case "home":
		gallery.index = 0
	case "end":
		gallery.index = len(gallery.urls) - 1
	case "tab", "g", "v":
		if len(gallery.urls) > 1 {
			gallery.grid = !gallery.grid
		}
	case "enter":
		if gallery.grid {
			gallery.grid = false
		} else {
			m.media.full = nil
		}
	case "q", "esc", "h", "backspace":
		m.media.full = nil
	case "i":
		m.media.full = nil
		m.media.enabled = false
		m.reflow()
	case "right", "j", "down", "l", "space", " ":
		gallery.index = (gallery.index + 1) % len(gallery.urls)
	case "left", "k", "up":
		gallery.index = (gallery.index + len(gallery.urls) - 1) % len(gallery.urls)
	}
	return nil
}

func (m *model) galleryWidth() int {
	return m.width - m.bodyLeft()
}

func (m *model) visiblePictures() []pictureSlot {
	if m.width < 28 || m.height < 10 || m.account || m.viewer.Pubkey == "" {
		return nil
	}
	if g := m.media.full; g != nil {
		if g.grid {
			start := g.index / 6 * 6
			end := min(len(g.urls), start+6)
			slots := imageGrid(g.urls[start:end], 1, 2, m.galleryWidth()-2, m.height-4)
			for i := range slots {
				slots[i].index += start
			}
			return slots
		}
		return []pictureSlot{{raw: g.urls[g.index], index: g.index, row: 1, height: m.height - 2, width: m.galleryWidth()}}
	}
	if !m.media.enabled {
		return nil
	}
	var slots []pictureSlot
	if portrait := m.authorPortrait(); portrait.raw != "" {
		slots = append(slots, portrait)
	}
	if m.draft != nil {
		return slots
	}
	for _, slot := range m.media.slots {
		slot.row += m.bodyTop() - m.current.scroll
		if slot.avatar && m.media.support.Protocol == tea.ImageProtocolHalfBlocks {
			continue
		}
		if slot.row < m.height-footerRows && slot.row+slot.height > m.bodyTop() {
			slots = append(slots, slot)
		}
	}
	return slots
}

// Only decode images intersecting the viewport. Keep the number of active
// fetches bounded even when the user scrolls faster than requests complete.
func (m *model) schedulePictures() tea.Cmd {
	p := &m.media
	if !p.enabled && p.full == nil && len(p.loading) == 0 {
		return nil
	}
	slots := m.visiblePictures()
	// A very tall viewport may hold more photos than the normal LRU.
	// Keep them resident while visible instead of endlessly fetching evictions.
	p.cache.Resize(max(12, len(slots)))
	for raw, cancel := range p.loading {
		if !slices.ContainsFunc(slots, func(s pictureSlot) bool { return s.raw == raw }) {
			cancel()
		}
	}
	var cmds []tea.Cmd
	for _, slot := range slots {
		if len(p.loading) >= 2 {
			break
		}
		raw := slot.raw
		if _, busy := p.loading[raw]; busy {
			continue
		}
		if prev, ok := p.cache.Get(raw); ok && (prev.pic != nil || time.Now().Before(prev.retry)) {
			continue
		}
		ctx, cancel := context.WithCancel(m.ctx)
		p.loading[raw] = cancel
		client := p.client
		cmds = append(cmds, func() tea.Msg {
			defer cancel()
			pic, err := fetchPicture(ctx, client, raw)
			result := pictureResult{raw: raw, pic: pic}
			if err != nil && ctx.Err() == nil {
				result.retry = time.Now().Add(time.Minute)
			}
			return result
		})
	}
	return tea.Batch(cmds...)
}

func (m *model) pictureStatus(raw string) string {
	if entry, ok := m.media.cache.Peek(raw); ok {
		if entry.pic != nil {
			return ""
		}
		return "Image unavailable"
	}
	return "Loading image…"
}

func (m *model) galleryView(p palette) []string {
	g := m.media.full
	lines := make([]string, m.height)
	lines[0] = p.author.Render(fmt.Sprintf("Image %d/%d", g.index+1, len(g.urls)))
	if g.grid {
		lines[0] += p.muted.Render(fmt.Sprintf("   Grid · %d/%d", g.index/6+1, (len(g.urls)+5)/6))
		keys := "←/→ select   Enter expand   Esc back"
		if len(g.urls) > 6 {
			keys += "   [ ] page"
		}
		if m.width < 40 {
			keys = "←/→  Enter expand  Esc back"
		}
		lines[m.height-1] = p.muted.Render(keys)
	} else {
		keys := "←/→ previous/next   g grid   Esc back"
		if len(g.urls) == 1 {
			keys = "Esc back"
		}
		if m.width < 40 && len(g.urls) > 1 {
			keys = "←/→ next  g grid  Esc back"
		}
		lines[m.height-1] = p.muted.Render(keys)
	}
	if proto := m.media.support.Protocol; proto != tea.ImageProtocolAuto {
		name := proto.String()
		if proto == tea.ImageProtocolHalfBlocks {
			name = "Text fallback"
		}
		if w := m.galleryWidth() - ansi.StringWidth(name); w > ansi.StringWidth(lines[0])+1 {
			lines[0] = padRight(lines[0], w) + p.muted.Render(name)
		}
	}
	m.tileLabels(lines, 0, p)
	return lines
}

// Both inline tiles and the gallery use coordinates relative to their panel.
func (m *model) drawPictures(view *tea.View, padding int) {
	clip := image.Rect(0, m.bodyTop(), m.width, m.height-footerRows)
	if m.media.full != nil {
		clip = image.Rect(padding, 1, m.width, m.height-1)
	}
	for _, slot := range m.visiblePictures() {
		entry, ok := m.media.cache.Peek(slot.raw)
		if !ok || entry.pic == nil {
			continue
		}
		fit := tea.FitContain
		if slot.avatar {
			fit = tea.FitCover
		} else if slot.cover && m.media.full == nil {
			// A small crop keeps inline mosaics even. For panoramas or tall
			// portraits, preserve the subject instead of showing a narrow slice.
			cellW, cellH := m.media.support.CellWidth, m.media.support.CellHeight
			if cellW < 1 || cellH < 1 {
				cellW, cellH = 10, 20
			}
			b := entry.pic.Bounds()
			ratio := float64(slot.width*cellW) * float64(b.Dy()) / (float64(slot.height*cellH) * float64(b.Dx()))
			if ratio >= 0.72 && ratio <= 1.4 {
				fit = tea.FitCover
			}
		}
		view.Images = append(view.Images, tea.Image{Image: entry.pic, X: padding + slot.x, Y: slot.row, Width: slot.width, Height: slot.height, Clip: &clip, Fit: fit})
	}
}

// Match the web grid. In sets of three or five the first image spans
// both rows. A one-cell gap separates adjacent photos.
func imageGrid(urls []string, x, y, w, h int) []pictureSlot {
	n := min(len(urls), 6)
	cols, rows := 1, 1
	if n >= 2 {
		cols = 2
	}
	if n >= 3 {
		rows = 2
	}
	if n >= 5 {
		cols = 3
	}
	slots := make([]pictureSlot, 0, n)
	tall := n == 3 || n == 5
	for i, raw := range urls[:n] {
		col, row := i%cols, i/cols
		if tall && i > 0 {
			col = 1 + (i-1)%(cols-1)
			row = (i - 1) / (cols - 1)
		}
		x0, x1 := col*(w+1)/cols, (col+1)*(w+1)/cols-1
		y0, y1 := row*(h+1)/rows, (row+1)*(h+1)/rows-1
		if tall && i == 0 {
			y1 = h
		}
		slots = append(slots, pictureSlot{raw: raw, index: i, x: x + x0, row: y + y0, width: x1 - x0, height: y1 - y0, cover: n > 1})
	}
	return slots
}

func putCells(line, text string, x int) string {
	left := ansi.Cut(line, 0, x)
	right := ansi.TruncateLeft(line, x+ansi.StringWidth(text), "")
	return padRight(left, x) + text + right
}

func (m *model) tileLabels(lines []string, top int, p palette) {
	for _, slot := range m.visiblePictures() {
		if slot.avatar {
			continue
		}
		if g := m.media.full; g != nil && g.grid {
			row := slot.row - 1
			label := fmt.Sprintf(" %d ", slot.index+1)
			if slot.index == g.index {
				label = p.accent.Render(fmt.Sprintf("▸ %d", slot.index+1))
			} else {
				label = p.muted.Render(label)
			}
			lines[row] = putCells(lines[row], label, slot.x)
		}
		if text := m.pictureStatus(slot.raw); text != "" {
			row := slot.row - top + slot.height/2
			if row < 0 || row >= len(lines) {
				continue
			}
			text = ansi.Truncate(text, slot.width, "…")
			x := slot.x + (slot.width-ansi.StringWidth(text))/2
			lines[row] = putCells(lines[row], p.muted.Render(text), x)
		}
	}
}

func (m *model) pictureClick(x, y int) tea.Cmd {
	for _, slot := range m.visiblePictures() {
		if x < slot.x || x >= slot.x+slot.width || y < slot.row || y >= slot.row+slot.height {
			continue
		}
		if g := m.media.full; g != nil {
			g.index = slot.index
			g.grid = false
			return nil
		}
		row := slot.row - m.bodyTop() + m.current.scroll
		it := m.current.items[m.atLine(row)]
		author, offset := it.author, 0
		for _, hit := range m.refHits {
			if row >= hit.first && row < hit.end {
				author, offset = hit.author, hit.offset
				break
			}
		}
		if slot.avatar {
			if author != "" {
				return m.navigate(route{screen: profile, key: author})
			}
			return nil
		}
		m.media.full = &gallery{urls: it.album(), index: offset + slot.index}
		return nil
	}
	return nil
}
