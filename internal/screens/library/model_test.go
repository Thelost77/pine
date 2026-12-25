package library

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/screens/search"
	"github.com/Thelost77/pine/internal/ui"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
)

func newTestModel() Model {
	return New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", nil)
}

func newTestModelNoClient() Model {
	return New(ui.DefaultStyles(), nil, nil, "lib-001", nil)
}

func ptrString(s string) *string  { return &s }
func ptrFloat(f float64) *float64 { return &f }

func makeItems(n int) []abs.LibraryItem {
	items := make([]abs.LibraryItem, n)
	for i := range items {
		items[i] = abs.LibraryItem{
			ID:        fmt.Sprintf("item-%d", i),
			MediaType: "book",
			Media: abs.Media{
				Metadata: abs.MediaMetadata{
					Title:      fmt.Sprintf("Book %d", i),
					AuthorName: ptrString(fmt.Sprintf("Author %d", i)),
					Duration:   ptrFloat(3600 * float64(i+1)),
				},
			},
		}
	}
	return items
}

func TestInitReturnsCommand(t *testing.T) {
	m := newTestModel()
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init() should return a non-nil command")
	}
}

func TestNewStartsWithSkeletonRows(t *testing.T) {
	m := newTestModel()

	rows := m.list.Items()
	if len(rows) == 0 {
		t.Fatal("expected initial skeleton rows")
	}
	row, ok := rows[0].(libraryListItem)
	if !ok {
		t.Fatalf("expected libraryListItem, got %T", rows[0])
	}
	if row.kind != rowKindSkeleton {
		t.Fatalf("expected first row to be skeleton, got kind %v", row.kind)
	}
}

func TestInitNoClientReturnsError(t *testing.T) {
	m := newTestModelNoClient()
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init() should return a command even without client")
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("expected tea.BatchMsg, got %T", msg)
	}

	var gotErr bool
	for _, batchCmd := range batch {
		batchMsg := batchCmd()
		lm, ok := batchMsg.(LibraryItemsMsg)
		if !ok {
			continue
		}
		if lm.Err != nil {
			gotErr = true
			break
		}
	}
	if !gotErr {
		t.Error("expected LibraryItemsMsg error from init batch")
	}
}

func TestLibraryItemsMsgPopulatesList(t *testing.T) {
	m := newTestModel()
	m.loading = true

	items := makeItems(3)
	msg := LibraryItemsMsg{Items: items, Total: 10, Page: 0}

	m, cmd := m.Update(msg)

	if m.Loading() {
		t.Error("loading should be false after receiving items")
	}
	if len(m.Items()) != 3 {
		t.Errorf("expected 3 items, got %d", len(m.Items()))
	}
	if m.TotalItems() != 10 {
		t.Errorf("expected total 10, got %d", m.TotalItems())
	}
	if m.Page() != 0 {
		t.Errorf("expected page 0, got %d", m.Page())
	}
	if cmd != nil {
		t.Fatal("expected no follow-up command after loading items")
	}
}

func TestLibraryItemsMsgAppendsOnNextPage(t *testing.T) {
	m := newTestModel()

	// First page
	first := makeItems(3)
	m, _ = m.Update(LibraryItemsMsg{Items: first, Total: 6, Page: 0})

	// Second page
	second := makeItems(3)
	m, _ = m.Update(LibraryItemsMsg{Items: second, Total: 6, Page: 1})

	if len(m.Items()) != 6 {
		t.Errorf("expected 6 items after two pages, got %d", len(m.Items()))
	}
	if m.Page() != 1 {
		t.Errorf("expected page 1, got %d", m.Page())
	}
}

func TestLibraryItemsMsgError(t *testing.T) {
	m := newTestModel()
	m.loading = true

	msg := LibraryItemsMsg{Err: fmt.Errorf("network error")}
	m, _ = m.Update(msg)

	if m.Loading() {
		t.Error("loading should be false after error")
	}
	if m.Error() == nil {
		t.Error("error should be set")
	}
}

