package search

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/db"
)

func TestCacheReusesPodcastSnapshotAcrossQueries(t *testing.T) {
	var listCalls int
	var itemCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/libraries/lib-pod/items":
			listCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":[{"id":"pod-001","libraryId":"lib-pod","mediaType":"podcast","media":{"metadata":{"title":"Joe Rogan"}}}],
				"total":1,
				"limit":100,
				"page":0
			}`))
		case "/api/items/pod-001":
			itemCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"pod-001",
				"libraryId":"lib-pod",
				"mediaType":"podcast",
				"media":{
					"metadata":{"title":"Joe Rogan"},
					"episodes":[
						{"id":"ep-001","title":"Jason...","duration":3600},
						{"id":"ep-002","title":"Carl...","duration":1800}
					]
				}
			}`))
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	if err := cache.Prepare(context.Background(), "lib-pod", "podcast"); err != nil {
		t.Fatalf("Prepare() error: %v", err)
	}

	first, err := cache.Search(context.Background(), "lib-pod", "podcast", "Joe")
	if err != nil {
		t.Fatalf("first Search() error: %v", err)
	}
	second, err := cache.Search(context.Background(), "lib-pod", "podcast", "Rogan")
	if err != nil {
		t.Fatalf("second Search() error: %v", err)
	}

	if len(first) < 1 || first[0].Media.Metadata.Title != "Joe Rogan" {
		t.Fatalf("unexpected first results: %#v", first)
	}
	if len(second) < 1 || second[0].Media.Metadata.Title != "Joe Rogan" {
		t.Fatalf("unexpected second results: %#v", second)
	}
	if listCalls != 1 {
		t.Fatalf("library list calls = %d, want 1", listCalls)
	}
	if itemCalls != 1 {
		t.Fatalf("item expansion calls = %d, want 1", itemCalls)
	}

	// Verify searching by episode title matches specific episode
	epResults, err := cache.Search(context.Background(), "lib-pod", "podcast", "Jason")
	if err != nil {
		t.Fatalf("episode Search() error: %v", err)
	}
	if len(epResults) < 1 || epResults[0].RecentEpisode == nil || epResults[0].RecentEpisode.Title != "Jason..." {
		t.Fatalf("unexpected episode results: %#v", epResults)
	}
}

func TestCacheKeepsSnapshotsPerLibraryID(t *testing.T) {
	calls := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/libraries/lib-a/items":
			calls["lib-a"]++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":[{"id":"book-001","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Alpha","authorName":"Ann","duration":3600}}}],
				"total":1,
				"limit":100,
				"page":0
			}`))
		case "/api/libraries/lib-b/items":
			calls["lib-b"]++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":[{"id":"book-002","libraryId":"lib-b","mediaType":"book","media":{"metadata":{"title":"Beta","authorName":"Bob","duration":2400}}}],
				"total":1,
				"limit":100,
				"page":0
			}`))
		case "/api/libraries/lib-a/series", "/api/libraries/lib-b/series":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)

	if err := cache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("prepare lib-a: %v", err)
	}
	if err := cache.Prepare(context.Background(), "lib-b", "book"); err != nil {
		t.Fatalf("prepare lib-b: %v", err)
	}
	if results, err := cache.Search(context.Background(), "lib-a", "book", "ann"); err != nil || len(results) != 1 {
		t.Fatalf("search lib-a again = %d results, err %v; want 1", len(results), err)
	}

	if calls["lib-a"] != 1 {
		t.Fatalf("lib-a calls = %d, want 1", calls["lib-a"])
	}
	if calls["lib-b"] != 1 {
		t.Fatalf("lib-b calls = %d, want 1", calls["lib-b"])
	}
}

