// Package proto defines the tschat wire protocol: newline-delimited JSON
// frames exchanged over a single stream connection.
//
// Hub session. After the welcome the session is subscribed to every room
// the user may access: it receives messages and presence for all of them.
// One room at a time is active (the one on screen); sends go there.
//
//	client → hello{proto, user}
//	server → welcome{user, key, rooms, show_active} | error (and close)
//	         rooms carry each room's last message and online counts
//	client → join{room}            server → joined{room, history, users, here} | error
//	         (sets the active room; history is sent on every join)
//	client → send{body}            server → msg{msg} to everyone subscribed
//	client → who / rooms           server → who{room, users, here} / rooms{rooms}
//	server → presence{room, users, here} when who is online or here changes
//	server → rooms{rooms} when access changes (config reload)
//	server → error{code, error}
//
// "users" lists who is online with access to a room; "here" lists who has
// it as their active room (only when the hub has show_active_room on).
//
// Peer-to-peer session: both sides send hello{proto, user}, then exchange
// msg{msg} frames. The receiver always overrides msg.from with the peer's
// hello username.
//
// File transfers use their own connection to the same port, so a large file
// never blocks the chat. The first frame selects the kind of connection:
//
//	hub upload:   client → upload{proto, user, room, file{name,size,sha256}, body}
//	              server → ready | error;  client → <size raw bytes>
//	              server → done{msg} | error  (and msg{msg} is broadcast)
//	hub download: client → download{proto, user, file{id}}
//	              server → ready{file} | error;  server → <size raw bytes>
//
// In p2p only the joiner can open connections (the host is the listening
// side). A file is first offered with msg{msg.file}; then:
//
//	joiner fetches:  joiner dials → download{file{id}}; host → ready{file} + bytes
//	host fetches:    host → get{file{id}} on the chat connection;
//	                 joiner dials → upload{file}; host → ready; joiner → bytes;
//	                 host → done
package proto

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version is the protocol version spoken by this build.
const Version = 2

// Frame types.
const (
	TypeHello    = "hello"
	TypeWelcome  = "welcome"
	TypeJoin     = "join"
	TypeJoined   = "joined"
	TypeSend     = "send"
	TypeMsg      = "msg"
	TypeWho      = "who"
	TypeRooms    = "rooms"
	TypePresence = "presence"
	TypeError    = "error"

	// Heartbeat (hub): the client sends ping every Heartbeat seconds once
	// the welcome advertises it, and the hub answers pong. Hubs that don't
	// advertise a heartbeat are never pinged.
	TypePing = "ping"
	TypePong = "pong"

	// File transfer frames.
	TypeUpload   = "upload"
	TypeDownload = "download"
	TypeReady    = "ready"
	TypeDone     = "done"
	TypeGet      = "get" // p2p: host asks the joiner to push an offered file
)

// Error codes.
const (
	CodeProto       = "proto"        // protocol version or malformed frame
	CodeBadUser     = "bad_user"     // invalid username
	CodeUserTaken   = "user_taken"   // username bound to another key
	CodeKeyBound    = "key_bound"    // this key is registered under another name
	CodeNoRoom      = "no_room"      // room does not exist
	CodeForbidden   = "forbidden"    // not allowed in room
	CodeNotJoined   = "not_joined"   // send before join
	CodeTooLarge    = "too_large"    // message exceeds room limit
	CodeBadMessage  = "bad_message"  // empty / invalid message
	CodeRateLimited = "rate_limited" // too many messages
	CodeRemoved     = "removed"      // access revoked by config reload
	CodeNoFile      = "no_file"      // unknown or expired file
	CodeNoUploads   = "no_uploads"   // attachments disabled in this room
	CodeBadFile     = "bad_file"     // size or checksum mismatch
	CodeBusy        = "busy"         // too many concurrent transfers
	CodeInternal    = "internal"
)

// Frame is a single protocol frame. Only the fields relevant to Type are set.
type Frame struct {
	Type    string     `json:"type"`
	Proto   int        `json:"proto,omitempty"`
	User    string     `json:"user,omitempty"`
	Key     string     `json:"key,omitempty"`
	Room    string     `json:"room,omitempty"`
	Body    string     `json:"body,omitempty"`
	Msg     *Message   `json:"msg,omitempty"`
	History []Message  `json:"history,omitempty"`
	Rooms   []RoomInfo `json:"rooms,omitempty"`
	Users   []string   `json:"users,omitempty"`
	Here    []string   `json:"here,omitempty"`
	// ShowActive (welcome) tells whether the hub shares which room each
	// user is viewing; Here fields are only meaningful when it does.
	ShowActive bool `json:"show_active,omitempty"`
	// Heartbeat (welcome) is the ping interval in seconds the hub expects
	// from clients; 0 means the hub doesn't support pings.
	Heartbeat int       `json:"heartbeat,omitempty"`
	Code      string    `json:"code,omitempty"`
	File      *FileInfo `json:"file,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// FileInfo describes an attachment.
type FileInfo struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"` // hex
}

// Message is a chat message.
type Message struct {
	ID   uint64    `json:"id,omitempty"`
	Room string    `json:"room,omitempty"`
	From string    `json:"from"`
	Body string    `json:"body"`
	TS   time.Time `json:"ts"`
	File *FileInfo `json:"file,omitempty"`
}

// RoomInfo describes a room and its configuration as seen by a client.
type RoomInfo struct {
	Name           string   `json:"name"`
	Description    string   `json:"description,omitempty"`
	Storage        string   `json:"storage"`           // "ephemeral" | "persistent"
	MaxMessages    int      `json:"max_messages"`      // 0 = unlimited
	MaxMessageSize int      `json:"max_message_size"`  // bytes
	Access         string   `json:"access"`            // "open" | "invite"
	Members        []string `json:"members,omitempty"` // invite rooms only
	Attachments    bool     `json:"attachments"`
	MaxAttachment  int64    `json:"max_attachment,omitempty"` // bytes
	Allowed        bool     `json:"allowed"`                  // whether the requesting user may join
	Online         int      `json:"online"`                   // users online with access
	Here           int      `json:"here,omitempty"`           // users viewing it (if shown)
	Last           *Message `json:"last,omitempty"`           // newest message, for previews
}

// ErrorFrame builds an error frame.
func ErrorFrame(code, msg string) Frame {
	return Frame{Type: TypeError, Code: code, Error: msg}
}

// ValidUsername reports whether name is an acceptable username:
// 1-32 characters of letters, digits, '_', '-' or '.'.
func ValidUsername(name string) bool {
	if len(name) == 0 || len(name) > 32 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
	}
	return true
}

// Sanitize removes control characters (except newline and tab) from s and
// trims surrounding whitespace. This prevents terminal escape injection.
// Invalid UTF-8 sequences are replaced.
func Sanitize(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		// Bidi overrides can be used to disguise text.
		if r >= '\u202A' && r <= '\u202E' || r >= '\u2066' && r <= '\u2069' {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}
