# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.2.1] - 2026-12-02

### Added

- **Clickable links.** URLs in messages are underlined and sent as OSC 8 hyperlinks, so they open on click even when wrapped over several lines. `--links off` (or `$TSCHAT_LINKS`) turns the hyperlinks off.
- **Automatic reconnection** to the hub. Waits grow from 1s up to `--reconnect-max` (default 5m, `off` disables it), then repeat at that interval until you quit. The header shows the countdown, and `/reconnect` retries at once.
  - While disconnected, messages are refused and stay in the input.
  - On reconnect, the room's history is merged in without duplicates, with a note if messages may be missing.
  - Desktop notifications when the connection is lost and when it's back.
- **Heartbeat.** Clients ping the hub every 15 seconds, and either side drops a connection that has been silent for 45 seconds. A dead connection is now noticed without sending a message, and the hub no longer shows dead sessions as online. This works with 0.2.0: an older hub is never pinged, and the hub only times out clients that ping.

## [0.2.0] - 2026-11-26

### Breaking changes

- **Protocol version 2.** Clients, hubs and p2p peers must all be on 0.2.0; a 0.1.0 client or peer is refused with "unsupported protocol version".
- **The room picker is gone.** `join` opens the first room you can access (in config order), or the one given with `-r`.
- **No more "joined" / "left" lines** in the conversation. Who is online is shown in the header and by `/who`.

### Added

- **Room sidebar** in hub mode, with each room's unread count and last message. You are in every room you have access to at once; rooms without access are never listed.
  - Switch rooms with `alt+↑`/`alt+↓`, `alt+1` … `alt+9`, `/join` or a click (with `--mouse`). Switching is instant, using cached messages.
  - `/sidebar` or `ctrl+b` shows and hides it. Shown by default on terminals at least 80 columns wide. While hidden, the header shows the unread count in other rooms.
- **Notifications from every room**, and `/mute [room]` to silence one for the session. Muted rooms still count unread messages.
- **"Here" presence:** the header, `/who` and the sidebar show who is viewing a room, not only who is online. Hubs can turn this off with `show_active_room = false`.

### Changed

- **Rooms are listed in config file order** instead of alphabetically.
- **The hub's per-client send queue holds 1024 frames** (was 256), since every client now gets traffic from all its rooms.

### Fixed

- **bolt and SQLite create their database's directory** if it doesn't exist, e.g. `path = "./data/tschat.sqlite"` without a `key_file` in the same directory.

## [0.1.0] - 2026-11-26

The first release: a terminal chat over [tailcat](https://github.com/tailscale/tailcat), with no Tailscale account, tailnet or root needed.

### Added

- **Hub mode (`tschat serve`).** A server with rooms that clients join over tailcat.
  - **Config file in HCL** (`-c`), with server settings, `user` blocks and `room` blocks. `SIGHUP` reloads users and rooms; sessions that lose access are removed from the room or disconnected.
  - **Quick mode** without a config file: one room configured from flags (`-room`, `-access`, `-storage`, `-max-messages`, `-allow`, …).
  - **Rooms** are `ephemeral` (kept in memory) or `persistent`, with `max_messages` (`0` = unlimited; the oldest are pruned).
  - **Storage backends:** `none` (fully stateless, nothing is written to disk), `bolt` (bbolt) or `sqlite` (pure Go). Both databases are single embedded files.
  - **Access:** `open` rooms, or `invite` rooms whose `members` are users bound to keys. If every room is invite-only, unknown keys are refused at the tailcat layer.
  - **Usernames are bound to keys.** Configured names are reserved for their key; other names go to the first key that uses them.
  - **Limits:** message size (per server and per room) and a per-connection rate limit.
  - **Stable address** with `key_file`, or `tschat genkey`. Key files use the `tailcat genkey` format.
- **Peer-to-peer mode (`tschat p2p`).** An ephemeral one-to-one chat. The host admits exactly one key: the first to connect, or the one given with `--peer`.
- **Terminal client** built with Bubble Tea.
  - Chat bubbles: yours on the right, others on the left. Consecutive messages within 5 minutes are grouped into one bubble showing the last time. Day separators.
  - Room picker that shows each room's settings, access and members.
  - Multi-line input (`alt+enter` / `ctrl+j`), scrolling, and a "new messages" marker.
  - `/help` panel with every command and key.
  - Autocomplete for commands and their arguments: rooms, file numbers, `on`/`off`, and file paths for `/send`, shell style.
  - `:shortcode:` emoji with autocomplete (the GitHub/Slack set from gemoji). Full codes are converted on send.
  - Mouse capture off by default (normal text selection works); `--mouse` or `/mouse` enables wheel scrolling.
  - Colors adapt to light and dark terminals.
- **Attachments.** `/send <path>` and `/get <n>`, in hub and p2p.
  - Each transfer uses its own tailcat connection, so chat keeps flowing. Size and SHA-256 are verified on both ends, and file names are sanitized.
  - Downloads go to `~/Downloads/tschat/<room>/` and never overwrite existing files.
  - Hub: files of persistent rooms on disk, others in memory up to `memory_limit`. Pruned messages' files are deleted. Size limits per server and per room.
  - p2p: the sender offers a file and the receiver fetches it; nothing is stored.
- **Images.** `/view <n>` shows an image full screen in terminals with the kitty graphics protocol (kitty, Ghostty, Rex, …), with previous/next and save keys.
  - `--images auto` asks the terminal whether it supports kitty graphics. Other terminals show image attachments with a `/get` hint.
  - PNG, JPEG, GIF and WebP, detected from the content. Images over 50 megapixels are refused before decoding, and images are re-encoded before being sent to the terminal.
- **Desktop notifications** through OSC 9, OSC 777, OSC 99 or the bell, while the terminal doesn't have focus. They show only the sender unless `--notify-preview` is set. `--notify` picks the kind (or `off`), and `/notify` toggles them during a chat. Supports tmux passthrough.
- **Commands:** `tschat id` prints your public key, `tschat genkey` creates a server key, and `tschat version` prints the version.
- **Release binaries** for linux, windows and darwin (amd64 and arm64), and a container image at `ghcr.io/jorgemarey/tschat` (amd64 and arm64).

[Unreleased]: https://github.com/jorgemarey/tschat/compare/v0.2.1...HEAD
[0.2.1]: https://github.com/jorgemarey/tschat/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/jorgemarey/tschat/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/jorgemarey/tschat/releases/tag/v0.1.0
