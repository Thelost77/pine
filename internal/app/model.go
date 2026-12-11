package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/captions"
	"github.com/Thelost77/pine/internal/config"
	"github.com/Thelost77/pine/internal/db"
	"github.com/Thelost77/pine/internal/logger"
	"github.com/Thelost77/pine/internal/mpris"
	"github.com/Thelost77/pine/internal/player"
	"github.com/Thelost77/pine/internal/screens/detail"
	"github.com/Thelost77/pine/internal/screens/home"
	"github.com/Thelost77/pine/internal/screens/library"
	"github.com/Thelost77/pine/internal/screens/login"
	"github.com/Thelost77/pine/internal/screens/metadataedit"
	"github.com/Thelost77/pine/internal/screens/search"
	"github.com/Thelost77/pine/internal/screens/series"
	"github.com/Thelost77/pine/internal/screens/serieslist"
	"github.com/Thelost77/pine/internal/screens/sessions"
	"github.com/Thelost77/pine/internal/ui"
	"github.com/Thelost77/pine/internal/ui/components"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const headerHeight = 2
const errorBannerHeight = 1
const playerFooterHeight = 1
const captionLineHeight = 1
const syncInterval = 30 * time.Second

// scanTimeout is the longest time that the palette action Scan Library waits
// for the end of the scan on the server.
const scanTimeout = 30 * time.Minute

// Model is the root application model that manages screen routing.
type Model struct {
	screen    Screen
	backStack []Screen

	login        login.Model
	home         home.Model
	library      library.Model
	detail       detail.Model
	metadataEdit metadataedit.Model
	seriesList   serieslist.Model
	searchCache  *search.Cache
	series       series.Model
	sessions     sessions.Model
	player       player.Model

	// Playback session state
	sessionID                string
	itemID                   string
	episodeID                string
	timeListened             float64
	lastPlayingTick          time.Time
	lastSyncPos              float64
	playGeneration           uint64
	chapters                 []abs.Chapter
	chapterOverlayVisible    bool
	chapterOverlayIndex      int
	captionCues              []captions.Cue
	captionsHidden           bool
	trackStartOffset         float64
	trackDuration            float64
	sleepDeadline            time.Time
	sleepDuration            time.Duration
	sleepGeneration          uint64
	queue                    []QueueEntry
	restorePaused            bool
	propertyUnavailableCount int
	seekPending              bool
	seekPendingSince         time.Time
	lastEvict                time.Time

	// playRequested is true after a play request of the user. The restore
	// of the last session at the start then does nothing.
	playRequested bool

	// sleepEpoch counts the system sleeps. A command that asks for a play
	// session stamps the session with it, and pine closes a session from an
	// earlier epoch and does not play it (see PlaySessionMsg.SleepEpoch).
	sleepEpoch uint64

	// The library and the series of the item that plays: for the cache
	// eviction after the playback, and for the series auto-continue.
	playbackLibraryID string
	playbackSeriesID  string

	keys       KeyMap
	err        components.ErrorBanner
	help       components.HelpOverlay
	width      int
	height     int
	styles     ui.Styles
	config     config.Config
	db         *db.Store
	client     *cache.Client
	cacheStore *cache.Store
	mpv        player.Player
	mprisLink  *mprisLink
	mprisState *MprisState

	palette components.Palette

	// scanStatus is the text of the box of a running scan. It is empty when
	// no scan runs.
	scanStatus  string
	scanSpinner spinner.Model

	lastPlayedTitle   string
	lastPlayedTrackID string
	lastPlayedAuthors []string
	currentAuthors    []string

	// now replaces time.Now in a test.
	now func() time.Time
}

// New creates a new root model. If client is non-nil (authenticated),
// the initial screen is Home; otherwise it starts at Login.
func New(cfg config.Config, store *db.Store, client *cache.Client, cacheStore *cache.Store) Model {
	mpv := player.NewMpv()
	mpv.ForceSeekable = true
	return NewWithPlayer(cfg, store, client, cacheStore, mpv)
}

// NewWithPlayer creates a new root model with a specific player implementation.
func NewWithPlayer(cfg config.Config, store *db.Store, client *cache.Client, cacheStore *cache.Store, mpv player.Player) Model {
	styles := ui.NewStyles(cfg.Theme)
	searchCache := search.NewCache(client, cacheStore)
	palette := components.NewPalette()
	palette.SetStyles(styles)
	initialScreen := ScreenLogin
	if client != nil {
		initialScreen = ScreenHome
	}
	return Model{
		screen:       initialScreen,
		backStack:    nil,
		login:        newLoginScreen(styles, store),
		home:         home.New(styles, client),
		library:      library.New(styles, client, searchCache, "", nil),
		searchCache:  searchCache,
		metadataEdit: metadataedit.New(styles, abs.LibraryItem{MediaType: "book"}),
		seriesList:   serieslist.New(styles, client, "", ""),
		series:       series.New(styles, client, "", "", ""),
		sessions:     sessions.New(styles, client, sessions.Target{}, cfg.DeviceID),
		player:       player.NewModel(mpv, cfg.Player.Speed, playerKeys(cfg.Keybinds), styles),
		keys:         DefaultKeyMap(cfg.Keybinds),
		err:          components.NewErrorBanner(styles.Error.Background(lipgloss.Color(cfg.Theme.Error)).Foreground(lipgloss.Color(cfg.Theme.Background))),
		help:         components.NewHelpOverlay(styles, helpGroups()),
		styles:       styles,
		config:       cfg,
		db:           store,
		client:       client,
		cacheStore:   cacheStore,
		mpv:          mpv,
		mprisLink:    &mprisLink{},
		mprisState:   &MprisState{},
		palette:      palette,
		scanSpinner:  spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(styles.Accent)),
	}
}

// Queue returns a copy of the current playback queue.
func (m Model) Queue() []QueueEntry {
	cp := make([]QueueEntry, 0, len(m.queue))
	for _, entry := range m.queue {
		cp = append(cp, cloneQueueEntry(entry))
	}
	return cp
}

// mprisLink holds the MPRIS bridge. The copies of the model share it, so the
// model that the program runs gets the bridge: main calls SetProgram after
// tea.NewProgram copies the model.
type mprisLink struct {
	bridge *mpris.Bridge
}

// SetProgram starts the MPRIS bridge, which sends the MPRIS requests to p.
func (m *Model) SetProgram(p *tea.Program) {
	bridge := mpris.NewBridge(p, "pine")
	state := m.mprisState
	bridge.Bind(func() mpris.ModelAccessor {
		return state
	}, float64(m.config.Player.SeekSeconds))
	m.mprisLink.bridge = bridge
	bridge.Start()
}

// mprisBridge returns the MPRIS bridge, or nil before SetProgram.
func (m Model) mprisBridge() *mpris.Bridge {
	if m.mprisLink == nil {
		return nil
	}
	return m.mprisLink.bridge
}

// setMprisPlaying applies an MPRIS request to play or pause the active item.
func (m Model) setMprisPlaying(playing bool) (Model, tea.Cmd) {
	if !m.isPlaying() || m.player.Playing == playing {
		return m, nil
	}
	m.player.Playing = playing
	m.syncMprisState()
	if m.mpv != nil {
		return m, tea.Batch(m.mprisPlayPauseCmd(), player.SetPauseCmd(m.mpv, !m.player.Playing))
	}
	return m, m.mprisPlayPauseCmd()
}

func (m *Model) mprisPlaybackCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	return func() tea.Msg {
		server.PlaybackChanged()
		return nil
	}
}

func (m *Model) mprisPlayPauseCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	return func() tea.Msg {
		server.StatusChanged()
		return nil
	}
}

func (m *Model) mprisEndedCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	return func() tea.Msg {
		server.StatusChanged()
		return nil
	}
}

func (m *Model) mprisTitleCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	return func() tea.Msg {
		server.MetadataChanged()
		return nil
	}
}

// mprisSeekedCmd tells MPRIS clients the position after a seek. A client
// computes the position of a playback from the rate, so a position tick sends
// no Seeked.
func (m *Model) mprisSeekedCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	pos := m.player.Position
	return func() tea.Msg {
		server.Seeked(pos)
		return nil
	}
}

