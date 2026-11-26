package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
)

// Hub mode keeps one roomState per room the user may access. The session
// is subscribed to all of them; m.room is the active one, whose entries
// are in m.entries while it is shown.

const (
	sidebarWidth    = 26 // including the separator column
	sidebarMinWidth = 80 // narrower terminals hide the sidebar unless asked
)

type roomState struct {
	info    proto.RoomInfo
	entries []entry // conversation, once loaded
	loaded  bool    // history received at least once
	unread  int
	last    *proto.Message // newest message, for the preview
	users   []string       // online with access
	here    []string       // viewing it (when the hub shares that)
	muted   bool
}

// allowedRooms returns the rooms shown in the sidebar, in hub order.
func (m *model) allowedRooms() []string {
	var out []string
	for _, r := range m.rooms {
		if _, ok := m.roomStates[r.Name]; ok {
			out = append(out, r.Name)
		}
	}
	return out
}

// syncRooms updates room states from a room list (welcome or rooms frame):
// new allowed rooms are added, rooms without access are dropped.
func (m *model) syncRooms(rooms []proto.RoomInfo) {
	m.rooms = rooms
	keep := map[string]bool{}
	for _, r := range rooms {
		if !r.Allowed {
			continue
		}
		keep[r.Name] = true
		st := m.roomStates[r.Name]
		if st == nil {
			st = &roomState{}
			m.roomStates[r.Name] = st
			if r.Last != nil {
				last := *r.Last
				st.last = &last
			}
		}
		st.info = r
	}
	for name := range m.roomStates {
		if !keep[name] {
			delete(m.roomStates, name)
		}
	}
}

// switchRoom makes name the active room: cached messages show at once and
// the hub sends the up-to-date history.
func (m *model) switchRoom(name string) {
	st := m.roomStates[name]
	if st == nil {
		m.addError(fmt.Sprintf("no room #%s (or you don't have access)", name))
		return
	}
	if old := m.roomStates[m.room]; old != nil && name != m.room {
		old.entries = m.entries
	}
	m.room = name
	st.unread = 0
	m.unseen = 0
	m.users, m.here = st.users, st.here
	if st.loaded {
		m.entries = st.entries
	} else {
		m.entries = nil
		m.addSystem("loading #" + name + "…")
	}
	m.send(proto.Frame{Type: proto.TypeJoin, Room: name})
	m.layout()
	m.refresh(true)
}

// moveRoom switches to the room d positions away in the sidebar.
func (m *model) moveRoom(d int) {
	rooms := m.allowedRooms()
	for i, r := range rooms {
		if r == m.room {
			m.switchRoom(rooms[(i+d+len(rooms))%len(rooms)])
			return
		}
	}
}

// roomEntry builds the entry for a hub message, registering its attachment.
func (m *model) roomEntry(msg proto.Message) entry {
	var a *attachment
	if fi := msg.File; fi != nil && files.ValidID(fi.ID) {
		a = m.attByID[fi.ID]
		if a == nil {
			clean := *fi
			clean.Name = files.SanitizeName(fi.Name)
			a = m.addAttachment(clean, proto.Sanitize(msg.From) == m.o.User)
		}
		a.room = msg.Room
	}
	from := proto.Sanitize(msg.From)
	if a != nil {
		a.from, a.ts = from, msg.TS
	}
	return entry{kind: kindMsg, ts: msg.TS, from: from, body: proto.Sanitize(msg.Body), att: a}
}

// addHubMsg adds a live hub message to its room.
func (m *model) addHubMsg(msg proto.Message) {
	st := m.roomStates[msg.Room]
	if st == nil {
		return
	}
	last := msg
	st.last = &last
	if msg.Room == m.room {
		e := m.roomEntry(msg)
		m.entries = append(m.entries, e)
		m.afterNewEntry(e.from)
		return
	}
	if st.loaded {
		st.entries = append(st.entries, m.roomEntry(msg))
	} else if msg.File != nil {
		m.roomEntry(msg) // register the attachment so /get works from anywhere
	}
	if proto.Sanitize(msg.From) != m.o.User {
		st.unread++
	}
}

