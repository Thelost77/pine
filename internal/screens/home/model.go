package home

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/logger"
	"github.com/Thelost77/pine/internal/ui"
	"github.com/Thelost77/pine/internal/ui/components"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
)

const continueListeningLimit = 5
const recentlyAddedLimit = 3
const loadingRevealDelay = 500 * time.Millisecond

// PersonalizedMsg carries the result of fetching personalized data.
type PersonalizedMsg struct {
	Items         []abs.LibraryItem
	RecentlyAdded []abs.LibraryItem
	Libraries     []abs.Library
	LibraryID     string
	Err           error

	// generation is the loadingGen of the load. The screen drops the answer
	// of an earlier load.
	generation uint64
	// refreshed is true when the load read the library list again. Libraries
	// is then the new list, and LibraryID is the library to select in it.
	refreshed bool
	// cached is true when the answer came from the local cache, expired
	// entries included. The answer of the server for the same load replaces
	// it, and it never replaces the answer of the server.
	cached bool
}

type rowKind int

const (
	rowKindItem rowKind = iota
	rowKindSection
	rowKindEmpty
	rowKindSkeleton
)

type loadingRevealMsg struct {
	generation uint64
}

// listItem wraps a home row for the bubbles list component.
type listItem struct {
	kind        rowKind
	item        abs.LibraryItem
	title       string
	description string
}

func (i listItem) Title() string {
	if i.kind != rowKindItem {
		return i.title
	}
	return itemTitle(i.item)
}

func (i listItem) Description() string {
	if i.kind != rowKindItem {
		return i.description
	}
	return itemDescription(i.item)
}

func (i listItem) FilterValue() string {
	if i.kind != rowKindItem {
		return ""
	}
	var parts []string
	if title := i.Title(); title != "" {
		parts = append(parts, title)
	}
	if i.item.MediaType == "podcast" && i.item.RecentEpisode != nil {
		if show := i.item.Media.Metadata.Title; show != "" && show != i.Title() {
			parts = append(parts, show)
		}
	} else {
		if author := i.item.Media.Metadata.DisplayAuthor(); author != "" && author != "Unknown author" {
			parts = append(parts, author)
		}
	}
	if ps := i.item.Media.Metadata.Series; ps != nil && ps.Name != "" {
		parts = append(parts, ps.Name)
	}
	return strings.Join(parts, " ")
}

// KeyMap defines keybindings for the home screen.
type KeyMap struct {
	Enter      key.Binding
	Back       key.Binding
	Library    key.Binding
	NextLib    key.Binding
	PageUp     key.Binding
	PageDown   key.Binding
	Select     key.Binding
	AddToQueue key.Binding
	PlayNext   key.Binding
}

// DefaultKeyMap returns the default keybindings for the home screen.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Enter: key.NewBinding(
			key.WithKeys("enter"),
			key.WithHelp("enter", "select"),
		),
		Back: key.NewBinding(
			key.WithKeys("left"),
			key.WithHelp("←", "back"),
		),
		Select: key.NewBinding(
			key.WithKeys("right"),
			key.WithHelp("→", "select"),
		),
		Library: key.NewBinding(
			key.WithKeys("o"),
			key.WithHelp("o", "open library"),
		),
		NextLib: key.NewBinding(
			key.WithKeys("tab"),
			key.WithHelp("tab", "next library"),
		),
		PageUp: key.NewBinding(
			key.WithKeys("H"),
			key.WithHelp("H", "page up"),
		),
		PageDown: key.NewBinding(
			key.WithKeys("L"),
			key.WithHelp("L", "page down"),
		),
		AddToQueue: key.NewBinding(
			key.WithKeys("a"),
			key.WithHelp("a", "add to queue"),
		),
		PlayNext: key.NewBinding(
			key.WithKeys("A"),
			key.WithHelp("A", "play next"),
		),
	}
}

// Model is the bubbletea model for the home screen.
type Model struct {
	list            list.Model
	items           []abs.LibraryItem
	recentlyAdded   []abs.LibraryItem
	contentLibrary  string
	loading         bool
	loadingVisible  bool
	loadingGen      uint64
	err             error
	keys            KeyMap
	width           int
	height          int
	styles          ui.Styles
	client          *cache.Client
	libraries       []abs.Library
	selectedLibrary int

	// serverAnswered is true after the server answered the current load with
	// no error. A cached answer of the load then does not apply.
	serverAnswered bool
}