func TestLibraryItemsMsgClearsEarlierError(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)
	m, _ = m.Update(LibraryItemsMsg{Items: makeItems(2), Total: 4, Page: 0})
	m, _ = m.Update(LibraryItemsMsg{Err: fmt.Errorf("network error")})
	m, _ = m.Update(LibraryItemsMsg{Items: makeItems(2), Total: 4, Page: 1})

	if m.Error() != nil {
		t.Fatalf("Error() = %v after a successful load, want nil", m.Error())
	}
	if view := m.View(); containsString(view, "network error") {
		t.Fatalf("view still shows the earlier error:\n%s", view)
	}
}

func TestEnterEmitsNavigateDetailMsg(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	items := makeItems(3)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 3, Page: 0})

	// Press enter on the selected (first) item
	enterMsg := tea.KeyMsg{Type: tea.KeyEnter}
	_, cmd := m.Update(enterMsg)

	if cmd == nil {
		t.Fatal("enter should produce a command")
	}
	msg := cmd()
	nav, ok := msg.(NavigateDetailMsg)
	if !ok {
		t.Fatalf("expected NavigateDetailMsg, got %T", msg)
	}
	if nav.Item.ID != items[0].ID {
		t.Errorf("expected item ID %s, got %s", items[0].ID, nav.Item.ID)
	}
}

func TestSelectedPaletteActionsUseSelectedItem(t *testing.T) {
	libs := []abs.Library{{ID: "lib-001", Name: "Books", MediaType: "book"}}
	m := New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", libs)
	m.SetSize(80, 24)
	items := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 2, Page: 0})

	actions := m.SelectedPaletteActions()
	var labels []string
	for _, action := range actions {
		labels = append(labels, action.Label)
		if action.Label == "Open Selected" && action.ItemID != items[0].ID {
			t.Errorf("Open Selected item = %q, want %q", action.ItemID, items[0].ID)
		}
	}
	want := []string{"Context Actions", "Open Selected", "Queue Item", "Play Next"}
	if strings.Join(labels, ",") != strings.Join(want, ",") {
		t.Fatalf("palette actions = %v, want %v", labels, want)
	}
}

func TestSKeyEmitsNavigateSeriesListMsg(t *testing.T) {
	libs := []abs.Library{{ID: "lib-001", Name: "Books", MediaType: "book"}}
	m := New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", libs)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if cmd == nil {
		t.Fatal("s should produce a command")
	}
	msg := cmd()
	navMsg, ok := msg.(NavigateSeriesListMsg)
	if !ok {
		t.Fatalf("expected NavigateSeriesListMsg, got %T", msg)
	}
	if navMsg.LibraryID != "lib-001" {
		t.Fatalf("library ID = %q, want lib-001", navMsg.LibraryID)
	}
	if navMsg.LibraryName != "Books" {
		t.Fatalf("library name = %q, want Books", navMsg.LibraryName)
	}
}

func TestViewDoesNotShowLoadingWhenEmpty(t *testing.T) {
	m := newTestModel()
	m.loading = true

	view := m.View()
	if containsString(view, "Loading library") {
		t.Error("View() should not show loading message")
	}
}

func TestViewShowsErrorMessage(t *testing.T) {
	m := newTestModel()
	m.err = fmt.Errorf("test error")

	view := m.View()
	if !containsString(view, "test error") {
		t.Error("View() should show error message")
	}
}

func TestViewShowsListAfterItems(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)
	items := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 2, Page: 0})

	view := m.View()
	if !containsString(view, "Library") {
		t.Error("View() should contain 'Library' title")
	}
	if !containsString(view, "Book 0") {
		t.Error("View() should contain item title")
	}
}

