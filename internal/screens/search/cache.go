package search

import (
	"context"
	"encoding/gob"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/logger"
	"github.com/Thelost77/pine/internal/ui"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/sahilm/fuzzy"
)

func init() {
	gob.Register(PersistedSnapshot{})
	gob.Register(PersistedEntry{})
}

// PersistedSnapshot is a gob-serializable representation of a librarySnapshot
// for disk cache persistence.
type PersistedSnapshot struct {
	LibraryID      string
	MediaType      string
	BuiltAt        time.Time
	LastAccessedAt time.Time
	Entries        []PersistedEntry
	Items          []abs.LibraryItem
}

// PersistedEntry is a gob-serializable representation of snapshotEntry.
type PersistedEntry struct {
	ItemID    string
	LibraryID string
	MediaType string
	Title     string
	Author    string
	Duration  float64

	SeriesID   string
	SeriesName string

	EpisodeID    string
	EpisodeTitle string

	PrimarySearchText   string
	SecondarySearchText string
	CombinedSearchText  string
	FuzzySearchText     string
	PrimaryTokens       []string
	CombinedTokens      []string
}

func (e snapshotEntry) toPersisted() PersistedEntry {
	return PersistedEntry{
		ItemID:              e.itemID,
		LibraryID:           e.libraryID,
		MediaType:           e.mediaType,
		Title:               e.title,
		Author:              e.author,
		Duration:            e.duration,
		SeriesID:            e.seriesID,
		SeriesName:          e.seriesName,
		EpisodeID:           e.episodeID,
		EpisodeTitle:        e.episodeTitle,
		PrimarySearchText:   e.primarySearchText,
		SecondarySearchText: e.secondarySearchText,
		CombinedSearchText:  e.combinedSearchText,
		FuzzySearchText:     e.fuzzySearchText,
		PrimaryTokens:       e.primaryTokens,
		CombinedTokens:      e.combinedTokens,
	}
}

func toSnapshotEntries(entries []PersistedEntry) []snapshotEntry {
	result := make([]snapshotEntry, len(entries))
	for i, e := range entries {
		result[i] = snapshotEntry{
			itemID:              e.ItemID,
			libraryID:           e.LibraryID,
			mediaType:           e.MediaType,
			title:               e.Title,
			author:              e.Author,
			duration:            e.Duration,
			seriesID:            e.SeriesID,
			seriesName:          e.SeriesName,
			episodeID:           e.EpisodeID,
			episodeTitle:        e.EpisodeTitle,
			primarySearchText:   e.PrimarySearchText,
			secondarySearchText: e.SecondarySearchText,
			combinedSearchText:  e.CombinedSearchText,
			fuzzySearchText:     e.FuzzySearchText,
			primaryTokens:       e.PrimaryTokens,
			combinedTokens:      e.CombinedTokens,
		}
	}
	return result
}

const (
	defaultCacheTTL   = 15 * time.Minute
	snapshotPageLimit = 50
)

// Cache keeps lightweight per-library search snapshots in memory.
type Cache struct {
	client *cache.Client
	store  *cache.Store
	ttl    time.Duration
	now    func() time.Time

	mu        sync.Mutex
	snapshots map[string]*librarySnapshot
	// builds holds the build in flight of each library. An invalidation
	// removes the build: its data can be from before the change, so it
	// stores nothing.
	builds map[string]*snapshotBuild
}

type snapshotBuild struct {
	done     chan struct{}
	snapshot *librarySnapshot
	err      error
}

type librarySnapshot struct {
	libraryID      string
	mediaType      string
	builtAt        time.Time
	lastAccessedAt time.Time
	entries        []snapshotEntry
	items          []abs.LibraryItem
}

type snapshotEntry struct {
	itemID    string
	libraryID string
	mediaType string
	title     string
	author    string
	duration  float64

	seriesID   string
	seriesName string

	episodeID    string
	episodeTitle string

	primarySearchText   string
	secondarySearchText string
	combinedSearchText  string
	fuzzySearchText     string
	primaryTokens       []string
	combinedTokens      []string
}

// NewCache creates a new in-memory search cache.
func NewCache(client *cache.Client, store *cache.Store) *Cache {
	c := &Cache{
		client:    client,
		store:     store,
		ttl:       defaultCacheTTL,
		now:       time.Now,
		snapshots: make(map[string]*librarySnapshot),
		builds:    make(map[string]*snapshotBuild),
	}
	if client != nil {
		client.OnInvalidate = func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			// The client clears the store before it calls this function. A
			// build can store its snapshot between the two steps.
			if c.store != nil {
				for libraryID := range c.snapshots {
					_ = c.store.Delete(cache.SearchSnapshotKey(libraryID))
				}
			}
			c.snapshots = make(map[string]*librarySnapshot)
			c.builds = make(map[string]*snapshotBuild)
		}
	}
	return c
}

