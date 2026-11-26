// Package store persists chat messages and username bindings.
//
// Three backends implement Store: Memory (nothing touches disk), Bolt
// (go.etcd.io/bbolt) and SQLite (modernc.org/sqlite, pure Go). All are
// embedded; none needs an external service.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/proto"
)

// Store is a message and username-binding store. Implementations are safe
// for concurrent use.
type Store interface {
	// Append stores m in room, assigning it the next ID, and prunes the
	// room down to the newest max messages (max 0 = unlimited). It returns
	// the stored message and the pruned messages that carried attachments,
	// so their files can be deleted.
	Append(room string, m proto.Message, max int) (stored proto.Message, prunedFiles []proto.Message, err error)

	// History returns up to n of the newest messages in room, oldest first.
	History(room string, n int) ([]proto.Message, error)

	// ClaimName binds username name to key if it is unbound, and returns
	// the key the name is bound to afterwards (key itself on success).
	ClaimName(name, key string) (owner string, err error)

	Close() error
}

// Open opens the backend described by s, creating the database file's
// directory if needed.
func Open(s config.Storage) (Store, error) {
	switch s.Type {
	case config.BackendNone:
		return NewMemory(), nil
	case config.BackendBolt, config.BackendSQLite:
		if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
			return nil, fmt.Errorf("store: creating database directory: %w", err)
		}
		if s.Type == config.BackendBolt {
			return OpenBolt(s.Path)
		}
		return OpenSQLite(s.Path)
	}
	return nil, fmt.Errorf("store: unknown backend %q", s.Type)
}

var errEmptyRoom = errors.New("store: empty room name")
