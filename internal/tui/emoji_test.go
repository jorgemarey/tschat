package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/emoji"
	"github.com/jorgemarey/tschat/internal/proto"
)

func mustEmoji(t *testing.T, code string) string {
	t.Helper()
	e, ok := emoji.Lookup(code)
	if !ok {
		t.Fatalf("no emoji %q", code)
	}
	return e
}

func TestEmojiSuggestions(t *testing.T) {
	m := chatModel(t, false)
	typeText(m, "nice :thu")
	if len(m.sugg) == 0 || !strings.Contains(m.sugg[0].label, ":thumbsup:") {
		t.Fatalf("suggestions: %v", labels(m.sugg))
	}
	if s := screen(m); !strings.Contains(s, ":thumbsup:") || !strings.Contains(s, "thumbs up") {
		t.Fatalf("popup not shown:\n%s", s)
	}
	press(m, tea.KeyTab)
	if want := "nice " + mustEmoji(t, "thumbsup") + " "; m.input.Value() != want {
		t.Fatalf("after tab: %q, want %q", m.input.Value(), want)
	}
	if m.suggestionsVisible() {
		t.Error("suggestions still open after inserting the emoji")
	}
}

func TestEmojiSuggestionTriggers(t *testing.T) {
	m := chatModel(t, false)
	for _, in := range []string{"meet at 12:30", "a:tada", ":t", "plain text", "/send :tada"} {
		for _, s := range m.suggestionsFor(in) {
			if strings.Contains(s.label, ":tada:") || strings.Contains(s.label, ":thumbsup:") {
				t.Errorf("emoji suggested for %q: %v", in, s.label)
			}
		}
	}
	for _, in := range []string{":ta", "ok (:ta", "line one\n:ta"} {
		if got := m.suggestionsFor(in); len(got) == 0 {
			t.Errorf("no emoji suggestions for %q", in)
		}
	}

	// Only at the cursor: moving left into the text closes the list.
	typeText(m, "x :tada")
	if !m.suggestionsVisible() {
		t.Fatal("no suggestions at the end")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	m.suggFor = "" // force a recompute, as the next keystroke would
	m.updateSuggestions()
	if m.suggestionsVisible() {
		t.Errorf("suggestions shown with the cursor inside the word: %v", labels(m.sugg))
	}
}

func TestEmojiReplacedOnSend(t *testing.T) {
	m := chatModel(t, false)
	m.input.SetValue("great :tada: :nope: at 12:30:45")
	m.updateSuggestions()
	press(m, tea.KeyEnter)
	f := <-m.outbox
	want := "great " + mustEmoji(t, "tada") + " :nope: at 12:30:45"
	if f.Type != proto.TypeSend || f.Body != want {
		t.Fatalf("sent %q, want %q", f.Body, want)
	}

	// p2p: the local echo shows the emoji too.
	p := newModel(Options{Mode: ModeP2P, User: "me"}, func() {})
	p.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	p.conn, p.peer, p.state = hostConnForTest(), "bob", stChat
	p.input.SetValue("hi :wave:")
	p.updateSuggestions()
	press(p, tea.KeyEnter)
	got := <-p.outbox
	if got.Msg == nil || got.Msg.Body != "hi "+mustEmoji(t, "wave") {
		t.Fatalf("p2p sent %+v", got.Msg)
	}
	if !strings.Contains(screen(p), mustEmoji(t, "wave")) {
		t.Errorf("echo lacks the emoji:\n%s", screen(p))
	}
}