func (m *model) handleHubFrame(f proto.Frame) tea.Cmd {
	switch f.Type {
	case proto.TypeWelcome:
		m.showActive = f.ShowActive
		m.syncRooms(f.Rooms)
		rooms := m.allowedRooms()
		if len(rooms) == 0 {
			m.end("you don't have access to any room on this hub")
			return nil
		}
		first := rooms[0]
		if want := m.o.Room; want != "" {
			if m.roomStates[want] != nil {
				first = want
			} else {
				m.notes = append(m.notes, fmt.Sprintf("no room #%s (or no access); opened #%s", want, first))
			}
		}
		m.room = first
		m.send(proto.Frame{Type: proto.TypeJoin, Room: first})

	case proto.TypeJoined:
		st := m.roomStates[f.Room]
		if st == nil {
			return nil
		}
		st.loaded = true
		st.users, st.here = f.Users, f.Here
		st.entries = []entry{{kind: kindSystem, ts: nowFunc(), body: fmt.Sprintf("#%s — %s", f.Room, describeRoom(st.info, false))}}
		for _, h := range f.History {
			h.Room = f.Room
			st.entries = append(st.entries, m.roomEntry(h))
		}
		if n := len(f.History); n > 0 {
			last := f.History[n-1]
			st.last = &last
		}
		if f.Room != m.room {
			return nil // switched away again before the history arrived
		}
		for _, n := range m.notes {
			st.entries = append(st.entries, entry{kind: kindError, ts: nowFunc(), body: n})
		}
		m.notes = nil
		m.entries = st.entries
		m.users, m.here = st.users, st.here
		m.state = stChat
		m.layout()
		m.refresh(true)

	case proto.TypeMsg:
		if f.Msg == nil {
			return nil
		}
		msg := *f.Msg
		st := m.roomStates[msg.Room]
		if st == nil {
			return nil
		}
		m.addHubMsg(msg)
		if from := proto.Sanitize(msg.From); from != m.o.User && !st.muted {
			m.notify(from, msg.Room, notifyBody(msg))
		}

	case proto.TypePresence:
		if st := m.roomStates[f.Room]; st != nil {
			st.users, st.here = f.Users, f.Here
			if f.Room == m.room {
				m.users, m.here = f.Users, f.Here
			}
		}

	case proto.TypeWho:
		line := "online in #" + f.Room + ": " + strings.Join(f.Users, ", ")
		if m.showActive {
			line += " · here: " + strings.Join(f.Here, ", ")
		}
		m.addSystem(line)

	case proto.TypeRooms:
		m.syncRooms(f.Rooms)
		if m.roomsRequested {
			m.roomsRequested = false
			for _, r := range f.Rooms {
				if r.Allowed {
					m.addSystem(m.roomLine(r))
				}
			}
		}
		m.layout()

	case proto.TypeError:
		msg := proto.Sanitize(f.Error)
		switch {
		case m.state == stHandshake && m.room == "":
			m.end("server refused: " + msg)
		case f.Code == proto.CodeRemoved:
			delete(m.roomStates, m.room)
			rooms := m.allowedRooms()
			if len(rooms) == 0 {
				m.end(msg + "; no other rooms are available")
				return nil
			}
			m.notes = append(m.notes, msg)
			m.room = ""
			m.switchRoom(rooms[0])
		default:
			m.addError(msg)
		}
	}
	return nil
}

// cmdMute handles /mute [room].
func (m *model) cmdMute(args []string) {
	name := m.room
	if len(args) > 0 {
		name = strings.TrimPrefix(args[0], "#")
	}
	st := m.roomStates[name]
	if st == nil {
		m.addError("no room #" + name)
		return
	}
	st.muted = !st.muted
	if st.muted {
		m.addSystem("#" + name + " muted: no notifications from it")
	} else {
		m.addSystem("#" + name + " unmuted")
	}
}

// --- layout ---

func (m *model) sidebarVisible() bool {
	if m.o.Mode != ModeHub || len(m.roomStates) == 0 || !m.sidebarOn {
		return false
	}
	return m.width >= sidebarMinWidth || m.sidebarForced
}

