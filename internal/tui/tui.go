// Package tui is the Bubble Tea terminal client for hub and peer-to-peer
// chats.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/emoji"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/images"
	"github.com/jorgemarey/tschat/internal/notify"
	"github.com/jorgemarey/tschat/internal/proto"
)

// Mode selects hub or peer-to-peer behaviour.
type Mode int

const (
	ModeHub Mode = iota
	ModeP2P
)

// Status is a progress report shown while connecting.
type Status struct {
	Text string
	Addr string // p2p host: the address to share
}

// Session is an established connection.
type Session struct {
	Conn *client.Conn
	Host *client.Host // p2p host only: accepts the joiner's transfer connections
}

// ConnectFunc establishes the connection, reporting progress via report.
type ConnectFunc func(ctx context.Context, report func(Status)) (Session, error)

// Options configures the TUI.
type Options struct {
	Mode           Mode
	User           string
	Room           string // hub: room to join directly (optional)
	Connect        ConnectFunc
	MaxMessageSize int   // p2p: outgoing message limit
	MaxAttachment  int64 // largest file to send (p2p) or receive; 0 = no limit
	DownloadDir    string
	Mouse          bool // capture the mouse (wheel scrolling); toggle with /mouse

	Notifier      *notify.Notifier // nil disables notifications entirely
	NotifyOff     bool             // start with notifications off (/notify turns them on)
	NotifyPreview bool             // include message text in notifications
	NotifyAlways  bool             // notify even while the terminal has focus

	Images   bool              // the terminal supports kitty graphics: enables /view
	CellSize func() (w, h int) // terminal cell size in pixels (0, 0 if unknown)
	Out      io.Writer         // terminal output for images; default os.Stdout
}

// Run runs the TUI until the user quits.
func Run(o Options) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.CellSize == nil {
		o.CellSize = images.CellSize
	}
	m := newModel(o, cancel)
	m.ctx = ctx
	opts := []tea.ProgramOption{tea.WithAltScreen(), tea.WithReportFocus()}
	if o.Mouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	p := tea.NewProgram(m, opts...)
	m.prog = p
	go m.connect(ctx)
	_, err := p.Run()
	m.clearImage()
	cancel()
	if m.conn != nil {
		m.conn.Close()
	}
	if m.host != nil {
		m.host.Close()
	}
	if err != nil {
		return err
	}
	return m.exitErr
}

type state int

const (
	stConnecting state = iota
	stHandshake
	stPicking
	stChat
	stEnded
)

type entryKind int

const (
	kindMsg entryKind = iota
	kindSystem
	kindError
)

type entry struct {
	kind entryKind
	ts   time.Time
	from string
	body string
	att  *attachment // file message
}

// Bubble Tea messages.
type (
	statusMsg    Status
	connectedMsg struct{ sess Session }
	connErrMsg   struct{ err error }
	frameMsg     struct{ f proto.Frame }
	recvErrMsg   struct{ err error }
)

type model struct {
	o       Options
	prog    *tea.Program
	ctx     context.Context
	cancel  context.CancelFunc
	conn    *client.Conn
	host    *client.Host
	outbox  chan proto.Frame
	exitErr error

	focused   bool
	showHelp  bool
	notifyOff bool

	// autocompletion
	sugg       []suggestion
	suggSel    int
	suggHidden bool   // closed with esc until the input changes
	suggFor    string // input the suggestions were computed for

	// attachments
	atts       map[int]*attachment
	attByID    map[string]*attachment
	nextAtt    int
	uploads    map[int]*upload
	nextUpload int
	offers     client.Offers // p2p: files we offered
	wanted     client.Wanted // p2p host: files we asked the joiner to push

	// image viewer
	viewer    *viewer
	viewGen   int
	viewCache []string // file IDs whose bytes are kept, oldest first

	state   state
	status  Status
	err     string
	wasChat bool // ended while chatting: keep showing the conversation

	// hub
	room    string
	rooms   []proto.RoomInfo
	users   []string
	pick    int
	pickErr string
	// p2p
	peer string

	entries []entry
	vp      viewport.Model
	input   textarea.Model
	mouse   bool
	unseen  int // messages that arrived while scrolled up
	width   int
	height  int
}

const maxInputLines = 5

