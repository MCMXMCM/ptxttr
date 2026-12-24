# Plain Text Nostr

**Read and write on Nostr from your terminal.** `ptxttr` is a keyboard-driven TUI for macOS and Linux. Open a conversation, see who follows the author, and reply with a photo. One standalone Go executable connects directly to relays and keeps a local SQLite cache.

**[Download TUI v0.2.5](#download-and-run)** · [Quick tour](#quick-tour) · [Key guide and settings](docs/tui.md) · [Build from source](#build-from-source)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/tui-thread-dark.png">
  <img src="docs/screenshots/tui-thread-light.png" alt="Plain Text Nostr in a wide terminal. Selecting a reply shows its author, shared connections and a Follow button in the right sidebar.">
</picture>

## Download and run

Choose a [TUI v0.2.5](https://github.com/MCMXMCM/ptxttr/releases/tag/tui-v0.2.5) archive. Run `uname -m` if you're unsure which processor you have. Both macOS builds are signed with Developer ID and notarized by Apple.

| System | Processor | Download |
| --- | --- | --- |
| macOS 13+ | Apple silicon (`arm64`) | [ptxttr-darwin-arm64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.2.5/ptxttr-darwin-arm64.tar.gz) |
| macOS 13+ | Intel (`x86_64`) | [ptxttr-darwin-amd64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.2.5/ptxttr-darwin-amd64.tar.gz) |
| Linux | Intel or AMD (`x86_64`) | [ptxttr-linux-amd64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.2.5/ptxttr-linux-amd64.tar.gz) |
| Linux | ARM64 (`aarch64`) | [ptxttr-linux-arm64.tar.gz](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.2.5/ptxttr-linux-arm64.tar.gz) |

To verify your download, compare the output of `shasum -a 256` on macOS or `sha256sum` on Linux with [SHA256SUMS](https://github.com/MCMXMCM/ptxttr/releases/download/tui-v0.2.5/SHA256SUMS). Pass the archive filename to the command.

Open a terminal in your downloads folder. This example uses Apple silicon. Substitute the filename you downloaded.

```sh
tar -xzf ptxttr-darwin-arm64.tar.gz
cd ptxttr-tui
./ptxttr
```

Start with a **public `npub`** to read your feed. Use `j` and `k` to move, `Enter` to open a thread, and `h` to go back. Press `?` for help or `q` to quit.

To post or follow people, press `s` and enter the matching `nsec` in the masked sign-in prompt. Signing happens locally. Saving your key in the OS keyring is optional. **Keep your private key out of shell commands and configuration files.** [Sign-in and key storage guide](docs/tui.md#sign-in-and-write)

<details>
<summary>Install on your PATH or update an existing copy</summary>

Run `./ptxttr --version` in the extracted folder. If `~/.local/bin` is on your `PATH`, you can install the executable there.

```sh
mkdir -p ~/.local/bin
install -m 755 ptxttr ~/.local/bin/ptxttr
ptxttr --version
```

The TUI stores your [settings and cache](docs/tui.md#terminal-settings) separately from the executable.

</details>

## Quick tour

### Find a conversation

Keep scrolling in Feed or Trending to load more notes without losing your place. Press `g` to jump back to the top.

Pause on a note to preload its replies. Press `Enter` to read the note immediately while the TUI fills in missing replies from relays. Switch between **Thread** and **Tree** with `Tab`, or press `e` to open a quoted post. On wide screens, `1` through `5` jump to the most active discussions in Feed and Trending.

![Feed with a selected note, keyboard navigation and the most active thread on this page](docs/screenshots/tui-feed-dark.png)

### See who you know

In a thread, move between replies to see each author's profile and which people you follow also follow them. Press `a` to open the full profile, `4` for Following, or `5` for known Followers. Press `Shift+F` to review a follow or unfollow, then `Enter` to confirm or `Esc` to cancel.

![Light mode profile showing a mutual follow, an Unfollow action and the author's posts](docs/screenshots/tui-profile-light.png)

### Like or reply

With signing unlocked, press `x` to send a public Like immediately. On a repost, the Like goes to the original author.

Press `y` on a note or reply. Expand the original with `Ctrl+o` to reread a passage without leaving your draft. Press `c` from the feed to start a new note. Attach images with `Ctrl+u` and publish with `Ctrl+s`. **Posts and uploaded files are public.**

![Reply editor with the original note expanded above a draft and shortcuts for publishing and attaching images](docs/screenshots/tui-reply-dark.png)

### Browse photos

Press `i` for inline photos and avatars, `v` to open the viewer, and `g` for a grid. Images start off. Viewing them contacts the image hosts directly. See [image settings](docs/tui.md#images) for Rex, Ghostty, Kitty graphics, tmux and other renderers.

The [terminal guide](docs/tui.md) covers shortcuts, search, polls, relay settings, contact lists and key storage. Screenshots use sample accounts and posts.

## Build from source

The TUI uses Go and Bubble Tea. With Git and Go 1.27.5 or newer installed, run the following commands.

```sh
git clone https://github.com/MCMXMCM/ptxttr.git
cd ptxttr
go run ./cmd/tui
```

| Command | Result |
| --- | --- |
| `make tui-build` | Build `./dist/ptxttr` for this machine |
| `make test-tui` | Run Go tests for the terminal client and engine lifecycle |
| `make tui-release` | Package macOS and Linux archives with SHA-256 checksums in `dist/tui/` |
| `make tui-release-signed` | Sign both macOS executables and submit them for Apple notarization using the desktop signing configuration |

The TUI runs the Go engine in process. Building and running it requires no JavaScript, browser, Electron or local HTTP server.

On macOS the `make` targets link the C libsecp256k1 library for faster signature checks, which needs the Xcode Command Line Tools. Add `TUI_PURE_GO=1` to build without a C compiler, as `go run ./cmd/tui` and the Linux builds do.

## Legacy desktop app

We recommend the TUI for new users. The [Electron app for macOS](https://github.com/MCMXMCM/ptxttr/releases/tag/v0.7.1) remains available if you prefer a graphical interface. It keeps a separate cache. See the [desktop and web development guide](docs/desktop.md) for setup and testing.
