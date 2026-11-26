package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorgemarey/tschat/internal/proto"
)

// chatModel returns a hub-mode model that has joined #general.
func chatModel(t *testing.T, mouse bool) *model {
	t.Helper()
	m := newModel(Options{Mode: ModeHub, User: "me", Mouse: mouse}, func() {})
	m.sidebarOn = false // these tests are about the conversation; see rooms_test.go
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	m.state = stHandshake
	m.Update(frameMsg{proto.Frame{Type: proto.TypeWelcome, Rooms: []proto.RoomInfo{{Name: "general", Allowed: true, Access: "open", Storage: "ephemeral"}}}})
	if f := <-m.outbox; f.Type != proto.TypeJoin || f.Room != "general" {
		t.Fatalf("after welcome the client sent %+v, want join general", f)
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "general", Users: []string{"me", "bob"}}})
	if m.state != stChat {
		t.Fatalf("state = %v, want chat", m.state)
	}
	return m
}

func screen(m *model) string { return ansi.Strip(m.View()) }

func typeText(m *model, s string) {
	for _, r := range s {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func incoming(m *model, from, body string) {
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: &proto.Message{Room: "general", From: from, Body: body, TS: time.Now()}}})
}

func TestModelSendAndMultiline(t *testing.T) {
	m := chatModel(t, false)
	typeText(m, "first line")
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlJ})
	typeText(m, "second line")
	if got := m.input.LineCount(); got != 2 {
		t.Fatalf("input lines = %d, want 2", got)
	}
	if m.vp.Height != 20-2-2 {
		t.Errorf("viewport height = %d, want %d (input grew to 2 lines)", m.vp.Height, 16)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	select {
	case f := <-m.outbox:
		if f.Type != proto.TypeSend || f.Body != "first line\nsecond line" {
			t.Fatalf("sent %+v", f)
		}
	default:
		t.Fatal("nothing sent")
	}
	if m.input.Value() != "" || m.vp.Height != 20-2-1 {
		t.Errorf("input not reset: %q, vp height %d", m.input.Value(), m.vp.Height)
	}

	// The server echoes it back; it renders as an own (right-aligned) bubble.
	incoming(m, "me", "first line\nsecond line")
	incoming(m, "bob", "got it")
	s := screen(m)
	if !strings.Contains(s, "second line") || !strings.Contains(s, "│ bob") || !strings.Contains(s, "── Today ──") {
		t.Fatalf("screen:\n%s", s)
	}
}

func TestModelNewMessagesIndicator(t *testing.T) {
	m := chatModel(t, false)
	for i := range 30 {
		incoming(m, "bob", fmt.Sprintf("message %d", i))
	}
	if !m.vp.AtBottom() {
		t.Fatal("should follow new messages while at the bottom")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	if m.vp.AtBottom() {
		t.Fatal("PgUp did not scroll")
	}
	incoming(m, "bob", "new one")
	incoming(m, "bob", "another")
	if s := screen(m); !strings.Contains(s, "↓ 2 new messages") {
		t.Fatalf("missing indicator:\n%s", s)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnd}) // input is empty
	if s := screen(m); strings.Contains(s, "new message") || !m.vp.AtBottom() {
		t.Fatalf("End should jump to bottom and clear the indicator:\n%s", s)
	}
	// Up/Down move the cursor in the input when it has text, not the view.
	typeText(m, "draft")
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if !m.vp.AtBottom() {
		t.Error("↑ with text in the input scrolled the conversation")
	}
}

func TestModelMouseToggle(t *testing.T) {
	m := chatModel(t, false)
	typeText(m, "/mouse")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.mouse || cmd == nil {
		t.Fatal("/mouse did not enable the mouse")
	}
	if fmt.Sprintf("%T", cmd()) != fmt.Sprintf("%T", tea.EnableMouseCellMotion()) {
		t.Errorf("enable cmd = %T", cmd())
	}
	typeText(m, "/mouse")
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mouse || cmd == nil || fmt.Sprintf("%T", cmd()) != fmt.Sprintf("%T", tea.DisableMouse()) {
		t.Fatal("/mouse did not disable the mouse")
	}
	select {
	case f := <-m.outbox:
		t.Fatalf("/mouse was sent to the server: %+v", f)
	default:
	}
	// Wheel scrolling goes to the viewport.
	for i := range 30 {
		incoming(m, "bob", fmt.Sprintf("m%d", i))
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.vp.AtBottom() {
		t.Error("wheel did not scroll")
	}
}