// New creates a new home screen model.
func New(styles ui.Styles, client *cache.Client) Model {
	delegate := list.NewDefaultDelegate()
	delegate.Styles.SelectedTitle = delegate.Styles.SelectedTitle.
		Foreground(styles.Accent.GetForeground()).
		BorderForeground(styles.Accent.GetForeground())
	delegate.Styles.SelectedDesc = delegate.Styles.SelectedDesc.
		Foreground(styles.Muted.GetForeground()).
		BorderForeground(styles.Accent.GetForeground())

	l := list.New(nil, delegate, 0, 0)
	l.Title = "Continue Listening"
	l.SetShowStatusBar(false)
	l.SetFilteringEnabled(true)
	l.Filter = components.UnicodeFilter
	l.SetShowHelp(false)
	l.DisableQuitKeybindings()
	l.SetItems(buildSkeletonRows(styles))

	return Model{
		list:    l,
		loading: true,
		keys:    DefaultKeyMap(),
		styles:  styles,
		client:  client,
	}
}

// SetSize updates the terminal dimensions for the home screen.
func (m *Model) SetSize(width, height int) {
	m.width = width
	m.height = height
	m.list.SetSize(width, height)
}

// Init returns the initial command that fetches personalized data.
func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetchPersonalizedCmd(false, true), m.fetchPersonalizedCmd(false, false), m.loadingRevealCmd())
}

