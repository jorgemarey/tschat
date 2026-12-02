# tschat

A terminal chat over [tailcat](https://github.com/tailscale/tailcat): Tailscale's
data plane (WireGuard, NAT traversal, DERP relays) without the control plane. No
Tailscale account, no tailnet, no root, no TUN device.

- **Hub mode**: a server with configured rooms. Each room is ephemeral or persistent
  (bolt or SQLite, with an optional message cap) and open or invite-only (key based).
  A fully stateless mode never touches disk.
- **Peer-to-peer mode**: an ephemeral one-to-one chat. The host admits exactly one key.
- **TUI**: [Bubble Tea](https://github.com/charmbracelet/bubbletea) client with chat bubbles,
  a room sidebar with unread counts, file attachments (`/send`, `/get`), images (`/view`)
  and desktop notifications.

## Install

- **Binaries** for linux, windows and macOS (amd64 and arm64) are attached to each
  [release](https://github.com/jorgemarey/tschat/releases).
- **Container image** (linux amd64 and arm64): `ghcr.io/jorgemarey/tschat`. See
  [Running the hub in a container](#running-the-hub-in-a-container).
- **From source** (Go 1.27.4 or newer):

  ```sh
  go install github.com/jorgemarey/tschat/cmd/tschat@latest
  # or, from a checkout:
  go build -o bin/tschat ./cmd/tschat
  ```

`tschat version` prints the version, the protocol version, the Go version and the git
commit (when known). Changes are listed in [CHANGELOG.md](CHANGELOG.md).

## Quick start

```sh
# Stateless hub, one open room, new address each run:
tschat serve

# Join it (opens the first room you can access, or the one given with -r):
tschat join tc... -u alice -r general
```

Quick-mode flags for `serve` (without `-c`): `-room`, `-access open|invite`,
`-storage none|bolt|sqlite`, `-db`, `-max-messages`, `-max-message-size`, `-key-file`,
`-port`, `-allow name=nodekey:...` (repeatable), `-no-attachments`, `-max-attachment-size`,
`-memory-limit`, `-files-dir`.

## Configured hub

```sh
tschat serve -c tschat.hcl
kill -HUP <pid>    # reload users and rooms without restarting
```

An example for a small team: a stable address, persistent storage in SQLite, an open
lobby, an invite-only room with history, and a room without files.

```hcl
# tschat.hcl
server {
  key_file = "./data/server.key"   # stable address; created on first start

  max_message_size    = 4096       # bytes, default for every room
  history_on_join     = 100        # messages sent when someone joins a room
  messages_per_second = 5          # per-connection rate limit
  burst               = 10

  storage "sqlite" {               # "none" (stateless), "bolt" or "sqlite"
    path = "./data/tschat.sqlite"
  }

  attachments {
    max_size     = "25MB"          # default per-file limit for rooms
    memory_limit = "200MB"         # files of ephemeral rooms, kept in memory
    dir          = "./data/files"  # files of persistent rooms
  }
}

# Reserve usernames for keys (from `tschat id`); invite lists refer to these.
user "alice" { key = "nodekey:0000000000000000000000000000000000000000000000000000000000000000" }
user "bob"   { key = "nodekey:1111111111111111111111111111111111111111111111111111111111111111" }
user "carol" { key = "nodekey:2222222222222222222222222222222222222222222222222222222222222222" }

# Anyone with the address can join; nothing is kept after a restart.
room "lobby" {
  description = "Say hi"
}

# Members only, history kept on disk (the newest 5000 messages).
room "team" {
  description         = "Core team"
  access              = "invite"
  members             = ["alice", "bob", "carol"]
  storage             = "persistent"
  max_messages        = 5000
  max_attachment_size = "100MB"
}

# Persistent but text only.
room "announcements" {
  description  = "Release notes and news"
  storage      = "persistent"
  max_messages = 0                 # 0 = keep everything
  attachments  = false
}
```

A fully stateless hub (nothing is ever written to disk, new address every run) only needs
rooms:

```hcl
room "general" {}

room "private" {
  access  = "invite"
  members = ["alice"]
}

user "alice" { key = "nodekey:0000000000000000000000000000000000000000000000000000000000000000" }
```

Every option, with its default:

| Block | Option | Default | Meaning |
|---|---|---|---|
| `server` | `key_file` | none (new address each run) | Server key; created if missing, unless storage is `none` |
| | `port` | `7777` | tailcat port clients dial |
| | `max_message_size` | `4096` | Bytes per message, default for rooms |
| | `history_on_join` | `50` | Messages sent when joining a room |
| | `messages_per_second`, `burst` | `5`, `10` | Per-connection rate limit |
| | `show_active_room` | `true` | Share which room each user is viewing ("here") |
| `server.storage "<type>"` | `path` | `tschat.db` / `tschat.sqlite` | `none`, `bolt` or `sqlite` (default `none`) |
| `server.attachments` | `enabled` | `true` | Default for rooms |
| | `max_size` | `25MB` | Default per-file limit |
| | `memory_limit` | `100MB` | In-memory files (ephemeral rooms, stateless mode); oldest dropped first |
| | `dir` | `<db dir>/files` | Files of persistent rooms |
| `user "<name>"` | `key` | (required) | `nodekey:...` from `tschat id` |
| `room "<name>"` | `description` | empty | Shown by `/rooms` and at the top of the room |
| | `access` | `open` | `open` or `invite` |
| | `members` | empty | Usernames from `user` blocks (invite rooms only) |
| | `storage` | `ephemeral` | `ephemeral` or `persistent` (needs a storage backend) |
| | `max_messages` | `0` | Messages kept; `0` = unlimited. Pruned messages' files are deleted |
| | `max_message_size` | server value | Per-room override |
| | `attachments` | server value | Allow files in this room |
| | `max_attachment_size` | server value | Per-room file limit |

Another commented example is in [`examples/rooms.hcl`](examples/rooms.hcl).

## Running the hub in a container

The image runs as a non-root user. Its working directory, `/var/lib/tschat`, is where
the hub writes its key, database and attachments, so relative paths in a config end up
there. Mount a volume on it to keep them.

```sh
# Stateless hub with one open room (the default command is `serve`):
docker run --rm ghcr.io/jorgemarey/tschat

# A configured hub with a stable address and persistent data:
docker run -d --name tschat \
  -v ./tschat.hcl:/etc/tschat/tschat.hcl:ro \
  -v tschat-data:/var/lib/tschat \
  ghcr.io/jorgemarey/tschat serve -c /etc/tschat/tschat.hcl

docker logs tschat         # shows the address to join
docker kill -s HUP tschat  # reload users and rooms
```

With a config like the one above, `key_file = "./data/server.key"` and
`path = "./data/tschat.sqlite"` both land in the `tschat-data` volume. The hub only
makes outgoing connections (to tailcat's relays and to peers), so no ports need to be
published.

## Identities and access

- Every client has a key at `~/.config/tschat/identity.json`, created on first use.
  `tschat id` prints the public key (`nodekey:...`) to send to a hub admin.
- Key files use the same format as `tailcat genkey`.
- **The server address is a secret.** It embeds a WireGuard pre-shared key, and anyone
  who has it can connect to open rooms.
- Usernames are bound to keys:
  - Names in `user` blocks are reserved for their key.
  - Other names go to the first key that uses them. With bolt or SQLite the binding is
    persistent; in stateless mode it lasts until restart.
- Invite rooms list `members` by username. Membership is checked against the key.
- If every room is invite-only, unknown keys are refused at the tailcat layer and never
  reach the chat code.
- Stable address: `tschat genkey data/server.key` and then `key_file = "data/server.key"`.
  If storage isn't `none`, the server creates the file itself when it's missing.

## Using the TUI

- Messages show as chat bubbles: yours on the right, everyone else's on the left.
  Consecutive messages from the same person within 5 minutes are grouped into one bubble
  that shows the time of the last message, and
  day separators mark each new day. Below 50 columns it switches to plain lines.
- **Enter** sends. **Alt+Enter** or **Ctrl+J** adds a new line; the input grows to 5 lines.
- Scroll with **PgUp/PgDn**. When the input is empty, **↑/↓** and **Home/End** scroll too.
  If you've scrolled up, new messages show a "↓ N new messages" marker.
- The mouse is not captured by default, so normal text selection works.
  `--mouse` (or `/mouse` while chatting) turns on wheel scrolling; hold Shift to select text
  or click links.
- **Autocomplete:** typing `/` shows matching commands, and after a command its arguments:
  rooms for `/join`, file numbers for `/get` and `/view`, `on`/`off` for `/notify`, and file
  paths for `/send`. Path completion works like a shell: directories end in `/`, hidden
  files only show after a `.`, spaces become `\ `, and `~` works. Use `↑`/`↓` to choose,
  **Tab** to complete and **Esc** to close the list. **Enter** always sends what you typed.
- **Emoji:** type `:` and at least two letters (e.g. `:thu`) to get emoji suggestions, ranked
  by code and description. **Tab** inserts the emoji. Codes typed out in full (`:tada:`) are
  converted when you send. Unknown codes and things like `12:30:45` are left alone. The
  codes are the GitHub/Slack set from [gemoji](https://github.com/github/gemoji) (MIT),
  built into the binary; regenerate them with `go generate ./internal/emoji`. You can
  also insert emoji with your desktop's emoji picker or by pasting.
- Commands: `/join <room>`, `/rooms`, `/who [room]`, `/sidebar`, `/mute [room]`, `/send <path>`,
  `/get <n>`, `/view <n>`, `/notify [on|off]`, `/mouse`, `/reconnect`, `/help`, `/quit`. `/help` opens a
  panel with every command and key. Start a message with `//` to send a literal `/`.

## Rooms and the sidebar

```
 tschat │ #team │ alice │ here: alice, bob · online: carol
 Rooms                   │ ╭──────────────────────╮
▌1 #team                 │ │ bob                  │
   you: all green        │ │ did the deploy go?   │
 2 #lobby              2 │ ╰─────────────── 10:41 ─╯
   👤1 carol: anyone up? │
 3 #random          🔕12 │
```

- In hub mode you're in **every room you have access to** at once. You get their messages
  in the background and see an unread count and the last message for each. Rooms you
  can't access are never listed.
- `join` opens the first room in the hub's config, or the one given with `-r`.
- **Switching:**
  - `alt+↑`/`alt+↓` move to the previous/next room, and `alt+1` … `alt+9` jump to a
    numbered room.
  - `/join <room>` works too, and with `--mouse` you can click a room.
  - Switching is instant: the room's messages are cached and refreshed from the hub.
- **Showing and hiding:** `/sidebar` or `ctrl+b`. The sidebar is shown by default on
  terminals at least 80 columns wide; on narrower ones it starts hidden, but `ctrl+b` still
  opens it. While it's hidden, the header shows how many messages are unread in other rooms.
- **Notifications** come from every room except muted ones. `/mute [room]` toggles a
  room (the current one by default). Muted rooms still count unread messages, shown
  dimmed with 🔕, and are left out of the header's unread count. Mutes last for the session.
- **Who's here:** "online" means connected and allowed in the room; "here" means currently
  viewing it. The header shows both, `/who` lists them, and the sidebar shows 👤N for rooms
  others are viewing.
  - Sharing which room you're viewing can be turned off for a hub with
    `show_active_room = false` in the `server` block. Then only "online" is shown.
- Rooms appear in the order they're written in the config file.
- p2p chats have no rooms and no sidebar.

## Links

- `http://` and `https://` URLs in messages are underlined and clickable. They're sent to the
  terminal as [OSC 8 hyperlinks](https://gist.github.com/egmontkob/eb114294efbcd5adb1944c9f3cb5feda),
  so a long URL wrapped over several lines of a bubble still opens as one link.
- Supported by kitty, Ghostty, WezTerm, iTerm2, Windows Terminal, GNOME Terminal and other
  VTE terminals, among others. Some need ctrl+click or cmd+click.
- With `--mouse`, tschat receives the clicks; hold Shift (or your terminal's link modifier)
  to click a link.
- The link text is always the URL itself, so a message can't disguise where a link goes.
  URLs are plain ASCII; anything after a non-ASCII character isn't part of the link.
- Inside tmux (3.4 or newer), enable hyperlinks with
  `set -as terminal-features "*:hyperlinks"`.
- `--links off` (or `$TSCHAT_LINKS=off`) stops sending hyperlinks, for terminals that show
  them as garbage.

## Connection drops

- The client pings the hub every 15 seconds. If nothing arrives for 45 seconds, the
  connection counts as lost. The hub does the same for clients, so dead sessions stop
  showing as online.
- When the connection drops, the client reconnects on its own. The header turns red and
  shows the countdown to the next attempt. The waits grow 1s, 2s, 4s, … up to
  `--reconnect-max` (default 5m, or `$TSCHAT_RECONNECT_MAX`), and then it retries at that
  interval until you quit. `/reconnect` tries right away. `--reconnect-max off` ends the
  chat instead.
- While disconnected you can read, scroll and switch rooms, but messages aren't sent:
  Enter leaves your text in the input. Running uploads and downloads fail; start them again
  once you're back.
- Once back, the room you're in is joined again and its recent history merged in, so
  messages sent while you were away show up (up to the hub's `history_on_join`, 50 by
  default). If there may be more, the chat says so. Other rooms catch up when you open them.
- If the hub refuses you on reconnect (for example, your key was removed), the chat ends.
- p2p chats don't reconnect.

## Attachments

- `/send <path>` sends a file. Quoted paths, `\ ` escapes, `file://` URLs and `~` all work,
  so you can drag a file into the terminal after `/send `.
- Files show as `📎 name · size · /get N`. `/get N` saves to `~/Downloads/tschat/<room>/`
  (override with `--download-dir` or `$TSCHAT_DOWNLOAD_DIR`). Existing files are never
  overwritten; `name (1).ext` is used instead. Nothing is ever opened or run.
- Every transfer uses its own tailcat connection, so chat keeps flowing while it runs.
  Size and SHA-256 are checked on both ends. File names are sanitized.
- **Hub:**
  - Files of persistent rooms go to `files_dir` on disk, next to the database by default.
  - Ephemeral rooms and stateless mode keep files in memory up to `memory_limit`
    (default 100 MB); the oldest files are dropped first.
  - When `max_messages` prunes a message, its file is deleted too.
  - Per-file limit: 25 MB by default, configurable per room. Attachments can be turned
    off per room.
- **p2p:** the sender offers the file and the other side fetches it with `/get`.
  Nothing is stored anywhere. `--max-attachment-size` (default 25 MB) limits what you
  send and receive.
- Over tailcat's public relays (when no direct path is found), large files are slow.

## Images

- In terminals with the kitty graphics protocol (kitty, Ghostty, Rex, …), image attachments
  show `/view N`. That opens the image full screen, scaled to fit with its aspect ratio
  kept. In the viewer, `←`/`→` move to the previous/next image in the conversation, `g`
  saves it to Downloads, and `Esc` goes back to the chat.
- `/view` fetches the image into memory only; nothing is written to disk unless you press
  `g` or use `/get`. The last 3 viewed images stay cached.
- In other terminals the attachment just says it's an image, with `/get N` to download it.
- `--images auto|kitty|off` (or `$TSCHAT_IMAGES`). `auto` asks the terminal at startup
  whether it supports kitty graphics. Use `kitty` to force it if detection fails.
- Supported formats: PNG, JPEG, GIF (first frame) and WebP, detected from the file's
  contents. Images over 50 megapixels are refused before decoding. The image is
  re-encoded before it's sent to the terminal, so the received bytes never reach the
  terminal directly.
- Inside tmux, `auto` detects no support (tmux doesn't pass the graphics protocol
  through), so images fall back to `/get`.

## Notifications

- When the terminal doesn't have focus, every new message in an unmuted room (hub) or
  from your peer (p2p) shows a desktop notification. Losing and regaining the hub
  connection notifies too.
- `/notify` turns notifications off and on during a chat (`/notify on|off` sets the state
  directly). Starting with `--notify off` begins with them off; `/notify on` still works.
- `--notify auto|osc9|osc777|osc99|bell|off` (or `$TSCHAT_NOTIFY`).
  - `auto` uses OSC 99 in kitty, OSC 777 in VTE/foot, and OSC 9 everywhere else.
  - OSC 9 works in iTerm2, WezTerm, Ghostty, Windows Terminal and Rex.
- By default the notification shows only who wrote ("tschat · bob in #team").
  `--notify-preview` adds the message text.
- `--notify-when always` also notifies while the terminal has focus. Use it if your
  terminal doesn't report focus changes.
- Inside tmux the sequences are wrapped for passthrough. That needs
  `set -g allow-passthrough on` in tmux.

## Peer-to-peer

```sh
tschat p2p -u alice                  # prints an address; share it
tschat p2p tc... -u bob              # the first key to connect gets the chat
tschat p2p -u alice --peer nodekey:… # or admit only a known key
```

## Notes

- The hub operator can read messages. Transport is encrypted (WireGuard), but there is
  no end-to-end encryption.
- tailcat's public DERP relays are rate-limited and have no SLA. tailcat's API and wire
  format aren't stable yet, so this module pins v0.8.0.
- Tests: `go test ./...`. Tests over real tailcat (need network):
  `go test -tags e2e ./internal/server/`.

## TODO

### Multi-room sidebar

- [x] Hub: one session is in every room it may access.
- [x] TUI: sidebar with each room's last message and unread count; instant switching.
- [x] Layout: shown on wide terminals, hidden (toggle with `ctrl+b`) on narrow ones.
- [x] p2p stays a single conversation (no sidebar).
- [ ] Unread counts that survive a reconnect (needs per-user read markers on the hub,
      see read receipts below).
- [ ] Remember muted rooms between sessions.

### Chat features

- [ ] Reply / quote a message (`send{reply_to: id}`), shown as a quote above the bubble.
- [ ] Typing indicator ("bob is typing…"): throttled `typing{room}` frames, never stored.
- [ ] @mentions: highlight your name and always notify, even with room notifications
      reduced.
- [ ] Load older history when scrolling to the top (`history{room, before_id, n}`).
- [ ] Read receipts ✓✓ (`read{room, up_to_id}`), with per-user read markers on the hub;
      in-memory only in stateless mode. Decide whether they are opt-in.
- [ ] Edit / delete your own messages (`edit{id}`, `delete{id}`), stored as updates.
- [ ] Reactions 👍 (`react{id, emoji}`), counted per message; reuse the emoji picker.

### Later

- [ ] Image previews inside bubbles (kitty Unicode placeholders), with an auto-download
      size limit.
- [ ] Bigger emoji in emoji-only messages, with kitty's text sizing protocol (OSC 66,
      kitty 0.40+): detect support like `--images auto`, fall back to normal size, and
      check that Bubble Tea's line redraws don't erase the 2× cells.
- [ ] Admin tools: kick a user, one-time invite codes.
- [ ] Self-hosted DERP relay support documented end to end.
- [ ] Browser client (WASM; relay-only connections).
