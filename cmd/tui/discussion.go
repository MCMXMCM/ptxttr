package main

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
	"ptxt-nstr/internal/thread"
)

type noteRole uint8

const (
	card noteRole = iota
	parentReply
	focusReply
	directReply
	otherReply
	treeNote
)

type threadState struct {
	tree, above, others bool
	folded              map[string]bool
}

// The engine has already repaired parents and applied visibility rules.
// Index its preorder walk once. Each subtree occupies [index,end), so
// changing views or folding a branch never needs a second store/relay read.
type branch struct {
	note        item
	parent, end int
}

type discussion struct {
	branches []branch
	byID     map[string]int
	selected string
}

func threadDocument(data httpx.ThreadPageData) document {
	t := timeline{data.Profiles, data.ReferencedEvents, data.ReplyCounts, data.ReactionTotals, data.ReactionViewers}
	tree := &discussion{byID: make(map[string]int), selected: data.SelectedID}
	view := data.Thread
	add := func(e nostrx.Event, parent int, rails uint32) int {
		idx := len(tree.branches)
		it := t.note(e)
		it.branch = idx
		it.rails = rails
		if parent >= 0 {
			it.depth = tree.branches[parent].note.depth + 1
		}
		tree.byID[e.ID] = idx
		tree.branches = append(tree.branches, branch{note: it, parent: parent, end: idx + 1})
		return idx
	}
	var walk func([]thread.Node, int)
	walk = func(nodes []thread.Node, parent int) {
		base := tree.branches[parent].note
		for i, n := range nodes {
			if _, ok := tree.byID[n.Event.ID]; ok {
				continue
			}
			rails := base.rails
			if i < len(nodes)-1 {
				rails |= 1 << base.depth
			}
			child := add(n.Event, parent, rails)
			walk(n.Children, child)
			tree.branches[child].end = len(tree.branches)
		}
	}
	root, nodes := view.Root, view.Nodes
	if data.Tree.Root.ID != "" {
		root, nodes = &data.Tree.Root, data.Tree.Nodes
	}
	if root != nil && root.ID != "" {
		add(*root, -1, 0)
		walk(nodes, 0)
	}
	if tree.selected == "" && view.Selected != nil {
		tree.selected = view.Selected.ID
	}
	// During partial hydration the selected note may not be reachable from
	// the root yet. Preserve the known path rather than losing the open note.
	if _, ok := tree.byID[tree.selected]; !ok {
		parent := -1
		for _, ev := range data.TraversalPath {
			if idx, exists := tree.byID[ev.ID]; exists {
				parent = idx
				continue
			}
			parent = add(ev, parent, 0)
		}
		if ev := view.Selected; ev != nil {
			if _, exists := tree.byID[ev.ID]; !exists {
				parent = add(*ev, parent, 0)
			}
		}
		for parent >= 0 {
			tree.branches[parent].end = len(tree.branches)
			parent = tree.branches[parent].parent
		}
	}
	if len(tree.branches) > 0 {
		tree.branches[0].end = len(tree.branches)
	}
	d := document{discussion: tree}
	d.pagination(data.ReplyCursor, data.ReplyCursorID, data.HasMore)
	d.project(threadState{}, tree.selected)
	return d
}

func (d *document) project(state threadState, id string) {
	tree := d.discussion
	if tree == nil || len(tree.branches) == 0 {
		return
	}
	nodes := tree.branches
	selected, ok := tree.byID[id]
	if !ok {
		selected = tree.byID[tree.selected]
	}
	d.items = nil
	d.focus = 0
	show := func(idx int, role noteRole) {
		it := nodes[idx].note
		it.role = role
		if idx == selected {
			it.target = route{}
			d.focus = len(d.items)
		}
		it.folded = state.tree && state.folded[it.event.ID] && nodes[idx].end > idx+1
		d.items = append(d.items, it)
	}
	if state.tree {
		for i := 0; i < len(nodes); {
			show(i, treeNote)
			if d.items[len(d.items)-1].folded {
				i = nodes[i].end
			} else {
				i++
			}
		}
		return
	}
	parent := nodes[selected].parent
	if parent >= 0 {
		var path []int
		for p := parent; p >= 0; p = nodes[p].parent {
			path = append(path, p)
			if !state.above {
				break
			}
		}
		for i := len(path) - 1; i >= 0; i-- {
			show(path[i], parentReply)
		}
		show(selected, focusReply)
	} else {
		show(selected, card)
	}
	// Twitter-style view deliberately shows only direct children. Opening
	// one promotes it to the focus row beneath its immediate parent.
	for i := selected + 1; i < nodes[selected].end; i = nodes[i].end {
		show(i, directReply)
	}
	if state.others && parent >= 0 {
		for i := 1; i < nodes[0].end; i = nodes[i].end {
			if i != selected && i != parent && !(state.above && i < selected && selected < nodes[i].end) {
				show(i, otherReply)
			}
		}
	}
}