// Update handles messages for the home screen.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case PersonalizedMsg:
		if msg.generation != m.loadingGen {
			logger.Debug("STALE: discarding personalized msg of an earlier load", "msgLib", msg.LibraryID)
			return m, nil
		}
		if msg.cached && m.serverAnswered {
			logger.Debug("personalized: the server answered before the cache", "msgLib", msg.LibraryID)
			return m, nil
		}
		currentLib := m.SelectedLibraryID()
		// The answer of a refresh selects its library in the new library list.
		if !msg.refreshed && msg.LibraryID != "" && currentLib != "" && msg.LibraryID != currentLib {
			logger.Debug("STALE: discarding personalized msg", "msgLib", msg.LibraryID, "currentLib", currentLib)
			return m, nil
		}
		m.loading = false
		m.loadingVisible = false
		m.updateListTitle()
		if msg.cached {
			logger.Debug("personalized: showing the cached shelves", "msgLib", msg.LibraryID)
		}
		// The shelves of the selected library stay when a later load fails,
		// for example a start with no network after the cached answer.
		if msg.Err != nil && m.contentLibrary != "" && m.contentLibrary == m.SelectedLibraryID() {
			logger.Warn("personalized load failed, keeping the shelves", "library", m.contentLibrary, "err", msg.Err)
			return m, nil
		}
		if msg.Err != nil {
			logger.Debug("personalized error", "err", msg.Err)
			m.err = msg.Err
			m.refreshListRows()
			return m, nil
		}
		m.err = nil
		if !msg.cached {
			m.serverAnswered = true
		}
		if msg.refreshed {
			m.libraries = msg.Libraries
			m.selectedLibrary = max(0, slices.IndexFunc(m.libraries, func(lib abs.Library) bool { return lib.ID == msg.LibraryID }))
		} else if len(msg.Libraries) > 0 {
			logger.Debug("personalized: updating libraries", "count", len(msg.Libraries))
			m.libraries = msg.Libraries
		}
		if libID := m.SelectedLibraryID(); libID != "" {
			items := limitItems(msg.Items, continueListeningLimit)
			recent := dedupeRecentlyAdded(items, msg.RecentlyAdded, recentlyAddedLimit)
			m.items = items
			m.recentlyAdded = recent
			m.contentLibrary = libID
			m.refreshListRows()
			m.updateListTitle()
			return m, nil
		}
		m.items = limitItems(msg.Items, continueListeningLimit)
		m.recentlyAdded = dedupeRecentlyAdded(m.items, msg.RecentlyAdded, recentlyAddedLimit)
		m.contentLibrary = msg.LibraryID
		m.refreshListRows()
		m.updateListTitle()
		return m, nil

	case loadingRevealMsg:
		if msg.generation != m.loadingGen || !m.loading {
			return m, nil
		}
		m.loadingVisible = true
		m.updateListTitle()
		m.refreshListRows()
		return m, nil

	case tea.KeyMsg:
		// Don't intercept keys while filtering
		if m.list.FilterState() == list.Filtering {
			break
		}

		switch {
		case key.Matches(msg, m.keys.Enter), key.Matches(msg, m.keys.Select):
			if item, ok := m.selectedItem(); ok {
				if item.MediaType == "podcast" && item.RecentEpisode != nil {
					ep := *item.RecentEpisode
					return m, func() tea.Msg {
						return PlayEpisodeMsg{Item: item, Episode: ep}
					}
				}
				return m, func() tea.Msg {
					return NavigateDetailMsg{Item: item}
				}
			}
		case key.Matches(msg, m.keys.AddToQueue):
			if item, episode, ok := m.selectedQueueTarget(); ok {
				return m, func() tea.Msg {
					return AddToQueueMsg{Item: item, Episode: episode}
				}
			}
		case key.Matches(msg, m.keys.PlayNext):
			if item, episode, ok := m.selectedQueueTarget(); ok {
				return m, func() tea.Msg {
					return PlayNextMsg{Item: item, Episode: episode}
				}
			}
		case key.Matches(msg, m.keys.Library):
			libID := m.SelectedLibraryID()
			libs := m.libraries
			return m, func() tea.Msg {
				return NavigateLibraryMsg{LibraryID: libID, Libraries: libs}
			}
		case key.Matches(msg, m.keys.NextLib):
			if len(m.libraries) > 1 {
				m.selectedLibrary = (m.selectedLibrary + 1) % len(m.libraries)
				m.loading = true
				m.loadingVisible = false
				m.loadingGen++
				m.serverAnswered = false
				m.err = nil
				m.updateListTitle()
				// Keep current content visible briefly; show skeletons only if
				// the fetch outlives the reveal delay.
				m.refreshListRows()
				return m, tea.Batch(m.fetchPersonalizedCmd(false, true), m.fetchPersonalizedCmd(false, false), m.loadingRevealCmd())
			}
			return m, nil
		case key.Matches(msg, m.keys.PageDown):
			m.pageDown()
			return m, nil
		case key.Matches(msg, m.keys.PageUp):
			m.pageUp()
			return m, nil
		case key.Matches(msg, m.keys.Back):
			if m.HasActiveFilter() {
				m.list.ResetFilter()
				return m, nil
			}
			return m, func() tea.Msg { return GoBackMsg{} }
		}
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	if keyMsg, ok := msg.(tea.KeyMsg); ok {
		m.skipNonInteractiveSelection(selectionStep(keyMsg))
	}
	return m, cmd
}