func TestLibraryListItemDescription(t *testing.T) {
	item := libraryListItem{Item: abs.LibraryItem{
		Media: abs.Media{
			Metadata: abs.MediaMetadata{
				Title:      "Test",
				AuthorName: ptrString("Jane Doe"),
				Duration:   ptrFloat(7200),
			},
		},
	}}

	desc := item.Description()
	if !containsString(desc, "Jane Doe") {
		t.Errorf("description should contain author, got %q", desc)
	}
	if !containsString(desc, "2h 0m") {
		t.Errorf("description should contain duration, got %q", desc)
	}
}

func TestLibraryListItemDescriptionOmitsSeriesInfo(t *testing.T) {
	item := libraryListItem{Item: abs.LibraryItem{
		MediaType: "book",
		Media: abs.Media{
			Metadata: abs.MediaMetadata{
				Title:      "Test",
				AuthorName: ptrString("Jane Doe"),
				Duration:   ptrFloat(7200),
				Series: &abs.SeriesSequence{
					ID:       "series-expanse",
					Name:     "The Expanse",
					Sequence: "2",
				},
			},
		},
	}}

	desc := item.Description()
	if containsString(desc, "The Expanse") {
		t.Errorf("description should omit series info, got %q", desc)
	}
}

func TestLibraryListItemDescriptionUnknownAuthor(t *testing.T) {
	item := libraryListItem{Item: abs.LibraryItem{
		Media: abs.Media{
			Metadata: abs.MediaMetadata{Title: "Test"},
		},
	}}

	desc := item.Description()
	if !containsString(desc, "Unknown author") {
		t.Errorf("description should show 'Unknown author', got %q", desc)
	}
}

func TestLibraryListItemFilterValue(t *testing.T) {
	item := libraryListItem{Item: abs.LibraryItem{
		Media: abs.Media{
			Metadata: abs.MediaMetadata{Title: "My Book"},
		},
	}}
	if item.FilterValue() != "My Book" {
		t.Errorf("FilterValue() = %q, want 'My Book'", item.FilterValue())
	}
}

func TestLibraryListItemFilterValue_PodcastEpisode(t *testing.T) {
	item := libraryListItem{
		kind: rowKindItem,
		Item: abs.LibraryItem{
			MediaType: "podcast",
			Media: abs.Media{
				Metadata: abs.MediaMetadata{Title: "Daily News"},
			},
			RecentEpisode: &abs.PodcastEpisode{
				Title: "Charlie",
			},
		},
	}
	fv := item.FilterValue()
	if !strings.Contains(strings.ToLower(fv), "charlie") {
		t.Errorf("FilterValue() = %q, want it to contain 'charlie'", fv)
	}
	if !strings.Contains(strings.ToLower(fv), "daily news") {
		t.Errorf("FilterValue() = %q, want it to contain 'daily news'", fv)
	}
}

func TestSetSize(t *testing.T) {
	m := newTestModel()
	m.SetSize(120, 40)
	if m.width != 120 || m.height != 40 {
		t.Errorf("dimensions = %dx%d, want 120x40", m.width, m.height)
	}
}

func TestMaybePrefetchTriggersAtThreshold(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	// Load 10 items with total of 20
	items := makeItems(10)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 20, Page: 0})

	// Move cursor to 80% (index 8) by updating the list
	for i := 0; i < 8; i++ {
		m.list, _ = m.list.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	// maybePrefetch should trigger since cursor >= 80% of loaded
	cmd := m.maybePrefetch()
	if cmd == nil {
		t.Error("maybePrefetch should return a command when cursor >= 80%")
	}
}

func TestMaybePrefetchDoesNotTriggerWhenAllLoaded(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	items := makeItems(5)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 5, Page: 0})

	// Move cursor near end
	for i := 0; i < 4; i++ {
		m.list, _ = m.list.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	cmd := m.maybePrefetch()
	if cmd != nil {
		t.Error("maybePrefetch should not trigger when all items are loaded")
	}
}

