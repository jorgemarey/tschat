package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestFindURLs(t *testing.T) {
	for in, want := range map[string][]string{
		"see https://example.com/a.":                 {"https://example.com/a"},
		"(https://example.com/a)":                    {"https://example.com/a"},
		"https://en.wikipedia.org/wiki/Go_(lang)":    {"https://en.wikipedia.org/wiki/Go_(lang)"},
		"a http://x.org/?q=1&b=2, b https://y.io!":   {"http://x.org/?q=1&b=2", "https://y.io"},
		`"https://q.org/x" <https://r.org>`:          {"https://q.org/x", "https://r.org"},
		"día https://ex.com/ñ ok":                    {"https://ex.com/"},
		"no links: https:// ftp://x.org example.com": nil,
	} {
		var got []string
		r := []rune(in)
		for _, u := range findURLs(in) {
			got = append(got, string(r[u[0]:u[1]]))
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("findURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLinksInBubbles(t *testing.T) {
	url := "https://example.com/a/very/long/path/that/does-not-fit/on-one-line/of-the-bubble?x=1"
	e := entry{kind: kindMsg, id: 7, ts: time.Now(), from: "bob", body: "look: " + url + " nice"}
	for _, width := range []int{80, 40} { // bubbles and plain lines
		out := renderEntries([]entry{e}, renderOpts{width: width, self: "me", now: time.Now(), links: true})
		plain := renderEntries([]entry{e}, renderOpts{width: width, self: "me", now: time.Now()})
		if ansi.Strip(out) != ansi.Strip(plain) {
			t.Fatalf("links changed the text:\n%s\nvs\n%s", ansi.Strip(out), ansi.Strip(plain))
		}
		var linked int
		for _, l := range strings.Split(out, "\n") {
			if ansi.StringWidth(l) > width {
				t.Errorf("width %d: line too wide (%d): %q", width, ansi.StringWidth(l), ansi.Strip(l))
			}
			opens := strings.Count(l, "\x1b]8;id=")
			if opens == 0 {
				continue
			}
			linked++
			// Each line opens the full URL and closes it again.
			if !strings.Contains(l, ";"+url+"\a") || strings.Count(l, "\x1b]8;;\a") != opens {
				t.Errorf("width %d: line not self-contained: %q", width, l)
			}
		}
		if linked < 2 {
			t.Errorf("width %d: the URL should be wrapped over several linked lines, got %d:\n%s", width, linked, ansi.Strip(out))
		}
	}

	// --links off: no OSC 8, but still underlined.
	out := renderEntries([]entry{e}, renderOpts{width: 80, self: "me", now: time.Now()})
	if strings.Contains(out, "\x1b]8;") {
		t.Fatalf("hyperlinks with links off: %q", out)
	}
}

func TestLinksInModel(t *testing.T) {
	m := chatModel(t, false)
	m.o.Links = true
	incoming(m, "bob", "docs at https://pkg.go.dev/github.com/tailscale/tailcat")
	if v := m.View(); !strings.Contains(v, "\x1b]8;id=") || !strings.Contains(v, "https://pkg.go.dev/github.com/tailscale/tailcat\a") {
		t.Fatalf("no hyperlink in the view:\n%q", v)
	}
	for _, l := range strings.Split(m.View(), "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Errorf("line too wide: %q", ansi.Strip(l))
		}
	}
}
