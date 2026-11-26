package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/jorgemarey/tschat/internal/proto"
)

// ErrNotFound is returned for unknown or expired files.
var ErrNotFound = errors.New("file not found or expired")

// ErrTooLarge is returned when a file exceeds a store's capacity.
var ErrTooLarge = errors.New("file exceeds the storage limit")

// Meta is a stored file's metadata.
type Meta struct {
	proto.FileInfo
	Room string `json:"room"`
}

// Store holds attachment contents on the hub.
type Store interface {
	// Put reads exactly m.Size bytes from r, verifies m.SHA256 and stores
	// the file under m.ID.
	Put(m Meta, r io.Reader, progress Progress) error
	// Open returns the file's metadata and contents.
	Open(id string) (Meta, io.ReadCloser, error)
	Delete(id string) error
}

// --- disk ---

// Disk stores files in a directory: <id> holds the data and <id>.json the
// metadata. Used for persistent rooms.
type Disk struct {
	dir string
}

// NewDisk returns a disk store rooted at dir, creating it if needed.
func NewDisk(dir string) (*Disk, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Disk{dir: dir}, nil
}

func (d *Disk) path(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrNotFound
	}
	return filepath.Join(d.dir, id), nil
}

func (d *Disk) Put(m Meta, r io.Reader, progress Progress) error {
	p, err := d.path(m.ID)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.dir, ".upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	sum, err := CopyN(tmp, r, m.Size, progress)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if sum != m.SHA256 {
		return ErrChecksum
	}
	mj, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p+".json", mj, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (d *Disk) Open(id string) (Meta, io.ReadCloser, error) {
	p, err := d.path(id)
	if err != nil {
		return Meta{}, nil, err
	}
	var m Meta
	mj, err := os.ReadFile(p + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return Meta{}, nil, ErrNotFound
	} else if err != nil {
		return Meta{}, nil, err
	}
	if err := json.Unmarshal(mj, &m); err != nil {
		return Meta{}, nil, fmt.Errorf("file metadata %s: %w", id, err)
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return Meta{}, nil, ErrNotFound
	}
	return m, f, err
}

func (d *Disk) Delete(id string) error {
	p, err := d.path(id)
	if err != nil {
		return err
	}
	err1 := os.Remove(p)
	err2 := os.Remove(p + ".json")
	if errors.Is(err1, os.ErrNotExist) {
		err1 = nil
	}
	if errors.Is(err2, os.ErrNotExist) {
		err2 = nil
	}
	return errors.Join(err1, err2)
}

// --- memory ---

// Memory keeps files in memory up to a total byte limit, evicting the
// oldest files first. Used for ephemeral rooms and stateless mode.
type Memory struct {
	limit int64

	mu    sync.Mutex
	files map[string]*memFile
	order []string // insertion order, oldest first
	used  int64
}

type memFile struct {
	meta Meta
	data []byte
}

// NewMemory returns a memory store holding at most limit bytes.
func NewMemory(limit int64) *Memory {
	return &Memory{limit: limit, files: map[string]*memFile{}}
}

func (s *Memory) Put(m Meta, r io.Reader, progress Progress) error {
	if m.Size > s.limit {
		return ErrTooLarge
	}
	var buf bytes.Buffer
	buf.Grow(int(m.Size))
	sum, err := CopyN(&buf, r, m.Size, progress)
	if err != nil {
		return err
	}
	if sum != m.SHA256 {
		return ErrChecksum
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.used+m.Size > s.limit && len(s.order) > 0 {
		s.deleteLocked(s.order[0])
	}
	s.files[m.ID] = &memFile{meta: m, data: buf.Bytes()}
	s.order = append(s.order, m.ID)
	s.used += m.Size
	return nil
}

func (s *Memory) Open(id string) (Meta, io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[id]
	if !ok {
		return Meta{}, nil, ErrNotFound
	}
	return f.meta, io.NopCloser(bytes.NewReader(f.data)), nil
}

func (s *Memory) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteLocked(id)
	return nil
}

func (s *Memory) deleteLocked(id string) {
	f, ok := s.files[id]
	if !ok {
		return
	}
	delete(s.files, id)
	s.used -= f.meta.Size
	for i, x := range s.order {
		if x == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// Used returns the bytes currently stored.
func (s *Memory) Used() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}
