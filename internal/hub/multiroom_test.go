package hub

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/proto"
)

const threeRooms = `
room "lobby" {}
room "dev" {}
room "random" {}
`

func names(rooms []proto.RoomInfo) []string {
	var out []string
	for _, r := range rooms {
		out = append(out, r.Name)
	}
	return out
}

func TestRoomsInConfigOrder(t *testing.T) {
	h := newHub(t, threeRooms, nil)
	_, w := connect(t, h, key.NewNode().Public(), "alice")
	if got := strings.Join(names(w.Rooms), ","); got != "lobby,dev,random" {
		t.Fatalf("room order = %s", got)
	}
}

func TestSubscribedToAllRooms(t *testing.T) {
	h := newHub(t, threeRooms, nil)
	alice, _ := connect(t, h, key.NewNode().Public(), "alice")
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "lobby"})
	alice.recvType(proto.TypeJoined)

	bob, _ := connect(t, h, key.NewNode().Public(), "bob")
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "dev"})
	bob.recvType(proto.TypeJoined)
	bob.send(proto.Frame{Type: proto.TypeSend, Body: "in dev"})

	// Alice gets dev's message although lobby is her active room.
	if m := alice.recvType(proto.TypeMsg).Msg; m.Room != "dev" || m.Body != "in dev" {
		t.Fatalf("alice got %+v", m)
	}
	// Sends go to the active room.
	alice.send(proto.Frame{Type: proto.TypeSend, Body: "in lobby"})
	if m := bob.recvType(proto.TypeMsg).Msg; m.Room == "dev" && m.Body == "in dev" {
		// bob's own message comes back first
		m = bob.recvType(proto.TypeMsg).Msg
		if m.Room != "lobby" {
			t.Fatalf("bob got %+v", m)
		}
	}

	// A new connection's welcome has each room's last message.
	_, w := connect(t, h, key.NewNode().Public(), "carol")
	last := map[string]string{}
	for _, r := range w.Rooms {
		if r.Last != nil {
			last[r.Name] = r.Last.Body
		}
	}
	if last["dev"] != "in dev" || last["lobby"] != "in lobby" || last["random"] != "" {
		t.Fatalf("last messages = %v", last)
	}
}

func TestPresenceOnlineAndHere(t *testing.T) {
	h := newHub(t, threeRooms, nil)
	alice, _ := connect(t, h, key.NewNode().Public(), "alice")
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "lobby"})
	alice.recvType(proto.TypeJoined)

	bob, _ := connect(t, h, key.NewNode().Public(), "bob")
	// Bob is online in every room as soon as he connects...
	alice.recvPresence("dev", func(p proto.Frame) bool { return slices.Contains(p.Users, "bob") && !slices.Contains(p.Here, "bob") })
	// ...and "here" only where he is looking.
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "dev"})
	alice.recvPresence("dev", func(p proto.Frame) bool { return slices.Contains(p.Here, "bob") })
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "lobby"})
	alice.recvPresence("dev", func(p proto.Frame) bool { return !slices.Contains(p.Here, "bob") })
	p := alice.recvPresence("lobby", func(p proto.Frame) bool { return slices.Contains(p.Here, "bob") })
	if !slices.Equal(p.Here, []string{"alice", "bob"}) {
		t.Errorf("lobby here = %v", p.Here)
	}

	alice.send(proto.Frame{Type: proto.TypeWho})
	who := alice.recvType(proto.TypeWho)
	if who.Room != "lobby" || !slices.Equal(who.Users, []string{"alice", "bob"}) || !slices.Equal(who.Here, []string{"alice", "bob"}) {
		t.Errorf("who = %+v", who)
	}

	// Disconnecting removes bob everywhere.
	bob.c.Close()
	alice.recvPresence("random", func(p proto.Frame) bool { return !slices.Contains(p.Users, "bob") })
}

