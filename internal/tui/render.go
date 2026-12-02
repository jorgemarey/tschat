package tui

import (
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Rendering is kept free of model state so it can be unit-tested:
// renderEntries(entries, opts) → string.

const (
	// groupWindow is how close in time consecutive messages from the same
	// sender must be to share one bubble.
	groupWindow = 5 * time.Minute
	// bubbleMinWidth is the terminal width below which plain lines are used.
	bubbleMinWidth = 50
	// bubbleMaxFrac is the share of the width a bubble may take, in percent.
	bubbleMaxFrac = 70
)

type renderOpts struct {
	width int
	self  string    // own username: right-aligned bubbles
	now   time.Time // for "Today"/"Yesterday"
	loc   *time.Location
	links bool // OSC 8 hyperlinks (URLs are underlined either way)
}

// Adaptive colors: {Light, Dark}.
var (
	colAccent  = lipgloss.AdaptiveColor{Light: "#1d6fd1", Dark: "#5fafff"}
	colBorder  = lipgloss.AdaptiveColor{Light: "#a8a8a8", Dark: "#5f5f5f"}
	colDim     = lipgloss.AdaptiveColor{Light: "#767676", Dark: "#8a8a8a"}
	colError   = lipgloss.AdaptiveColor{Light: "#c4262e", Dark: "#ff6b6b"}
	colHeaderF = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#000000"}
	colHeaderB = lipgloss.AdaptiveColor{Light: "#1d6fd1", Dark: "#5fafff"}
	colAddr    = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#7ee787"}

	nameColors = []lipgloss.AdaptiveColor{
		{Light: "#b3261e", Dark: "#ff8a80"},
		{Light: "#1a7f37", Dark: "#7ee787"},
		{Light: "#9a6700", Dark: "#f2cc60"},
		{Light: "#8250df", Dark: "#d2a8ff"},
		{Light: "#0f7b8a", Dark: "#76e3ea"},
		{Light: "#bf3989", Dark: "#ff9bce"},
		{Light: "#953800", Dark: "#ffa657"},
		{Light: "#0550ae", Dark: "#79c0ff"},
	}

	styleHeader        = lipgloss.NewStyle().Bold(true).Foreground(colHeaderF).Background(colHeaderB)
	styleHeaderOffline = lipgloss.NewStyle().Bold(true).Foreground(colHeaderF).Background(colError)
	styleDim           = lipgloss.NewStyle().Foreground(colDim)
	styleSystem        = lipgloss.NewStyle().Foreground(colDim).Italic(true)
	styleError         = lipgloss.NewStyle().Foreground(colError)
	styleSel           = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	styleAddr          = lipgloss.NewStyle().Bold(true).Foreground(colAddr)
	styleNotice        = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	styleKey           = lipgloss.NewStyle().Bold(true)
	styleFile          = lipgloss.NewStyle().Bold(true)
)

func nameColor(name string) lipgloss.AdaptiveColor {
	h := fnv.New32a()
	h.Write([]byte(name))
	return nameColors[h.Sum32()%uint32(len(nameColors))]
}

func nameStyle(name string) lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(nameColor(name))
}

// renderEntries renders the conversation for a viewport of o.width columns.
func renderEntries(entries []entry, o renderOpts) string {
	if o.loc == nil {
		o.loc = time.Local
	}
	if o.width < 10 {
		o.width = 10
	}
	plain := o.width < bubbleMinWidth
	var out []string
	var lastDay time.Time
	for i := 0; i < len(entries); {
		e := entries[i]
		if day := dayOf(e.ts, o.loc); !day.Equal(lastDay) {
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, center(styleDim.Render("── "+dayLabel(day, o.now, o.loc)+" ──"), o.width))
			lastDay = day
		}
		if e.kind != kindMsg {
			out = append(out, renderNotice(e, o.width))
			i++
			continue
		}
		// Collect a group of consecutive messages from the same sender.
		j := i + 1
		for j < len(entries) && sameGroup(entries[j-1], entries[j], o.loc) {
			j++
		}
		if plain {
			for _, m := range entries[i:j] {
				out = append(out, renderPlain(m, o))
			}
		} else {
			out = append(out, renderBubble(entries[i:j], o))
		}
		i = j
	}
	return strings.Join(out, "\n")
}

func sameGroup(a, b entry, loc *time.Location) bool {
	return a.kind == kindMsg && b.kind == kindMsg &&
		a.from == b.from &&
		b.ts.Sub(a.ts) < groupWindow && b.ts.Sub(a.ts) >= 0 &&
		dayOf(a.ts, loc).Equal(dayOf(b.ts, loc))
}

