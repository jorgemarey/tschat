// Package config loads and validates the tschat hub configuration (HCL).
package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclparse"
	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/proto"
)

// Storage backends.
const (
	BackendNone   = "none"
	BackendBolt   = "bolt"
	BackendSQLite = "sqlite"
)

// Room storage modes.
const (
	StorageEphemeral  = "ephemeral"
	StoragePersistent = "persistent"
)

// Room access modes.
const (
	AccessOpen   = "open"
	AccessInvite = "invite"
)

// Defaults.
const (
	DefaultPort              = 7777
	DefaultMaxMessageSize    = 4096
	DefaultHistoryOnJoin     = 50
	DefaultMessagesPerSecond = 5.0
	DefaultBurst             = 10
	DefaultBoltPath          = "tschat.db"
	DefaultSQLitePath        = "tschat.sqlite"
)

// Config is the validated hub configuration.
type Config struct {
	Server Server
	Users  map[string]key.NodePublic // username → key
	Rooms  map[string]*Room
}

// Server holds server-wide settings.
type Server struct {
	KeyFile           string
	Port              uint16
	MaxMessageSize    int
	HistoryOnJoin     int
	MessagesPerSecond float64
	Burst             int
	Storage           Storage
}

// Storage selects the persistence backend.
type Storage struct {
	Type string // none | bolt | sqlite
	Path string
}

// Room is a configured chat room.
type Room struct {
	Name           string
	Description    string
	Storage        string // ephemeral | persistent
	MaxMessages    int    // 0 = unlimited
	MaxMessageSize int
	Access         string   // open | invite
	Members        []string // invite only; usernames from Users
}

// UserKey returns the configured username for k, if any.
func (c *Config) UserKey(k key.NodePublic) (string, bool) {
	for name, uk := range c.Users {
		if uk == k {
			return name, true
		}
	}
	return "", false
}

// Allowed reports whether the user with key k may join room r.
func (c *Config) Allowed(r *Room, k key.NodePublic) bool {
	if r.Access == AccessOpen {
		return true
	}
	for _, m := range r.Members {
		if c.Users[m] == k {
			return true
		}
	}
	return false
}

// AnyOpen reports whether any room has open access.
func (c *Config) AnyOpen() bool {
	for _, r := range c.Rooms {
		if r.Access == AccessOpen {
			return true
		}
	}
	return false
}

// AllowKey reports whether a client with key k may connect to the server at
// all: always if any room is open, otherwise only keys that are members of
// at least one invite room.
func (c *Config) AllowKey(k key.NodePublic) bool {
	if c.AnyOpen() {
		return true
	}
	for _, r := range c.Rooms {
		if c.Allowed(r, k) {
			return true
		}
	}
	return false
}

// MaxFrame returns the largest frame size needed for any room.
func (c *Config) MaxFrame() int {
	m := c.Server.MaxMessageSize
	for _, r := range c.Rooms {
		m = max(m, r.MaxMessageSize)
	}
	return proto.MaxFrameFor(m)
}