func (m *Model) mprisVolumeCmd() tea.Cmd {
	bridge := m.mprisBridge()
	if bridge == nil {
		return nil
	}
	server := bridge.Server()
	return func() tea.Msg {
		server.VolumeChanged()
		return nil
	}
}

// mprisTrackID returns the MPRIS track of an item, or of an episode of a
// podcast: each episode is a track of its own.
func mprisTrackID(itemID, episodeID string) string {
	if episodeID == "" {
		return itemID
	}
	return itemID + "_" + episodeID
}

func (m *Model) syncMprisState() {
	authors := m.currentAuthors
	if m.player.Title == "" {
		authors = m.lastPlayedAuthors
	}
	title := m.player.Title
	if title == "" {
		title = m.lastPlayedTitle
	}
	itemID := mprisTrackID(m.itemID, m.episodeID)
	if itemID == "" {
		itemID = m.lastPlayedTrackID
	}
	playing := m.isPlaying()
	m.mprisState.Update(func(s *MprisState) {
		s.playing = playing && m.player.Playing
		s.paused = playing && !m.player.Playing
		s.hasActiveItem = playing
		s.itemID = itemID
		s.title = title
		s.authors = authors
		s.position = m.player.Position
		s.duration = m.player.Duration
		s.volume = m.player.Volume
		s.speed = m.player.Speed
		s.queueLength = len(m.queue)
	})
}

// Init returns the initial command for the active screen.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.initScreen(m.screen)}
	if m.client != nil && m.db != nil {
		cmds = append(cmds, restoreSessionCmd(m.client, m.db))
	}
	return tea.Batch(cmds...)
}

