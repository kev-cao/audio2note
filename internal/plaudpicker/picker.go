// Package plaudpicker renders an interactive TUI for selecting one or more
// recordings from a user's Plaud library. Recordings load one page at a time:
// the first page paints immediately and left/right fetch adjacent pages on
// demand. Starting a search loads the whole library so the filter spans it.
package plaudpicker

import (
	"audio2note/internal/plaud"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// errEmptyLibrary is returned from Pick when the library has no recordings.
var errEmptyLibrary = errors.New("plaud library is empty")

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("15")).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("12")).
			Padding(0, 2)

	selectedPrefixStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("12")).
				Bold(true)

	selectedNameStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("15")).
				Bold(true)

	pickedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("11")).
			Bold(true)

	nameStyle = lipgloss.NewStyle()

	idStyle = lipgloss.NewStyle().
		Faint(true)

	durationStyle = lipgloss.NewStyle().
			Faint(true).
			Italic(true)

	hasTranscriptStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("10")).
				Faint(true)
)

type item struct {
	file plaud.File
	// rank is the 1-based position in the user's ordered selection, or 0 if
	// not selected. The model rewrites these whenever the selection changes.
	rank int
}

func (i item) FilterValue() string { return i.file.Filename }

type delegate struct{}

func (delegate) Height() int                             { return 1 }
func (delegate) Spacing() int                            { return 0 }
func (delegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

func (delegate) Render(w io.Writer, m list.Model, index int, listItem list.Item) {
	it, ok := listItem.(item)
	if !ok {
		return
	}

	cursor := index == m.Index()

	var prefix string
	switch {
	case it.rank > 0 && cursor:
		prefix = pickedStyle.Render(fmt.Sprintf("▶[%d] ", it.rank))
	case it.rank > 0:
		prefix = pickedStyle.Render(fmt.Sprintf(" [%d] ", it.rank))
	case cursor:
		prefix = selectedPrefixStyle.Render("▶    ")
	default:
		prefix = "     "
	}

	name := nameStyle.Render(it.file.Filename)
	if cursor {
		name = selectedNameStyle.Render(it.file.Filename)
	}

	idShort := string(it.file.ID)
	if len(idShort) > 8 {
		idShort = idShort[:8] + "…"
	}

	dur := it.file.Duration.Round(time.Second).String()

	line := fmt.Sprintf("%s%s  %s  %s",
		prefix,
		name,
		idStyle.Render("("+idShort+")"),
		durationStyle.Render(dur),
	)
	if it.file.HasTranscript {
		line += "  " + hasTranscriptStyle.Render("✓ transcript")
	}
	fmt.Fprint(w, line)
}

// pageState is one fetched page: its files plus the cursor that fetches the
// following page ("" when it is the last page).
type pageState struct {
	nextCursor string
	files      []plaud.File
}

type model struct {
	ctx    context.Context
	client plaud.Client

	list list.Model
	// title is the heading drawn in the bordered box above the list.
	title string
	// width/height are the last known terminal size, used to resize the list
	// below the title box.
	width, height int

	// pages holds every page fetched so far, in order, so left/right redisplay
	// without refetching. pageIdx is the one currently shown.
	pages   []pageState
	pageIdx int

	// seen accumulates every file across visited pages (and the load-all) so a
	// final selection can be mapped from ID back to File.
	seen map[plaud.ID]plaud.File
	// pickedIDs is the ordered selection (recording IDs in toggle order),
	// stored by ID so it survives page switches and the list's filter cycles.
	pickedIDs []plaud.ID

	loading bool
	// allLoaded is set once the whole library has been pulled in for searching;
	// after that the bubbles list owns filtering and internal pagination.
	allLoaded bool

	confirmed bool
	err       error
}

// pageLoadedMsg carries the result of a ListPage call.
type pageLoadedMsg struct {
	nextCursor string
	files      []plaud.File
}

// allLoadedMsg carries the result of the load-everything ListFiles call.
type allLoadedMsg struct{ files []plaud.File }

type errMsg struct{ err error }

func (m model) fetchPageCmd(cursor string) tea.Cmd {
	return func() tea.Msg {
		files, next, err := m.client.ListPage(m.ctx, cursor)
		if err != nil {
			return errMsg{err}
		}
		return pageLoadedMsg{nextCursor: next, files: files}
	}
}

func (m model) loadAllCmd() tea.Cmd {
	return func() tea.Msg {
		files, err := m.client.ListFiles(m.ctx)
		if err != nil {
			return errMsg{err}
		}
		return allLoadedMsg{files: files}
	}
}

func (m model) Init() tea.Cmd { return m.fetchPageCmd("") }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetSize(msg.Width, msg.Height-m.chromeHeight())
		return m, nil

	case errMsg:
		m.err = msg.err
		return m, tea.Quit

	case pageLoadedMsg:
		m.loading = false
		m.pages = append(m.pages, pageState{nextCursor: msg.nextCursor, files: msg.files})
		m.pageIdx = len(m.pages) - 1
		for _, f := range msg.files {
			m.seen[f.ID] = f
		}
		if len(m.seen) == 0 && msg.nextCursor == "" {
			m.err = errEmptyLibrary
			return m, tea.Quit
		}
		m.showPage(m.pageIdx)
		m.updateTitle()
		return m, nil

	case allLoadedMsg:
		m.loading = false
		m.allLoaded = true
		for _, f := range msg.files {
			m.seen[f.ID] = f
		}
		m.setItems(msg.files)
		m.updateTitle()
		// Now that every recording is loaded, enter filter mode by replaying a
		// "/" into the list.
		return m, func() tea.Msg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}} }

	case tea.KeyMsg:
		// Only intercept when the user isn't typing into the filter input.
		if m.list.FilterState() != list.Filtering {
			switch msg.String() {
			case " ":
				if it, ok := m.list.SelectedItem().(item); ok {
					m.pickedIDs = toggleID(m.pickedIDs, it.file.ID)
					m.refreshRanks()
				}
				return m, nil
			case "enter":
				// Plain Enter with no explicit picks falls back to "select the
				// current row" so single-file flow stays one keystroke.
				if len(m.pickedIDs) == 0 {
					if it, ok := m.list.SelectedItem().(item); ok {
						m.pickedIDs = []plaud.ID{it.file.ID}
					}
				}
				if len(m.pickedIDs) > 0 {
					m.confirmed = true
					return m, tea.Quit
				}
				return m, nil
			case "right", "l":
				if !m.allLoaded {
					return m, m.nextPage()
				}
			case "left", "h":
				if !m.allLoaded {
					return m, m.prevPage()
				}
			case "/":
				// Searching needs the whole library; pull it in first, then let
				// the replayed "/" (from allLoadedMsg) open the filter.
				if !m.allLoaded {
					if !m.loading {
						m.loading = true
						m.updateTitle()
						return m, m.loadAllCmd()
					}
					return m, nil
				}
			}
		}
	}
	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m model) View() string {
	if m.err != nil {
		return ""
	}
	return lipgloss.JoinVertical(lipgloss.Left, m.titleBox(), m.list.View())
}

