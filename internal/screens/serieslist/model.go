package serieslist

import (
	"context"
	"fmt"
	"strings"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/ui"
	"github.com/Thelost77/pine/internal/ui/components"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
)

const pageLimit = 50

// thresholdPercent is the fraction of loaded items at which a prefetch fires.
const thresholdPercent = 0.8

// LoadedMsg carries a loaded page of series. LibraryID and Generation name the
// load, so that the screen drops the answer of an earlier load and the answer
// for a different library.
type LoadedMsg struct {
	Results    []abs.Series
	Total      int
	Page       int
	Err        error
	LibraryID  string
	Generation int
}

// NavigateSeriesMsg requests opening a specific series detail view.
type NavigateSeriesMsg struct {
	LibraryID string
	SeriesID  string
}

// BackMsg signals leaving the series browser screen.
type BackMsg struct{}

// KeyMap defines series browser bindings.
type KeyMap struct {
	Enter key.Binding
	Back  key.Binding
}

// DefaultKeyMap returns default series browser bindings.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Enter: key.NewBinding(
			key.WithKeys("enter"),
			key.WithHelp("enter", "open series"),
		),
		Back: key.NewBinding(
			key.WithKeys("esc", "left"),
			key.WithHelp("esc/left", "back"),
		),
	}
}

// Model is the Bubble Tea model for the all-series screen.
type Model struct {
	list        list.Model
	keys        KeyMap
	width       int
	height      int
	styles      ui.Styles
	client      *cache.Client
	libraryID   string
	libraryName string
	series      []abs.Series
	page        int
	total       int
	loading     bool
	generation  int
	err         error
}

// New creates a series browser model for a specific library.
func New(styles ui.Styles, client *cache.Client, libraryID, libraryName string) Model {
	delegate := list.NewDefaultDelegate()
	delegate.Styles.SelectedTitle = delegate.Styles.SelectedTitle.
		Foreground(styles.Accent.GetForeground()).
		BorderForeground(styles.Accent.GetForeground())
	delegate.Styles.SelectedDesc = delegate.Styles.SelectedDesc.
		Foreground(styles.Muted.GetForeground()).
		BorderForeground(styles.Accent.GetForeground())

	l := list.New(nil, delegate, 0, 0)
	l.Title = "Series"
	if libraryName != "" {
		l.Title = "Series — " + libraryName
	}
	l.SetShowStatusBar(true)
	l.SetFilteringEnabled(true)
	l.Filter = components.UnicodeFilter
	l.SetShowHelp(false)
	l.DisableQuitKeybindings()

	return Model{
		list:        l,
		keys:        DefaultKeyMap(),
		styles:      styles,
		client:      client,
		libraryID:   libraryID,
		libraryName: libraryName,
		loading:     true,
	}
}

// Init starts loading the first series page.
func (m Model) Init() tea.Cmd {
	return m.fetchSeriesCmd(0)
}

// ReloadCmd loads the first page again. The rows stay until that page comes.
// The screen drops the answer of each load that started before the reload,
// and it starts no load of a next page during the reload.
func (m *Model) ReloadCmd() tea.Cmd {
	m.generation++
	return m.fetchSeriesCmd(0)
}

// Update handles messages for the series browser.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case LoadedMsg:
		if msg.LibraryID != m.libraryID || msg.Generation != m.generation {
			return m, nil
		}
		m.loading = false
		if msg.Err != nil {
			m.err = msg.Err
			return m, nil
		}
		m.err = nil
		m.total = msg.Total
		m.page = msg.Page
		if msg.Page == 0 {
			m.series = append([]abs.Series(nil), msg.Results...)
		} else {
			m.series = append(m.series, msg.Results...)
		}
		m.syncListItems()
		return m, nil

	case tea.KeyMsg:
		if m.list.FilterState() == list.Filtering {
			break
		}
		switch {
		case key.Matches(msg, m.keys.Back):
			if m.HasActiveFilter() {
				m.list.ResetFilter()
				return m, nil
			}
			return m, func() tea.Msg { return BackMsg{} }
		case key.Matches(msg, m.keys.Enter):
			if sel, ok := m.list.SelectedItem().(seriesListItem); ok {
				return m, func() tea.Msg {
					return NavigateSeriesMsg{LibraryID: m.libraryID, SeriesID: sel.series.ID}
				}
			}
		}
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, tea.Batch(cmd, m.maybePrefetch())
}

// View renders the series browser.
func (m Model) View() string {
	if m.loading && len(m.series) == 0 {
		return m.styles.Muted.Render("Loading series…")
	}
	if m.err != nil {
		return m.styles.Error.Render(m.err.Error())
	}
	return m.list.View()
}

// SetSize updates the screen size.
func (m *Model) SetSize(width, height int) {
	m.width = width
	m.height = height
	m.list.SetSize(width, height)
}

// Loading reports whether the screen is currently loading data.
func (m Model) Loading() bool {
	return m.loading
}

func (m *Model) maybePrefetch() tea.Cmd {
	if m.loading {
		return nil
	}
	loaded := len(m.series)
	if loaded == 0 || loaded >= m.total {
		return nil
	}
	threshold := int(float64(loaded) * thresholdPercent)
	if m.list.Index() >= threshold {
		return m.fetchSeriesCmd(m.page + 1)
	}
	return nil
}

func (m *Model) fetchSeriesCmd(page int) tea.Cmd {
	msg := LoadedMsg{LibraryID: m.libraryID, Generation: m.generation}
	if m.client == nil {
		msg.Err = fmt.Errorf("not authenticated")
		return func() tea.Msg { return msg }
	}
	m.loading = true
	client := m.client
	return func() tea.Msg {
		resp, err := client.GetLibrarySeries(context.Background(), msg.LibraryID, page, pageLimit)
		if err != nil {
			msg.Err = fmt.Errorf("fetch series: %w", err)
			return msg
		}
		if resp != nil {
			msg.Results, msg.Total, msg.Page = resp.Results, resp.Total, resp.Page
		}
		return msg
	}
}

func (m *Model) syncListItems() {
	items := make([]list.Item, len(m.series))
	for i, series := range m.series {
		items[i] = seriesListItem{series: series}
	}
	m.list.SetItems(items)
}

type seriesListItem struct {
	series abs.Series
}

func (i seriesListItem) Title() string {
	return i.series.Name
}

func (i seriesListItem) Description() string {
	books := fmt.Sprintf("%d books", len(i.series.Books))
	if len(i.series.Books) == 1 {
		books = "1 book"
	}
	if strings.TrimSpace(i.series.Description) != "" {
		return books + " · " + i.series.Description
	}
	return books
}

func (i seriesListItem) FilterValue() string {
	return i.series.Name
}

// SelectedLibraryID returns the ID of the library being browsed.
func (m Model) SelectedLibraryID() string {
	return m.libraryID
}

func (m Model) SelectedPaletteActions() []components.PaletteItem {
	sel, ok := m.list.SelectedItem().(seriesListItem)
	if !ok {
		return nil
	}
	return []components.PaletteItem{
		{Label: "Context Actions", IsHeader: true},
		{Label: "Open Selected", Action: components.ActionOpenDetail, LibraryID: m.libraryID, ItemID: sel.series.ID, Payload: "series"},
	}
}

func (m Model) IsFiltering() bool {
	return m.list.FilterState() == list.Filtering
}

func (m Model) HasActiveFilter() bool {
	return m.list.FilterValue() != "" || m.list.FilterState() == list.FilterApplied
}