func TestCacheRebuildsStaleSnapshot(t *testing.T) {
	var listCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/libraries/lib-a/series" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
			return
		}
		if r.URL.Path != "/api/libraries/lib-a/items" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		listCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results":[{"id":"book-001","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Alpha","authorName":"Ann","duration":3600}}}],
			"total":1,
			"limit":100,
			"page":0
		}`))
	}))
	defer srv.Close()

	now := time.Unix(1000, 0)
	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	cache.ttl = time.Minute
	cache.now = func() time.Time { return now }

	if err := cache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := cache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("second prepare: %v", err)
	}

	if listCalls != 2 {
		t.Fatalf("list calls = %d, want 2", listCalls)
	}
}

func TestCacheInvalidationDiscardsInFlightBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/libraries/lib-1/items":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":[{"id":"book-1","libraryId":"lib-1","mediaType":"book","media":{"metadata":{"title":"Old Title","authorName":"Author"}}}],
				"total":1,
				"limit":100,
				"page":0
			}`))
		case "/api/libraries/lib-1/series":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	ctx := context.Background()
	_ = cache.Prepare(ctx, "lib-1", "book")
	cache.Invalidate("lib-1")

	cache.mu.Lock()
	_, ok := cache.snapshots["lib-1"]
	cache.mu.Unlock()
	if ok {
		t.Fatal("expected snapshot to be removed after invalidation")
	}
}

func TestCachePodcastSearchMatchesNumericTokenAfterPunctuation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/libraries/lib-pod/items":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":[{"id":"pod-001","libraryId":"lib-pod","mediaType":"podcast","media":{"metadata":{"title":"$100M+ Advice That'll Piss Off Every Business Guru (ft. DHH) [9xOaqIkaBZQ]"}}}],
				"total":1,
				"limit":100,
				"page":0
			}`))
		case "/api/items/pod-001":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"pod-001",
				"libraryId":"lib-pod",
				"mediaType":"podcast",
				"media":{
					"metadata":{"title":"$100M+ Advice That'll Piss Off Every Business Guru (ft. DHH) [9xOaqIkaBZQ]"},
					"episodes":[]
				}
			}`))
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	if err := cache.Prepare(context.Background(), "lib-pod", "podcast"); err != nil {
		t.Fatalf("Prepare() error: %v", err)
	}

	results, err := cache.Search(context.Background(), "lib-pod", "podcast", "100")
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Media.Metadata.Title != "$100M+ Advice That'll Piss Off Every Business Guru (ft. DHH) [9xOaqIkaBZQ]" {
		t.Fatalf("unexpected result: %#v", results)
	}
}

func TestCacheBookSearchUsesFuzzyFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/libraries/lib-a/series" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
			return
		}
		if r.URL.Path != "/api/libraries/lib-a/items" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results":[
				{"id":"book-001","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"The Great Gatsby","authorName":"F. Scott Fitzgerald","duration":3600}}},
				{"id":"book-002","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Gone Girl","authorName":"Gillian Flynn","duration":4200}}}
			],
			"total":2,
			"limit":100,
			"page":0
		}`))
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	if err := cache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("Prepare() error: %v", err)
	}

	results, err := cache.Search(context.Background(), "lib-a", "book", "tgg")
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("expected fuzzy results")
	}
	if results[0].Media.Metadata.Title != "The Great Gatsby" {
		t.Fatalf("top fuzzy result = %q, want %q", results[0].Media.Metadata.Title, "The Great Gatsby")
	}
}

func TestCacheSearchIgnoresDiacritics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/libraries/lib-a/series" {
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"results":[
				{"id":"book-001","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Łódź","authorName":"Józef Żółty","duration":3600}}},
				{"id":"book-002","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Solaris","authorName":"Stanisław Lem","duration":4200}}}
			],
			"total":2,
			"limit":100,
			"page":0
		}`))
	}))
	defer srv.Close()

	cache := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)
	if err := cache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("Prepare() error: %v", err)
	}

	for query, want := range map[string]string{
		"lodz":         "Łódź",
		"łódź":         "Łódź",
		"jozef zolty":  "Łódź",
		"stanislaw":    "Solaris",
		"stanisław le": "Solaris",
	} {
		results, err := cache.Search(context.Background(), "lib-a", "book", query)
		if err != nil {
			t.Fatalf("Search(%q) error: %v", query, err)
		}
		if len(results) != 1 || results[0].Media.Metadata.Title != want {
			t.Errorf("Search(%q) = %+v, want only %q", query, results, want)
		}
	}
}