// Update dispatches messages to the active screen and handles navigation.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Workaround for terminal emulators (like Ghostty with kitty keyboard protocol)
	// that set the Alt modifier when typing international characters via AltGr.
	// bubbles/textinput ignores KeyRunes if Alt is true.
	if keyMsg, ok := msg.(tea.KeyMsg); ok && keyMsg.Type == tea.KeyRunes && keyMsg.Alt {
		if len(keyMsg.Runes) == 1 && keyMsg.Runes[0] >= 0x80 {
			keyMsg.Alt = false
			msg = keyMsg
		}
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.player.SetWidth(normalizeViewWidth(msg.Width))
		m.err.SetWidth(msg.Width)
		m.help.SetSize(msg.Width, msg.Height)
		m.propagateSize()
		return m, nil

	case components.ErrMsg:
		if msg.Err == nil {
			return m, nil
		}
		logger.Error("app error", "err", msg.Err, "screen", m.screen)
		if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
			return m2, cmd
		}
		cmd := m.err.SetError(msg.Err)
		m.propagateSize()
		return m, cmd

	case components.ErrorDismissMsg:
		m.err.HandleDismiss(msg)
		m.propagateSize()
		return m, nil

	case NavigateMsg:
		return m.navigate(msg.Screen)

	case BackMsg:
		if len(m.backStack) == 0 {
			return m, nil
		}
		return m.back()

	case login.LoginSuccessMsg:
		logger.Info("login success", "server", msg.ServerURL, "user", msg.Username)
		// The cache keys have no account, so the cached data of an earlier
		// account must go.
		if m.cacheStore != nil {
			if err := m.cacheStore.ClearAll(); err != nil {
				logger.Warn("failed to clear the cache at login", "err", err)
			}
		}
		absClient := abs.NewClient(msg.ServerURL, msg.Token, msg.FallbackURLs...)
		m.client = cache.NewClient(absClient, m.cacheStore)
		if m.db != nil {
			accountID := fmt.Sprintf("%s@%s", msg.ServerURL, msg.Username)
			if err := m.db.SaveAccount(db.Account{
				ID:           accountID,
				ServerURL:    msg.ServerURL,
				FallbackURLs: msg.FallbackURLs,
				Username:     msg.Username,
				Token:        msg.Token,
			}); err != nil {
				logger.Warn("failed to save account", "err", err)
			}
		}
		m.home = home.New(m.styles, m.client)
		m.searchCache = search.NewCache(m.client, m.cacheStore)
		m.library = library.New(m.styles, m.client, m.searchCache, "", nil)
		m.metadataEdit = metadataedit.New(m.styles, abs.LibraryItem{MediaType: "book"})
		m.seriesList = serieslist.New(m.styles, m.client, "", "")
		m.series = series.New(m.styles, m.client, "", "", "")
		m.sessions = sessions.New(m.styles, m.client, sessions.Target{}, m.config.DeviceID)
		m.login, _ = m.login.Update(msg)
		m.backStack = nil
		m.screen = ScreenHome
		m.propagateSize()
		cmd := m.initScreen(ScreenHome)
		cmds := []tea.Cmd{cmd, m.prewarmCacheCmd()}
		return m, tea.Batch(cmds...)

	case home.NavigateDetailMsg:
		logger.Info("navigate to detail", "itemID", msg.Item.ID, "mediaType", msg.Item.MediaType, "title", msg.Item.Media.Metadata.Title)
		m.detail = detail.New(m.styles, msg.Item)
		m, navCmd := m.navigate(ScreenDetail)
		return m, tea.Batch(m.detailLoadCmds(msg.Item, navCmd)...)

	case home.PlayEpisodeMsg:
		logger.Info("play episode from home", "itemID", msg.Item.ID, "episodeID", msg.Episode.ID, "title", msg.Episode.Title)
		return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: msg.Episode})

	case home.PlayMsg:
		logger.Info("play book from home", "itemID", msg.Item.ID, "title", msg.Item.Media.Metadata.Title)
		return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})

	case home.AddToQueueMsg:
		if !m.isPlaying() {
			if msg.Episode != nil {
				return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
			}
			return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
		}
		m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: cloneEpisodePtr(msg.Episode)}, false)
		return m, nil

	case home.PlayNextMsg:
		if !m.isPlaying() {
			if msg.Episode != nil {
				return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
			}
			return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
		}
		m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: cloneEpisodePtr(msg.Episode)}, true)
		return m, nil

	case home.NavigateLibraryMsg:
		m.library.Configure(msg.LibraryID, msg.Libraries)
		return m.navigate(ScreenLibrary)

	case home.GoBackMsg:
		if len(m.backStack) > 0 {
			return m.back()
		}
		return m, nil

	case home.PersonalizedMsg:
		// The home screen keeps its shelves on a failed load, so a 401 must
		// open the login screen here.
		if msg.Err != nil {
			if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
				return m2, cmd
			}
		}
		var cmd tea.Cmd
		m.home, cmd = m.home.Update(msg)
		cmds := []tea.Cmd{}
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, m.prewarmCacheCmd())
		if len(cmds) == 1 {
			return m, cmds[0]
		}
		return m, tea.Batch(cmds...)

	case library.LibraryItemsMsg:
		var cmd tea.Cmd
		m.library, cmd = m.library.Update(msg)
		return m, cmd

	case library.NavigateDetailMsg:
		m.detail = detail.New(m.styles, msg.Item)
		m, navCmd := m.navigate(ScreenDetail)
		return m, tea.Batch(m.detailLoadCmds(msg.Item, navCmd)...)

	case library.GoBackMsg:
		if len(m.backStack) > 0 {
			return m.back()
		}
		return m, nil

	case library.NavigateSeriesListMsg:
		m.seriesList = serieslist.New(m.styles, m.client, msg.LibraryID, msg.LibraryName)
		return m.navigate(ScreenSeriesList)

	case EpisodesLoadedMsg:
		if msg.Err != nil {
			logger.Error("failed to load episodes", "err", msg.Err)
			if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
				return m2, cmd
			}
		} else {
			logger.Info("episodes loaded", "count", len(msg.Episodes))
		}
		if msg.ItemID != "" && msg.ItemID != m.detail.ItemID() {
			return m, nil
		}
		if msg.Err == nil && len(msg.Episodes) > 0 {
			m.detail.SetEpisodes(msg.Episodes)
		}
		return m, nil

	case BookDetailLoadedMsg:
		if msg.Err != nil {
			logger.Error("failed to load detail item", "err", msg.Err)
			if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
				return m2, cmd
			}
			return m, nil
		}
		if msg.ItemID != "" && msg.ItemID != m.detail.ItemID() {
			return m, nil
		}
		if msg.Item != nil {
			m.detail.SetItem(*msg.Item)
		}
		return m, nil

	// --- Playback lifecycle ---

	case detail.PlayCmd:
		logger.Info("play cmd", "itemID", msg.Item.ID, "title", msg.Item.Media.Metadata.Title)
		return m.handlePlayCmd(msg)

	case detail.PlayEpisodeCmd:
		logger.Info("play episode cmd", "itemID", msg.Item.ID, "episodeID", msg.Episode.ID, "title", msg.Episode.Title)
		return m.handlePlayEpisodeCmd(msg)

	case detail.AddBookmarkCmd:
		return m.handleAddBookmark(msg)

	case detail.AddToQueueCmd:
		if !m.isPlaying() {
			if msg.Episode != nil {
				return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
			}
			return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
		}
		m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: cloneEpisodePtr(msg.Episode)}, false)
		return m, nil

	case detail.PlayNextCmd:
		if !m.isPlaying() {
			if msg.Episode != nil {
				return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
			}
			return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
		}
		m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: cloneEpisodePtr(msg.Episode)}, true)
		return m, nil

	case detail.EditMetadataCmd:
		return m.openMetadataEditor(msg)

	case metadataedit.BackMsg:
		return m.back()

	case metadataedit.SaveCmd:
		return m.handleMetadataSave(msg)

	case metadataedit.SaveEpisodeCmd:
		return m.handleEpisodeMetadataSave(msg)

	case metadataedit.SavedMsg:
		return m.handleMetadataSaved(msg)

	case metadataedit.SavedEpisodeMsg:
		return m.handleEpisodeMetadataSaved(msg)

	case detail.NavigateSeriesMsg:
		m.series = series.New(m.styles, m.client, msg.LibraryID, msg.SeriesID, msg.CurrentItemID)
		return m.navigate(ScreenSeries)

	case serieslist.NavigateSeriesMsg:
		m.series = series.New(m.styles, m.client, msg.LibraryID, msg.SeriesID, "")
		return m.navigate(ScreenSeries)

	case serieslist.BackMsg:
		return m.back()

	// A load reaches its screen also behind the active screen: a scan loads
	// the screens in the back stack again.
	case serieslist.LoadedMsg:
		var cmd tea.Cmd
		m.seriesList, cmd = m.seriesList.Update(msg)
		return m, cmd

	case series.LoadedMsg:
		var cmd tea.Cmd
		m.series, cmd = m.series.Update(msg)
		return m, cmd

	case detail.MarkFinishedCmd:
		return m.handleMarkFinished(msg)

	case detail.MarkFinishedMsg:
		m.detail, _ = m.detail.Update(msg)
		return m, nil

	case detail.DeleteItemCmd:
		return m.handleDeleteItem(msg)

	case detail.ItemDeletedMsg:
		m.home.RemoveItem(msg.ItemID)
		m.library.RemoveItem(msg.ItemID)
		m.home.InvalidateLibrary(m.home.SelectedLibraryID())
		m.library.InvalidateLibrary(m.home.SelectedLibraryID())
		if m.searchCache != nil {
			m.searchCache.Invalidate(m.home.SelectedLibraryID())
		}
		m, navCmd := m.back()
		return m, tea.Batch(navCmd, m.home.ReloadCmd(), m.library.ReloadCmd(), m.prewarmCacheCmd())

	case detail.DeleteEpisodeCmd:
		return m.handleDeleteEpisode(msg)

	case detail.EpisodeDeletedMsg:
		m.home.RemoveEpisode(msg.ItemID, msg.EpisodeID)
		m.library.RemoveEpisode(msg.ItemID, msg.EpisodeID)
		m.home.InvalidateLibrary(m.home.SelectedLibraryID())
		m.library.InvalidateLibrary(m.home.SelectedLibraryID())
		if m.searchCache != nil {
			m.searchCache.Invalidate(m.home.SelectedLibraryID())
		}
		m.detail, _ = m.detail.Update(msg)
		return m, tea.Batch(m.home.ReloadCmd(), m.library.ReloadCmd(), m.prewarmCacheCmd())

	case LibraryScannedMsg:
		m.scanStatus = ""
		if msg.Err != nil {
			return m.Update(components.ErrMsg{Err: msg.Err})
		}
		m.home.InvalidateLibrary(msg.LibraryID)
		m.library.InvalidateLibrary(msg.LibraryID)
		if m.searchCache != nil {
			m.searchCache.Invalidate(msg.LibraryID)
		}
		cmd := tea.Batch(m.home.ReloadCmd(), m.library.ReloadCmd(), m.prewarmCacheCmd(), m.reloadOpenScreensCmd(msg.LibraryID))
		return m, cmd

	case CacheClearedMsg:
		for _, lib := range m.home.Libraries() {
			m.library.InvalidateLibrary(lib.ID)
		}
		// The warm-up of the search index starts with home.PersonalizedMsg.
		cmd := tea.Batch(m.home.RefreshCmd(), m.library.ReloadCmd(), m.reloadOpenScreensCmd(""))
		return m, cmd

	case spinner.TickMsg:
		// The ticks end with the scan.
		if m.scanStatus == "" {
			return m, nil
		}
		var cmd tea.Cmd
		m.scanSpinner, cmd = m.scanSpinner.Update(msg)
		return m, cmd

	case detail.SeekToBookmarkCmd:
		return m.handleSeekToBookmark(msg)

	case detail.SeekToChapterCmd:
		return m.handleSeekToBookmark(detail.SeekToBookmarkCmd{Item: m.detail.Item(), Time: msg.Time})

	case detail.DeleteBookmarkCmd:
		return m.handleDeleteBookmark(msg)

	case detail.UpdateBookmarkCmd:
		return m.handleUpdateBookmark(msg)

	case detail.BookmarksUpdatedMsg:
		if msg.ItemID != "" && msg.ItemID != m.detail.ItemID() {
			return m, nil
		}
		m.detail, _ = m.detail.Update(msg)
		return m, nil

	case series.NavigateDetailMsg:
		m.detail = detail.New(m.styles, msg.Item)
		m, navCmd := m.navigate(ScreenDetail)
		return m, tea.Batch(m.detailLoadCmds(msg.Item, navCmd)...)

	case series.BackMsg:
		return m.back()

	case sessions.PlayFromMsg:
		return m.handlePlayFromSession(msg)

	case sessions.BackMsg:
		return m.back()

	case SessionItemLoadedMsg:
		return m.playItemAt(msg.Item, msg.Episode, msg.Position)

	case CaptionLoadedMsg:
		return m.handleCaptionLoaded(msg)

	case PlaySessionMsg:
		if msg.SleepEpoch != m.sleepEpoch {
			return m, m.closeSessionFromBeforeSleep(msg.Session)
		}
		logger.Info("play session started", "session", abs.SessionTag(msg.Session.SessionID), "itemID", msg.Session.ItemID, "episodeID", msg.Session.EpisodeID, "currentTime", msg.Session.CurrentTime, "duration", msg.Session.Duration)
		return m.handlePlaySessionMsg(msg)

	case RestoreSessionMsg:
		if msg.Item == nil {
			logger.Debug("no session to restore")
			return m, nil
		}
		if m.isPlaying() || m.playRequested {
			logger.Info("skipping session restore: the user started a playback", "itemID", msg.Item.ID)
			return m, nil
		}
		logger.Info("restoring session", "itemID", msg.Item.ID, "savedEpisodeID", msg.SavedEpisodeID, "resolvedEpisodeID", func() string {
			if msg.Episode == nil {
				return ""
			}
			return msg.Episode.ID
		}())
		m.setSeriesContext(*msg.Item)
		return m, m.startRestorePlaybackCmd(msg)

	case RestorePlaySessionMsg:
		if msg.PlaySessionMsg.SleepEpoch != m.sleepEpoch {
			return m, m.closeSessionFromBeforeSleep(msg.PlaySessionMsg.Session)
		}
		if m.isPlaying() || m.playRequested {
			session := msg.PlaySessionMsg.Session
			logger.Info("closing restored session: the user started a playback", "session", abs.SessionTag(session.SessionID), "itemID", session.ItemID)
			return m, closeRestoredSessionCmd(m.client, session.SessionID)
		}
		m.restorePaused = true
		return m.handlePlaySessionMsg(msg.PlaySessionMsg)

	case player.PlayerReadyMsg:
		return m.handlePlayerReady(msg)

	case player.PositionMsg:
		return m.handlePositionMsg(msg)

	case SyncTickMsg:
		m, cmd := m.handleSyncTick(msg)
		if m.cacheStore != nil && time.Since(m.lastEvict) > 5*time.Minute {
			_ = m.cacheStore.EvictExpired()
			m.lastEvict = time.Now()
		}
		return m, cmd

	case SystemSleepMsg:
		return m.handleSystemSleep(msg)

	case SessionSyncedMsg:
		return m.handleSessionSynced(msg), nil

	case player.PlayerLaunchErrMsg:
		if msg.Generation != m.playGeneration {
			logger.Debug("ignoring stale player launch error", "msgGen", msg.Generation, "currentGen", m.playGeneration)
			return m, nil
		}
		logger.Error("player launch failed", "err", msg.Err)
		m.clearPlaybackSessionState()
		errCmd := m.err.SetError(msg.Err)
		m.propagateSize()
		return m, tea.Batch(errCmd, player.QuitCmd(m.mpv))

	case player.PlayerQuitMsg:
		return m, nil

	case player.CommandErrMsg:
		// A player that is closed has no state. The next launch sets the
		// speed and the volume.
		if errors.Is(msg.Err, player.ErrClosed) {
			return m, nil
		}
		cmd := m.err.SetError(msg.Err)
		m.propagateSize()
		return m, cmd

	// --- MPRIS control messages ---

	case mpris.PlayPauseMsg:
		return m.setMprisPlaying(!m.player.Playing)

	case mpris.PauseMsg:
		return m.setMprisPlaying(false)

	case mpris.PlayMsg:
		return m.setMprisPlaying(true)

	case mpris.SeekRelativeMsg:
		if m.isPlaying() {
			return m.handleSeek(msg.OffsetSeconds)
		}
		return m, nil

	case mpris.SeekAbsoluteMsg:
		if m.isPlaying() {
			return m.handleSeek(msg.PositionSeconds - m.player.Position)
		}
		return m, nil

	case mpris.SetVolumeMsg:
		m.player.Volume = msg.Volume
		m.syncMprisState()
		if m.mpv != nil {
			return m, tea.Batch(m.mprisVolumeCmd(), player.SetVolumeCmd(m.mpv, msg.Volume))
		}
		return m, m.mprisVolumeCmd()

	case mpris.SetRateMsg:
		return m.setSpeed(msg.Rate)

	case PlaybackStoppedMsg:
		return m, nil

	case PrewarmDoneMsg:
		var cmd tea.Cmd
		m.library, cmd = m.library.Update(library.SearchCacheReadyMsg{})
		return m, cmd

	case search.CacheReadyMsg:
		// The palette searches each library, so it shows the results of its
		// query again when the snapshot of a library is ready.
		m.palette.Refresh()
		return m.updateScreen(msg)

	case SleepTimerExpiredMsg:
		if m.isPlaying() && !m.sleepDeadline.IsZero() && msg.Generation == m.sleepGeneration {
			logger.Info("sleep timer expired, stopping playback")
			m.sleepDeadline = time.Time{}
			m.sleepDuration = 0
			m.player.SleepRemaining = ""
			m, stopCmd := m.stopPlayback()
			return m, stopCmd
		}
		return m, nil

	case SeriesContinueMsg:
		if msg.Err != nil {
			logger.Warn("series continue failed", "err", msg.Err)
			if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
				return m2, cmd
			}
			cmd := m.err.SetError(msg.Err)
			m.propagateSize()
			return m, cmd
		}
		if msg.Item.ID == "" {
			return m, nil
		}
		logger.Info("auto-continuing series", "nextItemID", msg.Item.ID, "title", msg.Item.Media.Metadata.Title)
		return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})

	case PlaybackErrorMsg:
		if msg.Err != nil {
			logger.Error("playback error", "err", msg.Err)
			if m2, cmd, ok := m.checkUnauthorized(msg.Err); ok {
				return m2, cmd
			}
			// A start that fails with no session, for example at the change
			// of a track, ends the playback. Its sleep timer must not stop
			// the next playback.
			if !m.isPlaying() {
				m.sleepDeadline = time.Time{}
				m.sleepDuration = 0
				m.player.SleepRemaining = ""
			}
			cmd := m.err.SetError(msg.Err)
			m.propagateSize()
			return m, cmd
		}
		return m, nil

	case tea.KeyMsg:
		// A quit sends no command for the session: Cleanup sends the last
		// position. See the quit with q below.
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if (m.help.Visible() || !m.capturesKeys()) && key.Matches(msg, m.keys.Help) {
			m.help.Toggle()
			return m, nil
		}
		if m.help.Visible() {
			if key.Matches(msg, m.keys.Back) {
				m.help.Hide()
			}
			return m, nil
		}
		if m.palette.Visible() {
			cmd, handled := m.palette.Update(msg)
			if !m.palette.Visible() {
				if action, payload, libID, itemID, data := m.palette.SelectedAction(); action != components.ActionNone {
					m.palette.ClearSelection()
					return m.handlePaletteAction(action, payload, libID, itemID, data)
				}
				return m, nil
			}
			if handled {
				return m, cmd
			}
			return m.updateScreen(msg)
		}
		// A text input or a confirmation dialog of the screen gets each key.
		if m.capturesKeys() {
			return m.updateScreen(msg)
		}
		if m.chapterOverlayVisible {
			if key.Matches(msg, m.keys.Back) {
				m.closeChapterOverlay()
				return m, nil
			}
			if msg.Type == tea.KeyEnter {
				if m.chapterOverlayIndex >= 0 && m.chapterOverlayIndex < len(m.chapters) {
					target := m.chapters[m.chapterOverlayIndex].Start
					m.closeChapterOverlay()
					return m.seekToChapter(target, true)
				}
				m.closeChapterOverlay()
				return m, nil
			}
			if msg.String() == "j" || msg.String() == "down" {
				m.moveChapterOverlaySelection(1)
				return m, nil
			}
			if msg.String() == "k" || msg.String() == "up" {
				m.moveChapterOverlaySelection(-1)
				return m, nil
			}
			if msg.String() == "H" {
				m.setChapterOverlaySelection(0)
				return m, nil
			}
			if msg.String() == "L" {
				m.setChapterOverlaySelection(len(m.chapters) - 1)
				return m, nil
			}
		}
		if m.err.HasError() {
			m.err.Dismiss()
			m.propagateSize()
			return m, nil
		}
		if key.Matches(msg, m.keys.GlobalPalette) {
			return m, m.openGlobalPalette()
		}
		if key.Matches(msg, m.keys.ChapterOverlay) {
			if m.canOpenChapterOverlay() {
				m.openChapterOverlay()
			}
			return m, nil
		}
		if key.Matches(msg, m.keys.Sessions) {
			return m.handleSessionsKey()
		}
		if m.isPlaying() && len(m.captionCues) > 0 && key.Matches(msg, m.keys.Captions) {
			m.toggleCaptions()
			return m, nil
		}
		// Global quit: q quits the app. The session stays in the model:
		// main calls Cleanup on the final model, and Cleanup waits until the
		// server has the last position. The program does not wait for a
		// command, so the request of a command can be lost.
		if key.Matches(msg, m.keys.Quit) {
			return m, tea.Quit
		}
		// Global back: esc/left goes back but never quits.
		if !m.hasActiveFilter() && key.Matches(msg, m.keys.Back) {
			if len(m.backStack) > 0 {
				return m.back()
			}
			return m, nil
		}
		// When playing, playback keys take priority over screen keys.
		if m.isPlaying() {
			if key.Matches(msg, m.keys.NextInQueue) {
				return m.skipToNextQueued()
			}
			if key.Matches(msg, m.keys.SleepTimer) {
				return m.cycleSleepTimer()
			}
			// Handle seek keys with offset conversion (player model doesn't know about track offsets)
			if key.Matches(msg, m.player.SeekForwardKey()) {
				return m.handleSeek(float64(m.config.Player.SeekSeconds))
			}
			if key.Matches(msg, m.player.SeekBackKey()) {
				return m.handleSeek(-float64(m.config.Player.SeekSeconds))
			}
			pm, pcmd := m.player.Update(msg)
			m.player = pm
			if pcmd != nil {
				return m, pcmd
			}
		}
		return m.updateScreen(msg)
	}

	m.syncMprisState()
	return m.updateScreen(msg)
}