func TestShowActiveRoomOff(t *testing.T) {
	h := newHub(t, "server {\n show_active_room = false\n}\n"+threeRooms, nil)
	alice, w := connect(t, h, key.NewNode().Public(), "alice")
	if w.ShowActive {
		t.Fatal("welcome says show_active")
	}
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "lobby"})
	if j := alice.recvType(proto.TypeJoined); j.Here != nil {
		t.Fatalf("joined has here: %v", j.Here)
	}
	bob, _ := connect(t, h, key.NewNode().Public(), "bob")
	bob.send(proto.Frame{Type: proto.TypeJoin, Room: "lobby"})
	bob.recvType(proto.TypeJoined)
	p := alice.recvPresence("lobby", func(p proto.Frame) bool { return slices.Contains(p.Users, "bob") })
	if p.Here != nil {
		t.Fatalf("presence leaks the active room: %+v", p)
	}
	alice.send(proto.Frame{Type: proto.TypeWho})
	if who := alice.recvType(proto.TypeWho); who.Here != nil {
		t.Fatalf("who leaks the active room: %+v", who)
	}
}

// Messages posted while a client opens a room must appear exactly once:
// either in the joined history or as a live message after it.
func TestJoinHistoryNoGapsNoDuplicates(t *testing.T) {
	h := newHub(t, `
server {
  history_on_join     = 1000
  messages_per_second = 100000
  burst               = 100000
}
room "busy" {}
room "other" {}
`, nil)
	writer, _ := connect(t, h, key.NewNode().Public(), "writer")
	writer.send(proto.Frame{Type: proto.TypeJoin, Room: "busy"})
	writer.recvType(proto.TypeJoined)

	reader, _ := connect(t, h, key.NewNode().Public(), "reader")
	// Read continuously, like a real client: a client that stops reading
	// fills its queue and is dropped as too slow.
	frames := make(chan proto.Frame, 100000)
	go func() {
		defer close(frames)
		for {
			f, err := reader.dec.Decode()
			if err != nil {
				return
			}
			frames <- f
		}
	}()
	const total = 300
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range total {
			writer.enc.Encode(proto.Frame{Type: proto.TypeSend, Body: fmt.Sprint(i)})
		}
	}()
	go func() { // drain the writer's own copies
		for {
			if _, err := writer.dec.Decode(); err != nil {
				return
			}
		}
	}()
	// Switch rooms while messages are flowing.
	for i := 0; i < 20; i++ {
		reader.send(proto.Frame{Type: proto.TypeJoin, Room: "other"})
		reader.send(proto.Frame{Type: proto.TypeJoin, Room: "busy"})
	}
	wg.Wait()

	// Replay what the reader saw as a client would: each joined of "busy"
	// resets the view to its history; live messages append.
	var view []uint64
	timeout := time.After(10 * time.Second)
	for len(view) < total {
		var f proto.Frame
		select {
		case fr, ok := <-frames:
			if !ok {
				t.Fatalf("reader disconnected after %d messages", len(view))
			}
			f = fr
		case <-timeout:
			t.Fatalf("timed out with %d of %d messages", len(view), total)
		}
		switch {
		case f.Type == proto.TypeJoined && f.Room == "busy":
			view = view[:0]
			for _, m := range f.History {
				view = append(view, m.ID)
			}
		case f.Type == proto.TypeMsg && f.Msg.Room == "busy":
			view = append(view, f.Msg.ID)
		}
	}
	for i, id := range view {
		if id != uint64(i+1) {
			t.Fatalf("message %d has ID %d: gap or duplicate in %v", i, id, view)
		}
	}
}

func TestReloadGrantsAccess(t *testing.T) {
	ka := key.NewNode().Public()
	base := `
user "alice" { key = "` + ka.String() + `" }
room "lobby" {}
room "team" {
  access  = "invite"
  members = []
}
`
	h := newHub(t, base, nil)
	alice, w := connect(t, h, ka, "alice")
	for _, r := range w.Rooms {
		if r.Name == "team" && r.Allowed {
			t.Fatal("team allowed before reload")
		}
	}
	cfg, err := config.Parse([]byte(strings.Replace(base, "members = []", `members = ["alice"]`, 1)), "t.hcl")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	rooms := alice.recvType(proto.TypeRooms)
	allowed := false
	for _, r := range rooms.Rooms {
		allowed = allowed || (r.Name == "team" && r.Allowed)
	}
	if !allowed {
		t.Fatalf("team not allowed after reload: %+v", rooms.Rooms)
	}
	alice.send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
	if j := alice.recvType(proto.TypeJoined); j.Room != "team" {
		t.Fatalf("joined %+v", j)
	}
}