func TestMaybePrefetchDoesNotTriggerWhileLoading(t *testing.T) {
	m := newTestModel()
	m.loading = true
	m.items = makeItems(10)
	m.totalItems = 20

	cmd := m.maybePrefetch()
	if cmd != nil {
		t.Error("maybePrefetch should not trigger while already loading")
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		secs float64
		want string
	}{
		{0, "0m"},
		{300, "5m"},
		{3600, "1h 0m"},
		{5400, "1h 30m"},
		{7261, "2h 1m"},
	}
	for _, tt := range tests {
		got := ui.FormatDuration(tt.secs)
		if got != tt.want {
			t.Errorf("ui.FormatDuration(%v) = %q, want %q", tt.secs, got, tt.want)
		}
	}
}

func TestViewNeverShowsLoadingMessage(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)
	m.loading = true

	// With items, should NOT show loading text
	items := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 10, Page: 0})
	m.loading = true // simulate loading next page

	view := m.View()
	if containsString(view, "Loading library") {
		t.Error("View() should not show loading message")
	}
}

func TestLoadingRevealShowsSkeletonRows(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	m, _ = m.Update(loadingRevealMsg{generation: m.loadingGen})

	rows := m.list.Items()
	if len(rows) == 0 {
		t.Fatal("expected skeleton rows after loading reveal")
	}
	row, ok := rows[0].(libraryListItem)
	if !ok {
		t.Fatalf("expected libraryListItem, got %T", rows[0])
	}
	if row.kind != rowKindSkeleton {
		t.Fatalf("expected skeleton row, got kind %v", row.kind)
	}
}

// Make list.Filtering accessible for test coverage
func TestUpdateDelegatesListKeys(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	items := makeItems(5)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 5, Page: 0})

	// j key should move cursor down
	before := m.list.Index()
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	after := m.list.Index()

	if after != before+1 {
		t.Errorf("j key should move cursor from %d to %d, got %d", before, before+1, after)
	}
}

func TestLKeyPagesDown(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 8)

	items := makeItems(30)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 30, Page: 0})

	before := m.list.GlobalIndex()
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'L'}})
	after := m.list.GlobalIndex()

	if after <= before {
		t.Fatalf("expected L to page down from %d, got %d", before, after)
	}

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'H'}})
	if m.list.GlobalIndex() >= after {
		t.Fatalf("expected H to page up from %d, got %d", after, m.list.GlobalIndex())
	}
}

func TestLKeyFallsBackToEndAndHToStart(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	items := makeItems(30)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 30, Page: 0})

	for i := 0; i < 5; i++ {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'L'}})
	}
	if got, want := m.list.GlobalIndex(), len(m.list.Items())-1; got != want {
		t.Fatalf("L at end should jump to last item: got %d want %d", got, want)
	}

	for i := 0; i < 5; i++ {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'H'}})
	}
	if got := m.list.GlobalIndex(); got != 0 {
		t.Fatalf("H at start should jump to first item: got %d want 0", got)
	}
}

// TestScrollNearBottomTriggersPrefetchViaUpdate verifies that scrolling near the
// bottom of a partially-loaded list through Update() emits a fetch command.
func TestScrollNearBottomTriggersPrefetchViaUpdate(t *testing.T) {
	m := newTestModel() // real client so fetchLibraryItemsCmd sets loading=true
	m.SetSize(80, 24)

	// Load 10 items with 20 total — only half loaded
	items := makeItems(10)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 20, Page: 0})

	// Scroll down to index 8 (≥ 80% of 10) via Update()
	var cmd tea.Cmd
	for i := 0; i < 8; i++ {
		m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	// The last Update that crosses the threshold should return a batch cmd
	if cmd == nil {
		t.Fatal("expected a command when scrolling past 80% threshold")
	}

	// Model should be in loading state after prefetch triggered
	if !m.Loading() {
		t.Error("expected loading=true after prefetch triggered")
	}
}