// setSpeed sets the speed of the player and tells MPRIS clients the rate.
func (m Model) setSpeed(speed float64) (Model, tea.Cmd) {
	m.player.Speed = speed
	m.syncMprisState()
	if m.mpv != nil {
		return m, tea.Batch(m.mprisPlaybackCmd(), player.SetSpeedCmd(m.mpv, speed))
	}
	return m, m.mprisPlaybackCmd()
}

// --- Sleep timer ---

var sleepDurations = []time.Duration{
	0,
	15 * time.Minute,
	30 * time.Minute,
	45 * time.Minute,
	60 * time.Minute,
}

func (m Model) cycleSleepTimer() (Model, tea.Cmd) {
	nextIdx := 0
	for i, d := range sleepDurations {
		if d == m.sleepDuration {
			nextIdx = (i + 1) % len(sleepDurations)
			break
		}
	}

	m.sleepDuration = sleepDurations[nextIdx]
	if m.sleepDuration == 0 {
		m.sleepDeadline = time.Time{}
		m.player.SleepRemaining = ""
		logger.Info("sleep timer disabled")
		return m, nil
	}

	m.sleepGeneration++
	m.sleepDeadline = time.Now().Add(m.sleepDuration)
	m.player.SleepRemaining = formatSleepRemaining(m.sleepDuration)
	logger.Info("sleep timer set", "duration", m.sleepDuration)
	return m, sleepTimerCmd(m.sleepDuration, m.sleepGeneration)
}

