package selector

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// chooserModel is one menu on screen: heading, rows, filter and footer around a Model.
type chooserModel struct {
	options       Options
	choices       *Model
	input         textinput.Model
	width         int
	height        int
	selected      Item
	confirmed     bool
	action        string
	canceled      bool
	interrupted   bool
	refreshFailed bool
	help          bool // the key list is open
	lastClickRow  int  // 1-based visible row of the last click, 0 for none
	lastClickAt   time.Time
	filterSeq     int  // latest scheduled debounced filter
	filterPending bool // the input changed but the filter has not run yet
	notice        string
	refused       string // Options.Problem, under the rows
}

// Lists longer than debounceAbove filter 50 ms after the last keystroke; shorter ones
// filter on every keystroke (well under a frame).
const (
	debounceAbove  = 500
	filterDebounce = 50 * time.Millisecond
)

// spinnerStep is how long one frame of the Busy spinner stays, in milliseconds.
const spinnerStep = 100

const doubleClickWindow = 500 * time.Millisecond

type filterDebounced struct{ seq int }
type chooserCanceled struct{}
type choicesRefreshTick struct{}
type choicesRefreshed struct {
	items []Item
	err   error
}

// lastSelected keeps a menu's cursor while its own action runs: a menu that reopens under the same
// title starts on the row that was used. Leaving the menu with Esc forgets it.
var lastSelected sync.Map // title -> item ID

func rememberSelection(title, id string) {
	if !ScreenActive() || title == "" {
		return
	}
	if id == "" {
		lastSelected.Delete(title)
		return
	}
	lastSelected.Store(title, id)
}

func newChooser(options Options) chooserModel {
	if options.Empty == "" {
		options.Empty = "Nothing here yet."
	}
	if options.Selected == "" && ScreenActive() {
		if id, ok := lastSelected.Load(options.Title); ok {
			options.Selected = id.(string)
		}
	}
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "type to filter"
	input.SetValue(options.Initial)
	input.Focus()
	model := chooserModel{options: options, refused: SanitizeText(options.Problem), choices: NewModel(options.Items, 8), input: input}
	model.resize(80, 24)
	model.filter(options.Initial)
	if options.Selected != "" {
		model.choices.Select(options.Selected)
	}
	return model
}

// filter applies the typed text: the rows made from it, then the matching ones.
func (m *chooserModel) filter(value string) {
	if m.options.Typed != nil {
		m.choices.SetTyped(m.options.Typed(value))
	}
	m.choices.SetFilter(value)
	m.filterPending = false
}

// flushFilter runs a pending debounced filter before anything acts on the list.
func (m *chooserModel) flushFilter() {
	if m.filterPending {
		m.filter(m.input.Value())
	}
}

func (m *chooserModel) resize(width, height int) {
	m.width, m.height = viewWidth(width), viewHeight(height)
	m.input.SetWidth(filterInputWidth(m.width))
	m.fit()
}

// fit gives the rows every line the heading, scroll hint, detail, filter and footer leave.
func (m *chooserModel) fit() {
	m.choices.rows = max(1, m.height-2-len(m.top())-2-m.detailLines()) // the two scroll hint lines
	m.choices.ensureVisible()
}

func (m chooserModel) refreshTick() tea.Cmd {
	if m.options.Refresh == nil {
		return nil
	}
	every := m.options.RefreshEvery
	if every < 0 {
		return nil
	}
	if every == 0 {
		every = 5 * time.Second
	}
	return func() tea.Msg {
		timer := time.NewTimer(every)
		defer timer.Stop()
		select {
		case <-timer.C:
			return choicesRefreshTick{}
		case <-m.options.Context.Done():
			return nil
		}
	}
}

func (m chooserModel) refresh() tea.Msg {
	ctx, cancel := context.WithTimeout(m.options.Context, 15*time.Second)
	defer cancel()
	var items []Item
	err := loadingWork(ctx, func(ctx context.Context) error {
		var refreshErr error
		items, refreshErr = m.options.Refresh(ctx)
		return refreshErr
	})
	return choicesRefreshed{items: items, err: err}
}

