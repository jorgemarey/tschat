package tui

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/proto"
)

var t0 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func msgN(id uint64, body string) proto.Message {
	return proto.Message{ID: id, Room: "general", From: "bob", Body: body, TS: t0.Add(time.Duration(id) * time.Second)}
}

// fakeHub is the far end of a pipe the model "reconnects" to.
type fakeHub struct {
	t   *testing.T
	dec *proto.Decoder
	nc  net.Conn
}

func (h *fakeHub) recv() proto.Frame {
	h.t.Helper()
	h.nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	f, err := h.dec.Decode()
	if err != nil {
		h.t.Fatalf("fake hub recv: %v", err)
	}
	return f
}

// reconnectable returns a chat model in #general that has seen messages
// 1 and 2, and whose Connect hands out pipes to fake hubs.
func reconnectable(t *testing.T) (*model, chan *fakeHub) {
	t.Helper()
	m := chatModel(t, false)
	m.o.ReconnectMax = 5 * time.Minute
	hubs := make(chan *fakeHub, 4)
	m.o.Connect = func(ctx context.Context, report func(Status)) (Session, error) {
		a, b := net.Pipe()
		hubs <- &fakeHub{t: t, dec: proto.NewDecoder(b, 0), nc: b}
		t.Cleanup(func() { a.Close(); b.Close() })
		return Session{Conn: client.NewConn(a)}, nil
	}
	for _, id := range []uint64{1, 2} {
		msg := msgN(id, "before "+string(rune('0'+id)))
		m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: &msg}})
	}
	return m, hubs
}

// goBack runs the reconnection: retry, dial, hello, welcome, join.
func goBack(t *testing.T, m *model, hubs chan *fakeHub, welcome proto.Frame) *fakeHub {
	t.Helper()
	cmd := m.handleReconnect(retryMsg{m.retryGen})
	if cmd == nil || !m.dialing {
		t.Fatal("retry did not dial")
	}
	m.Update(cmd())
	h := <-hubs
	if f := h.recv(); f.Type != proto.TypeHello || f.User != "me" {
		t.Fatalf("first frame on the new connection: %+v", f)
	}
	if !m.offline {
		t.Fatal("back online before the hub's welcome")
	}
	welcome.Type = proto.TypeWelcome
	m.Update(frameMsg{welcome})
	if m.offline {
		t.Fatal("still offline after the welcome")
	}
	return h
}

func countBodies(m *model, body string) int {
	n := 0
	for _, e := range m.entries {
		if e.body == body {
			n++
		}
	}
	return n
}

func TestReconnect(t *testing.T) {
	m, hubs := reconnectable(t)

	m.Update(connLostMsg{nil, client.ErrSilent})
	if !m.offline || m.state != stChat {
		t.Fatalf("offline=%v state=%v; want offline and still chatting", m.offline, m.state)
	}
	s := screen(m)
	if !strings.Contains(s, "disconnected · retrying in 1s") || !strings.Contains(s, "reconnecting…") {
		t.Fatalf("screen:\n%s", s)
	}

	// Messages are refused and stay in the input; local commands work.
	typeText(m, "hello?")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.input.Value() != "hello?" || !strings.Contains(screen(m), "not connected") {
		t.Fatalf("input %q, screen:\n%s", m.input.Value(), screen(m))
	}
	if f := drain(m); len(f) != 0 {
		t.Fatalf("sent while offline: %+v", f)
	}
	m.input.Reset()
	typeText(m, "/who")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if f := drain(m); len(f) != 0 {
		t.Fatalf("/who sent while offline: %+v", f)
	}

	// A failed attempt waits longer.
	m.retryGen++
	m.dialing = true
	m.Update(redialedMsg{err: errors.New("timed out")})
	if m.attempt != 2 || !strings.Contains(screen(m), "timed out") {
		t.Fatalf("attempt %d, screen:\n%s", m.attempt, screen(m))
	}

	// Back: the room is joined again and the history merged without
	// duplicating messages 1 and 2.
	h := goBack(t, m, hubs, proto.Frame{Heartbeat: 15, Rooms: []proto.RoomInfo{{Name: "general", Allowed: true, Access: "open"}}})
	if f := h.recv(); f.Type != proto.TypeJoin || f.Room != "general" {
		t.Fatalf("after welcome: %+v", f)
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "general", Users: []string{"me"},
		History: []proto.Message{msgN(1, "before 1"), msgN(2, "before 2"), msgN(3, "while away")}}})
	if countBodies(m, "before 1") != 1 || countBodies(m, "before 2") != 1 || countBodies(m, "while away") != 1 {
		t.Fatalf("history not merged:\n%s", screen(m))
	}
	s = screen(m)
	if !strings.Contains(s, "reconnected") || strings.Contains(s, "may be missing") || strings.Contains(s, "disconnected") {
		t.Fatalf("screen:\n%s", s)
	}

	// Sending works again, and the heartbeat pings this connection.
	typeText(m, "back")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if f := h.recv(); f.Type != proto.TypeSend || f.Body != "back" {
		t.Fatalf("sent %+v", f)
	}
	m.Update(pingMsg{m.conn, 15 * time.Second})
	if f := h.recv(); f.Type != proto.TypePing {
		t.Fatalf("ping: %+v", f)
	}
}

