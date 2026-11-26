package store

import (
	"encoding/binary"
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/jorgemarey/tschat/internal/proto"
)

var (
	bucketRooms = []byte("rooms")
	bucketNames = []byte("names")
)

// Bolt is a Store backed by a single bbolt file.
type Bolt struct {
	db *bolt.DB
}

// OpenBolt opens (creating if needed) the bbolt database at path.
func OpenBolt(path string) (*Bolt, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists(bucketRooms); err != nil {
			return err
		}
		_, err := tx.CreateBucketIfNotExists(bucketNames)
		return err
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Bolt{db: db}, nil
}

func idKey(id uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], id)
	return b[:]
}

func (s *Bolt) Append(room string, m proto.Message, max int) (proto.Message, []proto.Message, error) {
	if room == "" {
		return m, nil, errEmptyRoom
	}
	var pruned []proto.Message
	err := s.db.Update(func(tx *bolt.Tx) error {
		pruned = pruned[:0] // the transaction function may be retried
		b, err := tx.Bucket(bucketRooms).CreateBucketIfNotExists([]byte(room))
		if err != nil {
			return err
		}
		id, err := b.NextSequence()
		if err != nil {
			return err
		}
		m.ID = id
		m.Room = room
		v, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if err := b.Put(idKey(id), v); err != nil {
			return err
		}
		if max > 0 && id > uint64(max) {
			// IDs are contiguous, so everything below id-max+1 is pruned.
			cutoff := idKey(id - uint64(max) + 1)
			c := b.Cursor()
			for k, v := c.First(); k != nil && string(k) < string(cutoff); k, v = c.First() {
				var old proto.Message
				if json.Unmarshal(v, &old) == nil && old.File != nil {
					pruned = append(pruned, old)
				}
				if err := c.Delete(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return m, pruned, err
}

func (s *Bolt) History(room string, n int) ([]proto.Message, error) {
	if n <= 0 {
		return nil, nil
	}
	var out []proto.Message
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRooms).Bucket([]byte(room))
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.Last(); k != nil && len(out) < n; k, v = c.Prev() {
			var m proto.Message
			if err := json.Unmarshal(v, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return nil
	})
	// Reverse to oldest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

func (s *Bolt) ClaimName(name, key string) (string, error) {
	owner := key
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNames)
		if v := b.Get([]byte(name)); v != nil {
			owner = string(v)
			return nil
		}
		return b.Put([]byte(name), []byte(key))
	})
	return owner, err
}

func (s *Bolt) Close() error { return s.db.Close() }