func sleepTimerCmd(d time.Duration, generation uint64) tea.Cmd {
	return tea.Tick(d, func(_ time.Time) tea.Msg {
		return SleepTimerExpiredMsg{Generation: generation}
	})
}

func formatSleepRemaining(d time.Duration) string {
	m := int(d.Minutes())
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%d:%02d", m, s)
}

func (m Model) canOpenChapterOverlay() bool {
	return m.isPlaying() && len(m.chapters) > 0
}

func (m *Model) openChapterOverlay() {
	if !m.canOpenChapterOverlay() {
		return
	}
	m.chapterOverlayIndex = m.currentChapterOverlayIndex()
	m.chapterOverlayVisible = true
}

func (m *Model) closeChapterOverlay() {
	m.chapterOverlayVisible = false
}

func (m *Model) resetChapterOverlay() {
	m.chapterOverlayVisible = false
	m.chapterOverlayIndex = 0
}

func (m *Model) moveChapterOverlaySelection(delta int) {
	if !m.chapterOverlayVisible || len(m.chapters) == 0 {
		return
	}
	m.setChapterOverlaySelection(m.chapterOverlayIndex + delta)
}

func (m *Model) setChapterOverlaySelection(index int) {
	if len(m.chapters) == 0 {
		m.chapterOverlayIndex = 0
		return
	}
	if index < 0 {
		index = 0
	}
	if index >= len(m.chapters) {
		index = len(m.chapters) - 1
	}
	m.chapterOverlayIndex = index
}

func (m Model) currentChapterOverlayIndex() int {
	if len(m.chapters) == 0 {
		return 0
	}
	current := 0
	for i, ch := range m.chapters {
		if m.player.Position >= ch.Start {
			current = i
		}
		if m.player.Position >= ch.Start && m.player.Position < ch.End {
			return i
		}
	}
	return current
}

func (m *Model) clearPlaybackSessionState() {
	m.sessionID = ""
	m.itemID = ""
	m.episodeID = ""
	m.timeListened = 0
	m.lastSyncPos = 0
	m.chapters = nil
	m.resetChapterOverlay()
	m.captionCues = nil
	m.trackStartOffset = 0
	m.trackDuration = 0
	m.sleepDeadline = time.Time{}
	m.sleepDuration = 0
	m.player.SleepRemaining = ""
	m.player.Playing = false
	m.player.Title = ""
	m.currentAuthors = nil
	m.player.Position = 0
	m.player.Duration = 0
	m.playbackSeriesID = ""
	m.playbackLibraryID = ""
}

// isUnauthorized returns true if the server answered HTTP 401.
func isUnauthorized(err error) bool {
	return abs.IsHTTPStatus(err, http.StatusUnauthorized)
}

// checkUnauthorized checks if the error indicates a 401 response.
// If so, it opens the login screen with resetToLogin.
// Returns the updated model and init command plus true if 401 was handled.
func (m Model) checkUnauthorized(err error) (Model, tea.Cmd, bool) {
	if !isUnauthorized(err) {
		return m, nil, false
	}
	logger.Warn("401 unauthorized, redirecting to login")
	m, cmd := m.resetToLogin()
	return m, cmd, true
}

// logout deletes the saved token and opens the login screen. The account
// keeps its addresses and username, which fill the login form.
func (m Model) logout() (Model, tea.Cmd) {
	logger.Info("logout")
	if m.db != nil {
		if account, err := m.db.GetDefaultAccount(); err == nil {
			account.Token = ""
			if err := m.db.SaveAccount(account); err != nil {
				logger.Warn("failed to delete the token at logout", "err", err)
			}
		}
	}
	return m.resetToLogin()
}

// resetToLogin halts any active playback (stopping mpv, closing the session,
// clearing the queue and sleep timer), resets the client, and opens the login
// screen.
func (m Model) resetToLogin() (Model, tea.Cmd) {
	var stopCmd tea.Cmd
	if m.isPlaying() {
		m, stopCmd = m.stopPlayback()
	}
	m.queue = nil
	m.sleepDeadline = time.Time{}
	m.client = nil
	m.searchCache = search.NewCache(nil, nil)
	m.screen = ScreenLogin
	m.backStack = nil
	m.login = newLoginScreen(m.styles, m.db)
	initCmd := m.login.Init()
	m.propagateSize()
	return m, tea.Batch(stopCmd, initCmd)
}

// newLoginScreen returns the login screen, filled with the addresses and the
// username of the saved account.
func newLoginScreen(styles ui.Styles, store *db.Store) login.Model {
	screen := login.New(styles)
	if store == nil {
		return screen
	}
	if account, err := store.GetDefaultAccount(); err == nil {
		screen.Prefill(account.ServerURL, account.FallbackURLs, account.Username)
	}
	return screen
}

// openGlobalPalette opens the palette. The search of the palette answers only
// from a snapshot that is ready, so it returns a command that builds the
// snapshot of each library that has none. CacheReadyMsg then shows the results
// of the query.
func (m *Model) openGlobalPalette() tea.Cmd {
	playerItems, navItems := m.buildStaticPaletteItems()
	contextItems := m.buildContextPaletteItems()

	items := playerItems
	if len(contextItems) > 0 {
		items = append(items, contextItems...)
	}
	items = append(items, navItems...)
	m.palette.Open(items, m.contentSearchFunc())

	if m.searchCache == nil {
		return nil
	}
	var cmds []tea.Cmd
	for _, lib := range m.searchLibraries() {
		if _, ok := m.searchCache.TryGetAll(lib.ID, lib.MediaType); !ok {
			cmds = append(cmds, m.searchCache.PrebuildCmd(lib.ID, lib.MediaType))
		}
	}
	return tea.Batch(cmds...)
}

// searchLibraries returns the libraries of the palette search: the library of
// the current screen first, then the other libraries.
func (m Model) searchLibraries() []abs.Library {
	libID, libMediaType := m.currentLibraryForSearch()
	var libs []abs.Library
	if libID != "" {
		libs = append(libs, abs.Library{ID: libID, Name: m.libraryName(libID), MediaType: libMediaType})
	}
	for _, lib := range m.home.Libraries() {
		if lib.ID != libID {
			libs = append(libs, lib)
		}
	}
	return libs
}

