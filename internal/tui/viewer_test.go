package tui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	img.Set(0, 0, color.White)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// run executes cmd and feeds the resulting messages back into the model,
// following any commands they return.
func run(m *model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			run(m, c)
		}
	default:
		_, next := m.Update(msg)
		run(m, next)
	}
}

func viewerModel(t *testing.T, supported bool) (*model, *bytes.Buffer) {
	t.Helper()
	m := chatModel(t, false)
	var out bytes.Buffer
	m.o.Images = supported
	m.o.Out = &out
	m.o.CellSize = func() (int, int) { return 10, 20 }
	return m, &out
}

// addImage adds a received image message whose bytes are already cached,
// so viewing needs no network.
func addImage(m *model, from, name string, data []byte) *attachment {
	sum := sha256.Sum256(data)
	msg := proto.Message{Room: "general", From: from, TS: time.Now(),
		File: &proto.FileInfo{ID: files.NewID(), Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: &msg}})
	a := m.attByID[msg.File.ID]
	m.cacheData(a, data)
	return a
}

func enter(m *model, line string) tea.Cmd {
	typeText(m, line)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	return cmd
}

func TestImageHintWithoutKitty(t *testing.T) {
	m, out := viewerModel(t, false)
	addImage(m, "bob", "beach.jpg", pngBytes(t, 40, 30))
	if s := screen(m); !strings.Contains(s, "image ·") || !strings.Contains(s, "/get 1 to download") || strings.Contains(s, "/view") {
		t.Fatalf("bubble:\n%s", s)
	}
	run(m, enter(m, "/view 1"))
	if m.viewer != nil || !strings.Contains(screen(m), "can't display images") {
		t.Fatalf("/view without kitty:\n%s", screen(m))
	}
	if out.Len() != 0 {
		t.Fatalf("wrote to the terminal: %q", out.String())
	}
}

func TestViewerShowsAndClears(t *testing.T) {
	m, out := viewerModel(t, true)
	addImage(m, "bob", "beach.png", pngBytes(t, 400, 300))
	if s := screen(m); !strings.Contains(s, "/view 1 · /get 1") {
		t.Fatalf("bubble:\n%s", s)
	}
	run(m, enter(m, "/view 1"))
	if m.viewer == nil || m.viewer.img == nil || !m.viewer.placed {
		t.Fatalf("viewer not showing: %+v", m.viewer)
	}
	s := screen(m)
	for _, want := range []string{"beach.png", "400×300", "from bob", "1/1", "esc back to chat"} {
		if !strings.Contains(s, want) {
			t.Errorf("viewer screen lacks %q:\n%s", want, s)
		}
	}
	// 80×20 window: area 78×18 cells of 10×20 px → 400×300 fits as 40×15 cells,
	// centered: row 2+(18-15)/2 = 3, col 1+(80-40)/2 = 21.
	o := out.String()
	for _, want := range []string{"\x1b7\x1b[3;21H", "a=T,f=100,q=2,C=1", "c=40,r=15", "\x1b8"} {
		if !strings.Contains(o, want) {
			t.Errorf("terminal output lacks %q", want)
		}
	}
	out.Reset()
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.viewer != nil || !strings.Contains(out.String(), "a=d,d=I") {
		t.Fatalf("esc did not close and delete: viewer=%v out=%q", m.viewer, out.String())
	}
	if !strings.Contains(screen(m), "beach.png") || strings.Contains(screen(m), "esc back to chat") {
		t.Errorf("not back in the chat:\n%s", screen(m))
	}
}

func TestViewerNavigationAndResize(t *testing.T) {
	m, out := viewerModel(t, true)
	addImage(m, "bob", "one.png", pngBytes(t, 100, 100))
	incoming(m, "bob", "a text message in between")
	addImage(m, "carol", "two.png", pngBytes(t, 200, 100))
	run(m, enter(m, "/view 1"))
	out.Reset()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	run(m, cmd)
	if m.viewer == nil || m.viewer.att.info.Name != "two.png" || !strings.Contains(screen(m), "2/2") || !strings.Contains(screen(m), "from carol") {
		t.Fatalf("→ did not move to the next image:\n%s", screen(m))
	}
	if !strings.Contains(out.String(), "a=d,d=I") || !strings.Contains(out.String(), "a=T") {
		t.Error("switching images did not replace the drawn image")
	}
	// At the end, → stays.
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	run(m, cmd)
	if m.viewer.att.info.Name != "two.png" {
		t.Error("moved past the last image")
	}
	out.Reset()
	_, cmd = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	run(m, cmd)
	if o := out.String(); !strings.Contains(o, "a=d,d=I") || !strings.Contains(o, "a=T") {
		t.Errorf("resize did not redraw: %q", o)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.viewer != nil {
		t.Error("q did not close the viewer")
	}
}

func TestViewerRejectsBadContent(t *testing.T) {
	m, out := viewerModel(t, true)
	addImage(m, "bob", "fake.png", []byte("%PDF-1.7 definitely not a png"))
	run(m, enter(m, "/view 1"))
	if m.viewer == nil || !strings.Contains(screen(m), "not a supported image") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if strings.Contains(out.String(), "\x1b_G") {
		t.Fatal("drew something for invalid content")
	}
	// Non-image names are refused before fetching.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("bob", "notes.txt", 10))}})
	run(m, enter(m, "/view 2"))
	if m.viewer != nil || !strings.Contains(screen(m), "notes.txt is not an image") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}

func TestViewerP2PHostRequestsPush(t *testing.T) {
	m := newModel(Options{Mode: ModeP2P, User: "alice", Images: true}, func() {})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	m.conn = hostConnForTest() // the host side cannot dial
	m.peer, m.state = "bob", stChat
	fi := fileMsg("bob", "cat.jpg", 1000).File
	a := m.addAttachment(*fi, false)
	m.addEntry(proto.Message{From: "bob", TS: time.Now(), File: fi}, a)
	run(m, enter(m, "/view 1"))
	select {
	case f := <-m.outbox:
		if f.Type != proto.TypeGet || f.File == nil || f.File.ID != fi.ID {
			t.Fatalf("sent %+v", f)
		}
	default:
		t.Fatal("host did not ask the joiner to push the image")
	}
	if !strings.Contains(screen(m), "loading") {
		t.Errorf("screen:\n%s", screen(m))
	}
}