func sameItem(a, b item) bool {
	if a.event.ID != "" || b.event.ID != "" {
		return a.event.ID == b.event.ID
	}
	return a.target == b.target && a.author == b.author
}

func (m *model) threadKey(key string) {
	cur := &m.current
	tree := cur.discussion
	if tree == nil || len(cur.items) == 0 {
		return
	}
	previous := *cur
	it := m.selected()
	offset := cur.scroll - m.starts[cur.index]
	switch key {
	case "tab":
		cur.tree = !cur.tree
		m.preferTree = cur.tree
		if cur.tree {
			// Reveal the cursor even if its parent had previously been folded.
			for i := tree.branches[it.branch].parent; i >= 0; i = tree.branches[i].parent {
				delete(cur.folded, tree.branches[i].note.event.ID)
			}
		}
	case "z":
		if !cur.tree {
			m.message = "Tab switches to tree view."
			return
		}
		if tree.branches[it.branch].end == it.branch+1 {
			m.message = "No branch to fold."
			return
		}
		if cur.folded == nil {
			cur.folded = make(map[string]bool)
		}
		cur.folded[it.event.ID] = !cur.folded[it.event.ID]
	case "u":
		if cur.tree || cur.items[cur.focus].depth < 2 {
			m.message = "No earlier messages hidden."
			return
		}
		cur.above = !cur.above
	case "O":
		if cur.tree || cur.items[cur.focus].depth == 0 {
			m.message = "Open a reply to see other replies to the original post."
			return
		}
		cur.others = !cur.others
	}
	cur.project(cur.threadState, cur.key)
	cur.index = cur.focus
	found := false
	for i, candidate := range cur.items {
		if sameItem(candidate, it) {
			cur.index = i
			found = true
			break
		}
	}
	if key == "tab" && !cur.tree && !found {
		// A deep descendant has no direct row in the original linear view.
		// Recenter on that note from the same snapshot, retaining Back history.
		*cur = previous
		m.focusBranch(it)
		return
	}
	m.reflow()
	cur.scroll = m.starts[cur.index] + offset
	m.ensureVisible()
	if key == "u" && cur.above {
		m.selectIndex(0)
	}
	if key == "O" && cur.others {
		for i, row := range cur.items {
			if row.role == otherReply {
				m.selectIndex(i)
				return
			}
		}
		m.message = "No other replies to the original post."
	}
}

func (m *model) focusBranch(it item) {
	doc := m.current.document
	if it.event.ID != m.current.key || m.current.tree {
		m.push(route{screen: conversation, key: it.event.ID})
	}
	cur := &m.current
	cur.threadState = threadState{}
	doc.project(cur.threadState, it.event.ID)
	cur.document, cur.index, cur.ready, cur.scroll = doc, doc.focus, true, 0
	m.reflow()
}

func (m *model) openBranch(it item) tea.Cmd {
	if m.current.discussion == nil {
		return nil
	}
	m.focusBranch(it)
	return m.reload()
}

func (m *model) threadHints() string {
	cur := m.current
	if cur.discussion == nil || len(cur.items) == 0 {
		return ""
	}
	if cur.tree {
		return "Tab thread   z fold   Enter focus"
	}
	n := cur.items[cur.focus].depth
	hints := "Tab tree"
	if n > 1 {
		if cur.above {
			hints += "   u hide earlier"
		} else {
			hints += fmt.Sprintf("   u show %d above", n-1)
		}
	}
	if n > 0 {
		if cur.others {
			hints += "   O hide others"
		} else {
			hints += "   O other replies to OP"
		}
	}
	return hints
}