func (m chooserModel) Init() tea.Cmd {
	var cancellation, fade tea.Cmd
	if m.options.Context != nil {
		cancellation = func() tea.Msg { <-m.options.Context.Done(); return chooserCanceled{} }
	}
	if m.notice != "" {
		fade = tea.Tick(noticeLifetime, func(time.Time) tea.Msg { return noticeExpired{} })
	}
	refresh := m.refreshTick()
	if m.options.Refresh != nil && m.options.RefreshNow {
		refresh = m.refresh
	}
	return tea.Batch(RequestBackground(), textinput.Blink, refresh, cancellation, fade)
}

func (m chooserModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message.(type) {
	case tea.PasteMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseWheelMsg:
		if m.tooSmall() {
			return m, nil
		}
		m.help = false
	}
	switch message := message.(type) {
	case chooserCanceled:
		return m, tea.Quit
	case noticeExpired:
		m.notice = ""
	case filterDebounced:
		if message.seq == m.filterSeq {
			m.flushFilter()
		}
	case choicesRefreshTick:
		if m.options.Refresh != nil {
			return m, m.refresh
		}
	case choicesRefreshed:
		m.refreshed(message)
		return m, m.refreshTick()
	case tea.BackgroundColorMsg:
		ObserveBackground(message)
	case tea.WindowSizeMsg:
		if message.Width > 0 && message.Height > 0 { // some ptys report no size: keep the last known one
			m.resize(message.Width, message.Height)
		}
	case tea.KeyPressMsg:
		return m.pressed(message)
	case tea.PasteMsg:
		return m.typed(message)
	case tea.MouseClickMsg:
		return m.clicked(message)
	case tea.MouseMotionMsg:
		if index, ok := m.itemAtRow(message.Y); ok {
			m.choices.selected, m.choices.moved = index, true
			m.choices.ensureVisible()
		}
	case tea.MouseWheelMsg:
		switch message.Button {
		case tea.MouseWheelUp:
			m.choices.Move(-1)
		case tea.MouseWheelDown:
			m.choices.Move(1)
		}
	}
	return m, nil
}

func (m *chooserModel) refreshed(message choicesRefreshed) {
	if message.err != nil {
		if !m.refreshFailed {
			observeFailure(m.options.Context, message.err)
		}
		m.refreshFailed = true
		m.fit()
		return
	}
	m.refreshFailed = false
	if m.options.FreshSubtitle != nil {
		m.options.Subtitle = SanitizeText(m.options.FreshSubtitle())
	}
	m.setItems(message.items)
}

// setItems replaces the rows and keeps the cursor on its row once the user moved it there.
func (m *chooserModel) setItems(items []Item) {
	selected, _ := m.choices.Selected()
	moved := m.choices.moved
	m.choices.SetItems(items)
	if !moved {
		selected.ID = m.options.Selected
	}
	m.choices.Select(selected.ID)
	m.choices.moved = moved
	m.fit()
}

func (m chooserModel) confirm(item Item, action string) (tea.Model, tea.Cmd) {
	m.selected, m.action, m.confirmed = item, action, true
	return m, tea.Quit
}

func (m *chooserModel) cycle(item Item, delta int) {
	m.choices.moved = true
	m.setItems(m.options.Cycle(item.ID, delta))
}