func TestNormalizeSearchText(t *testing.T) {
	got := normalizeSearchText("$100M+ Advice That'll Piss Off Every Business Guru (ft. DHH) [9xOaqIkaBZQ]")
	want := "100m advice that ll piss off every business guru ft dhh 9xoaqikabzq"
	if got != want {
		t.Fatalf("normalizeSearchText() = %q, want %q", got, want)
	}
}

func TestCachePersistsSnapshotToDiskAndRestoresOnRestart(t *testing.T) {
	var listCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/libraries/lib-a/series" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":100,"page":0}`))
			return
		}
		if r.URL.Path != "/api/libraries/lib-a/items" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		listCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results":[{"id":"book-001","libraryId":"lib-a","mediaType":"book","media":{"metadata":{"title":"Alpha","authorName":"Ann","duration":3600}}}],
			"total":1,
			"limit":100,
			"page":0
		}`))
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	dbStore, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = dbStore.Close() }()

	cacheStore := cache.NewStore(dbStore)
	client := cache.NewClient(abs.NewClient(srv.URL, "tok"), nil)

	// Build snapshot with first cache instance
	firstCache := NewCache(client, cacheStore)
	if err := firstCache.Prepare(context.Background(), "lib-a", "book"); err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	results1, err := firstCache.Search(context.Background(), "lib-a", "book", "alp")
	if err != nil {
		t.Fatalf("first search: %v", err)
	}
	if len(results1) != 1 || results1[0].Media.Metadata.Title != "Alpha" {
		t.Fatalf("unexpected first results: %#v", results1)
	}
	if listCalls != 1 {
		t.Fatalf("list calls after first search = %d, want 1", listCalls)
	}

	// Simulate restart: create new cache instance with same store
	secondCache := NewCache(client, cacheStore)
	results2, err := secondCache.Search(context.Background(), "lib-a", "book", "alp")
	if err != nil {
		t.Fatalf("second search after restart: %v", err)
	}
	if len(results2) != 1 || results2[0].Media.Metadata.Title != "Alpha" {
		t.Fatalf("unexpected second results: %#v", results2)
	}
	if listCalls != 1 {
		t.Fatalf("list calls after restart = %d, want 1 (should have loaded from disk)", listCalls)
	}
}

func TestBuildSnapshotPagination(t *testing.T) {
	var listCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/libraries/lib-pagi/items" && r.URL.Path != "/api/libraries/lib-pagi/series" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}

		if r.URL.Path == "/api/libraries/lib-pagi/series" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":50,"page":0}`))
			return
		}

		listCalls++

		// Query params: limit=50, page=...
		// But in cache test we just serve based on the listCalls
		var count int
		if listCalls <= 2 {
			count = 50 // Pages 0 and 1
		} else {
			count = 0 // Page 2
		}

		w.Header().Set("Content-Type", "application/json")
		if count == 0 {
			_, _ = w.Write([]byte(`{"results":[],"total":100,"limit":50,"page":2}`))
			return
		}

		// generate count items
		results := ""
		for i := 0; i < count; i++ {
			if i > 0 {
				results += ","
			}
			results += fmt.Sprintf(`{"id":"book-%d","libraryId":"lib-pagi","mediaType":"book","media":{"metadata":{"title":"Book %d"}}}`, i, i)
		}
		_, _ = fmt.Fprintf(w, `{"results":[%s],"total":100,"limit":50,"page":%d}`, results, listCalls-1)
	}))
	defer srv.Close()

	c := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)

	err := c.Prepare(context.Background(), "lib-pagi", "book")
	if err != nil {
		t.Fatalf("failed to prepare cache: %v", err)
	}

	if listCalls != 2 {
		t.Fatalf("expected exactly 2 pagination calls, got %d", listCalls)
	}

	items, ok := c.TryGetAll("lib-pagi", "book")
	if !ok {
		t.Fatalf("expected cache to be built")
	}
	if len(items) != 100 {
		t.Fatalf("expected 100 items in cache, got %d", len(items))
	}
}