// contentSearchFunc searches the library of the current screen first, then
// each other library. The items of a different library are below a header with
// its name. A row at the end shows that an index is not ready.
func (m Model) contentSearchFunc() components.SearchFunc {
	return func(query string) []components.PaletteItem {
		if m.searchCache == nil {
			return nil
		}
		currentID, _ := m.currentLibraryForSearch()
		ctx := context.Background()
		var items []components.PaletteItem
		building := false
		for _, lib := range m.searchLibraries() {
			if _, ok := m.searchCache.TryGetAll(lib.ID, lib.MediaType); !ok {
				building = true
			}
			// With no ready index, Search builds it in the background.
			results, err := m.searchCache.Search(ctx, lib.ID, lib.MediaType, query)
			if err != nil || len(results) == 0 {
				continue
			}
			if lib.ID != currentID {
				items = append(items, components.PaletteItem{Label: lib.Name, IsHeader: true})
			}
			for _, res := range results {
				label := res.Media.Metadata.Title
				if res.MediaType == "podcast" && res.RecentEpisode != nil {
					label = res.RecentEpisode.Title + " — " + res.Media.Metadata.Title
				}
				itemCopy := res
				items = append(items, components.PaletteItem{
					Label:      label,
					Action:     components.ActionContentNavigate,
					PlayAction: components.ActionPlayDirect,
					LibraryID:  res.LibraryID,
					ItemID:     res.ID,
					Data:       itemCopy,
				})
			}
		}
		if building {
			items = append(items, components.PaletteItem{Label: "Building index…", IsHeader: true})
		}
		return items
	}
}

// currentLibraryForSearch returns the library ID and media type that should be
// searched based on the active screen. This ensures the palette searches the
// library the user is currently browsing, not just the home screen's library.
// Browse Series of the palette opens the series of the same library.
func (m Model) currentLibraryForSearch() (libID, libMediaType string) {
	switch m.screen {
	case ScreenLibrary:
		return m.library.SelectedLibraryID(), m.library.SelectedLibraryMediaType()
	case ScreenSeriesList:
		return m.seriesList.SelectedLibraryID(), "book"
	case ScreenSeries:
		return m.series.LibraryID(), "book"
	case ScreenDetail:
		item := m.detail.Item()
		if item.LibraryID != "" {
			return item.LibraryID, item.MediaType
		}
		return m.home.SelectedLibraryID(), m.home.SelectedLibraryMediaType()
	case ScreenSessions:
		// The sessions of all items have no library.
		if lib, ok := m.libraryByID(m.sessions.LibraryID()); ok {
			return lib.ID, lib.MediaType
		}
		return m.home.SelectedLibraryID(), m.home.SelectedLibraryMediaType()
	case ScreenHome:
		return m.home.SelectedLibraryID(), m.home.SelectedLibraryMediaType()
	default:
		return m.home.SelectedLibraryID(), m.home.SelectedLibraryMediaType()
	}
}

// libraryName returns the name of a library, or an empty string.
func (m Model) libraryName(id string) string {
	lib, _ := m.libraryByID(id)
	return lib.Name
}

// libraryByID returns a library of the library list of the home screen.
func (m Model) libraryByID(id string) (abs.Library, bool) {
	for _, lib := range m.home.Libraries() {
		if lib.ID == id {
			return lib, true
		}
	}
	return abs.Library{}, false
}

func (m Model) buildStaticPaletteItems() (player, nav []components.PaletteItem) {
	nav = []components.PaletteItem{
		{Label: "Navigation", IsHeader: true},
		{Label: "Go Home", Action: components.ActionGoHome},
	}
	if m.screen != ScreenLibrary {
		nav = append(nav, components.PaletteItem{Label: "Go Library", Action: components.ActionGoLibrary})
	}
	libID, mediaType := m.currentLibraryForSearch()
	// Only a book library has series. The series list is the target of the entry.
	if mediaType == "book" && m.screen != ScreenSeriesList {
		nav = append(nav, components.PaletteItem{Label: "Browse Series", Action: components.ActionBrowseSeries, LibraryID: libID, Payload: m.libraryName(libID)})
	}
	scanLabel := "Scan Library"
	if name := m.libraryName(libID); name != "" {
		scanLabel += ": " + name
	}
	nav = append(nav,
		components.PaletteItem{Label: "Listening History", Action: components.ActionShowSessions},
		components.PaletteItem{Label: "Library", IsHeader: true},
		components.PaletteItem{Label: scanLabel, Action: components.ActionScanLibrary},
		components.PaletteItem{Label: "Refresh", Action: components.ActionRefresh},
		components.PaletteItem{Label: "Account", IsHeader: true},
		components.PaletteItem{Label: "Log Out", Action: components.ActionLogout},
	)

	if !m.isPlaying() {
		return nil, nav
	}

	player = []components.PaletteItem{
		{Label: "Player", IsHeader: true},
		{Label: "Play / Pause", Action: components.ActionTogglePlay},
		{Label: "Seek Forward", Action: components.ActionSeekForward},
		{Label: "Seek Backward", Action: components.ActionSeekBackward},
		{Label: "Speed Up", Action: components.ActionSpeedUp},
		{Label: "Speed Down", Action: components.ActionSpeedDown},
	}
	if len(m.chapters) > 0 {
		player = append(player,
			components.PaletteItem{Label: "Next Chapter", Action: components.ActionNextChapter},
			components.PaletteItem{Label: "Previous Chapter", Action: components.ActionPrevChapter},
		)
	}
	if len(m.captionCues) > 0 {
		label := "Show Captions"
		if m.showingCaptions() {
			label = "Hide Captions"
		}
		player = append(player, components.PaletteItem{Label: label, Action: components.ActionToggleCaptions})
	}

	sleep := []components.PaletteItem{
		{Label: "Sleep Timer", IsHeader: true},
		{Label: "Sleep Timer: 15m", Action: components.ActionSleep15},
		{Label: "Sleep Timer: 30m", Action: components.ActionSleep30},
		{Label: "Sleep Timer: 45m", Action: components.ActionSleep45},
		{Label: "Sleep Timer: 60m", Action: components.ActionSleep60},
		{Label: "Sleep Timer: Off", Action: components.ActionSleepOff},
	}
	nav = append(nav, sleep...)

	if len(m.queue) > 0 {
		nav = append(nav,
			components.PaletteItem{Label: "Queue", IsHeader: true},
			components.PaletteItem{Label: "Clear Queue", Action: components.ActionClearQueue},
		)
	}

	return player, nav
}

func (m Model) buildContextPaletteItems() []components.PaletteItem {
	var items []components.PaletteItem
	switch m.screen {
	case ScreenHome:
		items = getPaletteActions(&m.home)
	case ScreenLibrary:
		items = getPaletteActions(&m.library)
	case ScreenDetail:
		items = getPaletteActions(&m.detail)
	case ScreenSeriesList:
		items = getPaletteActions(&m.seriesList)
	case ScreenSeries:
		items = getPaletteActions(&m.series)
	}

	if len(items) == 0 {
		return nil
	}

	filtered := make([]components.PaletteItem, 0, len(items))
	for _, item := range items {
		if item.Action == components.ActionAddBookmark {
			if !m.isPlaying() || m.itemID != item.ItemID {
				continue
			}
		}
		filtered = append(filtered, item)
	}

	if len(filtered) == 0 || (len(filtered) == 1 && filtered[0].IsHeader) {
		return nil
	}

	return filtered
}

func getPaletteActions(provider PaletteContextProvider) []components.PaletteItem {
	return provider.SelectedPaletteActions()
}

type PaletteContextProvider interface {
	SelectedPaletteActions() []components.PaletteItem
}

