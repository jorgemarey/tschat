package store

import (
	"path/filepath"
	"testing"

	"github.com/jorgemarey/tschat/internal/config"
)

// The database's directory is created if missing, e.g. path = "./data/x.db".
func TestOpenCreatesDirectory(t *testing.T) {
	for _, backend := range []string{config.BackendBolt, config.BackendSQLite} {
		t.Run(backend, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data", "nested", "tschat.db")
			st, err := Open(config.Storage{Type: backend, Path: path})
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
		})
	}
}
