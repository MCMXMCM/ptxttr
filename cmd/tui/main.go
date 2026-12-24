// Command tui is an in-process Nostr client.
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

const version = "0.2.5"

type preferences struct {
	NPub          string
	Theme         string
	Mouse         bool
	Images        bool
	Blossom       string
	ThreadView    string
	ImageProtocol string
}

func publicKey(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(value), "npub1") {
		if pub, err := nostrx.DecodeIdentifier(value); err == nil {
			return pub, nil
		}
	}
	return "", errors.New("Expected a valid public npub.")
}

func (p preferences) protocol() (tea.ImageProtocol, error) {
	switch p.ImageProtocol {
	case "", "auto":
		// Rex supports Kitty graphics, but Bubble Tea v2.3.0 only accepts
		// Kitty and Ghostty by name. Leave multiplexer passthrough to its probe.
		if strings.EqualFold(os.Getenv("TERM_PROGRAM"), "rex") && os.Getenv("TMUX") == "" && os.Getenv("STY") == "" {
			return tea.ImageProtocolKitty, nil
		}
		return tea.ImageProtocolAuto, nil
	case "kitty":
		return tea.ImageProtocolKitty, nil
	case "iterm2":
		return tea.ImageProtocolITerm2, nil
	case "sixel":
		return tea.ImageProtocolSixel, nil
	case "blocks":
		return tea.ImageProtocolHalfBlocks, nil
	default:
		return tea.ImageProtocolAuto, errors.New("imageProtocol must be auto, kitty, iterm2, sixel or blocks")
	}
}

func settings(dir, npub string) (preferences, error) {
	p := preferences{Theme: "auto", Blossom: defaultBlossom}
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
	case "auto", "dark", "light", "mono":
	default:
		return p, errors.New("theme must be auto, dark, light or mono")
	}
	if p.ThreadView != "" && p.ThreadView != "thread" && p.ThreadView != "tree" {
		return p, errors.New("threadView must be thread or tree")
	}
	if !validServer(p.Blossom) {
		return p, errors.New("blossom must be an HTTPS server URL")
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
	showVersion := flag.Bool("version", false, "print the terminal client version and exit")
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
	protocol, err := prefs.protocol()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*dir, 0700); err != nil {
		return err
	}

	// Keep worker logs off the alternate screen. Startup failures still reach stderr.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	apprun.ApplyTUIDefaults()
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
	// operations and wait for any that reached SQLite before closing the core.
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
	m.readFollows = func(ctx context.Context, v httpx.Viewer) (*nostrx.Event, error) {
		active.RLock()
		defer active.RUnlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return core.App.FollowListForWrite(ctx, v)
	}
	m.publishFollows = func(ctx context.Context, v httpx.Viewer, base string, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
		active.RLock()
		defer active.RUnlock()
		if err := ctx.Err(); err != nil {
			return nostrx.PublishResult{}, err
		}
		return core.App.PublishFollowList(ctx, v, base, ev, auth)
	}
	m.graph.lookup = func(ctx context.Context, viewer, author string, limit, offset int) (httpx.AuthorConnections, error) {
		active.RLock()
		defer active.RUnlock()
		if err := ctx.Err(); err != nil {
			return httpx.AuthorConnections{}, err
		}
		return core.App.CachedConnections(ctx, viewer, author, limit, offset)
	}
	m.fetchActivity = func(ctx context.Context, v httpx.Viewer, ids []string, refresh bool) []nostrx.Event {
		active.RLock()
		defer active.RUnlock()
		if ctx.Err() != nil {
			return nil
		}
		return core.App.NoteActivity(ctx, v, ids, refresh)
	}
	m.lookupViewer = func(ctx context.Context, key string) nostrx.Profile {
		active.RLock()
		defer active.RUnlock()
		if ctx.Err() != nil {
			return nostrx.Profile{}
		}
		return core.App.ViewerProfile(ctx, key)
	}
	m.prefetch = core.App.PrefetchThread
	m.setActivity = core.App.SetLocalActivityMode
	m.publish = func(ctx context.Context, v httpx.Viewer, ev nostrx.Event, auth nostrx.AuthSigner) (nostrx.PublishResult, error) {
		active.RLock()
		defer active.RUnlock()
		if err := ctx.Err(); err != nil {
			return nostrx.PublishResult{}, err
		}
		defer core.App.BeginForeground()()
		if ev.Kind == nostrx.KindReaction {
			return core.App.PublishLike(ctx, v, ev, auth)
		}
		return core.App.PublishNote(ctx, v, ev, auth)
	}
	_, err = tea.NewProgram(m, tea.WithImageProtocol(protocol)).Run()
	cancel()
	active.Lock()
	defer active.Unlock()
	return errors.Join(err, core.Close())
}