func newModel(o Options, cancel context.CancelFunc) *model {
	in := textarea.New()
	in.Placeholder = "Message… (enter send · alt+enter / ctrl+j newline · /help)"
	in.Prompt = "> "
	in.ShowLineNumbers = false
	in.SetHeight(1)
	in.MaxHeight = maxInputLines
	in.FocusedStyle.CursorLine = lipgloss.NewStyle()
	in.FocusedStyle.Placeholder = styleDim
	in.FocusedStyle.Prompt = styleSel
	in.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	in.Focus()
	if o.MaxMessageSize > 0 {
		in.CharLimit = o.MaxMessageSize
	} else {
		in.CharLimit = 0
	}
	return &model{
		o:         o,
		ctx:       context.Background(),
		cancel:    cancel,
		outbox:    make(chan proto.Frame, 64),
		status:    Status{Text: "starting…"},
		vp:        viewport.New(80, 20),
		input:     in,
		mouse:     o.Mouse,
		focused:   true,
		notifyOff: o.NotifyOff,
		atts:      map[int]*attachment{},
		attByID:   map[string]*attachment{},
		uploads:   map[int]*upload{},
	}
}

// connect runs in its own goroutine.
func (m *model) connect(ctx context.Context) {
	sess, err := m.o.Connect(ctx, func(s Status) { m.prog.Send(statusMsg(s)) })
	if err != nil {
		if ctx.Err() == nil {
			m.prog.Send(connErrMsg{err})
		}
		return
	}
	m.prog.Send(connectedMsg{sess})
}

func (m *model) recvCmd() tea.Cmd {
	conn := m.conn
	return func() tea.Msg {
		f, err := conn.Recv()
		if err != nil {
			return recvErrMsg{err}
		}
		return frameMsg{f}
	}
}

// writeLoop sends queued frames in order.
func (m *model) writeLoop(conn *client.Conn) {
	for f := range m.outbox {
		if err := conn.Send(f); err != nil {
			m.prog.Send(recvErrMsg{err})
			return
		}
	}
}

func (m *model) send(f proto.Frame) {
	select {
	case m.outbox <- f:
	default:
		m.addError("outgoing queue full; message dropped")
	}
}

func (m *model) Init() tea.Cmd { return textarea.Blink }

// layout sizes the viewport and input to the window. The input grows with
// its content up to maxInputLines.
func (m *model) layout() {
	lines := min(maxInputLines, max(1, m.input.LineCount()))
	m.input.SetWidth(max(10, m.width))
	m.input.SetHeight(lines)
	m.vp.Width = m.width
	extra := len(m.uploadLines()) + len(m.suggestionLines())
	atBottom := m.vp.AtBottom()
	m.vp.Height = max(1, m.height-2-lines-extra) // header + separator + input
	if atBottom {
		// Keep following the conversation when the input, uploads or
		// suggestions take more or less room.
		m.vp.GotoBottom()
	}
}

// cmdNotify handles /notify [on|off].
func (m *model) cmdNotify(args []string) {
	if m.o.Notifier == nil {
		m.addError("notifications are unavailable")
		return
	}
	switch {
	case len(args) == 0:
		m.notifyOff = !m.notifyOff
	case args[0] == "on":
		m.notifyOff = false
	case args[0] == "off":
		m.notifyOff = true
	default:
		m.addError("usage: /notify [on|off]")
		return
	}
	if m.notifyOff {
		m.addSystem("notifications off")
		return
	}
	when := "when the terminal is not focused"
	if m.o.NotifyAlways {
		when = "for every message"
	}
	m.addSystem(fmt.Sprintf("notifications on (%s, %s)", m.o.Notifier.Mode(), when))
}

