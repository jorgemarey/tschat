package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorgemarey/tschat/internal/notify"
	"github.com/jorgemarey/tschat/internal/proto"
)

func drain(m *model) []proto.Frame {
	var out []proto.Frame
	for {
		select {
		case f := <-m.outbox:
			out = append(out, f)
		default:
			return out
		}
	}
}

func lastJoin(t *testing.T, m *model) string {
	t.Helper()
	room := ""
	for _, f := range drain(m) {
		if f.Type == proto.TypeJoin {
			room = f.Room
		}
	}
	return room
}

func hubMsg(room, from, body string) frameMsg {
	return frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: &proto.Message{Room: room, From: from, Body: body, TS: time.Now()}}}
}

// multiRoom returns a connected hub model with lobby, dev and random
// (secret is not allowed), showing lobby.
func multiRoom(t *testing.T, width int, roomFlag string) *model {
	t.Helper()
	m := newModel(Options{Mode: ModeHub, User: "me", Room: roomFlag}, func() {})
	m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
	m.state = stHandshake
	m.Update(frameMsg{proto.Frame{Type: proto.TypeWelcome, ShowActive: true, Rooms: []proto.RoomInfo{
		{Name: "lobby", Allowed: true, Access: "open", Storage: "ephemeral"},
		{Name: "secret", Allowed: false, Access: "invite"},
		{Name: "dev", Allowed: true, Access: "open", Storage: "persistent",
			Last: &proto.Message{Room: "dev", From: "bob", Body: "build is green", TS: time.Now()}},
		{Name: "random", Allowed: true, Access: "open", Storage: "ephemeral"},
	}}})
	first := lastJoin(t, m)
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: first, Users: []string{"me", "bob"}, Here: []string{"me"}}})
	if m.state != stChat {
		t.Fatalf("state %v", m.state)
	}
	return m
}

func TestOpensFirstAllowedRoom(t *testing.T) {
	m := multiRoom(t, 100, "")
	if m.room != "lobby" {
		t.Fatalf("opened %q", m.room)
	}
	if got := strings.Join(m.allowedRooms(), ","); got != "lobby,dev,random" {
		t.Errorf("sidebar rooms = %s (secret must not be listed)", got)
	}
	// -r picks a room; an unknown one falls back with a note.
	if m := multiRoom(t, 100, "dev"); m.room != "dev" {
		t.Errorf("-r dev opened %q", m.room)
	}
	m = multiRoom(t, 100, "secret")
	if m.room != "lobby" || !strings.Contains(screen(m), "no room #secret") {
		t.Errorf("-r secret: room %q\n%s", m.room, screen(m))
	}
}

