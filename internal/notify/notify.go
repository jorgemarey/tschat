// Package notify sends desktop notifications through terminal escape
// sequences (OSC 9, OSC 777, OSC 99) or the terminal bell.
package notify

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
)

// Modes.
const (
	ModeAuto   = "auto"
	ModeOSC9   = "osc9"   // iTerm2, WezTerm, Ghostty, Windows Terminal, Rex, …
	ModeOSC777 = "osc777" // Ghostty, foot, rxvt, VTE-based terminals, Rex, …
	ModeOSC99  = "osc99"  // kitty
	ModeBell   = "bell"
	ModeOff    = "off"
)

// Modes lists the valid mode names.
var Modes = []string{ModeAuto, ModeOSC9, ModeOSC777, ModeOSC99, ModeBell, ModeOff}

// Notifier writes notifications to a terminal.
type Notifier struct {
	mode string
	tmux bool
	w    io.Writer
}

// New returns a notifier writing to w (normally os.Stdout). Mode "auto"
// picks a sequence from the environment. Inside tmux, sequences are
// wrapped for passthrough (requires `set -g allow-passthrough on`).
func New(mode string, w io.Writer, getenv func(string) string) (*Notifier, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch mode {
	case ModeAuto:
		mode = detect(getenv)
	case ModeOSC9, ModeOSC777, ModeOSC99, ModeBell, ModeOff:
	default:
		return nil, fmt.Errorf("unknown notify mode %q (want one of %s)", mode, strings.Join(Modes, ", "))
	}
	return &Notifier{mode: mode, tmux: getenv("TMUX") != "", w: w}, nil
}

func detect(getenv func(string) string) string {
	switch {
	case getenv("KITTY_WINDOW_ID") != "" || getenv("TERM") == "xterm-kitty":
		return ModeOSC99
	case getenv("VTE_VERSION") != "" || strings.HasPrefix(getenv("TERM"), "foot"):
		return ModeOSC777
	}
	// OSC 9 is the most widely supported, and terminals without support
	// ignore it.
	return ModeOSC9
}

// Mode returns the effective mode.
func (n *Notifier) Mode() string { return n.mode }

// clean strips control characters and separators that would end or split
// an escape sequence.
func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		if r == ';' {
			return ','
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// Sequence returns the bytes that show a notification, or nil when off.
func (n *Notifier) Sequence(title, body string) []byte {
	title, body = clean(title, 80), clean(body, 200)
	var seq string
	switch n.mode {
	case ModeOff:
		return nil
	case ModeBell:
		return []byte("\a")
	case ModeOSC9:
		text := title
		if body != "" {
			text += ": " + body
		}
		seq = "\x1b]9;" + text + "\x1b\\"
	case ModeOSC777:
		seq = "\x1b]777;notify;" + title + ";" + body + "\x1b\\"
	case ModeOSC99:
		// Title chunk (d=0: more to come), then the body.
		seq = "\x1b]99;i=tschat:d=0:p=title;" + title + "\x1b\\" +
			"\x1b]99;i=tschat:d=1:p=body;" + body + "\x1b\\"
	}
	if n.tmux {
		seq = tmuxWrap(seq)
	}
	return []byte(seq)
}

func tmuxWrap(seq string) string {
	return "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
}

// Notify shows a notification. The sequence is written in a single call so
// it is not interleaved with other terminal output.
func (n *Notifier) Notify(title, body string) error {
	seq := n.Sequence(title, body)
	if len(seq) == 0 {
		return nil
	}
	_, err := n.w.Write(seq)
	return err
}
