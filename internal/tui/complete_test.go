package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/notify"
	"github.com/jorgemarey/tschat/internal/proto"
)

func labels(s []suggestion) []string {
	var out []string
	for _, x := range s {
		out = append(out, x.label)
	}
	return out
}

func press(m *model, t tea.KeyType) { m.Update(tea.KeyMsg{Type: t}) }

func TestCommandSuggestions(t *testing.T) {
	m := chatModel(t, false)
	typeText(m, "/")
	all := strings.Join(labels(m.sugg), " ")
	for _, want := range []string{"/join <room>", "/send <path>", "/view <n>", "/notify [on|off]", "/quit"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in %v", want, all)
		}
	}
	vpBefore := m.vp.Height
	if s := screen(m); !strings.Contains(s, "tab complete") || !strings.Contains(s, "send a file") {
		t.Fatalf("suggestions not shown:\n%s", s)
	}
	if vpBefore >= 20-3 {
		t.Errorf("viewport did not shrink for the suggestions: %d", vpBefore)
	}
	typeText(m, "se")
	if got := labels(m.sugg); len(got) != 1 || got[0] != "/send <path>" {
		t.Fatalf("/se → %v", got)
	}
	press(m, tea.KeyTab)
	if m.input.Value() != "/send " {
		t.Fatalf("tab → %q", m.input.Value())
	}

	// p2p has no room commands.
	p := newModel(Options{Mode: ModeP2P, User: "me"}, func() {})
	p.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	p.state = stChat
	typeText(p, "/")
	if strings.Contains(strings.Join(labels(p.sugg), " "), "/join") {
		t.Errorf("p2p suggests /join: %v", labels(p.sugg))
	}
}

func TestSuggestionKeys(t *testing.T) {
	m := chatModel(t, false)
	for i := range 40 {
		incoming(m, "bob", "filler "+string(rune('a'+i%26)))
	}
	typeText(m, "/")
	press(m, tea.KeyDown)
	press(m, tea.KeyDown)
	if m.suggSel != 2 || !m.vp.AtBottom() {
		t.Fatalf("↓ should move the selection, not scroll (sel=%d)", m.suggSel)
	}
	press(m, tea.KeyUp)
	if m.suggSel != 1 {
		t.Fatalf("↑ → sel %d", m.suggSel)
	}
	press(m, tea.KeyEsc)
	if m.suggestionsVisible() || strings.Contains(screen(m), "tab complete") {
		t.Fatal("esc did not close the suggestions")
	}
	typeText(m, "j")
	if !m.suggestionsVisible() {
		t.Fatal("typing did not reopen the suggestions")
	}
	// Enter sends what is typed; it never takes the highlighted suggestion.
	m.input.SetValue("/jo")
	m.updateSuggestions()
	press(m, tea.KeyEnter)
	if !strings.Contains(screen(m), "unknown command /jo") {
		t.Fatalf("enter completed instead of sending:\n%s", screen(m))
	}
	// No suggestions for plain messages or literal slashes.
	for _, in := range []string{"hello", "//not a command", "/send x\nmore"} {
		if s := m.suggestionsFor(in); len(s) != 0 {
			t.Errorf("suggestions for %q: %v", in, labels(s))
		}
	}
	// Tab with nothing to complete inserts nothing.
	m.input.SetValue("hi")
	m.updateSuggestions()
	press(m, tea.KeyTab)
	if m.input.Value() != "hi" {
		t.Errorf("tab changed plain input: %q", m.input.Value())
	}
}

func TestArgumentSuggestions(t *testing.T) {
	m := chatModel(t, false)
	m.rooms = []proto.RoomInfo{
		{Name: "general", Allowed: true}, {Name: "games", Allowed: true}, {Name: "secret", Allowed: false},
	}
	if got := labels(m.suggestionsFor("/join g")); strings.Join(got, ",") != "#general,#games" {
		t.Errorf("/join g → %v", got)
	}
	if got := labels(m.suggestionsFor("/join #se")); len(got) != 0 {
		t.Errorf("suggested a room without access: %v", got)
	}
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("bob", "report.pdf", 1000))}})
	m.Update(frameMsg{proto.Frame{Type: proto.TypeMsg, Msg: ptr(fileMsg("carol", "cat.jpg", 2000))}})
	got := m.suggestionsFor("/get ")
	if len(got) != 2 || got[0].label != "2" || !strings.Contains(got[0].desc, "cat.jpg") || !strings.Contains(got[0].desc, "from carol") {
		t.Errorf("/get → %+v (want newest first)", got)
	}
	if got := labels(m.suggestionsFor("/view ")); strings.Join(got, ",") != "2" {
		t.Errorf("/view should offer only images: %v", got)
	}
	if got := labels(m.suggestionsFor("/notify o")); strings.Join(got, ",") != "on,off" {
		t.Errorf("/notify o → %v", got)
	}
}

