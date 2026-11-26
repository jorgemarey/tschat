package store

import (
	"sync"

	"github.com/jorgemarey/tschat/internal/proto"
)

// Memory is an in-memory Store. Everything is lost when the process exits.
type Memory struct {
	mu    sync.Mutex
	rooms map[string]*memRoom
	names map[string]string
}

type memRoom struct {
	seq  uint64
	msgs []proto.Message
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{rooms: map[string]*memRoom{}, names: map[string]string{}}
}

func (s *Memory) Append(room string, m proto.Message, max int) (proto.Message, []proto.Message, error) {
	if room == "" {
		return m, nil, errEmptyRoom
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rooms[room]
	if r == nil {
		r = &memRoom{}
		s.rooms[room] = r
	}
	r.seq++
	m.ID = r.seq
	m.Room = room
	r.msgs = append(r.msgs, m)
	var pruned []proto.Message
	if max > 0 && len(r.msgs) > max {
		for _, old := range r.msgs[:len(r.msgs)-max] {
			if old.File != nil {
				pruned = append(pruned, old)
			}
		}
		// Copy to release the backing array's old elements.
		r.msgs = append([]proto.Message(nil), r.msgs[len(r.msgs)-max:]...)
	}
	return m, pruned, nil
}

func (s *Memory) History(room string, n int) ([]proto.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rooms[room]
	if r == nil || n <= 0 {
		return nil, nil
	}
	msgs := r.msgs
	if len(msgs) > n {
		msgs = msgs[len(msgs)-n:]
	}
	return append([]proto.Message(nil), msgs...), nil
}

func (s *Memory) ClaimName(name, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner, ok := s.names[name]; ok {
		return owner, nil
	}
	s.names[name] = key
	return key, nil
}

func (s *Memory) Close() error { return nil }