func (m chooserModel) pressed(message tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	pressed := message.String()
	m.notice, m.refused = "", ""
	// Ctrl+C remains an unconditional interrupt even when a caller or a
	// preference maps another action to the same key.
	if pressed == "ctrl+c" {
		m.interrupted = true
		return m, tea.Quit
	}
	if m.help { // any key closes the key list
		m.help = false
		return m, nil
	}
	if KeyMatches(m.options.Context, "back", pressed) {
		if m.input.Value() != "" && !m.tooSmall() {
			m.input.SetValue("")
			m.filter("")
			return m, nil
		}
		m.canceled = true
		return m, tea.Quit
	}
	if m.tooSmall() {
		return m, nil // never select or type into a menu that cannot be read
	}
	item, ok := m.choices.Selected()
	if ok && item.Cycles && (pressed == "left" || pressed == "right") {
		m.cycle(item, map[string]int{"left": -1, "right": 1}[pressed])
		return m, nil
	}
	if ok && item.Ticks && pressed == "space" {
		m.cycle(item, 1)
		return m, nil
	}
	if KeyMatches(m.options.Context, "select", pressed) {
		m.flushFilter()
		if item, ok = m.choices.Selected(); ok && item.Cycles {
			m.cycle(item, 1)
			return m, nil
		} else if ok {
			return m.confirm(item, "")
		}
		return m, nil
	}
	for _, extra := range m.options.Keys {
		if extra.Key == pressed {
			m.flushFilter()
			if item, ok = m.choices.Selected(); extra.Row && !ok {
				return m, nil
			}
			return m.confirm(item, extra.Action)
		}
	}
	switch {
	case pressed == "?" && m.input.Value() == "":
		m.help = true
	case KeyMatches(m.options.Context, "up", pressed):
		m.flushFilter()
		m.choices.Move(-1)
	case KeyMatches(m.options.Context, "down", pressed):
		m.flushFilter()
		m.choices.Move(1)
	case pressed == "pgup":
		m.choices.Page(-1)
	case pressed == "pgdown":
		m.choices.Page(1)
	default:
		return m.typed(message)
	}
	return m, nil
}

func (m chooserModel) clicked(message tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if message.Button != tea.MouseLeft {
		return m, nil
	}
	if m.options.HeaderAction != "" && message.Y < len(m.header()) {
		return m.confirm(Item{}, m.options.HeaderAction)
	}
	index, ok := m.itemAtRow(message.Y)
	if !ok {
		return m, nil
	}
	// A click moves the selection; only a second click on the same row
	// confirms, so a stray click never opens or runs anything.
	doubleClick := m.lastClickRow == index+1 && time.Since(m.lastClickAt) <= doubleClickWindow
	m.choices.selected, m.choices.moved = index, true
	m.lastClickRow, m.lastClickAt = index+1, time.Now()
	item, _ := m.choices.Selected()
	switch {
	case !doubleClick:
	case item.Cycles || item.Ticks:
		m.cycle(item, 1)
	default:
		return m.confirm(item, "")
	}
	return m, nil
}

// typed feeds typed or pasted text to the filter input.
func (m chooserModel) typed(message tea.Msg) (tea.Model, tea.Cmd) {
	var command tea.Cmd
	before := m.input.Value()
	m.input, command = m.input.Update(message)
	value := SanitizeText(m.input.Value())
	if value != m.input.Value() {
		m.input.SetValue(value)
	}
	if value == before {
		return m, command // a cursor key: the list and its selection stay
	}
	if len(m.choices.items) > debounceAbove {
		m.filterSeq++
		m.filterPending = true
		seq := m.filterSeq
		return m, tea.Batch(command, tea.Tick(filterDebounce, func(time.Time) tea.Msg { return filterDebounced{seq} }))
	}
	m.filter(value)
	return m, command
}

func (m chooserModel) itemAtRow(row int) (int, bool) {
	line := len(m.top()) + 1 // the scroll hint line
	for position := m.choices.offset; position < m.choices.end(); position++ {
		line += m.choices.lineCount(position, m.choices.offset)
		if row == line-1 {
			return position, true
		}
	}
	return 0, false
}

func (m chooserModel) View() tea.View { return NewView(m.options.Context, m.render()) }

// tallScreen is the first height with room for a header of several lines above the rows of a full menu; a lower one has it above a
// menu that still fits.
const tallScreen = 28

func (m chooserModel) tall() bool {
	rows, groups := len(m.choices.items), map[string]bool{}
	for _, item := range m.choices.items {
		groups[item.Group] = true
	}
	// A heading and a blank line for each group, the hints above and below the rows, the filter, the footer and a title with its lines.
	return m.height >= tallScreen || rows+2*len(groups)+strings.Count(m.options.Header, "\n")+1+8 <= m.height
}

func (m chooserModel) header() []string {
	header := m.options.Header
	if m.options.ShortHeader != "" && (!m.tall() || !UTF8Locale(os.Getenv)) {
		header = m.options.ShortHeader
	}
	if header == "" {
		return nil
	}
	return strings.Split(header, "\n")
}

