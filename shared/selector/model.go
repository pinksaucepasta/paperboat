package selector

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/junegunn/fzf/src/algo"
	"github.com/junegunn/fzf/src/util"
)

func init() {
	algo.Init("path")
}

type Item struct {
	ID          string
	Title       string
	Description string
	Search      string
	Group       string // heading above the first row of a group, shown while nothing is typed
	Action      bool
	Favorite    bool
	Hidden      bool // listed only once something is typed
	Ticks       bool // space ticks this row in place (Options.Cycle), Enter goes on
	Cycles      bool // Enter and ←/→ change this row in place (Options.Cycle)
}

type rankedMatch struct {
	index, class, score, start, length int
}

// columnGap separates a row's title from its description.
const columnGap = 3

// Model is the list behind a menu: its rows, the filter and the window that is on screen.
type Model struct {
	items         []Item
	typed         []Item // rows made from the typed text (Options.Typed), listed first
	primary       []string
	searchable    []string
	searchChars   []util.Chars
	matches       []rankedMatch
	workerMatches [][]rankedMatch
	workerSlabs   []*util.Slab
	visible       []int // indexes into items; -1-i is typed[i]
	filter        []rune
	selected      int
	moved         bool // the user put the selection where it is; a refresh keeps it there
	offset        int
	rows          int // lines the rows and their group headings may take
	grouped       bool
	titleWidth    int // widest title that has a description beside it
	rowWidth      int // widest title and description together
}

// NewModel sanitizes the items once; rendering and filtering then use them as they are.
func NewModel(items []Item, rows int) *Model {
	m := &Model{rows: max(1, rows)}
	m.SetItems(items)
	return m
}

func sanitizeItem(item Item) Item {
	item.Title, item.Description = SanitizeText(item.Title), SanitizeText(item.Description)
	item.Search, item.Group = SanitizeText(item.Search), SanitizeText(item.Group)
	return item
}

func titleWidth(item Item) int {
	if item.Favorite {
		return ansi.StringWidth(item.Title) + 2 // the marker
	}
	return ansi.StringWidth(item.Title)
}

// SetItems replaces the rows (sanitizing each once) and re-applies the filter. The
// per-row search buffers and the fzf slabs are reused, so a refresh allocates only
// for rows that are new.
func (m *Model) SetItems(items []Item) {
	m.items = slices.Grow(m.items[:0], len(items))
	m.primary, m.searchable = m.primary[:0], m.searchable[:0]
	m.searchChars = m.searchChars[:0]
	m.grouped, m.titleWidth, m.rowWidth = false, 0, 0
	for _, item := range items {
		item = sanitizeItem(item)
		search := strings.ToLower(strings.TrimSpace(strings.Join([]string{item.Title, item.Search, item.Description}, " ")))
		m.items = append(m.items, item)
		m.primary = append(m.primary, strings.ToLower(item.Title))
		m.searchable = append(m.searchable, search)
		m.searchChars = append(m.searchChars, util.ToChars([]byte(search)))
		m.grouped = m.grouped || item.Group != ""
		width := titleWidth(item)
		if item.Description != "" {
			m.titleWidth = max(m.titleWidth, width)
			width += columnGap + ansi.StringWidth(item.Description)
		}
		m.rowWidth = max(m.rowWidth, width)
	}
	m.applyFilter()
}

// SetTyped replaces the rows made from the typed text; SetFilter lists them.
func (m *Model) SetTyped(items []Item) {
	m.typed = m.typed[:0]
	for _, item := range items {
		m.typed = append(m.typed, sanitizeItem(item))
	}
}

// at returns the row at a position of the visible list.
func (m *Model) at(position int) Item {
	if index := m.visible[position]; index >= 0 {
		return m.items[index]
	}
	return m.typed[-1-m.visible[position]]
}

const maxFilterWorkers = 8

