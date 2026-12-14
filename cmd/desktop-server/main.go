// Command desktop-server is the loopback-only Go sidecar packaged with the
// Electron application.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"ptxt-nstr/internal/apprun"
	"ptxt-nstr/internal/config"
	"ptxt-nstr/internal/memlimit"
	"ptxt-nstr/web"
)

const defaultDesktopAddr = "127.0.0.1:24787"

func main() {
	if err := applyDesktopDefaults(); err != nil {
		log.Fatal(err)
	}
	memlimit.ApplyDefaultFromEnv()
	instance, err := apprun.Start(context.Background(), config.Load(), web.Assets())
	if err != nil {
		log.Fatal(err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	select {
	case <-stop:
	case err := <-waitForServer(instance):
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := instance.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
}

func applyDesktopDefaults() error {
	if strings.TrimSpace(os.Getenv("PTXT_DESKTOP_SESSION_TOKEN")) == "" &&
		strings.TrimSpace(os.Getenv("PTXT_DESKTOP_ACTIVITY_TOKEN")) == "" {
		return errors.New("PTXT_DESKTOP_SESSION_TOKEN is required")
	}
	// These values define the privileged shell contract and are not user
	// overrides. The packaged sidecar can never become a network service.
	for key, value := range map[string]string{
		"PTXT_ADDR":         defaultDesktopAddr,
		"PTXT_SERVER_MODE":  "app",
		"PTXT_DESKTOP_MODE": "1",
		"PTXT_PPROF_ADDR":   "off",
	} {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	dataDir := os.Getenv("PTXT_DESKTOP_DATA_DIR")
	if dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		dataDir = filepath.Join(base, "Plain Text Nostr", "local")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if _, ok := os.LookupEnv("PTXT_DB"); !ok {
		if err := os.Setenv("PTXT_DB", filepath.Join(dataDir, "ptxt-nstr.sqlite")); err != nil {
			return err
		}
	}
	apprun.ApplyLocalDefaults()
	return nil
}

func waitForServer(instance *apprun.Instance) <-chan error {
	done := make(chan error, 1)
	go func() { done <- instance.Wait() }()
	return done
}