// blockingLibraryServer serves lib-1 with one book. The first request for the
// items waits until release is closed and gives the title "Old Title". Each
// later request gives "New Title" at once.
func blockingLibraryServer(t *testing.T, started chan<- struct{}, release <-chan struct{}) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	itemCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/api/items/book-1":
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/libraries/lib-1/series":
			_, _ = w.Write([]byte(`{"results":[],"total":0,"limit":50,"page":0}`))
		case r.URL.Path == "/api/libraries/lib-1/items":
			mu.Lock()
			itemCalls++
			first := itemCalls == 1
			mu.Unlock()
			title := "New Title"
			if first {
				started <- struct{}{}
				<-release
				title = "Old Title"
			}
			_, _ = fmt.Fprintf(w, `{"results":[{"id":"book-1","libraryId":"lib-1","mediaType":"book","media":{"metadata":{"title":%q}}}],"total":1,"limit":50,"page":0}`, title)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSearchDoesNotWaitForTheNetwork(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := blockingLibraryServer(t, started, release)
	c := NewCache(cache.NewClient(abs.NewClient(srv.URL, "tok"), nil), nil)

	searched := make(chan []abs.LibraryItem, 1)
	go func() {
		results, _ := c.Search(context.Background(), "lib-1", "book", "title")
		searched <- results
	}()
	select {
	case results := <-searched:
		if len(results) != 0 {
			t.Fatalf("results = %d with no snapshot, want 0", len(results))
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("Search waited for the network")
	}

	// The search started a build in the background.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Search started no build")
	}
	close(release)
	if err := c.Prepare(context.Background(), "lib-1", "book"); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	results, err := c.Search(context.Background(), "lib-1", "book", "title")
	if err != nil || len(results) != 1 {
		t.Fatalf("Search after the build = %d results, err %v; want 1", len(results), err)
	}
}

func TestInvalidationDiscardsBuildInFlight(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := blockingLibraryServer(t, started, release)

	dbStore, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	store := cache.NewStore(dbStore)
	client := cache.NewClient(abs.NewClient(srv.URL, "tok"), store)
	c := NewCache(client, store)

	oldBuild := make(chan error, 1)
	go func() { oldBuild <- c.Prepare(context.Background(), "lib-1", "book") }()
	<-started

	// The delete changes the library while the build reads it.
	if err := client.DeleteItem(context.Background(), "book-1", false); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	newBuild := make(chan error, 1)
	go func() { newBuild <- c.Prepare(context.Background(), "lib-1", "book") }()
	select {
	case err := <-newBuild:
		if err != nil {
			t.Fatalf("Prepare after the delete: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Prepare after the delete waited for the build from before the delete")
	}
	close(release)
	if err := <-oldBuild; err != nil {
		t.Fatalf("old build: %v", err)
	}

	for name, cc := range map[string]*Cache{"memory": c, "disk": NewCache(client, store)} {
		items, ok := cc.TryGetAll("lib-1", "book")
		if !ok || len(items) != 1 || items[0].Media.Metadata.Title != "New Title" {
			t.Errorf("%s: snapshot = %#v (ok %v), want the one book with New Title", name, items, ok)
		}
	}
}

func TestInvalidationRemovesSnapshotStoredBeforeTheHook(t *testing.T) {
	release := make(chan struct{})
	close(release)
	srv := blockingLibraryServer(t, make(chan struct{}, 1), release)
	dbStore, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	store := cache.NewStore(dbStore)
	client := cache.NewClient(abs.NewClient(srv.URL, "tok"), store)
	c := NewCache(client, store)

	// The client clears the store and then calls OnInvalidate. A build can
	// store its snapshot between the two steps, as this Prepare does.
	if err := c.Prepare(context.Background(), "lib-1", "book"); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	client.OnInvalidate()

	if _, ok := NewCache(client, store).TryGetAll("lib-1", "book"); ok {
		t.Fatal("the store keeps the snapshot after OnInvalidate")
	}
}