// top is everything above the rows: the header, the title (wrapped, so a link stays whole) and the subtitle.
func (m chooserModel) top() []string {
	styles := stylesForContext(m.options.Context)
	var lines []string
	for _, line := range m.header() {
		if line = truncateLine(line, m.width); m.options.Title != "" { // it stands above a question, not at the top of the home screen
			line = styles.help.Render(line)
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 && m.options.Title != "" {
		lines = append(lines, "")
	}
	if m.options.Title != "" {
		lines = append(lines, wrapStyled(styles.title.Render, m.options.Title, m.width, 4)...)
	}
	subtitle := m.options.Subtitle
	if m.refreshFailed {
		subtitle = strings.TrimPrefix(subtitle+" · Couldn't refresh; showing the last known state", " · ")
	}
	if subtitle != "" {
		lines = append(lines, wrapStyled(styles.subtitle.Render, subtitle, m.width, 3)...)
	}
	return append(lines, m.listed()...)
}

// listed is Options.Lines, as many as leave the rows their room.
func (m chooserModel) listed() []string {
	all := m.options.Lines
	shown := len(all)
	if room := min(12, max(3, m.height-len(m.choices.items)-8)); shown > room {
		shown = room - 1
	}
	styles := stylesForContext(m.options.Context)
	var lines []string
	for _, line := range all[:shown] {
		lines = append(lines, styles.subtitle.Render(truncateLine(SanitizeText(line), m.width)))
	}
	if more := len(all) - shown; more > 0 {
		lines = append(lines, styles.subtitle.Render(truncateLine(fmt.Sprintf("and %d more", more), m.width)))
	}
	return lines
}

func wrapStyled(render func(...string) string, text string, width, limit int) []string {
	lines := strings.Split(ansi.Wrap(text, width, ""), "\n")
	if len(lines) > limit {
		lines = append(lines[:limit-1], truncateLine(strings.Join(lines[limit-1:], " "), width))
	}
	for index, line := range lines {
		lines[index] = render(line)
	}
	return lines
}

// singleColumnWidth is the narrowest screen with titles and descriptions side by side.
const singleColumnWidth = 40

// rowWidths are the title and description columns; one long title may not push every description off the line.
func (m chooserModel) rowWidths() (title, description int) {
	available := max(1, m.width-3)
	if isCompact(m.options.Context) || m.width < singleColumnWidth || m.choices.titleWidth == 0 {
		return available, 0
	}
	title = m.choices.titleWidth
	if m.choices.rowWidth > available {
		title = min(title, available*2/5)
	}
	return title, max(0, available-title-columnGap)
}

// detailLines is the room under the rows for the whole text of a selected row that does not fit its line.
func (m chooserModel) detailLines() int {
	available := max(1, m.width-3)
	if m.height < 14 || isCompact(m.options.Context) || m.choices.rowWidth <= available {
		return 0
	}
	return 2
}

func (m chooserModel) detail() []string {
	room := m.detailLines()
	if room == 0 {
		return nil
	}
	lines := make([]string, room)
	item, ok := m.choices.Selected()
	title, description := m.rowWidths()
	if !ok || (titleWidth(item) <= title && ansi.StringWidth(item.Description) <= description) {
		return lines
	}
	text := item.Title
	if item.Description != "" {
		text += "  " + item.Description
	}
	copy(lines, wrapStyled(stylesForContext(m.options.Context).subtitle.Render, text, max(1, m.width-1), room))
	return lines
}

func (m chooserModel) row(item Item, active bool, titleRoom, detailRoom int) string {
	styles := stylesForContext(m.options.Context)
	bar, previous, next := "|", "<", ">" // ASCII off UTF-8
	if UTF8Locale(os.Getenv) {
		bar, previous, next = "│", "‹", "›"
	}
	// A left bar plus accent text marks the selection (NO_COLOR keeps the bar and bold).
	gutter := "   "
	if active {
		gutter = " " + styles.bar.Render(bar) + " "
	}
	if item.Description == "" {
		titleRoom = max(1, m.width-3)
	}
	marker := ""
	if item.Favorite {
		marker = " " + styles.favoriteMarker.Render("◆")
	}
	name := truncateLine(item.Title, max(1, titleRoom-ansi.StringWidth(marker)))
	padding := max(0, titleRoom-ansi.StringWidth(name)-ansi.StringWidth(marker)) + columnGap
	detail := item.Description
	if active && item.Cycles {
		detail = previous + " " + detail + " " + next
	}
	detail = truncateLine(detail, detailRoom)
	switch {
	case active:
		name, detail = styles.selected.Render(name), styles.selectedDetail.Render(detail)
	case item.Action:
		name, detail = styles.action.Render(name), styles.subtitle.Render(detail)
	case item.Favorite:
		name, detail = styles.favorite.Render(name), styles.subtitle.Render(detail)
	default:
		detail = styles.subtitle.Render(detail)
	}
	if item.Description == "" || detailRoom == 0 {
		return gutter + name + marker
	}
	return gutter + name + marker + strings.Repeat(" ", padding) + detail
}

// body is the scroll hint, the rows with their group headings, and the hint for the rows below.
func (m chooserModel) body() []string {
	styles := stylesForContext(m.options.Context)
	up, down := "^", "v"
	if UTF8Locale(os.Getenv) {
		up, down = "↑", "↓"
	}
	lines := []string{""}
	if m.choices.offset > 0 {
		lines[0] = styles.subtitle.Render(fmt.Sprintf(" %s %d more", up, m.choices.offset))
	}
	busy := ""
	if m.options.Busy != nil {
		busy = SanitizeText(m.options.Busy())
	}
	if busy != "" && m.choices.offset == 0 {
		frames := SpinnerFrames(os.Getenv)
		frame := frames[int(time.Now().UnixMilli()/spinnerStep)%len(frames)]
		lines[0] = truncateLine(" "+styles.accent.Render(frame)+" "+styles.subtitle.Render(busy), m.width)
	}
	if len(m.choices.visible) == 0 {
		if busy != "" && m.choices.Filter() == "" {
			return lines
		}
		empty := m.options.Empty
		if m.choices.Filter() != "" {
			empty = "Nothing matches “" + m.choices.Filter() + "”."
			if !UTF8Locale(os.Getenv) {
				empty = "Nothing matches \"" + m.choices.Filter() + "\"."
			}
		}
		for _, line := range strings.Split(ansi.Wrap(empty, max(1, m.width-3), ""), "\n") {
			lines = append(lines, "   "+styles.subtitle.Render(line))
		}
		return lines
	}
	titleRoom, detailRoom := m.rowWidths()
	end := m.choices.end()
	for position := m.choices.offset; position < end; position++ {
		item := m.choices.at(position)
		if m.choices.headed(position, m.choices.offset) {
			if position > m.choices.offset {
				lines = append(lines, "")
			}
			lines = append(lines, " "+styles.subtitle.Render(truncateLine(item.Group, max(1, m.width-1))))
		}
		lines = append(lines, m.row(item, position == m.choices.selected, titleRoom, detailRoom))
	}
	if hidden := len(m.choices.visible) - end; hidden > 0 {
		lines = append(lines, styles.subtitle.Render(fmt.Sprintf(" %s %d more", down, hidden)))
	}
	return lines
}

// bindings are the menu's own keys in footer order: Enter, the extra keys, ?, Esc. Without a row there is no Enter.
func (m chooserModel) bindings() (enter, extra []key.Binding, help, back key.Binding) {
	ctx := m.options.Context
	desc := func(value, fallback string) string {
		if value == "" {
			return fallback
		}
		return value
	}
	item, selected := m.choices.Selected()
	if selected {
		enter = []key.Binding{Binding(ctx, "select", desc(m.options.Select, "select"))}
	}
	if item.Ticks {
		extra = append(extra, Hint("Space", "tick", "space"))
	}
	if item.Cycles {
		label := "←/→"
		if !UTF8Locale(os.Getenv) {
			label = "Left/Right"
		}
		enter = []key.Binding{Hint(label, "change", "left", "right")}
	}
	for _, extraKey := range m.options.Keys {
		if extraKey.Desc != "" && (selected || !extraKey.Row) {
			extra = append(extra, Hint(keyLabel(extraKey.Key), extraKey.Desc, extraKey.Key))
		}
	}
	back = Binding(ctx, "back", desc(m.options.Back, "back"))
	if m.choices.Filter() != "" {
		back = Binding(ctx, "back", "clear")
	}
	return enter, extra, Hint("?", "keys", "?"), back
}

// footer names Enter, ? and Esc at every width and drops the extra keys, last first, when they do not fit.
func (m chooserModel) footer() string {
	enter, extra, help, back := m.bindings()
	for count := len(extra); ; count-- {
		keys := slices.Concat(enter, extra[:count])
		line := Footer(0, append(keys, help, back)...)
		if ansi.StringWidth(line) <= m.width {
			return line
		}
		if count == 0 { // the narrowest menu keeps the ? without its word
			return truncateLine(Footer(0, append(enter, Hint("?", "", "?"), back)...), m.width)
		}
	}
}

// keyList is the ? overlay: every key that works in this menu.
func (m chooserModel) keyList() []string {
	ctx := m.options.Context
	styles := stylesForContext(ctx)
	enter, extra, _, back := m.bindings()
	keys := append(slices.Concat(enter, extra), Move(ctx, "move"), Hint("PgUp/PgDn", "move a screen", "pgup"), Hint("type", "filter the list; / also starts a filter", "/"),
		back, Binding(ctx, "interrupt", "leave Paperboat"))
	if NewView(ctx, "").MouseMode != tea.MouseModeNone {
		keys = append(keys, Hint("mouse", "click selects, a second click opens; Shift+drag copies text", "mouse"))
	}
	wide := 0
	for _, binding := range keys {
		wide = max(wide, ansi.StringWidth(binding.Help().Key))
	}
	lines := []string{styles.title.Render("Keys"), ""}
	for _, binding := range keys {
		help := binding.Help()
		lines = append(lines, truncateLine("   "+help.Key+strings.Repeat(" ", wide-ansi.StringWidth(help.Key)+columnGap)+styles.subtitle.Render(help.Desc), m.width))
	}
	return lines
}

func (m chooserModel) render() string {
	lineWidth, height := viewWidth(m.width), viewHeight(m.height)
	m.width, m.height = lineWidth, height
	styles := stylesForContext(m.options.Context)
	if m.tooSmall() {
		return styles.help.Render(truncateLine("Enlarge terminal to use this menu; Esc goes back", lineWidth))
	}
	body, detail := append(m.top(), m.body()...), m.detail()
	if m.refused != "" {
		detail = append([]string{""}, wrapStyled(styles.error.Render, m.refused, max(1, lineWidth-1), 3)...)
	}
	footer := styles.help.Render(m.footer())
	if m.help {
		body, detail = m.keyList(), nil
		footer = styles.help.Render(truncateLine("Press any key to go back", lineWidth))
	}
	limit := max(0, height-2-len(detail))
	if len(body) > limit {
		body = body[:limit]
	}
	for len(body) < limit {
		body = append(body, "")
	}
	filterLine := truncateLine("Filter  "+m.input.View(), max(1, lineWidth-2))
	filterLine += strings.Repeat(" ", max(0, lineWidth-2-ansi.StringWidth(filterLine)))
	if m.notice != "" {
		footer = styles.accent.Bold(true).Render(truncateLine(m.notice, lineWidth))
	}
	return strings.Join(append(append(body, detail...), styles.filter.Render(filterLine), footer), "\n")
}

func viewWidth(width int) int {
	return max(1, width)
}

func viewHeight(height int) int {
	return max(1, height)
}

// minWidth and minHeight are the smallest terminal a menu can be read and used in.
const (
	minWidth  = 24
	minHeight = 5
)

func (m chooserModel) tooSmall() bool { return m.width < minWidth || m.height < minHeight }

func truncateLine(value string, width int) string {
	if width <= 0 {
		return ""
	}
	tail := "..."
	if width <= len(tail) {
		tail = "" // an ellipsis must never be wider than the screen
	}
	return ansi.Truncate(value, width, tail)
}

func filterInputWidth(width int) int {
	return max(1, width-2-ansi.StringWidth("Filter  ")-3) // textinput adds "> " and the cursor
}

// RenderFrame draws one menu frame without a terminal, so packages that build menus can
// pin them in golden tests.
func RenderFrame(options Options, width, height int) string {
	model := newChooser(options)
	model.resize(width, height)
	return model.render()
}