func (m *Model) applyFilter() {
	// A leading "/" starts a search, as in vim, less and k9s; the filter is always live here.
	query := strings.TrimPrefix(strings.ToLower(string(m.filter)), "/")
	m.visible = m.visible[:0]
	for index := range m.typed {
		m.visible = append(m.visible, -1-index)
	}
	if query == "" {
		for index := range m.items {
			if !m.items[index].Hidden {
				m.visible = append(m.visible, index)
			}
		}
	} else {
		pattern := []rune(query)
		m.matches = m.matches[:0]
		workerCount := min(max(1, runtime.GOMAXPROCS(0)), maxFilterWorkers, max(1, len(m.items)))
		for len(m.workerSlabs) < workerCount { // allocated on the first search, then kept
			m.workerSlabs = append(m.workerSlabs, util.MakeSlab(100*1024, 2048))
			m.workerMatches = append(m.workerMatches, nil)
		}
		var workers sync.WaitGroup
		for workerIndex := range workerCount {
			workers.Add(1)
			go func(workerIndex int) {
				defer workers.Done()
				matches := m.workerMatches[workerIndex][:0]
				for index := workerIndex; index < len(m.searchChars); index += workerCount {
					result, _ := algo.FuzzyMatchV2(false, false, true, &m.searchChars[index], pattern, false, m.workerSlabs[workerIndex])
					if result.Start >= 0 {
						matches = append(matches, rankedMatch{index: index, class: matchClass(m.primary[index], query), score: result.Score, start: result.Start, length: len(m.searchable[index])})
					}
				}
				m.workerMatches[workerIndex] = matches
			}(workerIndex)
		}
		workers.Wait()
		for _, matches := range m.workerMatches[:workerCount] {
			m.matches = append(m.matches, matches...)
		}
		slices.SortFunc(m.matches, func(a, b rankedMatch) int {
			if a.class != b.class {
				return a.class - b.class
			}
			if a.score != b.score {
				return b.score - a.score
			}
			if a.length != b.length {
				return a.length - b.length
			}
			if a.start != b.start {
				return a.start - b.start
			}
			return a.index - b.index
		})
		for _, match := range m.matches {
			m.visible = append(m.visible, match.index)
		}
	}
	m.selected = max(0, min(m.selected, len(m.visible)-1))
	m.ensureVisible()
}

func matchClass(primary, query string) int {
	normalized := strings.ReplaceAll(primary, "\\", "/")
	base := normalized
	if separator := strings.LastIndexByte(normalized, '/'); separator >= 0 {
		base = normalized[separator+1:]
	}
	if strings.HasPrefix(base, query) {
		return 0
	}
	if strings.Contains(base, query) {
		return 1
	}
	if strings.Contains(normalized, query) {
		return 2
	}
	return 3
}

// headed reports whether a group heading precedes the row at position when the window starts at offset.
func (m *Model) headed(position, offset int) bool {
	if !m.grouped || len(m.filter) > 0 {
		return false
	}
	group := m.at(position).Group
	return group != "" && (position == offset || m.at(position-1).Group != group)
}

// lineCount is the lines a row takes: its own, its heading, and a blank line before a heading that is not on top.
func (m *Model) lineCount(position, offset int) int {
	if !m.headed(position, offset) {
		return 1
	}
	if position == offset {
		return 2
	}
	return 3
}

// endFrom is the position after the last row that fits in a window starting at offset.
func (m *Model) endFrom(offset int) int {
	position, used := offset, 0
	for position < len(m.visible) {
		used += m.lineCount(position, offset)
		if used > m.rows && position > offset {
			break
		}
		position++
	}
	return position
}

func (m *Model) end() int { return m.endFrom(m.offset) }

func (m *Model) ensureVisible() {
	m.offset = max(0, min(m.offset, m.selected))
	if m.end() <= m.selected { // the selection is below the window: show it on the last line
		m.offset = m.selected
		for m.offset > 0 && m.endFrom(m.offset-1) > m.selected {
			m.offset--
		}
	}
	for m.offset > 0 && m.endFrom(m.offset-1) == len(m.visible) { // no empty lines below the list while rows hide above it
		m.offset--
	}
}

// Move moves the selection by delta rows and wraps around at both ends.
func (m *Model) Move(delta int) {
	if len(m.visible) == 0 {
		return
	}
	m.selected, m.moved = (m.selected+delta+len(m.visible))%len(m.visible), true
	m.ensureVisible()
}

// Page moves the selection by a screen and stops at the ends.
func (m *Model) Page(direction int) {
	if len(m.visible) == 0 {
		return
	}
	m.moved = true
	m.selected = max(0, min(m.selected+direction*max(1, m.end()-m.offset-1), len(m.visible)-1))
	m.ensureVisible()
}

func (m *Model) Type(r rune) {
	if r == 0 || unicode.IsControl(r) {
		return
	}
	m.SetFilter(string(m.filter) + string(r))
}

func (m *Model) Backspace() {
	if len(m.filter) > 0 {
		m.SetFilter(string(m.filter[:len(m.filter)-1]))
	}
}

func (m *Model) SetFilter(value string) {
	m.filter = []rune(value)
	m.selected, m.offset, m.moved = 0, 0, false
	m.applyFilter()
}

// Select moves the selection to the row with this ID, or to the first row when it is gone.
func (m *Model) Select(id string) {
	m.selected, m.offset = 0, 0
	for position := range m.visible {
		if m.at(position).ID == id {
			m.selected = position
			break
		}
	}
	m.ensureVisible()
}

func (m *Model) Selected() (Item, bool) {
	if len(m.visible) == 0 {
		return Item{}, false
	}
	return m.at(m.selected), true
}

func (m *Model) Filter() string { return string(m.filter) }