// fetchPersonalizedCmd creates a command that fetches personalized shelves.
// With refreshLibraries, the command also reads the library list again, and
// it loads the shelves of the selected library by its ID.
//
// With cachedOnly, the command reads only the local cache, expired entries
// included, and sends no request. It sends no message if the cache does not
// have the full answer.
func (m *Model) fetchPersonalizedCmd(refreshLibraries, cachedOnly bool) tea.Cmd {
	existingLibs := m.libraries
	if refreshLibraries {
		existingLibs = nil
	}
	// A load that reads the library list is a refresh of the list: at the
	// start, the list of the server can differ from the cached list.
	msg := PersonalizedMsg{generation: m.loadingGen, refreshed: len(existingLibs) == 0, cached: cachedOnly}
	if m.client == nil {
		if cachedOnly {
			return nil
		}
		msg.Err = fmt.Errorf("not authenticated")
		return func() tea.Msg { return msg }
	}
	client := m.client
	selectedIdx := m.selectedLibrary
	currentLibID := m.SelectedLibraryID()
	ctx := context.Background()
	if cachedOnly {
		ctx = cache.CachedOnly(ctx)
	}
	return func() tea.Msg {
		libs := existingLibs
		// Fetch libraries if we don't have them yet
		if len(libs) == 0 {
			var err error
			libs, err = client.GetLibraries(ctx)
			if err != nil {
				if cachedOnly {
					return nil
				}
				msg.Err = fmt.Errorf("fetch libraries: %w", err)
				return msg
			}
			libs = client.FilterAudioLibraries(ctx, libs)
		}
		msg.Libraries = libs
		if len(libs) == 0 {
			if cachedOnly {
				return nil
			}
			msg.LibraryID = currentLibID
			return msg
		}

		idx := selectedIdx
		if refreshLibraries {
			idx = max(0, slices.IndexFunc(libs, func(lib abs.Library) bool { return lib.ID == currentLibID }))
		}
		if idx >= len(libs) {
			idx = 0
		}
		msg.LibraryID = libs[idx].ID

		sections, err := client.GetPersonalized(ctx, libs[idx].ID)
		if err != nil {
			if cachedOnly {
				return nil
			}
			msg.Err = fmt.Errorf("fetch personalized: %w", err)
			return msg
		}

		for _, section := range sections {
			switch section.ID {
			case "continue-listening":
				msg.Items = section.Entities
			case "recently-added":
				msg.RecentlyAdded = section.Entities
			}
		}

		if libs[idx].MediaType == "podcast" {
			if eps, err := client.GetRecentEpisodes(ctx, libs[idx].ID, recentlyAddedLimit); err == nil {
				msg.RecentlyAdded = eps
			}
		}

		return msg
	}
}

// NavigateDetailMsg requests navigation to the detail screen for an item.
type NavigateDetailMsg struct {
	Item abs.LibraryItem
}

// PlayEpisodeMsg requests direct playback of a podcast episode from the home screen.
type PlayEpisodeMsg struct {
	Item    abs.LibraryItem
	Episode abs.PodcastEpisode
}

// PlayMsg requests direct playback of an audiobook from the home screen.
type PlayMsg struct {
	Item abs.LibraryItem
}

// AddToQueueMsg requests appending the selected home item to the queue.
type AddToQueueMsg struct {
	Item    abs.LibraryItem
	Episode *abs.PodcastEpisode
}

// PlayNextMsg requests inserting the selected home item at the front of the queue.
type PlayNextMsg struct {
	Item    abs.LibraryItem
	Episode *abs.PodcastEpisode
}

// NavigateLibraryMsg requests navigation to the library screen.
type NavigateLibraryMsg struct {
	LibraryID string
	Libraries []abs.Library
}

// GoBackMsg requests navigating back from the home screen.
type GoBackMsg struct{}

// Items returns the current library items.
func (m Model) Items() []abs.LibraryItem {
	return m.items
}

// RecentlyAdded returns the secondary recently added subsection items.
func (m Model) RecentlyAdded() []abs.LibraryItem {
	return m.recentlyAdded
}

// ReplaceItem updates matching visible items with fresh metadata.
func (m *Model) ReplaceItem(updated abs.LibraryItem) {
	changed := replaceItemsByID(m.items, updated)
	changed = replaceItemsByID(m.recentlyAdded, updated) || changed
	if changed {
		m.refreshListRows()
	}
}

// InvalidateLibrary is a no-op for the home screen; kept for interface parity.
func (m *Model) InvalidateLibrary(libraryID string) {}

func replaceItemsByID(items []abs.LibraryItem, updated abs.LibraryItem) bool {
	changed := false
	for i := range items {
		if items[i].ID == updated.ID {
			items[i] = mergedUpdatedItem(items[i], updated)
			changed = true
		}
	}
	return changed
}

func mergedUpdatedItem(existing, updated abs.LibraryItem) abs.LibraryItem {
	replacement := updated
	if existing.RecentEpisode != nil {
		replacement.RecentEpisode = existing.RecentEpisode
		for _, episode := range updated.Media.Episodes {
			if episode.ID == existing.RecentEpisode.ID {
				ep := episode
				replacement.RecentEpisode = &ep
				break
			}
		}
		replacement.AddedAt = existing.AddedAt
	}
	return replacement
}