// Invalidate removes the cached search snapshot for a library.
func (c *Cache) Invalidate(libraryID string) {
	if c == nil || libraryID == "" {
		return
	}
	c.mu.Lock()
	delete(c.snapshots, libraryID)
	delete(c.builds, libraryID)
	c.mu.Unlock()
}

// Prepare ensures the library snapshot exists before the user starts searching.
func (c *Cache) Prepare(ctx context.Context, libraryID, libraryMediaType string) error {
	if _, err := c.ensureSnapshot(ctx, libraryID, libraryMediaType); err != nil {
		return err
	}
	return nil
}

// CacheReadyMsg signals that the cache for a library is built.
type CacheReadyMsg struct {
	LibraryID string
}

// PrebuildCmd returns a tea.Cmd that builds the search cache in the background.
func (c *Cache) PrebuildCmd(libraryID, libraryMediaType string) tea.Cmd {
	return func() tea.Msg {
		// Use a detached background context since this runs asynchronously.
		err := c.Prepare(context.Background(), libraryID, libraryMediaType)
		if err != nil {
			logger.Error("PrebuildCmd failed to build cache", "err", err, "libraryID", libraryID)
		} else {
			logger.Info("PrebuildCmd successfully built cache", "libraryID", libraryID)
		}
		return CacheReadyMsg{LibraryID: libraryID}
	}
}

// Search returns search results from the cached snapshot of a library. The
// command palette calls it in the Update loop, so it does not wait for the
// network: if no snapshot is ready, it returns no results and builds the
// snapshot in the background.
func (c *Cache) Search(_ context.Context, libraryID, libraryMediaType, query string) ([]abs.LibraryItem, error) {
	normalized := normalizeQuery(query)
	if normalized == "" {
		return nil, nil
	}
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("not authenticated")
	}

	c.mu.Lock()
	snapshot, ok := c.readySnapshot(libraryID, libraryMediaType)
	c.mu.Unlock()
	if !ok {
		go func() {
			if err := c.Prepare(context.Background(), libraryID, libraryMediaType); err != nil {
				logger.Warn("search snapshot build failed", "libraryID", libraryID, "err", err)
			}
		}()
		return nil, nil
	}

	return snapshot.filter(normalized), nil
}