// TestScrollNearBottomFetchProducesLibraryItemsMsg verifies the fetch command
// produces a LibraryItemsMsg when executed (using nil client → error path).
func TestScrollNearBottomFetchProducesLibraryItemsMsg(t *testing.T) {
	m := newTestModelNoClient()
	m.SetSize(80, 24)

	items := makeItems(10)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 20, Page: 0})

	// Scroll to threshold
	for i := 0; i < 8; i++ {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	// Call maybePrefetch to get the fetch command
	cmd := m.maybePrefetch()
	if cmd == nil {
		// Already loading from the Update loop — reset and test directly
		m.loading = false
		cmd = m.maybePrefetch()
	}
	if cmd == nil {
		t.Fatal("expected a prefetch command")
	}

	// Execute the command — nil client returns LibraryItemsMsg with error
	msg := cmd()
	lm, ok := msg.(LibraryItemsMsg)
	if !ok {
		t.Fatalf("expected LibraryItemsMsg, got %T", msg)
	}
	if lm.Err == nil {
		t.Error("expected error from nil-client fetch")
	}
}

// TestEnterOnScrolledItemNavigatesCorrectItem verifies that pressing enter
// after scrolling to a specific item navigates to that item.
func TestEnterOnScrolledItemNavigatesCorrectItem(t *testing.T) {
	m := newTestModel()
	m.SetSize(80, 24)

	items := makeItems(5)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 5, Page: 0})

	// Scroll to the third item (index 2)
	for i := 0; i < 2; i++ {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	// Press enter
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected a command from enter key")
	}

	msg := cmd()
	nav, ok := msg.(NavigateDetailMsg)
	if !ok {
		t.Fatalf("expected NavigateDetailMsg, got %T", msg)
	}
	if nav.Item.ID != items[2].ID {
		t.Errorf("expected item ID %s, got %s", items[2].ID, nav.Item.ID)
	}
}

// TestNoPrefetchWhenBelowThreshold verifies no fetch fires when cursor is
// below the 80% threshold during Update().
func TestNoPrefetchWhenBelowThreshold(t *testing.T) {
	m := newTestModelNoClient()
	m.SetSize(80, 24)

	items := makeItems(10)
	m, _ = m.Update(LibraryItemsMsg{Items: items, Total: 20, Page: 0})

	// Scroll to index 5 (50% < 80% threshold)
	for i := 0; i < 5; i++ {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}

	if m.Loading() {
		t.Error("should not be loading when cursor is below threshold")
	}
}