// RemoveItem removes an item from visible items.
func (m *Model) RemoveItem(itemID string) {
	changed := false
	var c bool
	m.items, changed = removeItemsByID(m.items, itemID)
	m.recentlyAdded, c = removeItemsByID(m.recentlyAdded, itemID)
	changed = changed || c
	if changed {
		m.refreshListRows()
	}
}

func removeItemsByID(items []abs.LibraryItem, itemID string) ([]abs.LibraryItem, bool) {
	changed := false
	var out []abs.LibraryItem
	for _, item := range items {
		if item.ID == itemID {
			changed = true
		} else {
			out = append(out, item)
		}
	}
	return out, changed
}

// RemoveEpisode removes an episode from items, and drops the item entirely if it was featured as a recent episode.
func (m *Model) RemoveEpisode(itemID, episodeID string) {
	changed := false
	var c bool
	m.items, changed = removeEpisodeFromItems(m.items, itemID, episodeID)
	m.recentlyAdded, c = removeEpisodeFromItems(m.recentlyAdded, itemID, episodeID)
	changed = changed || c
	if changed {
		m.refreshListRows()
	}
}

func removeEpisodeFromItems(items []abs.LibraryItem, itemID, episodeID string) ([]abs.LibraryItem, bool) {
	changed := false
	var out []abs.LibraryItem
	for _, item := range items {
		if item.ID == itemID {
			if item.RecentEpisode != nil && item.RecentEpisode.ID == episodeID {
				changed = true
				continue
			}
			var newEpisodes []abs.PodcastEpisode
			for _, ep := range item.Media.Episodes {
				if ep.ID == episodeID {
					changed = true
				} else {
					newEpisodes = append(newEpisodes, ep)
				}
			}
			item.Media.Episodes = newEpisodes
			out = append(out, item)
		} else {
			out = append(out, item)
		}
	}
	return out, changed
}

// ReloadCmd forces a fresh data fetch for the current library.
func (m *Model) ReloadCmd() tea.Cmd {
	return m.reloadCmd(false)
}

// RefreshCmd reads the library list from the client again, and loads the
// shelves of the selected library. The library list and the selected library
// stay on the model until the answer comes.
func (m *Model) RefreshCmd() tea.Cmd {
	return m.reloadCmd(true)
}

func (m *Model) reloadCmd(refreshLibraries bool) tea.Cmd {
	m.loading = true
	m.loadingVisible = false
	m.loadingGen++
	m.serverAnswered = false
	m.refreshListRows()
	return tea.Batch(m.fetchPersonalizedCmd(refreshLibraries, false), m.loadingRevealCmd())
}

// Libraries returns the available libraries.
func (m Model) Libraries() []abs.Library {
	return m.libraries
}

// SelectedLibraryID returns the ID of the currently selected library, or empty string.
func (m Model) SelectedLibraryID() string {
	if len(m.libraries) == 0 {
		return ""
	}
	idx := m.selectedLibrary
	if idx >= len(m.libraries) {
		idx = 0
	}
	return m.libraries[idx].ID
}

// SelectedLibraryMediaType returns the media type of the current library, or empty string.
func (m Model) SelectedLibraryMediaType() string {
	if len(m.libraries) == 0 {
		return ""
	}
	idx := m.selectedLibrary
	if idx >= len(m.libraries) {
		idx = 0
	}
	return m.libraries[idx].MediaType
}

// updateListTitle updates the list title to show the selected library name.
func (m *Model) updateListTitle() {
	title := "Continue Listening"
	if len(m.libraries) > 1 && m.selectedLibrary < len(m.libraries) {
		title = fmt.Sprintf("Continue Listening — %s (tab to switch)", m.libraries[m.selectedLibrary].Name)
	}
	if m.loading && m.loadingVisible && m.contentLibrary != "" && m.contentLibrary != m.SelectedLibraryID() {
		title += " (loading...)"
	}
	m.list.Title = title
}

func (m *Model) refreshListRows() {
	if m.shouldShowSkeletons() {
		m.list.SetItems(buildSkeletonRows(m.styles))
		return
	}
	m.list.SetItems(buildListRows(m.styles, m.items, m.recentlyAdded))
	m.skipNonInteractiveSelection(1)
}

