package hub

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/proto"
	"github.com/jorgemarey/tschat/internal/store"
)

type testClient struct {
	t   *testing.T
	enc *proto.Encoder
	dec *proto.Decoder
	c   net.Conn
}

func (c *testClient) send(f proto.Frame) {
	c.t.Helper()
	if err := c.enc.Encode(f); err != nil {
		c.t.Fatalf("send: %v", err)
	}
}

// recvAny returns the next frame, whatever its type.
func (c *testClient) recvAny() proto.Frame {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	f, err := c.dec.Decode()
	if err != nil {
		c.t.Fatalf("recv: %v", err)
	}
	return f
}

// recv returns the next frame that is not a presence update (those arrive
// whenever anyone connects, disconnects or switches rooms).
func (c *testClient) recv() proto.Frame {
	c.t.Helper()
	for {
		if f := c.recvAny(); f.Type != proto.TypePresence {
			return f
		}
	}
}

// recvType reads frames until one of type typ arrives.
func (c *testClient) recvType(typ string) proto.Frame {
	c.t.Helper()
	for {
		if f := c.recvAny(); f.Type == typ {
			return f
		}
	}
}

// recvPresence reads frames until a presence update for room satisfies ok.
func (c *testClient) recvPresence(room string, ok func(proto.Frame) bool) proto.Frame {
	c.t.Helper()
	for {
		if f := c.recvType(proto.TypePresence); f.Room == room && ok(f) {
			return f
		}
	}
}

func newHub(t *testing.T, src string, st store.Store) *Hub {
	t.Helper()
	cfg, err := config.Parse([]byte(src), "test.hcl")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if st == nil {
		st = store.NewMemory()
	}
	h, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}

func connect(t *testing.T, h *Hub, k key.NodePublic, user string) (*testClient, proto.Frame) {
	t.Helper()
	a, b := net.Pipe()
	go h.Serve(context.Background(), b, k)
	c := &testClient{t: t, enc: proto.NewEncoder(a), dec: proto.NewDecoder(a, 0), c: a}
	t.Cleanup(func() { a.Close() })
	c.send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: user})
	return c, c.recv()
}

const openCfg = `
room "general" {
  description = "hi"
}
`

func TestOpenRoomChat(t *testing.T) {
	h := newHub(t, openCfg, nil)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()

	alice, w := connect(t, h, ka, "alice")
	if w.Type != proto.TypeWelcome || len(w.Rooms) != 1 || !w.Rooms[0].Allowed {
		t.Fatalf("welcome = %+v", w)
	}
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "general"})
	if f := alice.recv(); f.Type != proto.TypeJoined || len(f.Users) != 1 {
		t.Fatalf("joined = %+v", f)
	}
	alice.send(proto.Frame{Type: proto.TypeSend, Body: "first"})
	alice.recvType(proto.TypeMsg)

	bob, _ := connect(t, h, kb, "bob")
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "general"})
	j := bob.recv()
	if j.Type != proto.TypeJoined || len(j.History) != 1 || j.History[0].Body != "first" {
		t.Fatalf("bob joined = %+v", j)
	}
	// Alice sees bob come online, then become "here" once he opens the room.
	alice.recvPresence("general", func(p proto.Frame) bool { return slices.Contains(p.Users, "bob") })
	alice.recvPresence("general", func(p proto.Frame) bool { return slices.Contains(p.Here, "bob") })

	// Control characters are stripped; From is set by the server.
	bob.send(proto.Frame{Type: proto.TypeSend, Body: "hi \x1b[31malice", User: "mallory"})
	for _, c := range []*testClient{alice, bob} {
		m := c.recvType(proto.TypeMsg).Msg
		if m.From != "bob" || m.Body != "hi [31malice" || m.ID != 2 {
			t.Fatalf("msg = %+v", m)
		}
	}
}

func TestUsernameBinding(t *testing.T) {
	h := newHub(t, openCfg, nil)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	if _, w := connect(t, h, ka, "alice"); w.Type != proto.TypeWelcome {
		t.Fatalf("first claim: %+v", w)
	}
	if _, w := connect(t, h, kb, "alice"); w.Code != proto.CodeUserTaken {
		t.Fatalf("second claim: %+v", w)
	}
	if _, w := connect(t, h, ka, "alice"); w.Type != proto.TypeWelcome {
		t.Fatalf("same key again: %+v", w)
	}
	if _, w := connect(t, h, ka, "bad name!"); w.Code != proto.CodeBadUser {
		t.Fatalf("bad name: %+v", w)
	}
}

func inviteCfg(ka, kb key.NodePublic) string {
	return `
user "alice" { key = "` + ka.String() + `" }
user "bob"   { key = "` + kb.String() + `" }
room "general" {}
room "team" {
  access  = "invite"
  members = ["alice"]
}
`
}

func TestInviteRoom(t *testing.T) {
	ka, kb, kc := key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public()
	h := newHub(t, inviteCfg(ka, kb), nil)

	// Configured names are reserved for their keys.
	if _, w := connect(t, h, kc, "alice"); w.Code != proto.CodeUserTaken {
		t.Fatalf("impersonation: %+v", w)
	}
	// Configured keys must use their configured name.
	if _, w := connect(t, h, ka, "notalice"); w.Code != proto.CodeKeyBound {
		t.Fatalf("alias: %+v", w)
	}

	bob, w := connect(t, h, kb, "bob")
	for _, r := range w.Rooms {
		if r.Name == "team" && (r.Allowed || len(r.Members) != 0) {
			t.Fatalf("bob sees team as %+v", r)
		}
	}
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
	if f := bob.recv(); f.Code != proto.CodeForbidden {
		t.Fatalf("bob join team: %+v", f)
	}

	alice, _ := connect(t, h, ka, "alice")
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
	if f := alice.recv(); f.Type != proto.TypeJoined {
		t.Fatalf("alice join team: %+v", f)
	}
}

