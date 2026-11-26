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
	if m.o.Mode == ModeHub {
		cmds = append(cmds,
			helpItem{"/join <room>", "switch to another room"},
			helpItem{"/rooms", "list rooms and their settings"},
			helpItem{"/who [room]", "who is online"},
		)
	}
	cmds = append(cmds,
		helpItem{"/send <path>", "send a file (drag it into the terminal to paste its path)"},
		helpItem{"/get <n>", "download file number n into " + tildePath(m.o.DownloadDir)},
		helpItem{"/view <n>", viewHelp(m.o.Images)},
		helpItem{"/mouse", "toggle mouse capture (wheel scrolling vs. text selection)"},
		helpItem{"/help", "show this help"},
		helpItem{"/quit", "leave"},
		helpItem{"//text", "send a message that starts with /"},
	)
	keys := []helpItem{
		{"enter", "send"},
		{"alt+enter, ctrl+j", "new line"},
		{"pgup / pgdn", "scroll"},
		{"↑ ↓ home end", "scroll (when the input is empty)"},
		{"← →  g  esc", "image viewer: previous/next, save, back to chat"},
		{"esc", "close this help"},
		{"ctrl+c", "quit"},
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

func viewHelp(supported bool) string {
	if supported {
		return "show image number n full screen"
	}
	return "show an image (needs a terminal with kitty graphics, e.g. kitty, Ghostty, Rex)"
}

func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}
