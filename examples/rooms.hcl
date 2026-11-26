# tschat hub configuration.
#
#   tschat serve -c examples/rooms.hcl
#
# Send SIGHUP to reload users and rooms without restarting. Sessions that
# lose access are removed from the room (or disconnected).

server {
  # Stable address across restarts. Omit for a new address every run.
  # Created automatically if missing (unless storage is "none").
  key_file = "./data/server.key"

  port                = 7777   # tailcat port clients dial (default 7777)
  max_message_size    = 4096   # bytes; default for every room
  history_on_join     = 50     # messages sent when someone joins a room
  messages_per_second = 5      # per-connection rate limit
  burst               = 10

  # "none" = fully stateless: nothing is ever written to disk.
  # "bolt" or "sqlite" = embedded single-file database (no external service).
  storage "bolt" {
    path = "./data/tschat.db"
  }
}

# Users bind a username to a client key (from `tschat id`). A configured
# name can only be used by its key, and that key can only use that name.
# Invite lists refer to these users.
user "alice" { key = "nodekey:0000000000000000000000000000000000000000000000000000000000000000" }
user "bob"   { key = "nodekey:1111111111111111111111111111111111111111111111111111111111111111" }

room "general" {
  description = "Everyone welcome"
  storage     = "ephemeral"   # default; kept in memory, lost on restart
  access      = "open"        # default; anyone who has the address
}

room "team" {
  description      = "Core team"
  storage          = "persistent"
  max_messages     = 1000      # 0 = unlimited; oldest messages are pruned
  max_message_size = 8192      # per-room override
  access           = "invite"
  members          = ["alice", "bob"]
}