func (m Model) loadingRevealCmd() tea.Cmd {
	generation := m.loadingGen
	return tea.Tick(loadingRevealDelay, func(time.Time) tea.Msg {
		return loadingRevealMsg{generation: generation}
	})
}

func (m Model) shouldShowSkeletons() bool {
	if !m.loading {
		return false
	}
	if m.contentLibrary == "" {
		return true
	}
	return false
}

func (m *Model) pageDown() {
	before := m.list.GlobalIndex()
	m.list.NextPage()
	if m.list.GlobalIndex() == before {
		m.list.GoToEnd()
	}
	m.skipNonInteractiveSelection(1)
}

func (m *Model) pageUp() {
	before := m.list.GlobalIndex()
	m.list.PrevPage()
	if m.list.GlobalIndex() == before {
		m.list.GoToStart()
	}
	m.skipNonInteractiveSelection(-1)
}

func limitItems(items []abs.LibraryItem, limit int) []abs.LibraryItem {
	if len(items) <= limit {
		return append([]abs.LibraryItem(nil), items...)
	}
	return append([]abs.LibraryItem(nil), items[:limit]...)
}

func dedupeRecentlyAdded(primary, recent []abs.LibraryItem, limit int) []abs.LibraryItem {
	if len(recent) == 0 {
		return nil
	}

	seenTitles := make(map[string]struct{}, len(primary))
	for _, item := range primary {
		var key string
		if item.MediaType == "podcast" && item.RecentEpisode != nil {
			key = item.RecentEpisode.ID
		} else {
			title := strings.TrimSpace(item.Media.Metadata.Title)
			key = strings.ToLower(title)
		}
		if key != "" {
			seenTitles[key] = struct{}{}
		}
	}

	result := make([]abs.LibraryItem, 0, limit)
	for _, item := range recent {
		var key string
		if item.MediaType == "podcast" && item.RecentEpisode != nil {
			key = item.RecentEpisode.ID
		} else {
			title := strings.TrimSpace(item.Media.Metadata.Title)
			key = strings.ToLower(title)
		}
		if key != "" {
			if _, exists := seenTitles[key]; exists {
				continue
			}
			seenTitles[key] = struct{}{}
		}
		result = append(result, item)
		if len(result) >= limit {
			break
		}
	}
	return result
}

func buildListRows(styles ui.Styles, items, recent []abs.LibraryItem) []list.Item {
	rows := make([]list.Item, 0, len(items)+len(recent)+2)
	if len(items) == 0 {
		rows = append(rows, listItem{
			kind:  rowKindEmpty,
			title: styles.Muted.Render("No items in continue listening"),
		})
	} else {
		for _, item := range items {
			rows = append(rows, listItem{kind: rowKindItem, item: item})
		}
	}

	if len(recent) > 0 {
		rows = append(rows, listItem{
			kind:  rowKindSection,
			title: styles.Accent.Bold(true).Render("Recently Added"),
		})
		for _, item := range recent {
			rows = append(rows, listItem{kind: rowKindItem, item: item})
		}
	}

	return rows
}

func buildSkeletonRows(styles ui.Styles) []list.Item {
	placeholder := func(width int) string {
		return styles.Muted.Render(strings.Repeat("-", width))
	}

	rows := []list.Item{
		listItem{
			kind:        rowKindSkeleton,
			title:       placeholder(22),
			description: placeholder(14) + " • " + placeholder(5),
		},
		listItem{
			kind:        rowKindSkeleton,
			title:       placeholder(18),
			description: placeholder(12) + " • " + placeholder(6),
		},
		listItem{
			kind:        rowKindSkeleton,
			title:       placeholder(24),
			description: placeholder(15) + " • " + placeholder(4),
		},
		listItem{
			kind:  rowKindSection,
			title: styles.Accent.Bold(true).Render("Recently Added"),
		},
		listItem{
			kind:        rowKindSkeleton,
			title:       placeholder(20),
			description: placeholder(12) + " • " + placeholder(5),
		},
		listItem{
			kind:        rowKindSkeleton,
			title:       placeholder(17),
			description: placeholder(11) + " • " + placeholder(6),
		},
	}

	return rows
}

func itemTitle(item abs.LibraryItem) string {
	if item.MediaType == "podcast" && item.RecentEpisode != nil {
		return item.RecentEpisode.Title
	}
	return item.Media.Metadata.Title
}