func TestServerLevelAllow(t *testing.T) {
	ka := key.NewNode().Public()
	h := newHub(t, `
user "alice" { key = "`+ka.String()+`" }
room "team" {
  access  = "invite"
  members = ["alice"]
}`, nil)
	if !h.AllowKey(ka) || h.AllowKey(key.NewNode().Public()) {
		t.Fatal("AllowKey wrong for invite-only server")
	}
}

func TestLimits(t *testing.T) {
	h := newHub(t, `
server {
  max_message_size    = 10
  messages_per_second = 1
  burst               = 2
}
room "general" {}
`, nil)
	c, _ := connect(t, h, key.NewNode().Public(), "alice")
	c.send(proto.Frame{Type: proto.TypeSend, Body: "x"})
	if f := c.recv(); f.Code != proto.CodeNotJoined {
		t.Fatalf("send before join: %+v", f)
	}
	c.send(proto.Frame{Type: proto.TypeJoin, Room: "general"})
	c.recvType(proto.TypeJoined)
	c.send(proto.Frame{Type: proto.TypeSend, Body: strings.Repeat("x", 11)})
	if f := c.recv(); f.Code != proto.CodeTooLarge {
		t.Fatalf("too large: %+v", f)
	}
	c.send(proto.Frame{Type: proto.TypeSend, Body: "1"})
	c.send(proto.Frame{Type: proto.TypeSend, Body: "2"})
	c.send(proto.Frame{Type: proto.TypeSend, Body: "3"})
	c.recvType(proto.TypeMsg)
	c.recvType(proto.TypeMsg)
	if f := c.recv(); f.Code != proto.CodeRateLimited {
		t.Fatalf("rate limit: %+v", f)
	}
}

func TestReloadRevokes(t *testing.T) {
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	h := newHub(t, inviteCfg(ka, kb), nil)
	alice, _ := connect(t, h, ka, "alice")
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
	alice.recvType(proto.TypeJoined)

	cfg, err := config.Parse([]byte(strings.Replace(inviteCfg(ka, kb), `["alice"]`, `["bob"]`, 1)), "t.hcl")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	if f := alice.recv(); f.Code != proto.CodeRemoved {
		t.Fatalf("after reload: %+v", f)
	}
	// The updated room list follows, without access to team.
	rooms := alice.recv()
	if rooms.Type != proto.TypeRooms {
		t.Fatalf("expected rooms, got %+v", rooms)
	}
	for _, r := range rooms.Rooms {
		if r.Name == "team" && r.Allowed {
			t.Fatal("team still allowed after reload")
		}
	}
	alice.send(proto.Frame{Type: proto.TypeSend, Body: "still here?"})
	if f := alice.recv(); f.Code != proto.CodeNotJoined {
		t.Fatalf("send after removal: %+v", f)
	}
}

func TestPersistentHistory(t *testing.T) {
	for _, backend := range []string{"bolt", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			cfgSrc := `
server {
  storage "` + backend + `" { path = "` + path + `" }
}
room "log" {
  storage      = "persistent"
  max_messages = 3
}
room "tmp" {}
`
			ka := key.NewNode().Public()
			for round := range 2 {
				st, err := store.Open(config.Storage{Type: backend, Path: path})
				if err != nil {
					t.Fatal(err)
				}
				h := newHub(t, cfgSrc, st)
				c, w := connect(t, h, ka, "alice")
				if w.Type != proto.TypeWelcome {
					t.Fatalf("round %d welcome: %+v", round, w)
				}
				c.send(proto.Frame{Type: proto.TypeJoin, Room: "log"})
				j := c.recvType(proto.TypeJoined)
				if round == 1 {
					if len(j.History) != 3 || j.History[0].Body != "m3" || j.History[2].Body != "m5" || j.History[2].ID != 5 {
						t.Fatalf("history after restart: %+v", j.History)
					}
				}
				if round == 0 {
					for _, b := range []string{"m1", "m2", "m3", "m4", "m5"} {
						c.send(proto.Frame{Type: proto.TypeSend, Body: b})
						c.recvType(proto.TypeMsg)
					}
					c.send(proto.Frame{Type: proto.TypeJoin, Room: "tmp"})
					c.recvType(proto.TypeJoined)
					c.send(proto.Frame{Type: proto.TypeSend, Body: "gone"})
					c.recvType(proto.TypeMsg)
				} else {
					c.send(proto.Frame{Type: proto.TypeJoin, Room: "tmp"})
					if j := c.recvType(proto.TypeJoined); len(j.History) != 0 {
						t.Fatalf("ephemeral room kept history: %+v", j.History)
					}
				}
				// Name binding persists across restarts.
				if _, w := connect(t, h, key.NewNode().Public(), "alice"); round == 1 && w.Code != proto.CodeUserTaken {
					t.Fatalf("binding not persisted: %+v", w)
				}
				h.Close()
				st.Close()
			}
		})
	}
}