func TestPathCompletion(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"my file.txt", "notes.md", ".hidden", "docs/a.txt", "Downloads/x"} {
		p := filepath.Join(dir, f)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("x"), 0o600)
	}
	os.Symlink(filepath.Join(dir, "docs"), filepath.Join(dir, "link"))
	complete := func(typed string) []suggestion {
		return completePath("/send ", typed, dir, os.ReadDir, os.Stat)
	}
	// Directories first (symlinks to dirs count), no hidden files.
	if got := strings.Join(labels(complete(dir+"/")), ","); got != "docs/,Downloads/,link/,my file.txt,notes.md" {
		t.Errorf("listing = %s", got)
	}
	if got := complete(dir + "/my"); len(got) != 1 || got[0].text != "/send "+dir+`/my\ file.txt` {
		t.Errorf("escaping: %+v", got)
	}
	if got := labels(complete(dir + "/.")); strings.Join(got, ",") != ".hidden" {
		t.Errorf("hidden: %v", got)
	}
	if got := complete(dir + "/do"); len(got) != 1 || got[0].text != "/send "+dir+"/docs/" {
		t.Errorf("dir completion: %+v", got)
	}
	// Typed escapes and ~ are understood.
	if got := labels(complete("~/D")); strings.Join(got, ",") != "Downloads/" {
		t.Errorf("~/D → %v", got)
	}
	if got := complete("~"); len(got) != 1 || got[0].text != "/send ~/" {
		t.Errorf("~ → %+v", got)
	}
	if got := labels(complete(dir + `/my\ f`)); strings.Join(got, ",") != "my file.txt" {
		t.Errorf("escaped prefix → %v", got)
	}
	if got := complete(dir + "/nonexistent/"); len(got) != 0 {
		t.Errorf("missing dir → %v", labels(got))
	}

	// Through the model: tab into a directory keeps completing inside it.
	m := chatModel(t, false)
	typeText(m, "/send "+dir+"/do")
	press(m, tea.KeyTab)
	if m.input.Value() != "/send "+dir+"/docs/" || strings.Join(labels(m.sugg), ",") != "a.txt" {
		t.Errorf("after tab: %q, suggestions %v", m.input.Value(), labels(m.sugg))
	}
}

func TestNotifyCommand(t *testing.T) {
	var buf bytes.Buffer
	n, _ := notify.New(notify.ModeOSC9, &buf, func(string) string { return "" })
	m := chatModel(t, false)
	m.o.Notifier, m.notifyOff = n, true // as with --notify off
	m.Update(tea.BlurMsg{})
	incoming(m, "bob", "hi")
	if buf.Len() != 0 {
		t.Fatal("notified while off")
	}
	typeText(m, "/notify")
	press(m, tea.KeyEnter)
	if m.notifyOff || !strings.Contains(screen(m), "notifications on (osc9") {
		t.Fatalf("/notify did not turn them on:\n%s", screen(m))
	}
	incoming(m, "bob", "hi again")
	if buf.Len() == 0 {
		t.Fatal("no notification after /notify")
	}
	typeText(m, "/notify off")
	press(m, tea.KeyEnter)
	buf.Reset()
	incoming(m, "bob", "quiet")
	if !m.notifyOff || buf.Len() != 0 || !strings.Contains(screen(m), "notifications off") {
		t.Fatal("/notify off did not work")
	}
	typeText(m, "/notify maybe")
	press(m, tea.KeyEnter)
	if !strings.Contains(screen(m), "usage: /notify [on|off]") {
		t.Error("bad argument not reported")
	}
}