func TestSidebarRendering(t *testing.T) {
	m := multiRoom(t, 100, "")
	m.Update(hubMsg("random", "carol", "lol"))
	m.Update(hubMsg("random", "carol", "second"))
	m.Update(frameMsg{proto.Frame{Type: proto.TypePresence, Room: "dev", Users: []string{"me", "bob", "carol"}, Here: []string{"bob", "carol"}}})
	s := screen(m)
	for _, want := range []string{"Rooms", "▌1 #lobby", "2 #dev", "3 #random", "👤2 bob: build", "carol: second", "alt+↑↓ rooms"} {
		if !strings.Contains(s, want) {
			t.Errorf("sidebar lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "secret") {
		t.Errorf("sidebar shows a room without access:\n%s", s)
	}
	if m.roomStates["random"].unread != 2 {
		t.Errorf("random unread = %d", m.roomStates["random"].unread)
	}
	// Every line fits the window.
	for _, l := range strings.Split(s, "\n") {
		if w := len([]rune(l)); w > 100+2 { // emoji may count as 1 rune but 2 cells
			t.Errorf("line too wide (%d): %q", w, l)
		}
	}
}

func TestSwitchingRooms(t *testing.T) {
	m := multiRoom(t, 100, "")
	m.Update(hubMsg("lobby", "bob", "hello lobby"))

	// alt+↓ goes to dev and asks the hub for its history.
	m.Update(tea.KeyMsg{Type: tea.KeyDown, Alt: true})
	if m.room != "dev" || lastJoin(t, m) != "dev" {
		t.Fatalf("alt+↓ → %q", m.room)
	}
	if !strings.Contains(screen(m), "loading #dev") {
		t.Errorf("no loading note:\n%s", screen(m))
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "dev", Users: []string{"me", "bob"}, Here: []string{"me", "bob"},
		History: []proto.Message{{Room: "dev", From: "bob", Body: "build is green", TS: time.Now()}}}})
	if s := screen(m); !strings.Contains(s, "build is green") || !strings.Contains(s, "here: bob, me") && !strings.Contains(s, "here: me, bob") {
		t.Errorf("dev not shown:\n%s", s)
	}

	// Messages for the room in the background update it, not the view.
	m.Update(hubMsg("lobby", "carol", "while you were away"))
	if strings.Contains(screen(m), "while you were away") && !strings.Contains(screen(m), "carol: while you were") {
		t.Error("lobby message shown in dev's conversation")
	}
	if m.roomStates["lobby"].unread != 1 {
		t.Errorf("lobby unread = %d", m.roomStates["lobby"].unread)
	}

	// alt+1 jumps back: the cached conversation shows at once, with the
	// background message, and the unread count is cleared.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}, Alt: true})
	if m.room != "lobby" || lastJoin(t, m) != "lobby" {
		t.Fatalf("alt+1 → %q", m.room)
	}
	if s := screen(m); !strings.Contains(s, "hello lobby") || !strings.Contains(s, "while you were away") {
		t.Errorf("cached lobby conversation missing:\n%s", s)
	}
	if m.roomStates["lobby"].unread != 0 {
		t.Error("unread not cleared")
	}

	// /join works too; unknown rooms are refused locally.
	typeText(m, "/join #random")
	press(m, tea.KeyEnter)
	if m.room != "random" {
		t.Errorf("/join → %q", m.room)
	}
	typeText(m, "/join secret")
	press(m, tea.KeyEnter)
	if m.room != "random" || !strings.Contains(screen(m), "no room #secret") {
		t.Errorf("/join secret: %q\n%s", m.room, screen(m))
	}
	// alt+↑ wraps around.
	m.Update(tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	if m.room != "dev" {
		t.Errorf("alt+↑ from random → %q", m.room)
	}
}

func TestSendGoesToActiveRoomHubDecides(t *testing.T) {
	m := multiRoom(t, 100, "")
	m.Update(tea.KeyMsg{Type: tea.KeyDown, Alt: true}) // dev
	drain(m)
	typeText(m, "hi dev")
	press(m, tea.KeyEnter)
	f := <-m.outbox
	if f.Type != proto.TypeSend || f.Body != "hi dev" {
		t.Fatalf("sent %+v", f)
	}
}

func TestSidebarToggleAndNarrow(t *testing.T) {
	m := multiRoom(t, 100, "")
	if !m.sidebarVisible() {
		t.Fatal("sidebar hidden on a wide terminal")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	if m.sidebarVisible() || strings.Contains(screen(m), "alt+↑↓ rooms") {
		t.Fatal("ctrl+b did not hide the sidebar")
	}
	m.Update(hubMsg("random", "carol", "psst"))
	if !strings.Contains(screen(m), "1 unread in other rooms") {
		t.Errorf("hidden sidebar: no unread hint in the header:\n%s", screen(m))
	}
	typeText(m, "/sidebar")
	press(m, tea.KeyEnter)
	if !m.sidebarVisible() {
		t.Fatal("/sidebar did not show it again")
	}

	// Narrow terminals hide it by default, but it can be forced open.
	n := multiRoom(t, 60, "")
	if n.sidebarVisible() {
		t.Fatal("sidebar shown on a 60-column terminal")
	}
	n.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	if !n.sidebarVisible() {
		t.Fatal("ctrl+b did not force the sidebar open")
	}

	// p2p has no sidebar.
	p := newModel(Options{Mode: ModeP2P, User: "me"}, func() {})
	p.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	if p.sidebarVisible() {
		t.Fatal("sidebar in p2p")
	}
}

func TestMuteAndNotifications(t *testing.T) {
	var buf bytes.Buffer
	n, _ := notify.New(notify.ModeOSC9, &buf, func(string) string { return "" })
	m := multiRoom(t, 100, "")
	m.o.Notifier = n
	m.Update(tea.BlurMsg{})

	m.Update(hubMsg("dev", "bob", "ping"))
	if !strings.Contains(buf.String(), "bob in #dev") {
		t.Fatalf("no notification for a background room: %q", buf.String())
	}
	buf.Reset()
	typeText(m, "/mute dev")
	press(m, tea.KeyEnter)
	m.Update(hubMsg("dev", "bob", "ping again"))
	if buf.Len() != 0 {
		t.Fatalf("muted room notified: %q", buf.String())
	}
	if m.roomStates["dev"].unread != 2 || !strings.Contains(screen(m), "🔕2") {
		t.Errorf("muted room should still count unread:\n%s", screen(m))
	}
	// Muted rooms don't count in the header hint.
	m.sidebarOn = false
	if strings.Contains(screen(m), "unread in other rooms") {
		t.Error("muted unread counted in the header")
	}
	typeText(m, "/mute dev")
	press(m, tea.KeyEnter)
	m.Update(hubMsg("dev", "bob", "back"))
	if buf.Len() == 0 {
		t.Fatal("unmuted room did not notify")
	}
}

func TestRoomAccessChanges(t *testing.T) {
	m := multiRoom(t, 100, "dev")
	drain(m)
	// Losing the active room moves to the first remaining one.
	m.Update(frameMsg{proto.ErrorFrame(proto.CodeRemoved, `you no longer have access to room "dev"`)})
	if m.room != "lobby" || lastJoin(t, m) != "lobby" {
		t.Fatalf("after removal: room %q", m.room)
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeRooms, Rooms: []proto.RoomInfo{
		{Name: "lobby", Allowed: true}, {Name: "dev", Allowed: false}, {Name: "random", Allowed: true}, {Name: "secret", Allowed: true},
	}}})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "lobby"}})
	s := screen(m)
	if !strings.Contains(s, "no longer have access") {
		t.Errorf("removal note missing:\n%s", s)
	}
	if got := strings.Join(m.allowedRooms(), ","); got != "lobby,random,secret" {
		t.Errorf("rooms after update = %s", got)
	}
	// Losing every room ends the session.
	m.Update(frameMsg{proto.Frame{Type: proto.TypeRooms, Rooms: []proto.RoomInfo{{Name: "lobby", Allowed: true}}}})
	m.Update(frameMsg{proto.ErrorFrame(proto.CodeRemoved, "room \"lobby\" was removed")})
	if m.state != stEnded {
		t.Errorf("state %v after losing the last room", m.state)
	}
}