func itemDescription(item abs.LibraryItem) string {
	var contextLabel string
	if item.MediaType == "podcast" && item.RecentEpisode != nil {
		contextLabel = item.Media.Metadata.Title
	} else {
		contextLabel = item.Media.Metadata.DisplayAuthor()
	}

	progress := ""
	if item.UserMediaProgress != nil {
		progress = fmt.Sprintf(" • %d%%", int(item.UserMediaProgress.Progress*100))
	}

	duration := ""
	switch {
	case item.MediaType == "podcast" && item.RecentEpisode != nil && item.RecentEpisode.Duration > 0:
		duration = fmt.Sprintf(" • %s", ui.FormatDuration(item.RecentEpisode.Duration))
	case item.Media.HasDuration():
		duration = fmt.Sprintf(" • %s", ui.FormatDuration(item.Media.TotalDuration()))
	}
	return contextLabel + progress + duration
}

func (m Model) selectedItem() (abs.LibraryItem, bool) {
	if m.loading && m.contentLibrary != "" && m.contentLibrary != m.SelectedLibraryID() {
		return abs.LibraryItem{}, false
	}
	sel, ok := m.list.SelectedItem().(listItem)
	if !ok || sel.kind != rowKindItem {
		return abs.LibraryItem{}, false
	}
	return sel.item, true
}

func (m Model) selectedQueueTarget() (abs.LibraryItem, *abs.PodcastEpisode, bool) {
	item, ok := m.selectedItem()
	if !ok {
		return abs.LibraryItem{}, nil, false
	}
	if item.MediaType == "podcast" {
		if item.RecentEpisode != nil {
			return item, cloneEpisode(item.RecentEpisode), true
		}
		return abs.LibraryItem{}, nil, false
	}
	return item, nil, true
}

func (m *Model) skipNonInteractiveSelection(step int) {
	items := m.list.Items()
	if len(items) == 0 {
		return
	}

	idx := m.list.Index()
	if idx < 0 || idx >= len(items) {
		return
	}
	if row, ok := items[idx].(listItem); ok && row.kind == rowKindItem {
		return
	}

	if step == 0 {
		step = 1
	}
	for next := idx + step; next >= 0 && next < len(items); next += step {
		row, ok := items[next].(listItem)
		if !ok {
			continue
		}
		if row.kind == rowKindItem {
			m.list.Select(next)
			return
		}
	}
}

func selectionStep(msg tea.KeyMsg) int {
	switch msg.String() {
	case "j", "down":
		return 1
	case "k", "up":
		return -1
	default:
		return 0
	}
}

func cloneEpisode(episode *abs.PodcastEpisode) *abs.PodcastEpisode {
	if episode == nil {
		return nil
	}
	cp := *episode
	return &cp
}

// Loading returns whether data is being fetched.
func (m Model) Loading() bool {
	return m.loading
}

// Error returns the last error, if any.
func (m Model) Error() error {
	return m.err
}

func (m Model) SelectedPaletteActions() []components.PaletteItem {
	targetItem, targetEpisode, targetOk := m.selectedQueueTarget()
	if !targetOk {
		return nil
	}
	items := []components.PaletteItem{
		{Label: "Context Actions", IsHeader: true},
		{Label: "Open Selected", Action: components.ActionOpenDetail, LibraryID: targetItem.LibraryID, ItemID: targetItem.ID, Data: targetItem},
		{Label: "Queue Item", Action: components.ActionQueueItem, LibraryID: targetItem.LibraryID, ItemID: targetItem.ID, Data: AddToQueueMsg{Item: targetItem, Episode: targetEpisode}},
		{Label: "Play Next", Action: components.ActionPlayNextItem, LibraryID: targetItem.LibraryID, ItemID: targetItem.ID, Data: PlayNextMsg{Item: targetItem, Episode: targetEpisode}},
	}
	return items
}

func (m Model) IsFiltering() bool {
	return m.list.FilterState() == list.Filtering
}

func (m Model) HasActiveFilter() bool {
	return m.list.FilterValue() != "" || m.list.FilterState() == list.FilterApplied
}