// titleBox renders the bordered heading drawn above the list.
func (m model) titleBox() string { return titleStyle.Render(m.title) }

// chromeHeight is the number of rows the title box occupies, subtracted from the
// terminal height when sizing the list.
func (m model) chromeHeight() int { return lipgloss.Height(m.titleBox()) }

// nextPage shows the next cached page, or fetches it when the current page is
// the last one loaded and more exist.
func (m *model) nextPage() tea.Cmd {
	if len(m.pages) == 0 {
		return nil
	}
	if m.pageIdx+1 < len(m.pages) {
		m.pageIdx++
		m.showPage(m.pageIdx)
		m.updateTitle()
		return nil
	}
	if cur := m.pages[m.pageIdx]; cur.nextCursor != "" && !m.loading {
		m.loading = true
		m.updateTitle()
		return m.fetchPageCmd(cur.nextCursor)
	}
	return nil
}

// prevPage shows the previous cached page, if any.
func (m *model) prevPage() tea.Cmd {
	if m.pageIdx > 0 {
		m.pageIdx--
		m.showPage(m.pageIdx)
		m.updateTitle()
	}
	return nil
}

func (m *model) showPage(idx int) { m.setItems(m.pages[idx].files) }

// setItems replaces the visible list with files, re-applying selection marks
// and moving the cursor to the top.
func (m *model) setItems(files []plaud.File) {
	items := make([]list.Item, len(files))
	for i, f := range files {
		items[i] = item{file: f}
	}
	m.list.SetItems(items)
	m.refreshRanks()
	m.list.Select(0)
}