func TestTabSwitchPreservesStaleItemsAndFetches(t *testing.T) {
	libs := []abs.Library{
		{ID: "lib-001", Name: "Books", MediaType: "book"},
		{ID: "lib-002", Name: "Podcasts", MediaType: "podcast"},
	}
	m := New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", libs)
	m.SetSize(80, 24)

	firstItems := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{
		Items:     firstItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-001",
	})

	secondItems := makeItems(2)
	secondItems[0].ID = "pod-1"
	secondItems[0].Media.Metadata.Title = "Podcast 1"
	secondItems[1].ID = "pod-2"
	secondItems[1].Media.Metadata.Title = "Podcast 2"

	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if cmd == nil {
		t.Fatal("expected fetch command on first switch")
	}
	if m.libraryID != "lib-002" {
		t.Fatalf("libraryID = %q, want lib-002", m.libraryID)
	}
	if !m.Loading() {
		t.Fatal("expected loading=true while fetching")
	}
	if len(m.Items()) != len(firstItems) {
		t.Fatalf("expected stale items to remain visible while loading, got %d items", len(m.Items()))
	}
	if m.Items()[0].ID != firstItems[0].ID {
		t.Fatalf("first visible item ID = %q, want stale item %q", m.Items()[0].ID, firstItems[0].ID)
	}
	if containsString(m.View(), "Loading library") {
		t.Fatal("expected library view to avoid loading text during switch")
	}

	m, _ = m.Update(loadingRevealMsg{generation: m.loadingGen})
	rows := m.list.Items()
	if len(rows) == 0 {
		t.Fatal("expected rows after loading reveal")
	}
	row, ok := rows[0].(libraryListItem)
	if !ok {
		t.Fatalf("expected libraryListItem, got %T", rows[0])
	}
	if row.kind != rowKindSkeleton {
		t.Fatal("expected skeleton rows after delayed reveal")
	}
	if _, ok := m.selectedItem(); ok {
		t.Fatal("expected stale or skeleton rows to be non-selectable while loading")
	}

	m, _ = m.Update(LibraryItemsMsg{
		Items:     secondItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-002",
	})

	// Switching back always triggers a fetch since the screen has no manual cache.
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if cmd == nil {
		t.Fatal("expected fetch command on second switch")
	}
	if m.libraryID != "lib-001" {
		t.Fatalf("libraryID = %q, want lib-001", m.libraryID)
	}
	if !m.Loading() {
		t.Fatal("expected loading=true after switching back")
	}
	// Stale lib-002 items remain visible briefly until new data arrives.
	if len(m.Items()) != len(secondItems) {
		t.Fatalf("items length = %d, want %d", len(m.Items()), len(secondItems))
	}
	if m.Items()[0].ID != secondItems[0].ID {
		t.Fatalf("first stale item ID = %q, want %q", m.Items()[0].ID, secondItems[0].ID)
	}
}

func TestConfigureFetchesWhenLibraryChanges(t *testing.T) {
	libs := []abs.Library{
		{ID: "lib-001", Name: "Books", MediaType: "book"},
		{ID: "lib-002", Name: "Podcasts", MediaType: "podcast"},
	}
	m := New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", libs)
	firstItems := makeItems(2)
	secondItems := makeItems(2)
	secondItems[0].ID = "pod-1"
	secondItems[1].ID = "pod-2"

	m, _ = m.Update(LibraryItemsMsg{
		Items:     firstItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-001",
	})
	m.Configure("lib-002", libs)
	if !m.Loading() {
		t.Fatal("expected loading=true when configuring different library")
	}

	m, _ = m.Update(LibraryItemsMsg{
		Items:     secondItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-002",
	})

	// Re-configuring a previously-viewed library triggers a fresh fetch since
	// the screen no longer maintains an in-memory cache.
	m.Configure("lib-001", libs)
	if !m.Loading() {
		t.Fatal("expected loading=true when re-configuring a different library")
	}
	// Stale lib-002 items remain visible briefly until new data arrives.
	if len(m.Items()) != len(secondItems) {
		t.Fatalf("items length = %d, want %d", len(m.Items()), len(secondItems))
	}
	if m.Items()[0].ID != secondItems[0].ID {
		t.Fatalf("first stale item ID = %q, want %q", m.Items()[0].ID, secondItems[0].ID)
	}
}

func TestConfigureFetchesWhenSwitchingToPreviouslyEmptyLibrary(t *testing.T) {
	libs := []abs.Library{
		{ID: "lib-001", Name: "Books", MediaType: "book"},
		{ID: "lib-002", Name: "Podcasts", MediaType: "podcast"},
	}
	m := New(ui.DefaultStyles(), cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil, "lib-001", libs)

	firstItems := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{
		Items:     firstItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-001",
	})

	m.Configure("lib-002", libs)
	m, _ = m.Update(LibraryItemsMsg{
		Items:     nil,
		Total:     0,
		Page:      0,
		LibraryID: "lib-002",
	})

	// Without manual cache, switching back to a previously-empty library
	// re-enters the loading state and re-fetches.
	m.Configure("lib-002", libs)
	if !m.Loading() {
		t.Fatal("expected loading=true when re-configuring previously-empty library")
	}
	if len(m.Items()) != 0 {
		t.Fatalf("items length = %d, want 0", len(m.Items()))
	}
}