// notify shows a desktop notification unless the user is looking at the chat.
func (m *model) notify(from, room, body string) {
	n := m.o.Notifier
	if n == nil || m.notifyOff || (m.focused && !m.o.NotifyAlways) {
		return
	}
	title := "tschat · " + from
	if room != "" {
		title += " in #" + room
	}
	if !m.o.NotifyPreview {
		body = "new message"
	}
	n.Notify(title, body)
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		m.refresh(true)
		return m, m.viewerResized()

	case viewDataMsg, viewDecodedMsg, viewDrawMsg, viewSeqMsg:
		return m, m.handleViewer(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.FocusMsg:
		m.focused = true
		return m, nil
	case tea.BlurMsg:
		m.focused = false
		return m, nil

	case hostTransferMsg:
		if msg.Data != nil || (msg.Incoming && msg.Err != nil && m.viewer != nil && m.viewer.att.info.ID == msg.FileID && m.viewer.loading) {
			return m, m.handleViewer(viewDataMsg{fileID: msg.FileID, data: msg.Data, err: msg.Err})
		}
		m.handleTransfer(msg)
		return m, nil
	case uploadMsg, offerReadyMsg, progressMsg, transferDoneMsg:
		m.handleTransfer(msg)
		return m, nil

	case tea.MouseMsg:
		if m.state == stChat || (m.state == stEnded && m.wasChat) {
			var cmd tea.Cmd
			m.vp, cmd = m.vp.Update(msg)
			m.markSeen()
			return m, cmd
		}
		return m, nil

	case statusMsg:
		m.status = Status(msg)
		return m, nil

	case connectedMsg:
		m.conn, m.host = msg.sess.Conn, msg.sess.Host
		if m.host != nil {
			go m.serveHost(m.host)
		}
		go m.writeLoop(m.conn)
		m.state = stHandshake
		m.status = Status{Text: "handshaking…"}
		m.send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: m.o.User})
		return m, m.recvCmd()

	case connErrMsg:
		m.end(msg.err.Error())
		return m, nil

	case recvErrMsg:
		if m.state == stEnded {
			return m, nil
		}
		reason := "connection closed"
		if m.o.Mode == ModeP2P && m.peer != "" {
			reason = m.peer + " left the chat"
		} else if !errors.Is(msg.err, io.EOF) && !errors.Is(msg.err, net.ErrClosed) {
			reason = "connection lost: " + msg.err.Error()
		}
		m.end(reason)
		return m, nil

	case frameMsg:
		var cmd tea.Cmd
		if m.o.Mode == ModeP2P {
			cmd = m.handleP2PFrame(msg.f)
		} else {
			cmd = m.handleHubFrame(msg.f)
		}
		if m.state == stEnded {
			return m, cmd
		}
		return m, tea.Batch(cmd, m.recvCmd())
	}
	return m, nil
}

func (m *model) end(reason string) {
	m.wasChat = m.state == stChat
	m.state = stEnded
	m.err = reason
	if m.wasChat {
		m.addError(reason)
	} else {
		m.exitErr = errors.New(reason)
	}
}

func (m *model) quit() (tea.Model, tea.Cmd) {
	m.cancel()
	return m, tea.Quit
}

func (m *model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if k.Type == tea.KeyCtrlC {
		return m.quit()
	}
	if m.viewer != nil {
		return m, m.viewerKey(k)
	}
	if m.showHelp {
		switch k.String() {
		case "esc", "q", "enter", "?":
			m.showHelp = false
		}
		return m, nil
	}
	switch m.state {
	case stEnded:
		switch k.String() {
		case "q", "esc", "enter":
			return m.quit()
		}
		return m, nil
	case stConnecting, stHandshake:
		if k.String() == "esc" {
			return m.quit()
		}
		return m, nil
	case stPicking:
		switch k.String() {
		case "up", "k":
			m.movePick(-1)
		case "down", "j":
			m.movePick(1)
		case "enter":
			if m.pick < len(m.rooms) && m.rooms[m.pick].Allowed {
				m.pickErr = ""
				m.send(proto.Frame{Type: proto.TypeJoin, Room: m.rooms[m.pick].Name})
			}
		case "?":
			m.showHelp = true
		case "q", "esc":
			return m.quit()
		}
		return m, nil
	}

	// Chat.
	if m.suggestionsVisible() {
		switch k.Type {
		case tea.KeyTab:
			m.acceptSuggestion()
			return m, nil
		case tea.KeyUp:
			m.moveSuggestion(-1)
			return m, nil
		case tea.KeyDown:
			m.moveSuggestion(1)
			return m, nil
		case tea.KeyEsc:
			m.suggHidden = true
			m.layout()
			return m, nil
		}
	}
	if k.Type == tea.KeyTab {
		return m, nil // nothing to complete; don't insert a tab
	}
	if k.Type == tea.KeyEnter && !k.Alt {
		line := m.input.Value()
		m.input.Reset()
		m.updateSuggestions()
		m.layout()
		return m.submit(line)
	}
	empty := m.input.Value() == ""
	switch {
	case k.Type == tea.KeyPgUp:
		m.vp.HalfViewUp()
	case k.Type == tea.KeyPgDown:
		m.vp.HalfViewDown()
	case empty && k.Type == tea.KeyUp:
		m.vp.LineUp(1)
	case empty && k.Type == tea.KeyDown:
		m.vp.LineDown(1)
	case empty && k.Type == tea.KeyHome:
		m.vp.GotoTop()
	case empty && k.Type == tea.KeyEnd:
		m.vp.GotoBottom()
	default:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		m.updateSuggestions()
		m.layout()
		return m, cmd
	}
	m.markSeen()
	return m, nil
}

