package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
	"github.com/jorgemarey/tschat/internal/store"
)

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// rawConn opens a hub connection without sending hello.
func rawConn(t *testing.T, h *Hub, k key.NodePublic) (*testClient, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	go h.Serve(context.Background(), b, k)
	t.Cleanup(func() { a.Close() })
	return &testClient{t: t, enc: proto.NewEncoder(a), dec: proto.NewDecoder(a, 0), c: a}, a
}

func upload(t *testing.T, h *Hub, k key.NodePublic, user, room, name string, data []byte) proto.Frame {
	t.Helper()
	c, raw := rawConn(t, h, k)
	c.send(proto.Frame{Type: proto.TypeUpload, Proto: proto.Version, User: user, Room: room,
		File: &proto.FileInfo{Name: name, Size: int64(len(data)), SHA256: sum(data)}})
	f := c.recv()
	if f.Type != proto.TypeReady {
		return f
	}
	go raw.Write(data)
	return c.recv()
}

func download(t *testing.T, h *Hub, k key.NodePublic, user, id string) ([]byte, proto.Frame) {
	t.Helper()
	c, _ := rawConn(t, h, k)
	c.send(proto.Frame{Type: proto.TypeDownload, Proto: proto.Version, User: user, File: &proto.FileInfo{ID: id}})
	f := c.recv()
	if f.Type != proto.TypeReady {
		return nil, f
	}
	data := make([]byte, f.File.Size)
	if _, err := io.ReadFull(c.dec.Reader(), data); err != nil {
		t.Fatalf("reading file: %v", err)
	}
	return data, f
}

func TestUploadDownload(t *testing.T) {
	ka, kb, kc := key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public()
	h := newHub(t, `
user "alice" { key = "`+ka.String()+`" }
user "bob"   { key = "`+kb.String()+`" }
room "general" {}
room "team" {
  access  = "invite"
  members = ["alice", "bob"]
}
room "quiet" { attachments = false }
`, nil)
	bob, _ := connect(t, h, kb, "bob")
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
	bob.recvType(proto.TypeJoined)

	data := bytes.Repeat([]byte("tschat!"), 50000) // spans many buffers
	done := upload(t, h, ka, "alice", "team", "../../etc/report.pdf", data)
	if done.Type != proto.TypeDone || done.Msg.File == nil {
		t.Fatalf("upload: %+v", done)
	}
	fi := done.Msg.File
	if fi.Name != "report.pdf" || fi.Size != int64(len(data)) || done.Msg.From != "alice" {
		t.Fatalf("file info %+v", fi)
	}
	// Room members get the attachment message.
	if m := bob.recvType(proto.TypeMsg).Msg; m.File == nil || m.File.ID != fi.ID {
		t.Fatalf("bob got %+v", m)
	}
	// Members can download it; others can't (and can't tell it exists).
	got, ready := download(t, h, kb, "bob", fi.ID)
	if !bytes.Equal(got, data) || ready.File.SHA256 != sum(data) {
		t.Fatal("downloaded data differs")
	}
	if _, f := download(t, h, kc, "carol", fi.ID); f.Code != proto.CodeNoFile {
		t.Fatalf("outsider download: %+v", f)
	}
	if _, f := download(t, h, kb, "bob", files.NewID()); f.Code != proto.CodeNoFile {
		t.Fatalf("unknown id: %+v", f)
	}

	// Rejections.
	if f := upload(t, h, kc, "carol", "team", "x", []byte("x")); f.Code != proto.CodeForbidden {
		t.Fatalf("outsider upload: %+v", f)
	}
	if f := upload(t, h, ka, "alice", "quiet", "x", []byte("x")); f.Code != proto.CodeNoUploads {
		t.Fatalf("disabled room: %+v", f)
	}
	c, raw := rawConn(t, h, ka)
	c.send(proto.Frame{Type: proto.TypeUpload, Proto: proto.Version, User: "alice", Room: "general",
		File: &proto.FileInfo{Name: "x", Size: 3, SHA256: sum([]byte("abc"))}})
	c.recvType(proto.TypeReady)
	go raw.Write([]byte("abd"))
	if f := c.recv(); f.Code != proto.CodeBadFile {
		t.Fatalf("bad checksum: %+v", f)
	}
}

func TestUploadLimits(t *testing.T) {
	k := key.NewNode().Public()
	h := newHub(t, `
server {
  attachments {
    max_size     = "1KB"
    memory_limit = "2500B"
  }
}
room "general" {}
room "big" { max_attachment_size = "2KB" }
`, nil)
	if f := upload(t, h, k, "alice", "general", "x", make([]byte, 1001)); f.Code != proto.CodeTooLarge {
		t.Fatalf("over room limit: %+v", f)
	}
	// Memory cap: oldest files are evicted.
	first := upload(t, h, k, "alice", "big", "a", make([]byte, 2000))
	second := upload(t, h, k, "alice", "big", "b", make([]byte, 2000))
	if first.Type != proto.TypeDone || second.Type != proto.TypeDone {
		t.Fatalf("uploads: %+v %+v", first, second)
	}
	if _, f := download(t, h, k, "alice", first.Msg.File.ID); f.Code != proto.CodeNoFile {
		t.Fatalf("evicted file still served: %+v", f)
	}
	if _, f := download(t, h, k, "alice", second.Msg.File.ID); f.Type != proto.TypeReady {
		t.Fatalf("newest file missing: %+v", f)
	}
}

func TestPrunedAttachmentsDeleted(t *testing.T) {
	for _, backend := range []string{"bolt", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(config.Storage{Type: backend, Path: filepath.Join(dir, "db")})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			h := newHub(t, `
server {
  storage "`+backend+`" { path = "`+filepath.Join(dir, "db")+`" }
}
room "log" {
  storage      = "persistent"
  max_messages = 2
}`, st)
			k := key.NewNode().Public()
			up := upload(t, h, k, "alice", "log", "a.txt", []byte("hello"))
			if up.Type != proto.TypeDone {
				t.Fatalf("upload: %+v", up)
			}
			id := up.Msg.File.ID
			if _, f := download(t, h, k, "alice", id); f.Type != proto.TypeReady {
				t.Fatalf("download before prune: %+v", f)
			}
			// History keeps the file info.
			c, _ := connect(t, h, k, "alice")
			c.send(proto.Frame{Type: proto.TypeJoin, Room: "log"})
			if j := c.recvType(proto.TypeJoined); len(j.History) != 1 || j.History[0].File == nil || j.History[0].File.ID != id {
				t.Fatalf("history: %+v", j.History)
			}
			c.send(proto.Frame{Type: proto.TypeSend, Body: "one"})
			c.send(proto.Frame{Type: proto.TypeSend, Body: "two"})
			c.recvType(proto.TypeMsg)
			c.recvType(proto.TypeMsg)
			if _, f := download(t, h, k, "alice", id); f.Code != proto.CodeNoFile {
				t.Fatalf("pruned file still served: %+v", f)
			}
			if m, _ := filepath.Glob(filepath.Join(dir, "files", "*")); len(m) != 0 {
				t.Fatalf("files left on disk: %v", m)
			}
		})
	}
}

func TestSanitizedName(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd":                "passwd",
		`C:\Users\x\evil.exe`:             "evil.exe",
		".hidden":                         "hidden",
		"":                                "file",
		"a\x1b[31mb.txt":                  "a[31mb.txt",
		strings.Repeat("x", 300) + ".pdf": strings.Repeat("x", 196) + ".pdf",
	} {
		if got := files.SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}
