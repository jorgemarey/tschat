package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/notify"
	"github.com/jorgemarey/tschat/internal/proto"
)

func TestHelpOverlay(t *testing.T) {
	m := chatModel(t, false)
	typeText(m, "/help")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s := screen(m)
	for _, want := range []string{"Commands", "/join <room>", "/send <path>", "/get <n>", "/mouse", "/quit", "Keys", "ctrl+j", "esc to close"} {
		if !strings.Contains(s, want) {
			t.Errorf("help is missing %q:\n%s", want, s)
		}
	}
	select {
	case f := <-m.outbox:
		t.Fatalf("/help was sent: %+v", f)
	default:
	}
	// Typing while the help is open does nothing; esc closes it.
	typeText(m, "x")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.showHelp || m.input.Value() != "" {
		t.Fatalf("help still open or input changed: %v %q", m.showHelp, m.input.Value())
	}

	// p2p help has no room commands.
	p := newModel(Options{Mode: ModeP2P, User: "me"}, func() {})
	p.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	p.showHelp = true
	if s := screen(p); strings.Contains(s, "/join") || !strings.Contains(s, "/send") {
		t.Errorf("p2p help:\n%s", s)
	}

	// The picker opens it with '?'.
	q := newModel(Options{Mode: ModeHub, User: "me"}, func() {})
	q.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	q.state = stPicking
	q.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	if !q.showHelp {
		t.Error("? in the picker did not open help")
	}
}

func fileMsg(from, name string, size int64) proto.Message {
	return proto.Message{Room: "general", From: from, TS: time.Now(),
		File: &proto.FileInfo{ID: files.NewID(), Name: name, Size: size, SHA256: strings.Repeat("a", 64)}}
}

func TestAttachmentBubbles(t *testing.T) {
	m := chatModel(t, false)
	m.o.MaxAttachment = 10 << 20
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("bob", "report.pdf", 2_300_000))}})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("bob", "../../evil\x1b.sh", 100))}})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("bob", "huge.iso", 50<<20))}})
	s := screen(m)
	for _, want := range []string{"📎 report.pdf", "2.3 MB · /get 1", "📎 evil.sh", "/get 2", "huge.iso", "over your size limit"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "../") {
		t.Errorf("unsanitized name shown:\n%s", s)
	}

	// /get on a too-large file is refused locally.
	typeText(m, "/get 3")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(screen(m), "over your size limit") || m.atts[3].state != attIdle {
		t.Error("too-large /get was not refused")
	}
	typeText(m, "/get 9")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(screen(m), "no file #9") {
		t.Error("unknown /get not reported")
	}

	// Progress and completion update the bubble.
	a := m.atts[1]
	a.state = attDownloading
	m.Update(progressMsg{fileID: a.info.ID, done: 1_150_000})
	if !strings.Contains(screen(m), "↓ 50% of 2.3 MB") {
		t.Errorf("progress not shown:\n%s", screen(m))
	}
	m.Update(transferDoneMsg{fileID: a.info.ID, path: "/tmp/dl/report.pdf"})
	if !strings.Contains(screen(m), "✓ saved to /tmp/dl/report.pdf") {
		t.Errorf("saved state not shown:\n%s", screen(m))
	}
}

func ptr[T any](v T) *T { return &v }

func TestAttachmentDisabledRoom(t *testing.T) {
	m := chatModel(t, false) // the fixture room has attachments off
	typeText(m, "/send /etc/hostname")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(screen(m), "attachments are disabled in #general") || len(m.uploads) != 0 {
		t.Errorf("upload to a room without attachments:\n%s", screen(m))
	}
}

func TestNotifications(t *testing.T) {
	var buf bytes.Buffer
	n, err := notify.New(notify.ModeOSC9, &buf, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	m := chatModel(t, false)
	m.o.Notifier = n

	incoming(m, "bob", "secret plans")
	if buf.Len() != 0 {
		t.Fatalf("notified while focused: %q", buf.String())
	}
	m.Update(tea.BlurMsg{})
	incoming(m, "bob", "secret plans")
	got := buf.String()
	if !strings.Contains(got, "tschat · bob in #general: new message") || strings.Contains(got, "secret") {
		t.Fatalf("notification = %q (preview must be off by default)", got)
	}
	buf.Reset()
	incoming(m, "me", "my own message")
	if buf.Len() != 0 {
		t.Fatalf("notified for own message: %q", buf.String())
	}
	m.o.NotifyPreview = true
	incoming(m, "bob", "lunch?")
	if !strings.Contains(buf.String(), "bob in #general: lunch?") {
		t.Fatalf("preview notification = %q", buf.String())
	}
	buf.Reset()
	m.Update(tea.FocusMsg{})
	incoming(m, "bob", "back")
	if buf.Len() != 0 {
		t.Fatal("notified after focus returned")
	}
	m.o.NotifyAlways = true
	incoming(m, "bob", "always")
	if buf.Len() == 0 {
		t.Fatal("NotifyAlways did not notify while focused")
	}
	// History on join never notifies.
	buf.Reset()
	m.Update(tea.BlurMsg{})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeJoined, Room: "general", History: []proto.Message{{From: "bob", Body: "old", TS: time.Now()}}}})
	if buf.Len() != 0 {
		t.Fatalf("history notified: %q", buf.String())
	}
}

func TestParsePathArg(t *testing.T) {
	home, _ := os.UserHomeDir()
	for in, want := range map[string]string{
		"/tmp/a.txt":                "/tmp/a.txt",
		"  '/tmp/my file.pdf'  ":    "/tmp/my file.pdf",
		`"/tmp/my file.pdf"`:        "/tmp/my file.pdf",
		`/tmp/my\ file.pdf`:         "/tmp/my file.pdf",
		"file:///tmp/my%20file.pdf": "/tmp/my file.pdf",
		"~/notes.md":                filepath.Join(home, "notes.md"),
	} {
		if got := parsePathArg(in); got != want {
			t.Errorf("parsePathArg(%q) = %q, want %q", in, got, want)
		}
	}
}