func dayOf(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func dayLabel(day, now time.Time, loc *time.Location) string {
	today := dayOf(now, loc)
	switch {
	case day.Equal(today):
		return "Today"
	case day.Equal(today.AddDate(0, 0, -1)):
		return "Yesterday"
	case day.Year() == today.Year():
		return day.Format("Mon 2 Jan")
	}
	return day.Format("Mon 2 Jan 2006")
}

func center(s string, width int) string {
	w := ansi.StringWidth(s)
	if w >= width {
		return s
	}
	return strings.Repeat(" ", (width-w)/2) + s
}

func renderNotice(e entry, width int) string {
	style, prefix := styleSystem, ""
	if e.kind == kindError {
		style, prefix = styleError, "! "
	}
	wrapped := ansi.Wrap(prefix+e.body, max(10, width-8), "")
	var lines []string
	for _, l := range strings.Split(wrapped, "\n") {
		lines = append(lines, center(style.Render(l), width))
	}
	return strings.Join(lines, "\n")
}

func renderPlain(e entry, o renderOpts) string {
	name := nameStyle(e.from)
	if e.from == o.self {
		name = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	}
	body := e.body
	if e.att != nil {
		body = strings.TrimSpace("📎 " + e.att.info.Name + " · " + e.att.status() + " " + body)
	}
	// Wrap the plain text, then style it line by line.
	ts := e.ts.In(o.loc).Format("15:04")
	prefix := ts + " " + e.from + ": "
	n := len([]rune(ts))
	spans := []span{
		{0, n, func(s string) string { return styleDim.Render(s) }},
		{n + 1, n + 1 + len([]rune(e.from)), func(s string) string { return name.Render(s) }},
	}
	spans = append(spans, linkSpans(body, len([]rune(prefix)), o.links, linkSeed(e))...)
	plain := prefix + body
	return strings.Join(styleWrapped(plain, spans, strings.Split(ansi.Wrap(plain, o.width, ""), "\n")), "\n")
}

// linkSeed identifies a message for its hyperlink ids.
func linkSeed(e entry) string { return fmt.Sprintf("%d-%d", e.id, e.ts.UnixNano()) }

// attachmentLines renders a file inside a bubble: name, then status.
func attachmentLines(a *attachment, maxInner int) []bodyLine {
	var out []bodyLine
	for _, l := range strings.Split(ansi.Wrap("📎 "+a.info.Name, maxInner, ""), "\n") {
		out = append(out, bodyLine{text: styleFile.Render(l)})
	}
	style := styleDim
	switch a.state {
	case attFailed:
		style = styleError
	case attSaved, attDelivered:
		style = styleAddr
	case attDownloading, attSending:
		style = styleNotice
	}
	for _, l := range strings.Split(ansi.Wrap(a.status(), maxInner, ""), "\n") {
		out = append(out, bodyLine{text: style.Render(l)})
	}
	return out
}

// renderBubble draws one rounded bubble for a group of messages from the
// same sender. Own messages are right-aligned without a name header; others
// are left-aligned with the sender's name. The last message's time is set
// into the bottom border.
func renderBubble(group []entry, o renderOpts) string {
	self := group[0].from == o.self
	maxInner := max(12, o.width*bubbleMaxFrac/100-4)

	body := bubbleBody(group, o, maxInner)

	var header string
	if !self {
		header = nameStyle(group[0].from).Render(ansi.Truncate(group[0].from, maxInner, "…"))
	}
	label := " " + group[len(group)-1].ts.In(o.loc).Format("15:04") + " "

	inner := ansi.StringWidth(header)
	for _, l := range body {
		inner = max(inner, ansi.StringWidth(l.text))
	}
	inner = max(inner, ansi.StringWidth(label)+2)

	border := lipgloss.NewStyle().Foreground(colBorder)
	if self {
		border = lipgloss.NewStyle().Foreground(colAccent)
	}
	pad := func(s string) string {
		return s + strings.Repeat(" ", inner-ansi.StringWidth(s))
	}
	var lines []string
	lines = append(lines, border.Render("╭"+strings.Repeat("─", inner+2)+"╮"))
	if header != "" {
		lines = append(lines, border.Render("│")+" "+pad(header)+" "+border.Render("│"))
	}
	for _, l := range body {
		lines = append(lines, border.Render("│")+" "+pad(l.text)+" "+border.Render("│"))
	}
	fill := inner + 2 - ansi.StringWidth(label) - 1
	lines = append(lines, border.Render("╰"+strings.Repeat("─", fill))+styleDim.Render(label)+border.Render("─╯"))

	indent := 1
	if self {
		indent = max(0, o.width-(inner+4)-1)
	}
	prefix := strings.Repeat(" ", indent)
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

// bubbleBody builds the bubble body: each message's wrapped lines. Only the
// last message's time is shown, in the bottom border.
func bubbleBody(group []entry, o renderOpts, maxInner int) []bodyLine {
	var body []bodyLine
	for _, m := range group {
		if m.att != nil {
			body = append(body, attachmentLines(m.att, maxInner)...)
		}
		if m.body != "" || m.att == nil {
			wrapped := strings.Split(ansi.Wrap(m.body, maxInner, ""), "\n")
			for _, l := range styleWrapped(m.body, linkSpans(m.body, 0, o.links, linkSeed(m)), wrapped) {
				body = append(body, bodyLine{text: l})
			}
		}
	}
	return body
}

// bodyLine is one row inside a bubble.
type bodyLine struct {
	text string
}