func (m Model) handlePaletteAction(action components.PaletteAction, payload, libraryID, itemID string, data any) (Model, tea.Cmd) {
	switch action {
	case components.ActionLogout:
		return m.logout()
	case components.ActionGoHome:
		return m.navigate(ScreenHome)
	case components.ActionGoLibrary:
		libID, _ := m.currentLibraryForSearch()
		m.library.Configure(libID, m.home.Libraries())
		return m.navigate(ScreenLibrary)
	case components.ActionShowSessions:
		if entry, ok := data.(detail.AddToQueueCmd); ok {
			return m.openSessions(sessionsTarget(entry.Item, entry.Episode))
		}
		return m.openSessions(sessions.Target{})
	case components.ActionTogglePlay:
		if m.isPlaying() {
			m.player.Playing = !m.player.Playing
			m.syncMprisState()
			if m.mpv != nil {
				return m, tea.Batch(m.mprisPlayPauseCmd(), player.SetPauseCmd(m.mpv, !m.player.Playing))
			}
			return m, m.mprisPlayPauseCmd()
		}
		return m, nil
	case components.ActionSeekForward:
		return m.handleSeek(float64(m.config.Player.SeekSeconds))
	case components.ActionSeekBackward:
		return m.handleSeek(-float64(m.config.Player.SeekSeconds))
	// The speed keys and MPRIS can set a speed out of the range of the
	// palette, 0.25 to 3.0. Speed Up never lowers a speed, and Speed Down
	// never raises one.
	case components.ActionSpeedUp:
		return m.setSpeed(max(m.player.Speed, min(m.player.Speed+0.25, 3.0)))
	case components.ActionSpeedDown:
		return m.setSpeed(min(m.player.Speed, max(m.player.Speed-0.25, 0.25)))
	case components.ActionNextChapter:
		if len(m.chapters) > 0 {
			return m.seekToChapter(m.nextChapter())
		}
		return m, nil
	case components.ActionPrevChapter:
		if len(m.chapters) > 0 {
			return m.seekToChapter(m.prevChapter())
		}
		return m, nil
	case components.ActionToggleCaptions:
		m.toggleCaptions()
		return m, nil
	case components.ActionSleep15:
		m.sleepDuration = 15 * time.Minute
		m.sleepGeneration++
		m.sleepDeadline = time.Now().Add(m.sleepDuration)
		m.player.SleepRemaining = formatSleepRemaining(m.sleepDuration)
		return m, sleepTimerCmd(m.sleepDuration, m.sleepGeneration)
	case components.ActionSleep30:
		m.sleepDuration = 30 * time.Minute
		m.sleepGeneration++
		m.sleepDeadline = time.Now().Add(m.sleepDuration)
		m.player.SleepRemaining = formatSleepRemaining(m.sleepDuration)
		return m, sleepTimerCmd(m.sleepDuration, m.sleepGeneration)
	case components.ActionSleep45:
		m.sleepDuration = 45 * time.Minute
		m.sleepGeneration++
		m.sleepDeadline = time.Now().Add(m.sleepDuration)
		m.player.SleepRemaining = formatSleepRemaining(m.sleepDuration)
		return m, sleepTimerCmd(m.sleepDuration, m.sleepGeneration)
	case components.ActionSleep60:
		m.sleepDuration = 60 * time.Minute
		m.sleepGeneration++
		m.sleepDeadline = time.Now().Add(m.sleepDuration)
		m.player.SleepRemaining = formatSleepRemaining(m.sleepDuration)
		return m, sleepTimerCmd(m.sleepDuration, m.sleepGeneration)
	case components.ActionSleepOff:
		m.sleepDeadline = time.Time{}
		m.sleepDuration = 0
		m.player.SleepRemaining = ""
		return m, nil
	case components.ActionClearQueue:
		m.queue = nil
		return m, nil
	case components.ActionOpenDetail:
		if payload == "series" {
			m.series = series.New(m.styles, m.client, libraryID, itemID, "")
			return m.navigate(ScreenSeries)
		}
		if data != nil {
			if item, ok := data.(abs.LibraryItem); ok {
				if item.MediaType == "series" {
					m.series = series.New(m.styles, m.client, libraryID, itemID, "")
					return m.navigate(ScreenSeries)
				}
				m.detail = detail.New(m.styles, item)
				m2, navCmd := m.navigate(ScreenDetail)
				return m2, tea.Batch(m.detailLoadCmds(item, navCmd)...)
			}
		}
		if itemID != "" && libraryID != "" {
			m.detail = detail.New(m.styles, abs.LibraryItem{ID: itemID, LibraryID: libraryID, MediaType: "book"})
			m2, navCmd := m.navigate(ScreenDetail)
			return m2, tea.Batch(m.detailLoadCmds(abs.LibraryItem{ID: itemID, LibraryID: libraryID, MediaType: "book"}, navCmd)...)
		}
		return m, nil
	case components.ActionQueueItem:
		if data != nil {
			if cmd, ok := data.(detail.AddToQueueCmd); ok {
				if !m.isPlaying() {
					if cmd.Item.MediaType == "podcast" && cmd.Episode != nil {
						return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: cmd.Item, Episode: *cmd.Episode})
					}
					return m.handlePlayCmd(detail.PlayCmd{Item: cmd.Item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: cmd.Item, Episode: cmd.Episode}, false)
				return m, nil
			}
			if msg, ok := data.(home.AddToQueueMsg); ok {
				if !m.isPlaying() {
					if msg.Item.MediaType == "podcast" && msg.Episode != nil {
						return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
					}
					return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: msg.Episode}, false)
				return m, nil
			}
			if item, ok := data.(abs.LibraryItem); ok {
				if !m.isPlaying() {
					return m.handlePlayCmd(detail.PlayCmd{Item: item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: item}, false)
				return m, nil
			}
		}
		return m, nil
	case components.ActionPlayNextItem:
		if data != nil {
			if cmd, ok := data.(detail.PlayNextCmd); ok {
				if !m.isPlaying() {
					if cmd.Item.MediaType == "podcast" && cmd.Episode != nil {
						return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: cmd.Item, Episode: *cmd.Episode})
					}
					return m.handlePlayCmd(detail.PlayCmd{Item: cmd.Item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: cmd.Item, Episode: cmd.Episode}, true)
				return m, nil
			}
			if cmd, ok := data.(detail.AddToQueueCmd); ok {
				if !m.isPlaying() {
					if cmd.Item.MediaType == "podcast" && cmd.Episode != nil {
						return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: cmd.Item, Episode: *cmd.Episode})
					}
					return m.handlePlayCmd(detail.PlayCmd{Item: cmd.Item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: cmd.Item, Episode: cmd.Episode}, true)
				return m, nil
			}
			if msg, ok := data.(home.PlayNextMsg); ok {
				if !m.isPlaying() {
					if msg.Item.MediaType == "podcast" && msg.Episode != nil {
						return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{Item: msg.Item, Episode: *msg.Episode})
					}
					return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: msg.Item, Episode: msg.Episode}, true)
				return m, nil
			}
			if item, ok := data.(abs.LibraryItem); ok {
				if !m.isPlaying() {
					return m.handlePlayCmd(detail.PlayCmd{Item: item})
				}
				m.enqueueQueueEntry(QueueEntry{Item: item}, true)
				return m, nil
			}
		}
		return m, nil
	case components.ActionPlayDirect:
		if data != nil {
			if cmd, ok := data.(detail.AddToQueueCmd); ok {
				if cmd.Item.MediaType == "podcast" && cmd.Episode != nil {
					return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{
						Item:    cmd.Item,
						Episode: *cmd.Episode,
					})
				}
				return m.handlePlayCmd(detail.PlayCmd{Item: cmd.Item})
			}
			if msg, ok := data.(home.PlayMsg); ok {
				return m.handlePlayCmd(detail.PlayCmd{Item: msg.Item})
			}
			if msg, ok := data.(home.PlayEpisodeMsg); ok {
				return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{
					Item:    msg.Item,
					Episode: msg.Episode,
				})
			}
			if item, ok := data.(abs.LibraryItem); ok {
				if item.MediaType == "podcast" && item.RecentEpisode != nil {
					return m.handlePlayEpisodeCmd(detail.PlayEpisodeCmd{
						Item:    item,
						Episode: *item.RecentEpisode,
					})
				}
				return m.handlePlayCmd(detail.PlayCmd{Item: item})
			}
		}
		return m, nil
	case components.ActionContentNavigate:
		if data != nil {
			if item, ok := data.(abs.LibraryItem); ok {
				if item.MediaType == "series" {
					m.series = series.New(m.styles, m.client, libraryID, itemID, "")
					return m.navigate(ScreenSeries)
				}
				m.detail = detail.New(m.styles, item)
				m2, navCmd := m.navigate(ScreenDetail)
				return m2, tea.Batch(m.detailLoadCmds(item, navCmd)...)
			}
		}
		if itemID != "" {
			item := abs.LibraryItem{ID: itemID, LibraryID: libraryID, MediaType: "book"}
			m.detail = detail.New(m.styles, item)
			m2, navCmd := m.navigate(ScreenDetail)
			return m2, tea.Batch(m.detailLoadCmds(item, navCmd)...)
		}
		return m, nil
	case components.ActionAddBookmark:
		var targetID string
		if cmd, ok := data.(detail.AddToQueueCmd); ok {
			targetID = cmd.Item.ID
		} else if item, ok := data.(abs.LibraryItem); ok {
			targetID = item.ID
		} else {
			targetID = itemID
		}
		if targetID == "" {
			return m, nil
		}
		if m.isPlaying() && m.itemID == targetID {
			return m.handleAddBookmark(detail.AddBookmarkCmd{
				Item: abs.LibraryItem{ID: m.itemID, LibraryID: m.playbackLibraryID},
			})
		}
		cmd := m.err.SetError(fmt.Errorf("can only add bookmarks to the currently playing item"))
		m.propagateSize()
		return m, cmd
	case components.ActionMarkFinished:
		var targetItem abs.LibraryItem
		var targetEpisode *abs.PodcastEpisode
		hasTarget := false

		if cmd, ok := data.(detail.AddToQueueCmd); ok {
			targetItem = cmd.Item
			targetEpisode = cmd.Episode
			hasTarget = true
		} else if item, ok := data.(abs.LibraryItem); ok {
			targetItem = item
			hasTarget = true
		}

		if hasTarget {
			return m.handleMarkFinished(detail.MarkFinishedCmd{
				Item:    targetItem,
				Episode: targetEpisode,
			})
		}

		if m.isPlaying() {
			episodePtr := (*abs.PodcastEpisode)(nil)
			if m.episodeID != "" {
				episodePtr = &abs.PodcastEpisode{ID: m.episodeID}
			}
			return m.handleMarkFinished(detail.MarkFinishedCmd{
				Item:    abs.LibraryItem{ID: m.itemID, LibraryID: m.playbackLibraryID},
				Episode: episodePtr,
			})
		}
		return m, nil
	case components.ActionEditMetadata:
		if data != nil {
			if cmd, ok := data.(detail.EditMetadataCmd); ok {
				return m.openMetadataEditor(cmd)
			}
			if item, ok := data.(abs.LibraryItem); ok && item.MediaType == "book" {
				m.metadataEdit = metadataedit.New(m.styles, item)
				return m.navigate(ScreenMetadataEdit)
			}
		}
		if m.screen == ScreenDetail {
			item, episode, ok := m.detail.MetadataEditTarget()
			if ok {
				return m.openMetadataEditor(detail.EditMetadataCmd{Item: item, Episode: episode})
			}
		}
		return m, nil
	case components.ActionGoToSeries:
		if libraryID != "" && itemID != "" {
			m.series = series.New(m.styles, m.client, libraryID, itemID, payload)
			return m.navigate(ScreenSeries)
		}
		if m.playbackSeriesID != "" && m.playbackLibraryID != "" {
			m.series = series.New(m.styles, m.client, m.playbackLibraryID, m.playbackSeriesID, m.itemID)
			return m.navigate(ScreenSeries)
		}
		return m, nil
	case components.ActionBrowseSeries:
		m.seriesList = serieslist.New(m.styles, m.client, libraryID, payload)
		return m.navigate(ScreenSeriesList)
	case components.ActionSwitchLibrary:
		return m, nil
	case components.ActionScanLibrary:
		scanCmd := m.scanLibraryCmd()
		if m.scanStatus != "" || scanCmd == nil {
			return m, nil
		}
		libID, _ := m.currentLibraryForSearch()
		name := m.libraryName(libID)
		if name == "" {
			name = "library"
		}
		m.scanStatus = "Scanning " + name + "…"
		// The tick is first, because feedCmdWithin of the tests runs each
		// command of a batch and gives the command of the last one.
		return m, tea.Batch(m.scanSpinner.Tick, scanCmd)
	case components.ActionRefresh:
		if m.client == nil {
			return m, nil
		}
		client := m.client
		return m, func() tea.Msg {
			client.Invalidate()
			return CacheClearedMsg{}
		}
	case components.ActionDeleteItem:
		if msg, ok := data.(detail.ShowDeleteConfirmMsg); ok && m.screen == ScreenDetail {
			m.detail, _ = m.detail.Update(msg)
		}
		return m, nil
	}
	return m, nil
}

