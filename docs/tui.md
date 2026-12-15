# Plain Text Nostr terminal guide

[Download and run](../README.md#download-and-run) · [Sign in and write](#sign-in-and-write) · [Threads and profiles](#threads-and-profiles) · [Images](#images) · [Settings](#terminal-settings)

## Reading your feed

The first feed may take a few seconds while relays return your follows and their posts. Keep moving down with `j`, the arrow keys, Page Down, or the mouse wheel to load more notes in place. Feed checks relays when you reach the end of the local cache. Trending follows the ranked list for the last 24 hours. Press `G` to reach the last loaded note or `g` to return to the top.

The TUI checks for changes while you browse the first page of a feed or discussion. Once you load older notes, automatic refreshes wait until you return to the top. Press `Ctrl+r` to reload the current view. Only public bookmarks are shown.

Pause on a feed item to preload its discussion. Enter immediately expands the selected note, then shows cached replies and fills in missing context as relays respond. Opening a note ID that is absent from the cache still requires a relay lookup.

After two minutes without input, the TUI checks for updates less often. After ten minutes it pauses automatic feed refreshes and background maintenance. Typing, scrolling, clicking or resizing the terminal resumes normal activity. Press `Ctrl+r` to refresh on demand.

At 108 columns and 19 rows, the left navigation stays in place across all screens after sign-in. Press the backslash key while browsing to hide or restore it. At 144 columns, the TUI reserves a right sidebar so the center column stays aligned as you navigate. Feed and Trending use that space for the threads with the most replies on the current page. Press `1` through `5` to jump to one.

| Keys | Action |
| --- | --- |
| `j` / `k`, arrows | Move between items or scroll a long item |
| `g` / `G`, Page Up / Page Down | Jump to the top or bottom, or scroll a page |
| Enter / `l`, `h` / Esc | Open a note, article or profile, or go back |
| `]` / `[` | Load older items when available, or go back |
| `f`, `t`, `n`, `r`, `b` | Feed, trending, notifications, reads, public bookmarks |
| `p`, `a`, `4`, `5` | Your profile, selected author, Following or Followers |
| `m`, `Shift+F` | See shared connections in a thread, or review a follow change in a thread or on a profile |
| `e` | Open quoted, reposted or mentioned notes |
| Tab, `z` | Switch thread layouts or profile sections, fold a tree branch |
| `/` | Search cached notes, `#tag` or `@name`. An npub, nprofile, note or nevent opens directly. |
| `R`, `o` | Inspect relays, or choose a web link or media URL |
| `s`, `c`, `y` | Manage signing, compose a public note or reply |
| `x` | Send a public Like on the selected note or reply |
| `i`, `v` | Toggle inline images or expand the selected item's images |
| `?`, `q` | Show keys, quit |

## Sign in and write

Enter an `npub` to read or an `nsec` to sign public notes and replies. The sign-in prompt masks both. If you already started with an `npub`, press `s` and enter the matching `nsec` to enable writing. Use only the masked sign-in prompt for a private key. Keep it out of shell commands, environment variables and configuration files.

With signing unlocked, press **`x`** to send a public [NIP-25 Like](https://github.com/nostr-protocol/nips/blob/master/25.md) immediately. On a repost, the Like goes to the original note. **Liked** means at least one relay accepted the reaction or your vote was already cached. Pressing `x` again leaves the Like in place.

The upper-right corner shows your display name above a shortened npub, even when you're visiting another profile. If the name isn't cached, the TUI requests your public kind-0 metadata in the background and retries while you browse. Press `p`, then Enter on the profile header to see both your full npub and hex public key.

**Enter signs in for this session.** To save the key for next time, press `Ctrl+k` from the feed, then Enter to confirm. You can also press `Ctrl+k` with your nsec in the masked sign-in box. Wait for “Saved and verified” before quitting. The TUI stores one key in macOS Keychain or Linux Secret Service and checks it by reading it back.

At the next sign-in, press `Ctrl+k` with the input empty to restore the saved key. If you start with an npub, `Ctrl+k` unlocks the matching account. Press `s` then `l` to lock and keep reading. To remove the saved copy, unlock the key, press `s`, then `Ctrl+x` and confirm. Keep an independent backup. If your OS keyring is unavailable, session-only signing still works.

1. Press `c` for a public note or `y` on a text note or reply. Enter inserts a new line. Nested replies preserve the thread root and the selected parent. Replies start with a one-line preview. Press `Ctrl+o` to expand or collapse the original note above your draft. If the expanded text overflows, use Page Up and Page Down or scroll over the preview with the mouse. Your typing cursor stays in the draft.
2. Press `Ctrl+u`, enter a local image path and press Enter. Attach up to four JPEG, PNG, GIF or WebP files, each up to 10 MiB and 24 megapixels. `Ctrl+x` removes the last attachment. You can also send an image without text.
3. Press `Ctrl+s` to upload attachments and publish. **Uploads are public.** The original files, including embedded metadata, go to the displayed Blossom host. An upload can remain there even if no relay accepts the note. The default host is `https://blossom.primal.net`.
4. Check the relay acceptance count. If publishing fails, the draft stays open. Retrying an unchanged draft reuses completed uploads and the signed note. Press Esc and confirm with Enter to discard a draft.

Signing happens locally. When a write requires NIP-42 authentication, the client signs the relay challenge on that connection and retries once. Relays can still reject a write. Background reads remain anonymous.

## Threads and profiles

Press Enter on a note, then **Tab** to switch layouts. Both views use the same cached conversation. In wide terminals, the right sidebar shows the author of the selected note or reply. While browsing, press `a` or click the panel to open their full profile. Press `i` to toggle avatars and inline images. When you start a reply, the panel stays on the person you're answering.

- **Thread** lines up the parent, the focused note and its direct replies on one avatar rail. Press Enter on a reply to focus it. Use `u` for earlier messages or `O` for other replies to the original post.
- **Tree** shows the whole available conversation from the original post. Press `z` to fold or expand the selected branch. Enter opens the selected note in Thread view. Use `h` or Esc to return to your previous position.
- **Followed by** shows people you follow who also follow the selected author. Click a name to open that person's profile, or click the heading or press `m` for the full known list. Click Following (`4`) or Followers (`5`) for the author's regular lists. The sidebar reads the local cache after a short pause and reuses results for two minutes. Missing public follow lists can make these numbers incomplete. While composing, the panel is read-only.
- The **Author** sidebar and profile header show **Followed by you**, **Follows you**, or **Mutual follow** when a connection is known. Open Following (`4`) to refresh an author's public list. While signed in with your nsec, click Follow or Unfollow or press `Shift+F`. In a discussion this targets the selected author. On a profile it targets the profile owner. Review the action and target, then press Enter to publish or Esc to cancel.

Nostr publishes the entire public contact list with each change. The TUI checks your write and configured relays, uses the newest signed list it can find there or in the cache, and keeps unrelated tags and content intact. If no list is found after complete reads, the confirmation explicitly offers to create one. Cancel if you expected existing contacts. A relay that is unavailable may have newer changes.

**Profiles** open with `a` for the selected author or `p` for yourself. The profile groups the avatar, public identifiers, website and Lightning address above the bio. Use Tab or the number keys to choose Posts (1), Replies (2), Media (3), Following (4) or Followers (5). Press `6` to inspect that profile's relays. In a contact list, use `/` to filter, Enter to open a profile and `[` or `]` to page. Submit an empty filter to clear it.

Lists show cached accounts while the client checks relays. Following comes from the author's latest public contact list. Followers are the accounts known to follow that person based on public contact lists discovered so far. This count can be incomplete. Press `Ctrl+r` to check again.

## Quotes, reposts and polls

- Press Enter on a quote to open the discussion about the outer post. Press `e` to open the quoted note or choose among multiple references. The TUI previews up to six referenced posts per note. A missing original remains available for a direct lookup.
- A repost names the person who shared it and shows the original underneath. Enter opens the original. Pressing `y` on a repost of a text note replies to its author. Press `v` to browse images from both the post and its references.
- Polls show the choices, deadline and known results. An asterisk marks your recorded choices. Results count the latest response per voter from the cache and configured read relays. Counts can be incomplete. Polls are read-only in this version. Zap amounts reflect reported receipts and do not verify settlement.

## Images

Press `i` to toggle inline photos and avatars. Notes show up to six photos together, with smaller grids in narrow columns. Press `v` to view a photo full screen even with inline images off. Use the arrow keys or `j` and `k` to browse. Press `g` to see the gallery grid, `[` or `]` to switch pages, Enter to expand a tile and Esc to return. With the mouse enabled you can click a photo directly.

Image mode starts off. Viewing images contacts their HTTPS hosts directly. The viewer accepts JPEGs up to 25 MiB and 64 megapixels. It scales down large photos before caching them in memory and shows the first frame of animated GIFs. Initials hold each author's place until their avatar loads, or when graphics are unavailable.

**Rex and Ghostty** support Kitty graphics. Leave `imageProtocol` on `auto` for normal use. Press `v` on a note with an image and look for **Kitty** in the gallery header. “Text fallback” means each character cell shows just two blocks of color. If you see it in a direct Rex or Ghostty session, set `imageProtocol` to `kitty` and restart. Inside tmux, Kitty graphics need `set -g allow-passthrough on`. The other choices are `iterm2`, `sixel` and `blocks`.

## Terminal settings

The TUI keeps `events.sqlite` in `~/Library/Application Support/Plain Text Nostr/tui` on macOS and `$XDG_CONFIG_HOME/Plain Text Nostr/tui` (normally under `~/.config`) on Linux. Set `-data-dir` or `PTXT_TUI_DATA_DIR` to choose another directory. The terminal ignores the server's `PTXT_DB` setting. Keep the cache separate from the desktop app so each process can manage its own background work and pruning.

The default SQLite cache budget is 512 MiB. When the cache reaches its budget, the TUI can prune older cached events. To keep a larger cache, set `PTXT_DB_MAX_BYTES` before launching. For example, `PTXT_DB_MAX_BYTES=2147483648 ./ptxttr` gives the cache a 2 GiB budget. Pruning affects only local copies.

The Go runtime has a soft memory target of 128 MiB. Total process memory can exceed that target, particularly when decoding images. Set `GOMEMLIMIT` or `PTXT_MEMORY_LIMIT_BYTES` to override it.

To skip the prompt in read-only mode, pass `-npub`, set `PTXT_TUI_NPUB`, or put an optional `config.json` in the terminal data directory. Flags take precedence over environment variables and the file. Replace the example value with a public key or omit the `npub` field to keep the prompt.

```json
{
  "npub": "npub1…",
  "theme": "auto",
  "mouse": false,
  "images": false,
  "imageProtocol": "auto",
  "threadView": "thread",
  "blossom": "https://blossom.primal.net"
}
```

The default `auto` theme checks the terminal background at startup and falls back to dark if the terminal doesn't respond. Set `theme` to `dark`, `light` or `mono` to override it. A subtle background tint marks the selected note. Its dashed border turns navy in light mode and mint in dark mode.

Set `threadView` to `thread` or `tree` for the initial layout. With mouse support enabled, scroll the wheel to move, click to select and click the selected item to open it. The TUI uses the local engine's relay and storage settings, including `PTXT_RELAYS` and `PTXT_DB_MAX_BYTES`.
