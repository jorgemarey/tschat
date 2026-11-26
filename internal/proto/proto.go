// Package proto defines the tschat wire protocol: newline-delimited JSON
// frames exchanged over a single stream connection.
//
// Hub session:
//
//	client → hello{proto, user}
//	server → welcome{user, key, rooms} | error (and close)
//	client → join{room}            server → joined{room, history, users} | error
//	client → send{body}            server → msg{msg} broadcast to the room
//	client → who / rooms           server → who{room, users} / rooms{rooms}
//	server → presence{room, user, event}, error{code, error}
//
// Peer-to-peer session: both sides send hello{proto, user}, then exchange
// msg{msg} frames. The receiver always overrides msg.from with the peer's
// hello username.
package proto

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version is the protocol version spoken by this build.
const Version = 1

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
)

// Presence events.
const (
	EventJoin  = "join"
	EventLeave = "leave"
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
	Event   string     `json:"event,omitempty"`
	Msg     *Message   `json:"msg,omitempty"`
	History []Message  `json:"history,omitempty"`
	Rooms   []RoomInfo `json:"rooms,omitempty"`
	Users   []string   `json:"users,omitempty"`
	Code    string     `json:"code,omitempty"`
	Error   string     `json:"error,omitempty"`
}

// Message is a chat message.
type Message struct {
	ID   uint64    `json:"id,omitempty"`
	Room string    `json:"room,omitempty"`
	From string    `json:"from"`
	Body string    `json:"body"`
	TS   time.Time `json:"ts"`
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
	Allowed        bool     `json:"allowed"`           // whether the requesting user may join
	Online         int      `json:"online"`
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