// TryGetAll returns all items from the cached snapshot if it is ready,
// otherwise it returns false. It does not block to build the snapshot.
func (c *Cache) TryGetAll(libraryID, libraryMediaType string) ([]abs.LibraryItem, bool) {
	if c == nil {
		return nil, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	snapshot, ok := c.readySnapshot(libraryID, libraryMediaType)
	if !ok {
		return nil, false
	}
	return snapshot.items, true
}

// readySnapshot returns the snapshot of a library from memory or from the
// store, with no network request. The caller holds c.mu.
func (c *Cache) readySnapshot(libraryID, libraryMediaType string) (*librarySnapshot, bool) {
	resolvedID, resolvedMediaType := libraryID, libraryMediaType // Best effort without blocking

	// 1. Check in-memory cache
	if snapshot, ok := c.snapshots[resolvedID]; ok {
		if c.now().Sub(snapshot.builtAt) <= c.ttl && snapshot.mediaType == resolvedMediaType {
			snapshot.lastAccessedAt = c.now()
			return snapshot, true
		}
	}

	// 2. Check SQLite cache
	var persisted PersistedSnapshot
	if c.store != nil {
		if hit, _ := c.store.Get(cache.SearchSnapshotKey(resolvedID), &persisted); hit {
			if c.now().Sub(persisted.BuiltAt) <= c.ttl && persisted.MediaType == resolvedMediaType {
				// Prevent loading legacy cache where Items was not saved yet
				if len(persisted.Items) > 0 || len(persisted.Entries) == 0 {
					snapshot := &librarySnapshot{
						libraryID:      persisted.LibraryID,
						mediaType:      persisted.MediaType,
						builtAt:        persisted.BuiltAt,
						lastAccessedAt: c.now(),
						entries:        toSnapshotEntries(persisted.Entries),
						items:          persisted.Items,
					}
					c.snapshots[resolvedID] = snapshot
					return snapshot, true
				}
			}
		}
	}

	return nil, false
}

func (c *Cache) ensureSnapshot(ctx context.Context, libraryID, libraryMediaType string) (*librarySnapshot, error) {
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("not authenticated")
	}

	resolvedID, resolvedMediaType, err := c.resolveLibrary(ctx, libraryID, libraryMediaType)
	if err != nil {
		return nil, err
	}
	if resolvedID == "" {
		return &librarySnapshot{libraryID: "", mediaType: resolvedMediaType}, nil
	}

	now := c.now()

	c.mu.Lock()
	if snapshot, ok := c.snapshots[resolvedID]; ok && snapshot.mediaType == resolvedMediaType && now.Sub(snapshot.builtAt) < c.ttl {
		snapshot.lastAccessedAt = now
		c.mu.Unlock()
		return snapshot, nil
	}
	c.mu.Unlock()

	// Try to restore from disk cache
	if c.store != nil {
		var persisted PersistedSnapshot
		if hit, _ := c.store.Get(cache.SearchSnapshotKey(resolvedID), &persisted); hit && persisted.MediaType == resolvedMediaType && (len(persisted.Items) > 0 || len(persisted.Entries) == 0) {
			snapshot := &librarySnapshot{
				libraryID:      persisted.LibraryID,
				mediaType:      persisted.MediaType,
				builtAt:        persisted.BuiltAt,
				lastAccessedAt: persisted.LastAccessedAt,
				entries:        toSnapshotEntries(persisted.Entries),
				items:          persisted.Items,
			}
			c.mu.Lock()
			c.snapshots[resolvedID] = snapshot
			c.mu.Unlock()
			return snapshot, nil
		}
	}

	c.mu.Lock()
	if build, ok := c.builds[resolvedID]; ok {
		c.mu.Unlock()
		select {
		case <-build.done:
			return build.snapshot, build.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	build := &snapshotBuild{done: make(chan struct{})}
	c.builds[resolvedID] = build
	c.mu.Unlock()

	snapshot, err := c.buildSnapshot(ctx, resolvedID, resolvedMediaType)
	if err == nil {
		snapshot.builtAt = now
		snapshot.lastAccessedAt = now
	}

	// The check of the build and the writes are one step under c.mu, so an
	// invalidation comes before or after both.
	c.mu.Lock()
	current := c.builds[resolvedID] == build
	if current {
		delete(c.builds, resolvedID)
	}
	if err == nil && current {
		// Persist to disk cache
		if c.store != nil {
			persistedEntries := make([]PersistedEntry, len(snapshot.entries))
			for i, e := range snapshot.entries {
				persistedEntries[i] = e.toPersisted()
			}
			_ = c.store.Put(cache.SearchSnapshotKey(resolvedID), PersistedSnapshot{
				LibraryID:      snapshot.libraryID,
				MediaType:      snapshot.mediaType,
				BuiltAt:        now,
				LastAccessedAt: now,
				Entries:        persistedEntries,
				Items:          snapshot.items,
			}, c.ttl)
		}
		c.snapshots[resolvedID] = snapshot
	}
	build.snapshot = snapshot
	build.err = err
	close(build.done)
	c.mu.Unlock()

	return snapshot, err
}

func (c *Cache) buildSnapshot(ctx context.Context, libraryID, libraryMediaType string) (*librarySnapshot, error) {
	switch libraryMediaType {
	case "podcast":
		return c.buildPodcastSnapshot(ctx, libraryID)
	default:
		var wg sync.WaitGroup
		var bookSnap, seriesSnap *librarySnapshot
		var bookErr, seriesErr error

		wg.Add(2)
		go func() {
			defer wg.Done()
			bookSnap, bookErr = c.buildBookSnapshot(ctx, libraryID)
		}()
		go func() {
			defer wg.Done()
			seriesSnap, seriesErr = c.buildSeriesSnapshot(ctx, libraryID)
		}()
		wg.Wait()

		if bookErr != nil {
			return nil, bookErr
		}
		if seriesErr == nil && seriesSnap != nil {
			bookSnap.entries = append(bookSnap.entries, seriesSnap.entries...)
		}
		return bookSnap, nil
	}
}

func (c *Cache) buildBookSnapshot(ctx context.Context, libraryID string) (*librarySnapshot, error) {
	entries := make([]snapshotEntry, 0)
	items := make([]abs.LibraryItem, 0)
	page := 0

	for {
		resp, err := c.client.GetLibraryItems(ctx, libraryID, page, snapshotPageLimit)
		if err != nil {
			return nil, fmt.Errorf("list library items: %w", err)
		}

		items = append(items, resp.Results...)

		for _, item := range resp.Results {
			author := item.Media.Metadata.DisplayAuthor()
			if author == "Unknown author" {
				author = ""
			}
			entries = append(entries, snapshotEntry{
				itemID:              item.ID,
				libraryID:           item.LibraryID,
				mediaType:           item.MediaType,
				title:               item.Media.Metadata.Title,
				author:              author,
				duration:            item.Media.TotalDuration(),
				primarySearchText:   normalizeSearchText(item.Media.Metadata.Title),
				secondarySearchText: normalizeSearchText(author),
				combinedSearchText:  combineSearchText(item.Media.Metadata.Title, author),
				fuzzySearchText:     compactNormalizedText(combineSearchText(item.Media.Metadata.Title, author)),
				primaryTokens:       tokenizeSearchText(normalizeSearchText(item.Media.Metadata.Title)),
				combinedTokens:      tokenizeSearchText(combineSearchText(item.Media.Metadata.Title, author)),
			})
		}

		if len(resp.Results) == 0 || len(resp.Results) < snapshotPageLimit {
			break
		}
		loaded := (page + 1) * snapshotPageLimit
		if resp.Total > 0 && loaded >= resp.Total {
			break
		}
		page++
	}

	return &librarySnapshot{
		libraryID: libraryID,
		mediaType: "book",
		entries:   entries,
		items:     items,
	}, nil
}

func (c *Cache) buildSeriesSnapshot(ctx context.Context, libraryID string) (*librarySnapshot, error) {
	entries := make([]snapshotEntry, 0)
	page := 0

	for {
		resp, err := c.client.GetLibrarySeries(ctx, libraryID, page, snapshotPageLimit)
		if err != nil {
			return nil, fmt.Errorf("list library series: %w", err)
		}

		for _, series := range resp.Results {
			entries = append(entries, snapshotEntry{
				seriesID:            series.ID,
				libraryID:           libraryID,
				mediaType:           "series",
				seriesName:          series.Name,
				primarySearchText:   normalizeSearchText(series.Name),
				secondarySearchText: "",
				combinedSearchText:  normalizeSearchText(series.Name),
				fuzzySearchText:     compactNormalizedText(normalizeSearchText(series.Name)),
				primaryTokens:       tokenizeSearchText(normalizeSearchText(series.Name)),
				combinedTokens:      tokenizeSearchText(normalizeSearchText(series.Name)),
			})
		}

		if len(resp.Results) == 0 || len(resp.Results) < snapshotPageLimit {
			break
		}
		loaded := (page + 1) * snapshotPageLimit
		if resp.Total > 0 && loaded >= resp.Total {
			break
		}
		page++
	}

	return &librarySnapshot{
		libraryID: libraryID,
		mediaType: "series",
		entries:   entries,
	}, nil
}

func (c *Cache) buildPodcastSnapshot(ctx context.Context, libraryID string) (*librarySnapshot, error) {
	entries := make([]snapshotEntry, 0)
	items := make([]abs.LibraryItem, 0)
	page := 0

	for {
		resp, err := c.client.GetLibraryItems(ctx, libraryID, page, snapshotPageLimit)
		if err != nil {
			return nil, fmt.Errorf("list podcast library items: %w", err)
		}

		ids := make([]string, len(resp.Results))
		for i, item := range resp.Results {
			ids[i] = item.ID
		}
		fullItems, err := c.client.GetLibraryItemsBatch(ctx, ids)
		if err != nil {
			return nil, err
		}

		for _, fullItem := range fullItems {
			if fullItem == nil {
				continue
			}
			items = append(items, *fullItem)

			author := fullItem.Media.Metadata.DisplayAuthor()
			if author == "Unknown author" {
				author = ""
			}

			// Add the podcast itself to the search index
			entries = append(entries, snapshotEntry{
				itemID:              fullItem.ID,
				libraryID:           fullItem.LibraryID,
				mediaType:           "podcast",
				title:               fullItem.Media.Metadata.Title,
				author:              author,
				duration:            fullItem.Media.TotalDuration(),
				primarySearchText:   normalizeSearchText(fullItem.Media.Metadata.Title),
				secondarySearchText: normalizeSearchText(author),
				combinedSearchText:  combineSearchText(fullItem.Media.Metadata.Title, author),
				fuzzySearchText:     compactNormalizedText(combineSearchText(fullItem.Media.Metadata.Title, author)),
				primaryTokens:       tokenizeSearchText(normalizeSearchText(fullItem.Media.Metadata.Title)),
				combinedTokens:      tokenizeSearchText(combineSearchText(fullItem.Media.Metadata.Title, author)),
			})

			for _, ep := range fullItem.Media.Episodes {
				if strings.TrimSpace(ep.Title) == "" {
					continue
				}
				entries = append(entries, snapshotEntry{
					itemID:              fullItem.ID,
					libraryID:           fullItem.LibraryID,
					mediaType:           "podcast",
					title:               fullItem.Media.Metadata.Title,
					author:              author,
					duration:            ep.Duration,
					episodeID:           ep.ID,
					episodeTitle:        ep.Title,
					primarySearchText:   normalizeSearchText(ep.Title),
					secondarySearchText: normalizeSearchText(fullItem.Media.Metadata.Title),
					combinedSearchText:  combineSearchText(ep.Title, fullItem.Media.Metadata.Title),
					fuzzySearchText:     compactNormalizedText(combineSearchText(ep.Title, fullItem.Media.Metadata.Title)),
					primaryTokens:       tokenizeSearchText(normalizeSearchText(ep.Title)),
					combinedTokens:      tokenizeSearchText(combineSearchText(ep.Title, fullItem.Media.Metadata.Title)),
				})
			}
		}

		if len(resp.Results) == 0 || len(resp.Results) < snapshotPageLimit {
			break
		}
		loaded := (page + 1) * snapshotPageLimit
		if resp.Total > 0 && loaded >= resp.Total {
			break
		}
		page++
	}

	return &librarySnapshot{
		libraryID: libraryID,
		mediaType: "podcast",
		entries:   entries,
		items:     items,
	}, nil
}

func (c *Cache) resolveLibrary(ctx context.Context, libraryID, libraryMediaType string) (string, string, error) {
	if libraryID != "" && libraryMediaType != "" {
		return libraryID, libraryMediaType, nil
	}

	libs, err := c.client.GetLibraries(ctx)
	if err != nil {
		return "", "", fmt.Errorf("fetch libraries: %w", err)
	}
	libs = c.client.FilterAudioLibraries(ctx, libs)
	if len(libs) == 0 {
		return "", "", nil
	}
	if libraryID == "" {
		return libs[0].ID, libs[0].MediaType, nil
	}
	for _, lib := range libs {
		if lib.ID == libraryID {
			return lib.ID, lib.MediaType, nil
		}
	}
	return "", "", nil
}

func (s *librarySnapshot) filter(normalizedQuery string) []abs.LibraryItem {
	queryTokens := tokenizeSearchText(normalizedQuery)
	compactQuery := compactNormalizedText(normalizedQuery)
	fuzzyScores := make(map[int]int)
	fuzzyMatched := make(map[int]bool)
	if len(compactQuery) >= 2 {
		for _, match := range fuzzy.FindFromNoSort(compactQuery, snapshotSource{s.entries}) {
			fuzzyScores[match.Index] = match.Score
			fuzzyMatched[match.Index] = true
		}
	}

	candidates := make([]rankedSnapshotEntry, 0)
	for idx, entry := range s.entries {
		score, ok := entry.matchScore(normalizedQuery, queryTokens, fuzzyScores[idx], fuzzyMatched[idx])
		if !ok {
			continue
		}
		candidates = append(candidates, rankedSnapshotEntry{
			index: idx,
			score: score,
			entry: entry,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score == candidates[j].score {
			return candidates[i].index < candidates[j].index
		}
		return candidates[i].score > candidates[j].score
	})

	results := make([]abs.LibraryItem, 0, len(candidates))
	for _, candidate := range candidates {
		switch candidate.entry.mediaType {
		case "podcast":
			results = append(results, candidate.entry.podcastResult())
		case "series":
			results = append(results, candidate.entry.seriesResult())
		default:
			results = append(results, candidate.entry.bookResult())
		}
	}
	return results
}

type snapshotSource struct {
	entries []snapshotEntry
}

func (s snapshotSource) Len() int {
	return len(s.entries)
}

func (s snapshotSource) String(i int) string {
	return s.entries[i].fuzzySearchText
}

type rankedSnapshotEntry struct {
	index int
	score int
	entry snapshotEntry
}

func (e snapshotEntry) matchScore(normalizedQuery string, queryTokens []string, fuzzyScore int, fuzzyHit bool) (int, bool) {
	score := 0
	matched := false

	if idx := strings.Index(e.primarySearchText, normalizedQuery); idx >= 0 {
		score += 100000 - idx
		matched = true
	}
	if idx := strings.Index(e.secondarySearchText, normalizedQuery); idx >= 0 {
		score += 70000 - idx
		matched = true
	}
	if idx := strings.Index(e.combinedSearchText, normalizedQuery); idx >= 0 {
		score += 85000 - idx
		matched = true
	}
	if allTokensPrefixMatch(queryTokens, e.primaryTokens) {
		score += 90000 + tokenPrefixBonus(queryTokens, e.primaryTokens)
		matched = true
	}
	if allTokensPrefixMatch(queryTokens, e.combinedTokens) {
		score += 80000 + tokenPrefixBonus(queryTokens, e.combinedTokens)
		matched = true
	}
	if fuzzyHit {
		score += 5000 + fuzzyScore
		matched = true
	}

	return score, matched
}

func allTokensPrefixMatch(queryTokens, candidateTokens []string) bool {
	if len(queryTokens) == 0 || len(candidateTokens) == 0 {
		return false
	}
	for _, queryToken := range queryTokens {
		found := false
		for _, candidateToken := range candidateTokens {
			if strings.HasPrefix(candidateToken, queryToken) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func tokenPrefixBonus(queryTokens, candidateTokens []string) int {
	bonus := 0
	for _, queryToken := range queryTokens {
		for _, candidateToken := range candidateTokens {
			if strings.HasPrefix(candidateToken, queryToken) {
				bonus += max(1, len(queryToken))*10 - (len(candidateToken) - len(queryToken))
				break
			}
		}
	}
	return bonus
}

func (e snapshotEntry) bookResult() abs.LibraryItem {
	var author *string
	if e.author != "" {
		authorValue := e.author
		author = &authorValue
	}
	var duration *float64
	if e.duration > 0 {
		durationValue := e.duration
		duration = &durationValue
	}
	return abs.LibraryItem{
		ID:        e.itemID,
		LibraryID: e.libraryID,
		MediaType: "book",
		Media: abs.Media{
			Metadata: abs.MediaMetadata{
				Title:      e.title,
				AuthorName: author,
				Duration:   duration,
			},
		},
	}
}

func (e snapshotEntry) podcastResult() abs.LibraryItem {
	var authorName *string
	if e.author != "" {
		authorName = &e.author
	}
	item := abs.LibraryItem{
		ID:        e.itemID,
		LibraryID: e.libraryID,
		MediaType: "podcast",
		Media: abs.Media{
			Metadata: abs.MediaMetadata{
				Title:      e.title,
				AuthorName: authorName,
			},
		},
	}
	if e.episodeID != "" || e.episodeTitle != "" {
		ep := abs.PodcastEpisode{
			ID:       e.episodeID,
			Title:    e.episodeTitle,
			Duration: e.duration,
		}
		item.RecentEpisode = &ep
		item.Media.Episodes = []abs.PodcastEpisode{ep}
	}
	return item
}

func (e snapshotEntry) seriesResult() abs.LibraryItem {
	return abs.LibraryItem{
		ID:        e.seriesID,
		LibraryID: e.libraryID,
		MediaType: "series",
		Media: abs.Media{
			Metadata: abs.MediaMetadata{
				Title: e.seriesName,
			},
		},
	}
}

func normalizeQuery(query string) string {
	return normalizeSearchText(query)
}

func normalizeSearchText(text string) string {
	var builder strings.Builder
	lastWasSpace := true
	for _, r := range strings.ToLower(ui.FoldDiacritics(text)) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			builder.WriteRune(r)
			lastWasSpace = false
		case !lastWasSpace:
			builder.WriteByte(' ')
			lastWasSpace = true
		}
	}
	return strings.TrimSpace(builder.String())
}

func compactNormalizedText(text string) string {
	return strings.ReplaceAll(text, " ", "")
}

func combineSearchText(parts ...string) string {
	normalizedParts := make([]string, 0, len(parts))
	for _, part := range parts {
		normalized := normalizeSearchText(part)
		if normalized == "" {
			continue
		}
		normalizedParts = append(normalizedParts, normalized)
	}
	return strings.Join(normalizedParts, " ")
}

func tokenizeSearchText(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Fields(text)
}
