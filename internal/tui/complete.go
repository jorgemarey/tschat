package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/jorgemarey/tschat/internal/emoji"
	"github.com/jorgemarey/tschat/internal/files"
)

func truncateWidth(s string, w int) string { return ansi.Truncate(s, max(1, w), "…") }

// command describes a slash command, for /help and autocompletion.
type command struct {
	name    string
	aliases []string
	args    string // shown after the name, e.g. "<room>"
	desc    string
	hubOnly bool
	arg     argKind
}

type argKind int

const (
	argNone argKind = iota
	argRoom
	argFile  // any attachment number
	argImage // image attachment number
	argPath  // local file path
	argOnOff
)

func (m *model) commands() []command {
	all := []command{
		{name: "/join", aliases: []string{"/j"}, args: "<room>", desc: "switch to another room", hubOnly: true, arg: argRoom},
		{name: "/rooms", desc: "list rooms and their settings", hubOnly: true},
		{name: "/who", args: "[room]", desc: "who is online", hubOnly: true, arg: argRoom},
		{name: "/sidebar", desc: "show or hide the room list (ctrl+b)", hubOnly: true},
		{name: "/mute", args: "[room]", desc: "mute or unmute a room's notifications", hubOnly: true, arg: argRoom},
		{name: "/send", aliases: []string{"/file"}, args: "<path>", desc: "send a file (drag it into the terminal to paste its path)", arg: argPath},
		{name: "/get", aliases: []string{"/download"}, args: "<n>", desc: "download file number n into " + tildePath(m.o.DownloadDir), arg: argFile},
		{name: "/view", aliases: []string{"/v"}, args: "<n>", desc: viewHelp(m.o.Images), arg: argImage},
		{name: "/notify", args: "[on|off]", desc: "turn desktop notifications on or off", arg: argOnOff},
		{name: "/mouse", desc: "toggle mouse capture (wheel scrolling vs. text selection)"},
		{name: "/reconnect", desc: "retry now while disconnected, instead of waiting", hubOnly: true},
		{name: "/help", aliases: []string{"/h", "/?"}, desc: "show this help"},
		{name: "/quit", aliases: []string{"/q", "/exit"}, desc: "leave"},
	}
	var out []command
	for _, c := range all {
		if c.hubOnly && m.o.Mode != ModeHub {
			continue
		}
		out = append(out, c)
	}
	return out
}

func (m *model) lookupCommand(name string) (command, bool) {
	for _, c := range m.commands() {
		if c.name == name {
			return c, true
		}
		for _, a := range c.aliases {
			if a == name {
				return c, true
			}
		}
	}
	return command{}, false
}

// suggestion is one completion candidate.
type suggestion struct {
	text  string // the full input after accepting it
	label string
	desc  string
}

const (
	maxSuggestionsShown = 6
	maxSuggestions      = 200
)

// updateSuggestions recomputes the completion list for the current input.
func (m *model) updateSuggestions() {
	value := m.input.Value()
	if value != m.suggFor {
		m.suggFor = value
		m.suggHidden = false
		m.suggSel = 0
		m.sugg = m.suggestionsFor(value)
	}
	if m.suggSel >= len(m.sugg) {
		m.suggSel = 0
	}
}

func (m *model) suggestionsVisible() bool {
	return m.state == stChat && !m.suggHidden && len(m.sugg) > 0
}

// suggestionsFor returns the completions for input.
func (m *model) suggestionsFor(input string) []suggestion {
	if !strings.HasPrefix(input, "/") || strings.HasPrefix(input, "//") {
		// Plain message: complete a :shortcode being typed at the cursor.
		if input == m.input.Value() && !m.cursorAtEnd() {
			return nil
		}
		return emojiSuggestions(input)
	}
	if strings.Contains(input, "\n") {
		return nil
	}
	name, arg, hasArg := strings.Cut(input, " ")
	if !hasArg {
		var out []suggestion
		for _, c := range m.commands() {
			if strings.HasPrefix(c.name, name) {
				label := c.name
				if c.args != "" {
					label += " " + c.args
				}
				out = append(out, suggestion{text: c.name + " ", label: label, desc: c.desc})
			}
		}
		return out
	}
	c, ok := m.lookupCommand(name)
	if !ok {
		return nil
	}
	prefix := name + " "
	switch c.arg {
	case argRoom:
		var out []suggestion
		typed := strings.TrimPrefix(arg, "#")
		for _, r := range m.rooms {
			if r.Allowed && strings.HasPrefix(r.Name, typed) {
				out = append(out, suggestion{text: prefix + r.Name, label: "#" + r.Name, desc: describeRoom(r, true)})
			}
		}
		return out
	case argFile, argImage:
		var out []suggestion
		typed := strings.TrimPrefix(arg, "#")
		for n := 1; n <= m.nextAtt; n++ {
			a := m.atts[n]
			if a == nil || (c.arg == argImage && !a.image) {
				continue
			}
			ns := strconv.Itoa(n)
			if strings.HasPrefix(ns, typed) {
				desc := a.info.Name + " · " + files.HumanSize(a.info.Size)
				if a.from != "" {
					desc += " · from " + a.from
				}
				out = append(out, suggestion{text: prefix + ns, label: ns, desc: desc})
			}
		}
		// Newest first: that is usually the one you want.
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	case argOnOff:
		var out []suggestion
		for _, v := range []string{"on", "off"} {
			if strings.HasPrefix(v, arg) {
				out = append(out, suggestion{text: prefix + v, label: v})
			}
		}
		return out
	case argPath:
		home, _ := os.UserHomeDir()
		return completePath(prefix, arg, home, os.ReadDir, os.Stat)
	}
	return nil
}

