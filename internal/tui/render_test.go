package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

var (
	utc = time.UTC
	now = time.Date(2026, 11, 26, 12, 0, 0, 0, utc)
)

func msg(from, body string, ts time.Time) entry {
	return entry{kind: kindMsg, from: from, body: body, ts: ts}
}

func plainRender(entries []entry, width int) []string {
	out := ansi.Strip(renderEntries(entries, renderOpts{width: width, self: "me", now: now, loc: utc}))
	return strings.Split(out, "\n")
}

func TestBubbleAlignmentAndGrouping(t *testing.T) {
	t0 := now.Add(-10 * time.Minute)
	lines := plainRender([]entry{
		msg("bob", "hi", t0),
		msg("bob", "are you there?", t0.Add(time.Minute)),
		msg("me", "yes", t0.Add(2*time.Minute)),
	}, 80)
	got := strings.Join(lines, "\n")

	if !strings.Contains(lines[0], "── Today ──") {
		t.Errorf("missing day separator:\n%s", got)
	}
	// One bubble for bob (grouped), one for me.
	if n := strings.Count(got, "╭"); n != 2 {
		t.Errorf("got %d bubbles, want 2:\n%s", n, got)
	}
	if strings.Count(got, "bob") != 1 {
		t.Errorf("sender header should appear once per group:\n%s", got)
	}
	if strings.Contains(got, "me\n") || strings.Contains(got, "│ me ") {
		t.Errorf("own bubble should have no name header:\n%s", got)
	}
	// A group shows only its last message's time, in the border; earlier
	// times are not shown even when they differ.
	if strings.Contains(got, "11:50") || !strings.Contains(got, "─ 11:51 ─╯") || !strings.Contains(got, "─ 11:52 ─╯") {
		t.Errorf("timestamps wrong:\n%s", got)
	}
	// Bob's bubble starts at the left; mine ends at the right edge.
	for _, l := range lines {
		if strings.Contains(l, "hi") && !strings.HasPrefix(l, " │") {
			t.Errorf("bob's bubble not left-aligned: %q", l)
		}
		if strings.Contains(l, "yes") {
			if w := ansi.StringWidth(l); w != 79 {
				t.Errorf("own bubble line width %d, want right edge at 79: %q", w, l)
			}
		}
	}
	// All lines fit the width.
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > 80 {
			t.Errorf("line too wide (%d): %q", w, l)
		}
	}
}

func TestGroupBreaks(t *testing.T) {
	t0 := now.Add(-time.Hour)
	got := strings.Join(plainRender([]entry{
		msg("bob", "one", t0),
		msg("bob", "two", t0.Add(6*time.Minute)), // beyond the window
		{kind: kindSystem, body: "carol joined", ts: t0.Add(7 * time.Minute)},
		msg("bob", "three", t0.Add(8*time.Minute)), // after a system line
	}, 80), "\n")
	if n := strings.Count(got, "╭"); n != 3 {
		t.Errorf("got %d bubbles, want 3:\n%s", n, got)
	}
	if !strings.Contains(got, "carol joined") {
		t.Errorf("missing system line:\n%s", got)
	}
}

func TestDaySeparators(t *testing.T) {
	got := strings.Join(plainRender([]entry{
		msg("bob", "old", time.Date(2025, 3, 1, 10, 0, 0, 0, utc)),
		msg("bob", "this year", time.Date(2026, 11, 2, 10, 0, 0, 0, utc)),
		msg("bob", "yesterday", now.AddDate(0, 0, -1)),
		msg("bob", "today", now),
	}, 80), "\n")
	for _, want := range []string{"── Sat 1 Mar 2025 ──", "── Mon 2 Nov ──", "── Yesterday ──", "── Today ──"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

func TestWrapAndNarrowFallback(t *testing.T) {
	long := strings.Repeat("word ", 40)
	lines := plainRender([]entry{msg("bob", long, now)}, 60)
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > 60*bubbleMaxFrac/100+2 {
			t.Errorf("bubble wider than %d%%: %d %q", bubbleMaxFrac, w, l)
		}
	}
	// Narrow terminals use plain lines.
	got := strings.Join(plainRender([]entry{msg("bob", "hello", now), msg("me", "hey", now)}, 40), "\n")
	if strings.Contains(got, "╭") || !strings.Contains(got, "bob: hello") || !strings.Contains(got, "me: hey") {
		t.Errorf("narrow fallback wrong:\n%s", got)
	}
}

func TestMultilineAndWideRunes(t *testing.T) {
	lines := plainRender([]entry{msg("bob", "line one\nsecond 🎉 línea", now)}, 80)
	var widths []int
	for _, l := range lines {
		if strings.Contains(l, "│") {
			widths = append(widths, ansi.StringWidth(l))
		}
	}
	if len(widths) != 3 { // header + 2 body lines
		t.Fatalf("got %d bubble rows, want 3:\n%s", len(widths), strings.Join(lines, "\n"))
	}
	for _, w := range widths[1:] {
		if w != widths[0] {
			t.Errorf("misaligned borders: widths %v\n%s", widths, strings.Join(lines, "\n"))
		}
	}
}