func TestInitSkipsFetchWhenItemsAlreadyLoaded(t *testing.T) {
	m := newTestModel()
	m.items = makeItems(2)
	m.contentLibrary = m.libraryID
	m.totalItems = 2

	if cmd := m.Init(); cmd != nil {
		t.Fatal("expected no init command when items are already loaded")
	}
}

func TestInitFetchesWhenConfiguredLibraryDiffersFromVisibleItems(t *testing.T) {
	libs := []abs.Library{
		{ID: "lib-001", Name: "Books", MediaType: "book"},
		{ID: "lib-002", Name: "Podcasts", MediaType: "podcast"},
	}
	m := New(ui.DefaultStyles(), nil, nil, "lib-001", libs)
	m.SetSize(80, 24)

	firstItems := makeItems(2)
	m, _ = m.Update(LibraryItemsMsg{
		Items:     firstItems,
		Total:     2,
		Page:      0,
		LibraryID: "lib-001",
	})

	m.Configure("lib-002", libs)
	if len(m.Items()) != len(firstItems) {
		t.Fatalf("expected stale items to remain visible, got %d items", len(m.Items()))
	}
	if m.contentLibrary != "lib-001" {
		t.Fatalf("contentLibrary = %q, want lib-001 before fetch", m.contentLibrary)
	}

	cmd := m.Init()
	if cmd == nil {
		t.Fatal("expected init to fetch uncached configured library even with stale items visible")
	}

	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("expected tea.BatchMsg, got %T", msg)
	}
	var gotFetch bool
	for _, batchCmd := range batch {
		batchMsg := batchCmd()
		if lm, ok := batchMsg.(LibraryItemsMsg); ok {
			if lm.Err != nil {
				gotFetch = true
				break
			}
		}
	}
	if !gotFetch {
		t.Fatal("expected init batch to include library fetch command")
	}
}

func containsString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestLibraryItemsMsgPrefersCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":"cache-1","libraryId":"lib-race","mediaType":"book","media":{"metadata":{"title":"Cached Book"}}}],"total":1,"limit":100,"page":0}`))
	}))
	defer srv.Close()

	c := search.NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	_ = c.Prepare(context.Background(), "lib-race", "book")

	libs := []abs.Library{
		{ID: "lib-race", MediaType: "book"},
	}
	m := New(ui.DefaultStyles(), nil, c, "lib-race", libs)
	m.loading = true

	pageItems := []abs.LibraryItem{
		{ID: "page-1", LibraryID: "lib-race", MediaType: "book"},
	}
	msg := LibraryItemsMsg{
		Items:     pageItems,
		Total:     1,
		Page:      0,
		LibraryID: "lib-race",
	}

	m, _ = m.Update(msg)

	if len(m.Items()) != 1 {
		t.Fatalf("expected 1 item, got %d", len(m.Items()))
	}
	if m.Items()[0].ID != "cache-1" {
		t.Errorf("expected cached item 'cache-1', got '%s'", m.Items()[0].ID)
	}
}

func newPreparedSearchCache(t *testing.T, libraryID string, items int) *search.Cache {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/series") {
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":50,"page":0}`))
			return
		}
		results := make([]string, items)
		for i := range results {
			results[i] = fmt.Sprintf(`{"id":"item-%d","libraryId":%q,"mediaType":"book","media":{"metadata":{"title":"Book %d"}}}`, i, libraryID, i)
		}
		_, _ = fmt.Fprintf(w, `{"results":[%s],"total":%d,"limit":50,"page":0}`, strings.Join(results, ","), items)
	}))
	t.Cleanup(srv.Close)
	return search.NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
}

