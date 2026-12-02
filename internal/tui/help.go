package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type helpItem struct{ key, desc string }

// helpSections returns the help content for the current mode.
func (m *model) helpSections() []struct {
	title string
	items []helpItem
} {
	type section = struct {
		title string
		items []helpItem
	}
	var cmds []helpItem
	for _, c := range m.commands() {
		k := c.name
		if c.args != "" {
			k += " " + c.args
		}
		cmds = append(cmds, helpItem{k, c.desc})
	}
	cmds = append(cmds,
		helpItem{"//text", "send a message that starts with /"},
		helpItem{":code:", "emoji: type : and two letters for suggestions, e.g. :tada:"},
	)
	keys := []helpItem{
		{"enter", "send"},
		{"tab", "complete a command, room, file number, path or :emoji:"},
		{"↑ ↓", "choose a suggestion (while suggestions are shown)"},
		{"alt+enter, ctrl+j", "new line"},
		{"pgup / pgdn", "scroll"},
		{"↑ ↓ home end", "scroll (when the input is empty)"},
		{"← →  g  esc", "image viewer: previous/next, save, back to chat"},
		{"click a link", m.linkHelp()},
		{"esc", "close this help"},
		{"ctrl+c", "quit"},
	}
	if m.o.Mode == ModeHub {
		keys = append(keys[:5:5], append([]helpItem{
			{"alt+↑ alt+↓", "previous / next room"},
			{"alt+1 … alt+9", "go to room 1-9 (numbered in the sidebar)"},
			{"ctrl+b", "show or hide the room list"},
		}, keys[5:]...)...)
	}
	return []section{{"Commands", cmds}, {"Keys", keys}}
}

// viewHelp renders the help panel centered in the window.
func (m *model) viewHelp() string {
	keyW := 0
	for _, s := range m.helpSections() {
		for _, it := range s.items {
			keyW = max(keyW, ansi.StringWidth(it.key))
		}
	}
	inner := max(20, min(76, m.width-6))
	descW := max(10, inner-keyW-2)
	var lines []string
	for i, s := range m.helpSections() {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, styleSel.Render(s.title))
		for _, it := range s.items {
			desc := strings.Split(ansi.Wrap(it.desc, descW, ""), "\n")
			for j, d := range desc {
				k := ""
				if j == 0 {
					k = it.key
				}
				lines = append(lines, styleKey.Render(padRight(k, keyW))+"  "+d)
			}
		}
	}
	lines = append(lines, "", styleDim.Render("esc to close"))
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colAccent).
		Padding(0, 1).
		Render(strings.Join(lines, "\n"))
	header := styleHeader.Render(padTrunc(" tschat │ help ", m.width))
	return header + "\n" + lipgloss.Place(m.width, max(1, m.height-1), lipgloss.Center, lipgloss.Center, box)
}

// linkHelp describes how to open links.
func (m *model) linkHelp() string {
	switch {
	case !m.o.Links:
		return "links are off (--links off): your terminal may still detect URLs that fit on one line"
	case m.mouse:
		return "open it: shift+click (or the terminal's link modifier) while the mouse is captured"
	}
	return "open it (some terminals need ctrl+click or cmd+click; inside tmux, enable hyperlinks)"
}

func viewHelp(supported bool) string {
	if supported {
		return "show image number n full screen"
	}
	return "show an image (needs a terminal with kitty graphics, e.g. kitty, Ghostty, Rex)"
}

func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}