func TestSidebarClick(t *testing.T) {
	m := multiRoom(t, 100, "")
	screen(m) // render once to record the sidebar rows
	// Line 0 is the header, 1 the "Rooms" title; dev's rows are 4 and 5.
	m.Update(tea.MouseMsg{X: 5, Y: 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.room != "dev" {
		t.Fatalf("click → %q", m.room)
	}
	// Clicks in the conversation don't switch rooms.
	m.Update(tea.MouseMsg{X: 60, Y: 6, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.room != "dev" {
		t.Fatalf("click in the chat switched to %q", m.room)
	}
}

func TestNoAllowedRooms(t *testing.T) {
	m := newModel(Options{Mode: ModeHub, User: "me"}, func() {})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.state = stHandshake
	m.Update(frameMsg{proto.Frame{Type: proto.TypeWelcome, Rooms: []proto.RoomInfo{{Name: "secret", Allowed: false}}}})
	if m.state != stEnded || !strings.Contains(screen(m), "don't have access to any room") {
		t.Fatalf("state %v:\n%s", m.state, screen(m))
	}
}

// The sidebar border stays in one column, whatever the previews contain.
func TestSidebarBorderAligned(t *testing.T) {
	m := multiRoom(t, 100, "")
	m.Update(frameMsg{proto.Frame{Type: proto.TypePresence, Room: "dev", Users: []string{"me", "bob"}, Here: []string{"bob"}}})
	m.Update(hubMsg("random", "carol", "wide 🎉🎉🎉 emoji and a very long preview line indeed"))
	for i, l := range m.sidebarLines(20) {
		if w := ansi.StringWidth(l); w != sidebarWidth {
			t.Errorf("sidebar line %d is %d columns, want %d: %q", i, w, sidebarWidth, ansi.Strip(l))
		}
	}
}
