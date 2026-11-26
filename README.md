# tschat

A terminal chat over [tailcat](https://github.com/tailscale/tailcat): Tailscale's
data plane (WireGuard, NAT traversal, DERP relays) without the control plane. No
Tailscale account, no tailnet, no root, no TUN device.

- **Hub mode**: a server with configured rooms. Each room is ephemeral or persistent
  (bolt or SQLite, with an optional message cap) and open or invite-only (key based).
  A fully stateless mode never touches disk.
- **Peer-to-peer mode**: an ephemeral one-to-one chat. The host admits exactly one key.
- **TUI**: [Bubble Tea](https://github.com/charmbracelet/bubbletea) client with a room
  picker that shows each room's configuration.

## Build

```sh
go build -o bin/tschat ./cmd/tschat
```

## Quick start

```sh
# Stateless hub, one open room, new address each run:
tschat serve

# Join it (the room picker opens if -r is omitted):
tschat join tc... -u alice -r general
```

Quick-mode flags for `serve` (without `-c`): `-room`, `-access open|invite`,
`-storage none|bolt|sqlite`, `-db`, `-max-messages`, `-max-message-size`, `-key-file`,
`-port`, `-allow name=nodekey:...` (repeatable).

## Configured hub

See [`examples/rooms.hcl`](examples/rooms.hcl).

```sh
tschat serve -c examples/rooms.hcl
kill -HUP <pid>    # reload users/rooms
```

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
  Consecutive messages from the same person within 5 minutes are grouped, and
  day separators mark each new day. Below 50 columns it switches to plain lines.
- **Enter** sends. **Alt+Enter** or **Ctrl+J** adds a new line; the input grows to 5 lines.
- Scroll with **PgUp/PgDn**. When the input is empty, **↑/↓** and **Home/End** scroll too.
  If you've scrolled up, new messages show a "↓ N new messages" marker.
- The mouse is not captured by default, so normal text selection works.
  `--mouse` (or `/mouse` while chatting) turns on wheel scrolling; hold Shift to select text.
- Commands: `/join <room>`, `/rooms`, `/who [room]`, `/mouse`, `/help`, `/quit`.
  Start a message with `//` to send a literal `/`.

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