func TestReconnectGapAndLostRoom(t *testing.T) {
	m, hubs := reconnectable(t)
	m.Update(connLostMsg{nil, io.EOF})

	// The hub no longer lets us into #general but has #other.
	h := goBack(t, m, hubs, proto.Frame{Rooms: []proto.RoomInfo{{Name: "other", Allowed: true, Access: "open"}}})
	if f := h.recv(); f.Type != proto.TypeJoin || f.Room != "other" {
		t.Fatalf("after welcome: %+v", f)
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "other"}})
	if s := screen(m); !strings.Contains(s, "no longer have access to #general") || m.room != "other" {
		t.Fatalf("room %q, screen:\n%s", m.room, s)
	}

	// Another drop; this time history starts after our newest message.
	m.Update(connLostMsg{m.conn, io.EOF})
	m.switchRoom("other")
	m.roomStates["other"].entries = append(m.roomStates["other"].entries, m.roomEntry(msgN(2, "old")))
	m.entries = m.roomStates["other"].entries
	h = goBack(t, m, hubs, proto.Frame{Rooms: []proto.RoomInfo{{Name: "other", Allowed: true, Access: "open"}}})
	h.recv()
	far := msgN(90, "much later")
	far.Room = "other"
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "other", History: []proto.Message{far}}})
	if s := screen(m); !strings.Contains(s, "may be missing") {
		t.Fatalf("no gap note:\n%s", s)
	}
}

func TestReconnectRefusedAndDisabled(t *testing.T) {
	// The hub refuses us on reconnect: stop retrying.
	m, hubs := reconnectable(t)
	m.Update(connLostMsg{nil, io.EOF})
	m.Update(m.handleReconnect(retryMsg{m.retryGen})())
	(<-hubs).recv()
	m.Update(frameMsg{proto.ErrorFrame(proto.CodeForbidden, "not allowed")})
	if m.state != stEnded || !strings.Contains(screen(m), "server refused: not allowed") {
		t.Fatalf("state %v, screen:\n%s", m.state, screen(m))
	}

	// --reconnect-max off: the chat ends as before.
	m = chatModel(t, false)
	m.Update(connLostMsg{nil, io.EOF})
	if m.state != stEnded || m.offline {
		t.Fatalf("state %v offline %v", m.state, m.offline)
	}
}

func TestBackoff(t *testing.T) {
	max := 5 * time.Minute
	for n, want := range map[int]time.Duration{1: time.Second, 4: 8 * time.Second, 8: 128 * time.Second} {
		got := backoff(n, max)
		if got < want*8/10 || got > want*12/10 {
			t.Errorf("backoff(%d) = %v, want about %v", n, got, want)
		}
	}
	for _, n := range []int{10, 11, 50} {
		if got := backoff(n, max); got != max {
			t.Errorf("backoff(%d) = %v, want %v", n, got, max)
		}
	}
	if got := backoff(3, 3*time.Second); got != 3*time.Second {
		t.Errorf("small max: %v", got)
	}
}