// markSeen clears the new-messages indicator once the view is at the bottom.
func (m *model) markSeen() {
	if m.vp.AtBottom() {
		m.unseen = 0
	}
}

func (m *model) movePick(d int) {
	if len(m.rooms) == 0 {
		return
	}
	m.pick = (m.pick + d + len(m.rooms)) % len(m.rooms)
}

func (m *model) submit(line string) (tea.Model, tea.Cmd) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return m, nil
	}
	if strings.HasPrefix(trimmed, "/") {
		fields := strings.Fields(trimmed)
		cmd, args := fields[0], fields[1:]
		switch cmd {
		case "/quit", "/q", "/exit":
			return m.quit()
		case "/help", "/?", "/h":
			m.showHelp = true
			return m, nil
		case "/send", "/file":
			return m, m.cmdSend(strings.TrimSpace(strings.TrimPrefix(trimmed, cmd)))
		case "/get", "/download":
			return m, m.cmdGet(strings.Join(args, " "))
		case "/view", "/v":
			return m, m.cmdView(strings.Join(args, " "))
		case "/notify":
			m.cmdNotify(args)
			return m, nil
		case "/mouse":
			m.mouse = !m.mouse
			if m.mouse {
				m.addSystem("mouse on: wheel scrolls; hold shift to select text")
				return m, tea.EnableMouseCellMotion
			}
			m.addSystem("mouse off: text selection works normally; scroll with PgUp/PgDn")
			return m, tea.DisableMouse
		}
		if m.o.Mode == ModeHub {
			switch cmd {
			case "/join", "/j":
				if len(args) != 1 {
					m.addError("usage: /join <room>")
				} else {
					m.send(proto.Frame{Type: proto.TypeJoin, Room: strings.TrimPrefix(args[0], "#")})
				}
				return m, nil
			case "/rooms":
				m.send(proto.Frame{Type: proto.TypeRooms})
				return m, nil
			case "/who":
				f := proto.Frame{Type: proto.TypeWho}
				if len(args) > 0 {
					f.Room = strings.TrimPrefix(args[0], "#")
				}
				m.send(f)
				return m, nil
			}
		}
		if !strings.HasPrefix(trimmed, "//") {
			m.addError("unknown command " + cmd + " (try /help; start with // to send a literal /)")
			return m, nil
		}
		line = trimmed[1:]
	}

	line = emoji.Replace(line) // complete :codes: typed out by hand
	if m.o.Mode == ModeHub {
		m.send(proto.Frame{Type: proto.TypeSend, Body: line})
		return m, nil
	}
	body := proto.Sanitize(line)
	if body == "" {
		return m, nil
	}
	if m.o.MaxMessageSize > 0 && len(body) > m.o.MaxMessageSize {
		m.addError(fmt.Sprintf("message too long (%d > %d bytes)", len(body), m.o.MaxMessageSize))
		return m, nil
	}
	msg := proto.Message{From: m.o.User, Body: body, TS: time.Now().UTC()}
	m.send(proto.Frame{Type: proto.TypeMsg, Msg: &msg})
	m.addMsg(msg)
	return m, nil
}