func (m *model) updateTitle() {
	switch {
	case m.loading:
		m.title = "Loading…"
	case m.allLoaded:
		m.title = "Pick Plaud recording(s)"
	default:
		title := fmt.Sprintf("Pick Plaud recording(s) · page %d", m.pageIdx+1)
		if len(m.pages) > 0 && m.pages[m.pageIdx].nextCursor != "" {
			title += " →"
		}
		m.title = title
	}
}

// refreshRanks rewrites the rank on each visible item to match its position in
// pickedIDs (1-based) or 0 if not picked, so the delegate renders the right [N]
// marker after a selection change or page switch.
func (m *model) refreshRanks() {
	ranks := make(map[plaud.ID]int, len(m.pickedIDs))
	for i, id := range m.pickedIDs {
		ranks[id] = i + 1
	}
	items := m.list.Items()
	for i, li := range items {
		it, ok := li.(item)
		if !ok {
			continue
		}
		it.rank = ranks[it.file.ID]
		items[i] = it
	}
	m.list.SetItems(items)
}

// toggleID adds id to ids if absent, or removes it if present.
func toggleID(ids []plaud.ID, id plaud.ID) []plaud.ID {
	for i, existing := range ids {
		if existing == id {
			return append(ids[:i], ids[i+1:]...)
		}
	}
	return append(ids, id)
}

// newList builds the configured bubbles list the picker drives: single-line
// delegate, filtering enabled, and the picker's custom paging and selection
// keys advertised in the help line (they aren't part of the list's own keymap,
// so they'd otherwise be invisible). The title is drawn by the model's View
// instead of the list: the list truncates its title bar to the terminal width,
// which clips the bottom edge off a multi-line bordered title.
func newList() list.Model {
	l := list.New(nil, delegate{}, 80, 20)
	l.SetShowTitle(false)
	l.SetShowStatusBar(false)
	l.SetFilteringEnabled(true)
	l.AdditionalShortHelpKeys = func() []key.Binding {
		return []key.Binding{
			key.NewBinding(key.WithKeys("left", "right"), key.WithHelp("←/→", "page")),
			key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "select")),
			key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "confirm")),
		}
	}
	return l
}

// Pick renders a TUI menu of Plaud recordings, loading pages lazily from
// client. Space toggles items in/out of an ordered selection; left/right page
// through the library; "/" searches the whole library; Enter confirms. With no
// explicit picks, Enter selects the cursor row (single-file flow). Returns the
// ordered selection plus ok=true on confirmation, ok=false when the user
// cancels (q / ctrl+c), or an error (including an empty library).
func Pick(ctx context.Context, client plaud.Client) ([]plaud.File, bool, error) {
	m := model{
		ctx:     ctx,
		client:  client,
		list:    newList(),
		title:   "Loading…",
		seen:    map[plaud.ID]plaud.File{},
		loading: true,
	}

	final, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	if err != nil {
		return nil, false, err
	}
	fm := final.(model)
	if fm.err != nil {
		return nil, false, fm.err
	}
	if !fm.confirmed || len(fm.pickedIDs) == 0 {
		return nil, false, nil
	}

	// Map IDs back to files, preserving toggle order.
	out := make([]plaud.File, 0, len(fm.pickedIDs))
	for _, id := range fm.pickedIDs {
		if f, ok := fm.seen[id]; ok {
			out = append(out, f)
		}
	}
	return out, true, nil
}