// prewarmCacheCmd builds the search snapshot of each library, the library of
// the current screen first.
func (m Model) prewarmCacheCmd() tea.Cmd {
	cache := m.searchCache
	libs := m.searchLibraries()
	return func() tea.Msg {
		if cache == nil {
			return PrewarmDoneMsg{}
		}
		for _, lib := range libs {
			_ = cache.Prepare(context.Background(), lib.ID, lib.MediaType)
		}
		return PrewarmDoneMsg{}
	}
}

// scanLibraryCmd scans the library of the current screen on the server. At the
// end of the scan, the cache client clears the cache, and LibraryScannedMsg
// closes the scan box and loads the screens again, or shows the error.
func (m Model) scanLibraryCmd() tea.Cmd {
	libraryID, _ := m.currentLibraryForSearch()
	if m.client == nil || libraryID == "" {
		return nil
	}
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
		defer cancel()
		if err := client.ScanLibrary(ctx, libraryID); err != nil {
			if abs.IsHTTPStatus(err, http.StatusForbidden) {
				err = fmt.Errorf("ABS user does not have the admin permission to scan: %w", err)
			}
			return LibraryScannedMsg{LibraryID: libraryID, Err: fmt.Errorf("failed to scan library: %w", err)}
		}
		return LibraryScannedMsg{LibraryID: libraryID}
	}
}

// reloadOpenScreensCmd loads the open series list, series screen, and detail
// screen of a library again. With an empty libraryID, it loads them for each
// library.
func (m *Model) reloadOpenScreensCmd(libraryID string) tea.Cmd {
	inLibrary := func(id string) bool {
		return libraryID == "" || id == libraryID
	}
	var cmds []tea.Cmd
	if m.screenOpen(ScreenSeriesList) && inLibrary(m.seriesList.SelectedLibraryID()) {
		cmds = append(cmds, m.seriesList.ReloadCmd())
	}
	if m.screenOpen(ScreenSeries) && inLibrary(m.series.LibraryID()) {
		cmds = append(cmds, m.series.Init())
	}
	if item := m.detail.Item(); m.screenOpen(ScreenDetail) && inLibrary(item.LibraryID) {
		cmds = append(cmds, m.detailItemCmd(item))
		// A load of the bookmarks closes the bookmark title editor.
		if !m.detail.EditingBookmark() {
			cmds = append(cmds, m.fetchBookmarksCmd(item.ID))
		}
	}
	return tea.Batch(cmds...)
}

func (m Model) handleDeleteItem(cmd detail.DeleteItemCmd) (Model, tea.Cmd) {
	if m.client == nil {
		return m, nil
	}
	client := m.client
	return m, func() tea.Msg {
		err := client.DeleteItem(context.Background(), cmd.ItemID, false)
		if err != nil {
			return components.ErrMsg{Err: fmt.Errorf("failed to delete item: %w", err)}
		}
		return detail.ItemDeletedMsg(cmd)
	}
}

func (m Model) handleDeleteEpisode(cmd detail.DeleteEpisodeCmd) (Model, tea.Cmd) {
	if m.client == nil {
		return m, nil
	}
	client := m.client
	return m, func() tea.Msg {
		err := client.DeleteEpisode(context.Background(), cmd.ItemID, cmd.EpisodeID, false)
		if err != nil {
			return components.ErrMsg{Err: fmt.Errorf("failed to delete episode: %w", err)}
		}
		return detail.EpisodeDeletedMsg(cmd)
	}
}