// toggleSidebar handles /sidebar and ctrl+b.
func (m *model) toggleSidebar() {
	if m.o.Mode != ModeHub {
		m.addError("there are no rooms in a peer-to-peer chat")
		return
	}
	if m.sidebarVisible() {
		m.sidebarOn, m.sidebarForced = false, false
	} else {
		m.sidebarOn, m.sidebarForced = true, m.width < sidebarMinWidth
	}
	m.layout()
	m.refresh(false)
}

// chatWidth is the width of the conversation column.
func (m *model) chatWidth() int {
	if m.sidebarVisible() {
		return max(20, m.width-sidebarWidth)
	}
	return m.width
}

func (m *model) unreadElsewhere() int {
	n := 0
	for name, st := range m.roomStates {
		if name != m.room && !st.muted {
			n += st.unread
		}
	}
	return n
}

// sidebarLines renders the sidebar, height lines tall, and records which
// room each line belongs to (for mouse clicks).
func (m *model) sidebarLines(height int) []string {
	inner := sidebarWidth - 1 // one column for the separator
	var rows []string
	var rowRoom []string
	for i, name := range m.allowedRooms() {
		st := m.roomStates[name]
		active := name == m.room
		marker := " "
		if active {
			marker = "▌"
		}
		label := "#" + name
		if i < 9 {
			label = strconv.Itoa(i+1) + " " + label
		}
		badge := ""
		switch {
		case st.muted && st.unread > 0:
			badge = styleDim.Render(fmt.Sprintf("🔕%d", st.unread))
		case st.muted:
			badge = styleDim.Render("🔕")
		case st.unread > 0:
			badge = styleNotice.Render(strconv.Itoa(st.unread))
		}
		nameStyle := lipgloss.NewStyle()
		switch {
		case active:
			nameStyle = styleSel
		case st.muted:
			nameStyle = styleDim
		case st.unread > 0:
			nameStyle = lipgloss.NewStyle().Bold(true)
		}
		space := inner - 1 - ansi.StringWidth(badge) - 1
		line1 := styleSel.Render(marker) + nameStyle.Render(padRight(ansi.Truncate(label, space, "…"), space)) + badge + " "

		preview := "no messages yet"
		if l := st.last; l != nil {
			who := proto.Sanitize(l.From)
			if who == m.o.User {
				who = "you"
			}
			text := strings.ReplaceAll(proto.Sanitize(l.Body), "\n", " ")
			if l.File != nil {
				text = "📎 " + files.SanitizeName(l.File.Name)
			}
			preview = who + ": " + text
		}
		if m.showActive && len(st.here) > 0 && !active {
			// 👤 has an unambiguous width of 2 in every terminal (👁 does not).
			preview = fmt.Sprintf("👤%d %s", len(st.here), preview)
		}
		line2 := "   " + styleDim.Render(ansi.Truncate(preview, inner-4, "…"))
		rows = append(rows, line1, padRight(line2, inner))
		rowRoom = append(rowRoom, name, name)
	}
	footer := []string{styleDim.Render(padRight(" alt+↑↓ rooms", inner)), styleDim.Render(padRight(" ctrl+b hide", inner))}

	// Keep the active room visible when there are more rooms than space.
	avail := max(1, height-len(footer)-1)
	start := 0
	for i, r := range rowRoom {
		if r == m.room {
			if i+2 > avail {
				start = i + 2 - avail
			}
			break
		}
	}
	end := min(len(rows), start+avail)
	m.sidebarRows = append([]string{""}, rowRoom[start:end]...) // line 0: title
	title := styleDim.Render(padRight(" Rooms", inner))
	out := append([]string{title}, rows[start:end]...)
	for len(out) < height-len(footer) {
		out = append(out, strings.Repeat(" ", inner))
	}
	out = append(out, footer...)
	sep := styleDim.Render("│")
	for i := range out {
		out[i] = padRight(out[i], inner) + sep
	}
	return out[:height]
}

// sidebarClick switches to the room under a click on screen line y.
func (m *model) sidebarClick(x, y int) bool {
	if !m.sidebarVisible() || x >= sidebarWidth-1 {
		return false
	}
	line := y - 1 // the header is line 0
	if line >= 0 && line < len(m.sidebarRows) && m.sidebarRows[line] != "" {
		m.switchRoom(m.sidebarRows[line])
		return true
	}
	return false
}