func TestSearchCacheReadyClearsEarlierError(t *testing.T) {
	c := newPreparedSearchCache(t, "lib-001", 2)
	libs := []abs.Library{{ID: "lib-001", MediaType: "book"}}
	m := New(ui.DefaultStyles(), nil, c, "lib-001", libs)
	m, _ = m.Update(LibraryItemsMsg{LibraryID: "lib-001", Err: fmt.Errorf("network error")})

	if err := c.Prepare(context.Background(), "lib-001", "book"); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	m, _ = m.Update(search.CacheReadyMsg{LibraryID: "lib-001"})

	if m.Error() != nil {
		t.Fatalf("Error() = %v after the cache load, want nil", m.Error())
	}
	if len(m.Items()) != 2 {
		t.Fatalf("items = %d, want 2", len(m.Items()))
	}
}

func TestLatePageAfterCacheLoadIsDropped(t *testing.T) {
	c := newPreparedSearchCache(t, "lib-001", 4)
	libs := []abs.Library{{ID: "lib-001", MediaType: "book"}}
	m := New(ui.DefaultStyles(), nil, c, "lib-001", libs)

	// Page 0 comes from the server before the search cache is ready.
	m, _ = m.Update(LibraryItemsMsg{Items: makeItems(2), Total: 4, Page: 0, LibraryID: "lib-001"})
	// The search cache gets ready while the fetch of page 1 is in flight.
	if err := c.Prepare(context.Background(), "lib-001", "book"); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	m, _ = m.Update(search.CacheReadyMsg{LibraryID: "lib-001"})
	m, _ = m.Update(LibraryItemsMsg{Items: makeItems(4)[2:], Total: 4, Page: 1, LibraryID: "lib-001"})

	if len(m.Items()) != 4 {
		t.Fatalf("items = %d, want the 4 items of the cache", len(m.Items()))
	}
}

func TestNextLibTriggersPrebuild(t *testing.T) {
	libs := []abs.Library{
		{ID: "lib-1", Name: "Books", MediaType: "book"},
		{ID: "lib-2", Name: "Podcasts", MediaType: "podcast"},
	}
	c := search.NewCache(cache.NewClient(abs.NewClient("http://test", "tok"), nil), nil)
	m := New(ui.DefaultStyles(), nil, c, "lib-1", libs)

	msg := tea.KeyMsg{Type: tea.KeyTab}
	_, cmd := m.Update(msg)

	if cmd == nil {
		t.Fatal("expected a command after TAB")
	}

	batchMsg := cmd()
	batch, ok := batchMsg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("expected tea.BatchMsg, got %T", batchMsg)
	}

	var gotLibraryItemsMsg bool
	var gotPrewarmDoneMsg bool

	for _, batchCmd := range batch {
		if batchCmd == nil {
			continue
		}
		res := batchCmd()
		switch res.(type) {
		case LibraryItemsMsg:
			gotLibraryItemsMsg = true
		case search.CacheReadyMsg:
			gotPrewarmDoneMsg = true
		}
	}

	if !gotLibraryItemsMsg {
		t.Error("expected LibraryItemsMsg from batch")
	}
	if !gotPrewarmDoneMsg {
		t.Error("expected CacheReadyMsg from batch")
	}
}

func TestLibraryFilterIgnoresDiacritics(t *testing.T) {
	m := newTestModelNoClient()
	m.list.SetItems([]list.Item{
		ListItem{Item: abs.LibraryItem{ID: "1", Media: abs.Media{Metadata: abs.MediaMetadata{Title: "Łódź"}}}},
		ListItem{Item: abs.LibraryItem{ID: "2", Media: abs.Media{Metadata: abs.MediaMetadata{Title: "Solaris"}}}},
	})
	m.list.SetFilterText("lodz")

	visible := m.list.VisibleItems()
	if len(visible) != 1 || visible[0].(ListItem).Item.ID != "1" {
		t.Fatalf("visible items for lodz = %+v, want only Łódź", visible)
	}
}