func (m *model) handleHubFrame(f proto.Frame) tea.Cmd {
	switch f.Type {
	case proto.TypeWelcome:
		m.rooms = f.Rooms
		m.state = stPicking
		m.selectFirstAllowed()
		if m.o.Room != "" {
			m.send(proto.Frame{Type: proto.TypeJoin, Room: m.o.Room})
		}
	case proto.TypeJoined:
		m.room = f.Room
		m.users = f.Users
		m.entries = nil
		m.addSystem(fmt.Sprintf("joined #%s — %s", f.Room, m.roomSummary(f.Room)))
		for _, h := range f.History {
			m.addHubMsg(h)
		}
		if len(f.History) > 0 {
			m.addSystem("— end of history —")
		}
		m.state = stChat
		m.refresh(true)
	case proto.TypeMsg:
		if f.Msg != nil && f.Msg.Room == m.room {
			m.addHubMsg(*f.Msg)
			if from := proto.Sanitize(f.Msg.From); from != m.o.User {
				m.notify(from, m.room, notifyBody(*f.Msg))
			}
		}
	case proto.TypePresence:
		if f.Room != m.room {
			break
		}
		if f.Event == proto.EventJoin {
			m.users = appendUnique(m.users, f.User)
			m.addSystem(proto.Sanitize(f.User) + " joined")
		} else {
			m.users = remove(m.users, f.User)
			m.addSystem(proto.Sanitize(f.User) + " left")
		}
	case proto.TypeWho:
		m.addSystem(fmt.Sprintf("online in #%s: %s", f.Room, strings.Join(f.Users, ", ")))
		if f.Room == m.room {
			m.users = f.Users
		}
	case proto.TypeRooms:
		m.rooms = f.Rooms
		if m.state == stPicking {
			m.selectFirstAllowed()
			break
		}
		for _, r := range f.Rooms {
			m.addSystem(m.roomLine(r))
		}
	case proto.TypeError:
		msg := proto.Sanitize(f.Error)
		switch {
		case m.state == stHandshake:
			m.end("server refused: " + msg)
		case f.Code == proto.CodeRemoved:
			m.room, m.users = "", nil
			m.state = stPicking
			m.pickErr = msg
			m.send(proto.Frame{Type: proto.TypeRooms})
		case m.state == stPicking:
			m.pickErr = msg
		default:
			m.addError(msg)
		}
	}
	return nil
}

func (m *model) handleP2PFrame(f proto.Frame) tea.Cmd {
	switch f.Type {
	case proto.TypeHello:
		if f.Proto != proto.Version {
			m.end(fmt.Sprintf("peer speaks protocol %d, we speak %d", f.Proto, proto.Version))
			return nil
		}
		if !proto.ValidUsername(f.User) {
			m.end("peer sent an invalid username")
			return nil
		}
		m.peer = f.User
		m.state = stChat
		m.addSystem(fmt.Sprintf("connected to %s · peer key %s", m.peer, m.conn.PeerKey.ShortString()))
		m.addSystem("this chat is ephemeral: nothing is stored, it ends when either side quits")
		if m.host != nil {
			m.notify(m.peer, "", "joined your chat")
		}
	case proto.TypeMsg:
		if m.peer == "" || f.Msg == nil {
			return nil
		}
		body := proto.Sanitize(f.Msg.Body)
		if m.o.MaxMessageSize > 0 && len(body) > m.o.MaxMessageSize {
			return nil
		}
		msg := proto.Message{From: m.peer, Body: body, TS: f.Msg.TS}
		var a *attachment
		if fi := f.Msg.File; fi != nil {
			if !validOffer(fi) || m.attByID[fi.ID] != nil {
				return nil
			}
			clean := *fi
			clean.Name = files.SanitizeName(fi.Name)
			msg.File = &clean
			a = m.addAttachment(clean, false)
		} else if body == "" {
			return nil
		}
		m.addEntry(msg, a)
		m.notify(m.peer, "", notifyBody(msg))
	case proto.TypeGet:
		m.p2pGet(f.File)
	}
	return nil
}

// validOffer checks an attachment announced by a p2p peer.
func validOffer(fi *proto.FileInfo) bool {
	return files.ValidID(fi.ID) && fi.Size > 0 && len(fi.SHA256) == 64
}

func notifyBody(m proto.Message) string {
	if m.File != nil {
		return "📎 " + files.SanitizeName(m.File.Name)
	}
	return proto.Sanitize(m.Body)
}