// completePath lists the files that complete typed (as typed after
// prefix), shell style: directories end in "/", hidden files appear only
// when the typed name starts with ".", spaces are escaped as "\ ".
func completePath(prefix, typed, home string,
	readDir func(string) ([]os.DirEntry, error), stat func(string) (os.FileInfo, error)) []suggestion {
	if strings.HasPrefix(typed, "'") || strings.HasPrefix(typed, `"`) || strings.HasPrefix(typed, "file://") {
		return nil // quoted paths and URLs are left alone
	}
	dirPart, base := "", typed
	if i := strings.LastIndex(typed, "/"); i >= 0 {
		dirPart, base = typed[:i+1], typed[i+1:]
	} else if typed == "~" {
		return []suggestion{{text: prefix + "~/", label: "~/"}}
	}
	dir := unescapePath(dirPart)
	if dir == "" {
		dir = "."
	} else if dir == "~/" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(home, dir[2:]) + "/"
	}
	base = unescapePath(base)
	entries, err := readDir(dir)
	if err != nil {
		return nil
	}
	type cand struct {
		name  string
		isDir bool
	}
	var cands []cand
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, base) || (strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".")) {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if st, err := stat(filepath.Join(dir, name)); err == nil {
				isDir = st.IsDir()
			}
		}
		cands = append(cands, cand{name, isDir})
		if len(cands) == maxSuggestions {
			break
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].isDir != cands[j].isDir {
			return cands[i].isDir // directories first
		}
		return strings.ToLower(cands[i].name) < strings.ToLower(cands[j].name)
	})
	out := make([]suggestion, 0, len(cands))
	for _, c := range cands {
		label := c.name
		if c.isDir {
			label += "/"
		}
		text := prefix + dirPart + escapePath(c.name)
		if c.isDir {
			text += "/"
		}
		out = append(out, suggestion{text: text, label: label})
	}
	return out
}

// emojiToken matches a :shortcode being typed at the end of the input,
// after a space or bracket (so "12:30" is not taken for a code).
var emojiToken = regexp.MustCompile(`(?:^|[\s(\[{"'])(:[a-zA-Z0-9_+\-]{2,})$`)

// cursorAtEnd reports whether the input cursor is after the last character.
func (m *model) cursorAtEnd() bool {
	if m.input.Line() != m.input.LineCount()-1 {
		return false
	}
	value := m.input.Value()
	last := value[strings.LastIndex(value, "\n")+1:]
	li := m.input.LineInfo()
	return li.StartColumn+li.ColumnOffset == utf8.RuneCountInString(last)
}

// emojiSuggestions completes a :shortcode at the end of input. Accepting
// one replaces the code with the emoji and a space.
func emojiSuggestions(input string) []suggestion {
	loc := emojiToken.FindStringSubmatchIndex(input)
	if loc == nil {
		return nil
	}
	start := loc[2]
	var out []suggestion
	for _, e := range emoji.Search(input[start+1:], 50) {
		out = append(out, suggestion{
			text:  input[:start] + e.Emoji + " ",
			label: e.Emoji + "  :" + e.Code + ":",
			desc:  e.Desc,
		})
	}
	return out
}

func escapePath(s string) string   { return strings.ReplaceAll(s, " ", `\ `) }
func unescapePath(s string) string { return strings.ReplaceAll(s, `\ `, " ") }

// acceptSuggestion replaces the input with the selected suggestion.
func (m *model) acceptSuggestion() {
	if !m.suggestionsVisible() {
		return
	}
	m.input.SetValue(m.sugg[m.suggSel].text)
	m.input.CursorEnd()
	m.updateSuggestions()
	m.layout()
}

func (m *model) moveSuggestion(d int) {
	if n := len(m.sugg); n > 0 {
		m.suggSel = (m.suggSel + d + n) % n
	}
}

// suggestionLines renders the visible window of the suggestion list.
func (m *model) suggestionLines() []string {
	if !m.suggestionsVisible() {
		return nil
	}
	start := 0
	if m.suggSel >= maxSuggestionsShown {
		start = m.suggSel - maxSuggestionsShown + 1
	}
	end := min(len(m.sugg), start+maxSuggestionsShown)
	labelW := 0
	for _, s := range m.sugg[start:end] {
		labelW = max(labelW, ansi.StringWidth(s.label)) // emoji are 2 columns wide
	}
	var out []string
	for i := start; i < end; i++ {
		s := m.sugg[i]
		cursor, style := "  ", styleKey
		if i == m.suggSel {
			cursor, style = "> ", styleSel
		}
		line := cursor + style.Render(padRight(s.label, labelW))
		if s.desc != "" {
			line += "  " + styleDim.Render(s.desc)
		}
		out = append(out, truncateWidth(" "+line, m.chatWidth()))
	}
	if len(m.sugg) > maxSuggestionsShown {
		out = append(out, styleDim.Render(truncateWidth(fmt.Sprintf("   %d/%d · ↑↓ select · tab complete · esc close", m.suggSel+1, len(m.sugg)), m.chatWidth())))
	} else {
		out = append(out, styleDim.Render(truncateWidth("   ↑↓ select · tab complete · esc close", m.chatWidth())))
	}
	return out
}
