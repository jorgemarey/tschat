//go:build unix

package images

import (
	"bytes"
	"os"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// DetectKitty asks the terminal whether it supports the kitty graphics
// protocol. It sends a kitty query followed by a Primary Device Attributes
// request: every terminal answers the latter, so we know when to stop
// waiting, and a kitty-capable terminal answers the query first.
//
// It must run before the TUI takes over the terminal. It returns false if
// stdin/stdout are not a terminal or nothing answers within timeout.
func DetectKitty(timeout time.Duration) bool {
	in, out := int(os.Stdin.Fd()), os.Stdout
	if !term.IsTerminal(in) || !term.IsTerminal(int(out.Fd())) {
		return false
	}
	state, err := term.MakeRaw(in)
	if err != nil {
		return false
	}
	defer term.Restore(in, state)

	// A 1×1 RGB image query: a=q checks support without storing anything.
	if _, err := out.WriteString("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\\x1b[c"); err != nil {
		return false
	}
	var resp []byte
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 256)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false
		}
		fds := []unix.PollFd{{Fd: int32(in), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(left/time.Millisecond)+1)
		if err != nil && err != unix.EINTR {
			return false
		}
		if n <= 0 {
			continue
		}
		k, err := unix.Read(in, buf)
		if err != nil || k <= 0 {
			return false
		}
		resp = append(resp, buf[:k]...)
		if kitty := bytes.Contains(resp, []byte("\x1b_Gi=31;OK")); kitty {
			drainUntilDA(in, resp, deadline)
			return true
		}
		if containsDA(resp) {
			return false
		}
	}
}

// containsDA reports whether b contains a Primary Device Attributes
// response: ESC [ ? ... c
func containsDA(b []byte) bool {
	i := bytes.Index(b, []byte("\x1b[?"))
	return i >= 0 && bytes.IndexByte(b[i:], 'c') > 0
}

// drainUntilDA consumes the rest of the terminal's answer so it does not
// show up as keystrokes in the TUI.
func drainUntilDA(in int, resp []byte, deadline time.Time) {
	buf := make([]byte, 256)
	for !containsDA(resp) {
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		fds := []unix.PollFd{{Fd: int32(in), Events: unix.POLLIN}}
		if n, err := unix.Poll(fds, int(left/time.Millisecond)+1); err != nil || n <= 0 {
			return
		}
		k, err := unix.Read(in, buf)
		if err != nil || k <= 0 {
			return
		}
		resp = append(resp, buf[:k]...)
	}
}

// CellSize returns the terminal's cell size in pixels, or 0, 0 if unknown.
func CellSize() (w, h int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return 0, 0
	}
	return int(ws.Xpixel) / int(ws.Col), int(ws.Ypixel) / int(ws.Row)
}