// addHubMsg adds a hub message, registering its attachment if any.
func (m *model) addHubMsg(msg proto.Message) {
	var a *attachment
	if fi := msg.File; fi != nil && files.ValidID(fi.ID) {
		a = m.attByID[fi.ID]
		if a == nil {
			clean := *fi
			clean.Name = files.SanitizeName(fi.Name)
			a = m.addAttachment(clean, proto.Sanitize(msg.From) == m.o.User)
		}
	}
	m.addEntry(msg, a)
}

func (m *model) selectFirstAllowed() {
	for i, r := range m.rooms {
		if r.Allowed {
			m.pick = i
			return
		}
	}
	m.pick = 0
}

func (m *model) roomByName(name string) (proto.RoomInfo, bool) {
	for _, r := range m.rooms {
		if r.Name == name {
			return r, true
		}
	}
	return proto.RoomInfo{}, false
}

func (m *model) roomSummary(name string) string {
	r, ok := m.roomByName(name)
	if !ok {
		return ""
	}
	return describeRoom(r, false)
}

func describeRoom(r proto.RoomInfo, online bool) string {
	parts := []string{r.Access}
	if r.Storage == "persistent" {
		if r.MaxMessages > 0 {
			parts = append(parts, fmt.Sprintf("persistent (last %d)", r.MaxMessages))
		} else {
			parts = append(parts, "persistent (unlimited)")
		}
	} else {
		parts = append(parts, "ephemeral")
	}
	parts = append(parts, fmt.Sprintf("max %dB", r.MaxMessageSize))
	if r.Attachments {
		parts = append(parts, "files ≤ "+files.HumanSize(r.MaxAttachment))
	} else {
		parts = append(parts, "no files")
	}
	if online {
		parts = append(parts, fmt.Sprintf("%d online", r.Online))
	}
	return strings.Join(parts, " · ")
}

func (m *model) roomLine(r proto.RoomInfo) string {
	s := fmt.Sprintf("#%s — %s", r.Name, describeRoom(r, true))
	if !r.Allowed {
		s += " [no access]"
	}
	if d := proto.Sanitize(r.Description); d != "" {
		s += " — " + d
	}
	return s
}

// --- entries & rendering ---

func (m *model) addMsg(msg proto.Message) { m.addEntry(msg, nil) }

func (m *model) addEntry(msg proto.Message, a *attachment) {
	from := proto.Sanitize(msg.From)
	if a != nil {
		a.from, a.ts = from, msg.TS
	}
	m.entries = append(m.entries, entry{kind: kindMsg, ts: msg.TS, from: from, body: proto.Sanitize(msg.Body), att: a})
	if from == m.o.User {
		m.refresh(true) // sending jumps to the latest message
		m.unseen = 0
		return
	}
	if !m.vp.AtBottom() {
		m.unseen++
	}
	m.refresh(false)
}

func (m *model) addSystem(s string) {
	m.entries = append(m.entries, entry{kind: kindSystem, ts: time.Now(), body: s})
	m.refresh(false)
}

func (m *model) addError(s string) {
	m.entries = append(m.entries, entry{kind: kindError, ts: time.Now(), body: s})
	m.refresh(false)
}

func (m *model) refresh(force bool) {
	atBottom := m.vp.AtBottom()
	m.vp.SetContent(renderEntries(m.entries, renderOpts{
		width: max(10, m.width-1), // keep a column free at the right edge
		self:  m.o.User,
		now:   time.Now(),
	}))
	if atBottom || force {
		m.vp.GotoBottom()
	}
}

func (m *model) View() string {
	if m.width == 0 {
		return ""
	}
	if m.viewer != nil {
		return m.viewViewer()
	}
	if m.showHelp {
		return m.viewHelp()
	}
	switch m.state {
	case stConnecting, stHandshake:
		return m.viewConnecting()
	case stPicking:
		return m.viewPicker()
	case stEnded:
		if !m.wasChat {
			return m.viewEnded()
		}
	}
	footer := m.input.View()
	if m.state == stEnded {
		footer = styleDim.Render("  chat ended · press q or enter to exit")
	}
	view := m.header() + "\n" + m.vp.View() + "\n"
	for _, l := range m.uploadLines() {
		view += l + "\n"
	}
	for _, l := range m.suggestionLines() {
		view += l + "\n"
	}
	return view + m.separator() + "\n" + footer
}

