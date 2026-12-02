package tui

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/proto"
)

// Hub connections are kept alive with a heartbeat and re-established when
// they drop:
//
//   - The welcome advertises a ping interval. The client pings at that
//     interval and treats three intervals without any frame as a dead
//     connection (client.ErrSilent).
//   - When the connection drops during a chat, the model goes offline and
//     redials with growing waits (1s, 2s, 4s, … up to Options.ReconnectMax,
//     then every ReconnectMax) until it is back or the user quits.
//   - Once back, the hub's welcome refreshes the rooms and the active room
//     is joined again; its history is merged into what is already shown.

type (
	retryMsg    struct{ gen int }
	tickMsg     struct{}
	redialedMsg struct {
		sess Session
		err  error
	}
	pingMsg struct {
		conn     *client.Conn
		interval time.Duration
	}
)

// lostReason describes why the connection ended.
func (m *model) lostReason(err error) string {
	switch {
	case m.o.Mode == ModeP2P && m.peer != "":
		return m.peer + " left the chat"
	case errors.Is(err, client.ErrSilent):
		return "connection lost: " + err.Error()
	case errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed):
		return "connection closed"
	}
	return "connection lost: " + err.Error()
}

// connLost handles the end of the current connection.
func (m *model) connLost(err error) tea.Cmd {
	reason := m.lostReason(err)
	canRetry := m.o.Mode == ModeHub && m.o.ReconnectMax > 0 && (m.state == stChat || m.offline)
	if !canRetry {
		m.end(reason)
		return nil
	}
	first := !m.offline
	m.offline, m.awaitWelcome = true, false
	if m.conn != nil {
		go m.conn.Close() // may wait briefly to drain
		m.conn = nil
	}
	close(m.outbox) // stops the writer
	m.outbox = make(chan proto.Frame, 64)
	if first {
		m.attempt = 0
		m.addError(reason + "; reconnecting…")
		m.notifySystem("connection to the hub lost; reconnecting")
	} else {
		m.lastDialErr = reason
	}
	return m.scheduleRetry()
}

// scheduleRetry waits before the next attempt, longer each time.
func (m *model) scheduleRetry() tea.Cmd {
	m.attempt++
	d := backoff(m.attempt, m.o.ReconnectMax)
	m.retryAt = nowFunc().Add(d)
	m.retryGen++
	gen := m.retryGen
	return tea.Batch(tea.Tick(d, func(time.Time) tea.Msg { return retryMsg{gen} }), m.startTick())
}

// backoff is the wait before attempt n (1-based): 1s, 2s, 4s, … capped at
// max, with ±20% jitter below the cap so many clients don't retry in step.
func backoff(n int, max time.Duration) time.Duration {
	d := time.Second
	for i := 1; i < n && d < max; i++ {
		d *= 2
	}
	if d >= max {
		return max
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return min(max, time.Duration(float64(d)*jitter))
}

// startTick runs a once-a-second tick while offline, for the countdown.
func (m *model) startTick() tea.Cmd {
	if m.ticking {
		return nil
	}
	m.ticking = true
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// reconnectNow handles /reconnect: retry at once instead of waiting.
func (m *model) reconnectNow() tea.Cmd {
	switch {
	case !m.offline:
		m.addSystem("already connected")
		return nil
	case m.dialing || m.conn != nil:
		m.addSystem("already reconnecting…")
		return nil
	}
	m.retryGen++
	return m.redial()
}

func (m *model) redial() tea.Cmd {
	m.dialing = true
	ctx, connect := m.ctx, m.o.Connect
	return func() tea.Msg {
		sess, err := connect(ctx, func(Status) {})
		return redialedMsg{sess, err}
	}
}

// handleReconnect handles the messages of the reconnection machinery.
func (m *model) handleReconnect(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tickMsg:
		m.ticking = false
		if m.offline && m.state != stEnded {
			return m.startTick() // the header redraws with the new countdown
		}

	case retryMsg:
		if m.offline && !m.dialing && m.conn == nil && msg.gen == m.retryGen && m.state != stEnded {
			return m.redial()
		}

	case redialedMsg:
		m.dialing = false
		if m.state == stEnded {
			if msg.err == nil {
				msg.sess.Conn.Close()
			}
			return nil
		}
		if msg.err != nil {
			m.lastDialErr = msg.err.Error()
			return m.scheduleRetry()
		}
		m.attach(msg.sess) // still offline until the hub welcomes us
		return m.recvCmd()

	case pingMsg:
		if msg.conn != m.conn || m.state == stEnded {
			return nil // that connection is gone; its pings stop
		}
		m.send(proto.Frame{Type: proto.TypePing})
		return pingAfter(msg.conn, msg.interval)
	}
	return nil
}

// startHeartbeat starts pinging the hub when its welcome asks for it.
func (m *model) startHeartbeat(seconds int) tea.Cmd {
	if seconds <= 0 || m.conn == nil {
		return nil
	}
	interval := time.Duration(seconds) * time.Second
	m.conn.SetReadTimeout(3 * interval)
	return pingAfter(m.conn, interval)
}

func pingAfter(conn *client.Conn, interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(time.Time) tea.Msg { return pingMsg{conn, interval} })
}

// backOnline is called when the hub welcomed a reconnected session.
func (m *model) backOnline() {
	m.offline, m.attempt, m.lastDialErr = false, 0, ""
	m.retryGen++ // cancel a pending retry
	m.rejoined = true
	m.notifySystem("reconnected to the hub")
}

// offlineStatus is the header text while offline.
func (m *model) offlineStatus() string {
	switch {
	case m.conn != nil:
		return "reconnecting: handshaking…"
	case m.dialing:
		return fmt.Sprintf("reconnecting (attempt %d)…", m.attempt)
	}
	s := "disconnected · retrying in " + formatWait(m.retryAt.Sub(nowFunc()))
	if m.lastDialErr != "" {
		s += " (" + m.lastDialErr + ")"
	}
	return s + " · /reconnect"
}

func formatWait(d time.Duration) string {
	d = max(0, d.Round(time.Second))
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
}

// notConnected reports (and tells the user) that the hub is unreachable.
func (m *model) notConnected() bool {
	if m.offline {
		m.addError("not connected; try again once reconnected")
		return true
	}
	return false
}

// notifySystem sends a desktop notification about the connection.
func (m *model) notifySystem(body string) {
	n := m.o.Notifier
	if n == nil || m.notifyOff || (m.focused && !m.o.NotifyAlways) {
		return
	}
	n.Notify("tschat", body)
}
