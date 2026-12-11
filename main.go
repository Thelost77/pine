package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Thelost77/pine/internal/abs"
	"github.com/Thelost77/pine/internal/app"
	"github.com/Thelost77/pine/internal/cache"
	"github.com/Thelost77/pine/internal/config"
	"github.com/Thelost77/pine/internal/db"
	"github.com/Thelost77/pine/internal/logger"
	"github.com/Thelost77/pine/internal/player"
	"github.com/Thelost77/pine/internal/systemsleep"
	"github.com/Thelost77/pine/internal/ui"
	tea "github.com/charmbracelet/bubbletea"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage of pine:\n")
		flag.PrintDefaults()
	}
	clearCache := flag.Bool("clear-cache", false, "Clear all local application cache")
	var showVersion bool
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.BoolVar(&showVersion, "v", false, "Print version and exit")
	flag.Parse()
	if showVersion {
		fmt.Printf("pine %s\n", app.Version())
		return
	}

	cfgDir := config.ConfigDir()
	closeLog := logger.Init(cfgDir, "pine")
	defer closeLog()
	logger.Session()
	logger.Info("log file", "path", logger.Path())

	cfgPath := filepath.Join(cfgDir, "config.toml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading config: %v\n", err)
		os.Exit(1)
	}
	if err := config.EnsureExists(cfgPath, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error creating config: %v\n", err)
		os.Exit(1)
	}

	dbPath := filepath.Join(cfgDir, "pine.db")
	store, err := db.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error opening database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = store.Close() }()

	var absClient *abs.Client
	if acct, err := store.GetDefaultAccount(); err == nil && acct.Token != "" {
		absClient = abs.NewClient(acct.ServerURL, acct.Token, acct.FallbackURLs...)
	}
	cacheStore := cache.NewStore(store)
	var cachedClient *cache.Client
	if absClient != nil {
		cachedClient = cache.NewClient(absClient, cacheStore)
	}

	if *clearCache {
		if err := cacheStore.ClearAll(); err != nil {
			fmt.Fprintf(os.Stderr, "error clearing cache: %v\n", err)
			_ = store.Close()
			os.Exit(1)
		}
		_ = store.Close()
		fmt.Println("Cache cleared successfully.")
		os.Exit(0)
	}

	player.SetAppName("pine")
	model := app.New(cfg, store, cachedClient, cacheStore)
	p := tea.NewProgram(model, tea.WithAltScreen())
	model.SetProgram(p)
	// After the program ends, p.Send returns at once, and the monitor
	// releases logind after its wait time.
	sleepMonitor := systemsleep.Start("pine", func(release func()) {
		p.Send(app.SystemSleepMsg{Release: release})
	})
	defer sleepMonitor.Close()
	logger.Info("starting TUI")
	finalModel, err := ui.RunProgram(p)
	if err != nil {
		logger.Error("program exited with error", "err", err)
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
	}

	if m, ok := finalModel.(app.Model); ok {
		m.Cleanup()
	}
	logger.Info("session ended")
}