// RoomNames returns the room names sorted.
func (c *Config) RoomNames() []string {
	names := make([]string, 0, len(c.Rooms))
	for n := range c.Rooms {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// --- HCL schema ---

type fileConfig struct {
	Server *fileServer `hcl:"server,block"`
	Users  []fileUser  `hcl:"user,block"`
	Rooms  []fileRoom  `hcl:"room,block"`
}

type fileServer struct {
	KeyFile           *string      `hcl:"key_file,optional"`
	Port              *int         `hcl:"port,optional"`
	MaxMessageSize    *int         `hcl:"max_message_size,optional"`
	HistoryOnJoin     *int         `hcl:"history_on_join,optional"`
	MessagesPerSecond *float64     `hcl:"messages_per_second,optional"`
	Burst             *int         `hcl:"burst,optional"`
	Storage           *fileStorage `hcl:"storage,block"`
}

type fileStorage struct {
	Type string  `hcl:"type,label"`
	Path *string `hcl:"path,optional"`
}

type fileUser struct {
	Name string `hcl:"name,label"`
	Key  string `hcl:"key"`
}

type fileRoom struct {
	Name           string   `hcl:"name,label"`
	Description    *string  `hcl:"description,optional"`
	Storage        *string  `hcl:"storage,optional"`
	MaxMessages    *int     `hcl:"max_messages,optional"`
	MaxMessageSize *int     `hcl:"max_message_size,optional"`
	Access         *string  `hcl:"access,optional"`
	Members        []string `hcl:"members,optional"`
}

// Load reads and validates the HCL config file at path.
func Load(path string) (*Config, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(src, path)
}

// Parse parses and validates HCL config source. filename is used in
// diagnostics.
func Parse(src []byte, filename string) (*Config, error) {
	f, diags := hclparse.NewParser().ParseHCL(src, filename)
	if diags.HasErrors() {
		return nil, diagErr(diags)
	}
	var fc fileConfig
	if diags := gohcl.DecodeBody(f.Body, nil, &fc); diags.HasErrors() {
		return nil, diagErr(diags)
	}
	return fc.build()
}

func diagErr(d hcl.Diagnostics) error {
	var errs []error
	for _, x := range d {
		errs = append(errs, errors.New(x.Error()))
	}
	return errors.Join(errs...)
}

func deref[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

func (fc *fileConfig) build() (*Config, error) {
	fs := fc.Server
	if fs == nil {
		fs = &fileServer{}
	}
	c := &Config{
		Server: Server{
			KeyFile:           deref(fs.KeyFile, ""),
			MaxMessageSize:    deref(fs.MaxMessageSize, DefaultMaxMessageSize),
			HistoryOnJoin:     deref(fs.HistoryOnJoin, DefaultHistoryOnJoin),
			MessagesPerSecond: deref(fs.MessagesPerSecond, DefaultMessagesPerSecond),
			Burst:             deref(fs.Burst, DefaultBurst),
			Storage:           Storage{Type: BackendNone},
		},
		Users: map[string]key.NodePublic{},
		Rooms: map[string]*Room{},
	}
	port := deref(fs.Port, DefaultPort)
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("server.port %d out of range", port)
	}
	c.Server.Port = uint16(port)
	if fs.Storage != nil {
		c.Server.Storage.Type = fs.Storage.Type
		c.Server.Storage.Path = deref(fs.Storage.Path, "")
	}
	for _, u := range fc.Users {
		var k key.NodePublic
		if err := k.UnmarshalText([]byte(u.Key)); err != nil {
			return nil, fmt.Errorf("user %q: invalid key %q (expected nodekey:...): %v", u.Name, u.Key, err)
		}
		if _, dup := c.Users[u.Name]; dup {
			return nil, fmt.Errorf("user %q defined twice", u.Name)
		}
		c.Users[u.Name] = k
	}
	for _, r := range fc.Rooms {
		if _, dup := c.Rooms[r.Name]; dup {
			return nil, fmt.Errorf("room %q defined twice", r.Name)
		}
		c.Rooms[r.Name] = &Room{
			Name:           r.Name,
			Description:    deref(r.Description, ""),
			Storage:        deref(r.Storage, StorageEphemeral),
			MaxMessages:    deref(r.MaxMessages, 0),
			MaxMessageSize: deref(r.MaxMessageSize, c.Server.MaxMessageSize),
			Access:         deref(r.Access, AccessOpen),
			Members:        r.Members,
		}
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate checks the configuration for consistency and fills in defaults
// that depend on other fields.
func (c *Config) Validate() error {
	s := &c.Server
	switch s.Storage.Type {
	case BackendNone:
		if s.Storage.Path != "" {
			return errors.New(`storage "none" takes no path`)
		}
	case BackendBolt:
		if s.Storage.Path == "" {
			s.Storage.Path = DefaultBoltPath
		}
	case BackendSQLite:
		if s.Storage.Path == "" {
			s.Storage.Path = DefaultSQLitePath
		}
	default:
		return fmt.Errorf("unknown storage backend %q (want none, bolt or sqlite)", s.Storage.Type)
	}
	if s.MaxMessageSize < 1 {
		return errors.New("server.max_message_size must be positive")
	}
	if s.HistoryOnJoin < 0 {
		return errors.New("server.history_on_join must be >= 0")
	}
	if s.MessagesPerSecond <= 0 || s.Burst < 1 {
		return errors.New("server.messages_per_second must be > 0 and server.burst >= 1")
	}
	for name, k := range c.Users {
		if !proto.ValidUsername(name) {
			return fmt.Errorf("user %q: invalid username (1-32 of a-z A-Z 0-9 _ - .)", name)
		}
		for other, ok := range c.Users {
			if other != name && ok == k {
				return fmt.Errorf("users %q and %q share the same key", name, other)
			}
		}
	}
	if len(c.Rooms) == 0 {
		return errors.New("no rooms configured")
	}
	for name, r := range c.Rooms {
		if !proto.ValidUsername(name) { // same charset rules
			return fmt.Errorf("room %q: invalid name (1-32 of a-z A-Z 0-9 _ - .)", name)
		}
		switch r.Storage {
		case StorageEphemeral:
		case StoragePersistent:
			if s.Storage.Type == BackendNone {
				return fmt.Errorf("room %q is persistent but server storage is \"none\" (stateless)", name)
			}
		default:
			return fmt.Errorf("room %q: unknown storage %q (want ephemeral or persistent)", name, r.Storage)
		}
		if r.MaxMessages < 0 {
			return fmt.Errorf("room %q: max_messages must be >= 0", name)
		}
		if r.MaxMessageSize < 1 {
			return fmt.Errorf("room %q: max_message_size must be positive", name)
		}
		switch r.Access {
		case AccessOpen:
			if len(r.Members) > 0 {
				return fmt.Errorf("room %q: members only apply to invite rooms", name)
			}
		case AccessInvite:
			for _, m := range r.Members {
				if _, ok := c.Users[m]; !ok {
					return fmt.Errorf("room %q: member %q has no user block with a key", name, m)
				}
			}
			r.Members = slices.Compact(slices.Sorted(slices.Values(r.Members)))
		default:
			return fmt.Errorf("room %q: unknown access %q (want open or invite)", name, r.Access)
		}
	}
	return nil
}