// separator is the line between the conversation and the input. It carries
// the new-messages indicator when scrolled up.
func (m *model) separator() string {
	if m.unseen == 0 || m.vp.AtBottom() {
		return styleDim.Render(strings.Repeat("─", m.width))
	}
	label := fmt.Sprintf(" ↓ %d new message", m.unseen)
	if m.unseen > 1 {
		label += "s"
	}
	label += " (End) "
	left := max(0, (m.width-ansi.StringWidth(label))/2)
	right := max(0, m.width-left-ansi.StringWidth(label))
	return styleDim.Render(strings.Repeat("─", left)) + styleNotice.Render(label) + styleDim.Render(strings.Repeat("─", right))
}

func (m *model) header() string {
	var s string
	if m.o.Mode == ModeP2P {
		s = fmt.Sprintf(" tschat p2p │ %s ⇄ %s │ peer key %s ", m.o.User, m.peer, m.conn.PeerKey.ShortString())
	} else {
		s = fmt.Sprintf(" tschat │ #%s │ %s │ %d online: %s ", m.room, m.o.User, len(m.users), strings.Join(m.users, ", "))
	}
	return styleHeader.Render(padTrunc(s, m.width))
}

func padTrunc(s string, w int) string {
	r := []rune(s)
	if len(r) > w {
		if w > 1 {
			return string(r[:w-1]) + "…"
		}
		return string(r[:w])
	}
	return s + strings.Repeat(" ", w-len(r))
}

func (m *model) viewConnecting() string {
	var b strings.Builder
	b.WriteString(styleHeader.Render(padTrunc(" tschat ", m.width)) + "\n\n")
	b.WriteString("  " + m.status.Text + "\n")
	if m.status.Addr != "" {
		b.WriteString("\n  Share this address with the person you want to chat with:\n\n")
		// Hard-wrap: word wrapping would break the address at its '-'
		// characters, which makes copying it error-prone.
		for _, l := range strings.Split(ansi.Hardwrap(m.status.Addr, max(10, m.width-4), false), "\n") {
			b.WriteString("  " + styleAddr.Render(l) + "\n")
		}
		b.WriteString("\n")
		b.WriteString(styleDim.Render("  Treat it like a password: the first person to connect with it gets the chat.") + "\n")
	}
	b.WriteString("\n" + styleDim.Render("  esc / ctrl+c to cancel"))
	return b.String()
}

func (m *model) viewPicker() string {
	var b strings.Builder
	b.WriteString(styleHeader.Render(padTrunc(" tschat │ "+m.o.User+" │ select a room ", m.width)) + "\n\n")
	if len(m.rooms) == 0 {
		b.WriteString("  no rooms available\n")
	}
	nameW := 0
	for _, r := range m.rooms {
		nameW = max(nameW, len(r.Name)+1)
	}
	for i, r := range m.rooms {
		cursor := "  "
		name := fmt.Sprintf("%-*s", nameW, "#"+r.Name)
		info := describeRoom(r, true)
		if !r.Allowed {
			info += " · no access"
		}
		line := name + "  " + info
		switch {
		case i == m.pick && r.Allowed:
			cursor = "> "
			line = styleSel.Render(line)
		case i == m.pick:
			cursor = "> "
			line = styleDim.Render(line)
		case !r.Allowed:
			line = styleDim.Render(line)
		}
		b.WriteString(" " + cursor + line + "\n")
		pad := strings.Repeat(" ", nameW+5)
		if d := proto.Sanitize(r.Description); d != "" {
			b.WriteString(pad + styleDim.Render(d) + "\n")
		}
		if len(r.Members) > 0 {
			b.WriteString(pad + styleDim.Render("members: "+strings.Join(r.Members, ", ")) + "\n")
		}
	}
	if m.pickErr != "" {
		b.WriteString("\n  " + styleError.Render(m.pickErr) + "\n")
	}
	b.WriteString("\n" + styleDim.Render("  ↑/↓ select · enter join · ? help · q quit"))
	return b.String()
}

func (m *model) viewEnded() string {
	var b strings.Builder
	b.WriteString(styleHeader.Render(padTrunc(" tschat ", m.width)) + "\n\n")
	b.WriteString(lipgloss.NewStyle().Width(m.width).PaddingLeft(2).Render(m.err) + "\n\n")
	b.WriteString(styleDim.Render("  press q or enter to exit"))
	return b.String()
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func remove(s []string, v string) []string {
	out := s[:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}
