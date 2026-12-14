# Plain Text Nostr

Plain Text Nostr is a local-first Nostr client. The terminal reader and macOS desktop app share a Go engine for Nostr relays, SQLite storage and thread assembly. Each app has its own user interface and cache.

## Terminal reader

### Download and run

Download [TUI v0.1.0](https://github.com/MCMXMCM/ptxttr/releases/tag/tui-v0.1.0) for your machine. Run `uname -m` in a terminal if you're unsure which processor you have. The archive contains a standalone executable.

| System | Processor | Download |
| --- | --- | --- |
| macOS 13+ | Apple silicon (`arm64`) | [ptxttr-darwin-arm64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.1.0/ptxttr-darwin-arm64.tar.gz) |
| macOS 13+ | Intel (`x86_64`) | [ptxttr-darwin-amd64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.1.0/ptxttr-darwin-amd64.tar.gz) |
| Linux | Intel or AMD (`x86_64`) | [ptxttr-linux-amd64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.1.0/ptxttr-linux-amd64.tar.gz) |
| Linux | ARM64 (`aarch64`) | [ptxttr-linux-arm64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.1.0/ptxttr-linux-arm64.tar.gz) |

To verify a download, compare its checksum with [SHA256SUMS](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.1.0/SHA256SUMS). Use `shasum -a 256` on macOS or `sha256sum` on Linux followed by the archive filename.

Open a terminal and run these commands. This example uses an Apple silicon Mac. Substitute the filename from the table for your system.

```sh
cd ~/Downloads
tar -xzf ptxttr-darwin-arm64.tar.gz
cd ptxttr-tui
./ptxttr
```

Enter your **public npub** at the prompt. The TUI is read-only. Never enter a private key. Use `j` and `k` to move, Enter to open a thread, `h` to go back, `?` for help and `q` to quit.

Run `./ptxttr --version` to check the version. To run `ptxttr` from anywhere, copy the executable to a directory on your `PATH`. For example, if `~/.local/bin` is on your `PATH`, run `mkdir -p ~/.local/bin && install -m 755 ptxttr ~/.local/bin/ptxttr` from the extracted folder.

### Reading your feed

The first feed may take a few seconds while relays return your follows and their posts. The reader checks for changes while you browse the first page of a feed or discussion. Press `Ctrl+r` to reload the current view. The reader can show public bookmarks. It cannot publish events or decrypt private bookmarks.

Pause on a feed item to preload its discussion. Enter immediately expands the selected note, then shows cached replies and fills in missing context as relays respond. Opening a note ID that is absent from the cache still requires a relay lookup.

| Keys | Action |
| --- | --- |
| `j` / `k`, arrows | Move between items or scroll a long item |
| `g` / `G`, Page Up / Page Down | Jump to the top or bottom, or scroll a page |
| Enter / `l`, `h` / Esc | Open a note, article or profile, or go back |
| `]` / `[` | Load older items when available, or go back |
| `f`, `t`, `n`, `r`, `b` | Feed, trending, notifications, reads, public bookmarks |
| `p`, `a`, Tab | Your profile, selected author, cycle posts / replies / media |
| `/` | Search cached notes, `#tag` or `@name`. An npub, nprofile, note or nevent opens directly. |
| `R`, `o` | Inspect relays, or choose a web link or media URL and press Enter to open it in the system browser |
| `?`, `q` | Show keys, quit |

### Terminal settings

The reader keeps `events.sqlite` in `~/Library/Application Support/Plain Text Nostr/tui` on macOS and `$XDG_CONFIG_HOME/Plain Text Nostr/tui` (normally under `~/.config`) on Linux. Set `-data-dir` or `PTXT_TUI_DATA_DIR` to choose another directory. The terminal ignores the server's `PTXT_DB` setting. Keep the cache separate from the desktop app so each process can manage its own background work and pruning.

The prompt does not save your login. To skip it, pass `-npub`, set `PTXT_TUI_NPUB`, or put an optional `config.json` in the terminal data directory. Flags take precedence over environment variables and the file. Replace the example value with a public key or omit the `npub` field to keep the prompt.

```json
{
  "npub": "npub1…",
  "theme": "dark",
  "mouse": false
}
```

Themes are `dark`, `light` and `mono`. With mouse support enabled, scroll the wheel to move, click to select and click the selected item to open it. The reader uses the local engine's relay and storage settings, including `PTXT_RELAYS` and `PTXT_DB_MAX_BYTES`.

### Terminal development

To run from source, install Go 1.27.5 or newer and Git. The reader uses Bubble Tea and calls the Go engine in process. Building, running and testing it requires no JavaScript, web bundle, Electron or local HTTP listener.

```sh
git clone https://github.com/MCMXMCM/ptxttr.git
cd ptxttr
go run ./cmd/tui
```

- `make tui` runs the reader.
- `make test-tui` runs the Go terminal and engine lifecycle tests. A local WebSocket fixture exercises the first feed load without contacting public relays.
- `make tui-build` builds `dist/ptxttr` for this machine.
- `make tui-release` creates local macOS and Linux archives for arm64 and amd64 in `dist/tui/`, with SHA-256 checksums. It uses Go, Bash, tar and shasum.
- `make tui-release-signed` also signs the two macOS executables and submits them to Apple for notarization. It uses the same signing configuration as `make desktop-release`.

## macOS desktop app

Requirements for development are macOS 12 or newer, Go, Node.js/npm, Xcode Command Line Tools, and `lipo`.

```sh
npm install
make desktop-dev
```

Useful targets:

- `make desktop-dev` builds the universal Go sidecar and starts Electron Forge.
- `make desktop-build` creates an ad-hoc-signed universal application bundle for local testing.
- `make desktop-package` creates universal macOS distributables.
- `make desktop-release` requires signing and notarization environment variables, then builds the release DMG and ZIP.

The packaged sidecar is `resources/bin/ptxt-nstr-server`. Electron starts exactly one copy on `127.0.0.1:24787`, waits for `/healthz`, and shuts it down when the last window closes. A port collision or startup failure stays on a diagnostic screen with Retry, Open Logs, and Quit actions.

The app uses bundle ID `com.ptxttr.desktop` and stores fresh state under:

```text
~/Library/Application Support/Plain Text Nostr/
├── Chromium cache, accounts, and preferences (no desktop event database)
└── local/ptxt-nstr.sqlite
```

There is no Wails data migration. Older browser state, keys, accounts, IndexedDB, and SQLite files are not read or copied.

### Navigation

- ⌘T creates a native macOS tab at Home; ⌘W closes the active tab.
- ⌘-click, middle-click, `target="_blank"`, and same-origin `window.open()` create native tabs.
- Tabs share the persistent Chromium session and Go cache, but keep independent history and scroll state.
- ⌘[, ⌘], Reload, and macOS two-finger Back/Forward swipes use Chromium’s navigation history. The app opts fresh installs into fluid swipe tracking and retains a precise-trackpad fallback for configurations where macOS does not deliver the native swipe event.
- The macOS title bar uses native hidden-inset, translucent window chrome; its traffic lights, tabbing, and inactive-window appearance remain system-native.
- Two-finger click on selected text or a link opens a native macOS context menu. Text supports copy, edit commands, Dictionary Look Up, spelling suggestions, and macOS Services; local links can open in a foreground or background native tab.
- External HTTP(S) links open in the system browser. Non-loopback main-frame navigation and unsupported schemes are blocked.

Renderers use Chromium sandboxing with Node integration disabled, context isolation enabled, no preload bridge, strict window/navigation handlers, and a deny-by-default permission policy.

## Local-first behavior

Desktop mode is selected by an explicit bootstrap capability contract; the UI does not infer Electron from its user agent. Chromium signs events and renders the UI, while the authenticated Go sidecar owns relay reads, relay writes, and durable SQLite state. Desktop also enables local signing accounts, relay selection, web-of-trust depth 1–3, storage reporting, and scoped cache clearing.

Hosted traffic shielding, guest admission, anonymous cache-only behavior, CDN policies, and per-IP cost throttles are bypassed in desktop mode. Input validation, body limits, signature verification, relay timeouts, fan-out limits, backoff, CSP, same-origin checks, and the process-wide relay concurrency bound remain active.

Desktop defaults are balanced for a modern local machine:

- SQLite cache: user-configurable in Settings, defaulting to 2 GiB with least-recently-used pruning toward 90%.
- No renderer event cache; Chromium keeps only normal HTTP assets and UI/account preferences.
- Process-wide relay operations: 12.
- Maintenance warm workers: 1; queue capacity: 64. A separate one-worker interactive intent lane is reserved for hover, focus, and pointer navigation.
- Go memory limit: 1 GiB.

SQLite preserves pinned dependencies and the newest metadata, follow-list, and relay-list events ahead of cold notes. Desktop enables the signed-in viewer crawler and hydration sweeper while keeping seed, guest, global hot-feed, and trending crawlers off. Direct follows are checked every 30 seconds in the foreground, degree-two and bounded degree-three cohorts use slower durable schedules, and minimized windows retain a reduced five-minute direct-follow pass. Feed rendering queues likely threads for durable server-side materialization; coherent stored graphs render immediately with stale-while-revalidate relay work after the response.

Settings shows SQLite and Chromium usage, lets the user change the persistent SQLite cache limit, and provides scoped clearing for note data, metadata, user data, or all cache without clearing signing accounts and app preferences.

### Advanced overrides

The desktop sidecar honors the normal `PTXT_*` environment variables. Useful local overrides include:

| Variable | Desktop default | Purpose |
| --- | ---: | --- |
| `PTXT_DB_MAX_BYTES` | `2147483648` | Initial SQLite + WAL/SHM byte budget. The desktop Settings preference takes precedence after the user saves a limit. |
| `PTXT_DB_PRUNE_TARGET_BYTES` | `1932735283` | Target after byte-budget pruning. |
| `PTXT_EVENT_RETENTION` | `0` | Optional event-count ceiling; `0` disables the count limit. |
| `PTXT_RELAY_MAX_OUTBOUND_CONNS` | `12` | Process-wide outbound relay operations. |
| `PTXT_WARM_WORKERS` | `1` | On-demand warm worker count. Desktop currently clamps this to one. |
| `PTXT_WARM_QUEUE_CAPACITY` | `64` | Bounded on-demand warm queue capacity. |
| `PTXT_HYDRATION_ENABLED` | `true` | Durable projection hydration. Retained as an emergency kill switch. |
| `PTXT_VIEWER_CRAWLER_ENABLED` | `true` | Signed-in follow-graph synchronization. Retained as an emergency kill switch. |
| `PTXT_VIEWER_CRAWLER_INTERVAL` | `30s` | Foreground direct-follow crawler tick. |
| `PTXT_VIEWER_CRAWLER_DEGREE2_INTERVAL` | `5m` | Degree-two note and graph refresh interval. |
| `PTXT_VIEWER_CRAWLER_DEGREE3_INTERVAL` | `30m` | Bounded degree-three candidate refresh interval. |
| `PTXT_VIEWER_CRAWLER_REDUCED_INTERVAL` | `5m` | Minimized-window direct-follow refresh interval. |
| `PTXT_VIEWER_CRAWLER_DIRECT_METADATA_INTERVAL` | `15m` | Direct-follow kind-3 and relay-list metadata refresh interval. |
| `PTXT_VIEWER_CRAWLER_DEGREE2_METADATA_INTERVAL` | `6h` | Degree-two metadata refresh interval. |
| `PTXT_VIEWER_CRAWLER_DEGREE3_METADATA_INTERVAL` | `24h` | Degree-three metadata refresh interval. |
| `PTXT_VIEWER_CRAWLER_PROFILE_INTERVAL` | `6h` | Missing or stale profile refresh interval. |
| `GOMEMLIMIT` | `1GiB` | Go runtime memory limit override. |
| `PTXT_MEMORY_LIMIT_BYTES` | `1073741824` | Decimal-byte override when `GOMEMLIMIT` is unset. |
| `PTXT_DESKTOP_DATA_DIR` | `…/Plain Text Nostr/local` | Test/development-only local SQLite directory override. |

`PTXT_DESKTOP_MODE` and `PTXT_DESKTOP_SESSION_TOKEN` are shell-owned. The desktop entry point refuses to start without the per-launch session token. Do not enable desktop mode on a publicly reachable server, and never expose that token to page JavaScript.

## CLI server

The same application can run without Electron:

```sh
npm run build:web
go run ./cmd/server
```

Open `http://127.0.0.1:8080` unless `PTXT_ADDR` is changed. CLI defaults keep SQLite at `data/ptxt-nstr.sqlite`.

## Architecture

- `desktop/` — Electron main process, native-window policy, startup diagnostics, and shell tests.
- `cmd/desktop-server` — packaged universal sidecar entrypoint and desktop defaults.
- `cmd/tui` — Bubble Tea reader with an npub-only login and its own SQLite cache.
- `cmd/server` — local CLI entrypoint.
- `internal/apprun` — Go engine startup and shutdown, with an optional HTTP listener.
- `internal/httpx` — shared read services and background workers, plus HTTP adapters for the web and desktop apps.
- `internal/store` — SQLite events, projections, web-of-trust graph, retention, and scoped storage controls.
- `internal/nostrx` — validated Nostr events and bounded websocket relay fan-out.
- `web` — supplies the HTML templates and static files only to the web and desktop entry points.

In desktop mode, Chromium talks only to the authenticated loopback origin. The Go sidecar fetches from selected Nostr relays, validates events, persists SQLite projections, and serves renderer reads from that single durable authority. The reusable web build retains its browser relay adapter, but desktop calls are routed through the bounded sidecar bridge.

## Web and desktop testing

```sh
make test
make test-e2e
node --test desktop/*.test.mjs
```

Before a release, also run the tracked-tree check:

```sh
npm run check:public-tree
```

The release workflow must additionally verify both architectures, codesigning, notarization, stapling, Gatekeeper acceptance, DMG installation, and sidecar cleanup on a signing-capable macOS runner.
