// Command tui is a read-only, in-process Nostr client.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/memlimit"
	"ptxt-nstr/internal/nostrx"
)

const version = "0.1.0"

type preferences struct {
	NPub  string
	Theme string
	Mouse bool
}

func publicKey(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(value), "npub1") {
		if pub, err := nostrx.DecodeIdentifier(value); err == nil {
			return pub, nil
		}
	}
	return "", errors.New("Enter a valid npub public key. Never enter a private key.")
}

func settings(dir, npub string) (preferences, error) {
	p := preferences{Theme: "dark"}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err == nil {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, fmt.Errorf("config.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	if npub != "" {
		p.NPub = npub
	}
	if p.NPub != "" {
		if _, err := publicKey(p.NPub); err != nil {
			return p, err
		}
	}
	switch p.Theme {
	case "dark", "light", "mono":
	default:
		return p, errors.New("theme must be dark, light or mono")
	}
	return p, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ptxttr:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := flag.String("data-dir", os.Getenv("PTXT_TUI_DATA_DIR"), "terminal cache and config directory")
	npub := flag.String("npub", os.Getenv("PTXT_TUI_NPUB"), "public npub to read (default: prompt)")
	showVersion := flag.Bool("version", false, "print the terminal reader version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("ptxttr " + version)
		return nil
	}
	if flag.NArg() != 0 {
		return errors.New("use -npub to specify a public key")
	}
	if *dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		*dir = filepath.Join(base, "Plain Text Nostr", "tui")
	}
	prefs, err := settings(*dir, *npub)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*dir, 0700); err != nil {
		return err
	}

	// Keep worker logs off the alternate screen. Startup failures still reach stderr.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	apprun.ApplyLocalDefaults()
	memlimit.ApplyDefaultFromEnv()
	cfg := config.Load()
	cfg.DBPath = filepath.Join(*dir, "events.sqlite")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	core, err := apprun.StartCore(ctx, cfg)
	if err != nil {
		return err
	}
	// Bubble Tea can return while a command is still running. Cancel pending
	// reads and wait for any that reached SQLite before closing the core.
	var active sync.RWMutex
	load := func(ctx context.Context, v httpx.Viewer, r route) (document, error) {
		active.RLock()
		defer active.RUnlock()
		if err := ctx.Err(); err != nil {
			return document{}, err
		}
		defer core.App.BeginForeground()()
		return read(ctx, core.App, v, r)
	}
	m := newModel(ctx, prefs, cfg.DefaultRelays, load)
	m.prefetch = core.App.PrefetchThread
	_, err = tea.NewProgram(m).Run()
	cancel()
	active.Lock()
	defer active.Unlock()
	return errors.Join(err, core.Close())
}
