package tui

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Links: URLs in messages are underlined and, with Options.Links, wrapped
// in OSC 8 hyperlinks so the terminal opens them on click. A long URL is
// wrapped over several lines inside a bubble, where the terminal's own URL
// detection fails (the bubble border and padding break it up); with OSC 8
// every fragment carries the whole URL, and a shared id makes terminals
// highlight all fragments together.
//
// The text shown is always the URL itself, so a message cannot make a link
// that says one thing and opens another.

var styleLink = lipgloss.NewStyle().Underline(true).Foreground(colAccent)

// urlRe matches http(s) URLs made of printable ASCII, stopping at spaces,
// quotes and angle brackets. Non-ASCII ends a URL: OSC 8 wants it
// percent-encoded, and it keeps look-alike characters out of links.
var urlRe = regexp.MustCompile(`https?://[!#-;=?-~]+`)

// span is a styled range of runes [start, end) in a plain string.
type span struct {
	start, end int
	render     func(string) string
}

// findURLs returns the URLs in s as rune ranges, with trailing punctuation
// that most likely ends the sentence removed: "see https://x.org/a." links
// https://x.org/a, and "(https://x.org/a)" keeps its closing parenthesis
// outside the link unless the URL opened one.
func findURLs(s string) [][2]int {
	var out [][2]int
	for _, loc := range urlRe.FindAllStringIndex(s, -1) {
		u := trimURL(s[loc[0]:loc[1]])
		if len(u) <= len("https://") || !strings.Contains(u, "://") || strings.HasSuffix(u, "://") {
			continue
		}
		// Byte offsets to rune offsets (the URL itself is ASCII).
		start := len([]rune(s[:loc[0]]))
		out = append(out, [2]int{start, start + len(u)})
	}
	return out
}

func trimURL(u string) string {
	for len(u) > 0 {
		c := u[len(u)-1]
		var open byte
		switch c {
		case '.', ',', ';', ':', '!', '?', '\'', '*', '_':
			u = u[:len(u)-1]
			continue
		case ')':
			open = '('
		case ']':
			open = '['
		case '}':
			open = '{'
		default:
			return u
		}
		if strings.Count(u, string(open)) >= strings.Count(u, string(c)) {
			return u // balanced: part of the URL, as in wiki links
		}
		u = u[:len(u)-1]
	}
	return u
}

// linkSpans returns spans that render the URLs of text (offset by off
// runes) as links. id makes the hyperlink ids unique per message.
func linkSpans(text string, off int, hyperlinks bool, id string) []span {
	var out []span
	runes := []rune(text)
	for i, r := range findURLs(text) {
		url := string(runes[r[0]:r[1]])
		params := []string{"id=" + linkID(id, i, url)}
		out = append(out, span{start: off + r[0], end: off + r[1], render: func(s string) string {
			if !hyperlinks {
				return styleLink.Render(s)
			}
			return ansi.SetHyperlink(url, params...) + styleLink.Render(s) + ansi.ResetHyperlink()
		}})
	}
	return out
}

func linkID(seed string, i int, url string) string {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s|%d|%s", seed, i, url)
	return fmt.Sprintf("tschat-%08x", h.Sum32())
}

// styleWrapped applies spans of plain to its wrapped lines (the result of
// wrapping plain, which only removes or adds whitespace at line breaks).
// Each line is styled on its own, so a span cut by a line break is closed
// at the end of the line and reopened on the next, which keeps every line
// self-contained when the viewport shows only part of a message.
func styleWrapped(plain string, spans []span, wrapped []string) []string {
	if len(spans) == 0 {
		return wrapped
	}
	orig := []rune(plain)
	owner := make([]int, len(orig)) // span index per rune, or -1
	for i := range owner {
		owner[i] = -1
	}
	for si, sp := range spans {
		for i := max(0, sp.start); i < min(len(orig), sp.end); i++ {
			owner[i] = si
		}
	}
	out := make([]string, len(wrapped))
	p := 0
	for li, line := range wrapped {
		var b strings.Builder
		var seg []rune
		cur := -1
		flush := func() {
			if len(seg) == 0 {
				return
			}
			if cur >= 0 {
				b.WriteString(spans[cur].render(string(seg)))
			} else {
				b.WriteString(string(seg))
			}
			seg = seg[:0]
		}
		for _, r := range line {
			// Skip whitespace the wrapping dropped.
			for p < len(orig) && orig[p] != r && unicode.IsSpace(orig[p]) {
				p++
			}
			idx := -1
			if p < len(orig) && orig[p] == r {
				idx = owner[p]
				p++
			}
			if idx != cur {
				flush()
				cur = idx
			}
			seg = append(seg, r)
		}
		flush()
		out[li] = b.String()
	}
	return out
}
