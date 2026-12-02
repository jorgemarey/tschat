package tui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/images"
	"github.com/jorgemarey/tschat/internal/proto"
)

type attState int

const (
	attIdle        attState = iota
	attDownloading          // receiving
	attSaved                // received and saved
	attFailed               // last transfer failed
	attOffered              // p2p: our offer, not fetched yet
	attSending              // p2p: our offer is being transferred
	attDelivered            // p2p: our offer was delivered
)

// attachment is a file shown in the conversation.
type attachment struct {
	n        int // short number for /get
	info     proto.FileInfo
	own      bool
	tooBig   bool // over our receive limit
	image    bool // looks like an image (by name; content is checked on view)
	viewable bool // image and the terminal can display it
	from     string
	ts       time.Time
	room     string // hub: the room it was posted in
	state    attState
	done     int64 // bytes transferred
	path     string
	err      string
	data     []byte // cached contents while recently viewed
}

// status is the line shown under the file name in its bubble.
func (a *attachment) status() string {
	size := files.HumanSize(a.info.Size)
	pct := func() int64 {
		if a.info.Size == 0 {
			return 100
		}
		return a.done * 100 / a.info.Size
	}
	get := fmt.Sprintf("/get %d", a.n)
	switch a.state {
	case attDownloading:
		return fmt.Sprintf("↓ %d%% of %s", pct(), size)
	case attSaved:
		return "✓ saved to " + tildePath(a.path)
	case attFailed:
		return "✗ " + a.err + " · " + get + " to retry"
	case attOffered:
		return size + " · offered"
	case attSending:
		return fmt.Sprintf("↑ %d%% of %s", pct(), size)
	case attDelivered:
		return "✓ delivered · " + size
	}
	if a.tooBig {
		return size + " · over your size limit"
	}
	if a.viewable {
		return fmt.Sprintf("%s · /view %d · %s", size, a.n, get)
	}
	if a.image {
		return "image · " + size + " · " + get + " to download"
	}
	return size + " · " + get
}

func protoGet(id string) proto.Frame {
	return proto.Frame{Type: proto.TypeGet, File: &proto.FileInfo{ID: id}}
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// Transfer messages.
type (
	// uploadMsg reports hub upload progress; done/err set at the end.
	uploadMsg struct {
		id     int
		name   string
		size   int64
		sent   int64
		finish bool
		err    error
	}
	// offerReadyMsg: a p2p file was hashed and can be offered.
	offerReadyMsg struct {
		lf  client.LocalFile
		err error
	}
	// progressMsg updates the attachment with file ID.
	progressMsg struct {
		fileID string
		done   int64
	}
	// transferDoneMsg ends a transfer of the attachment with file ID.
	transferDoneMsg struct {
		fileID string
		path   string // received file
		err    error
	}
	// hostTransferMsg is a finished transfer handled by the p2p host.
	hostTransferMsg client.HostTransferEvent
)

// upload is a hub upload in progress, shown above the separator.
type upload struct {
	name string
	size int64
	sent int64
}

// throttle limits progress callbacks to one per 100ms (and the last one).
func throttle(total int64, fn func(done int64)) files.Progress {
	var mu sync.Mutex
	var last time.Time
	return func(done int64) {
		mu.Lock()
		defer mu.Unlock()
		if done < total && time.Since(last) < 100*time.Millisecond {
			return
		}
		last = time.Now()
		fn(done)
	}
}

// post sends a message to the program from a goroutine.
func (m *model) post(msg tea.Msg) {
	if m.prog != nil {
		m.prog.Send(msg)
	}
}

// parsePathArg normalizes a path typed, pasted or dropped into the input:
// quotes, shell escapes ("\ "), file:// URLs and a leading ~.
func parsePathArg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	} else {
		s = strings.ReplaceAll(s, `\ `, " ")
	}
	if strings.HasPrefix(s, "file://") {
		if u, err := url.Parse(s); err == nil {
			s = u.Path
		}
	}
	if s == "~" || strings.HasPrefix(s, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			s = filepath.Join(home, s[1:])
		}
	}
	return s
}

// addAttachment registers a file shown in the conversation.
func (m *model) addAttachment(fi proto.FileInfo, own bool) *attachment {
	m.nextAtt++
	a := &attachment{n: m.nextAtt, info: fi, own: own, image: images.LooksLikeImage(fi.Name)}
	a.viewable = a.image && m.o.Images
	if !own && m.o.MaxAttachment > 0 && fi.Size > m.o.MaxAttachment {
		a.tooBig = true
	}
	m.atts[a.n] = a
	if fi.ID != "" {
		m.attByID[fi.ID] = a
	}
	return a
}

// cmdSend handles /send <path>.
func (m *model) cmdSend(arg string) tea.Cmd {
	path := parsePathArg(arg)
	if path == "" {
		m.addError("usage: /send <path>  (tip: drag a file into the terminal to paste its path)")
		return nil
	}
	if m.notConnected() {
		return nil
	}
	if m.o.Mode == ModeHub {
		r, ok := m.roomByName(m.room)
		if ok && !r.Attachments {
			m.addError("attachments are disabled in #" + m.room)
			return nil
		}
		limit := int64(0)
		if ok {
			limit = r.MaxAttachment
		}
		m.nextUpload++
		id := m.nextUpload
		m.uploads[id] = &upload{name: filepath.Base(path)}
		m.layout()
		conn, user, room, ctx := m.conn, m.o.User, m.room, m.ctx
		go func() {
			lf, err := client.PrepareFile(path, limit)
			if err != nil {
				m.post(uploadMsg{id: id, finish: true, err: err})
				return
			}
			m.post(uploadMsg{id: id, name: lf.Info.Name, size: lf.Info.Size})
			_, err = client.Upload(ctx, conn, user, room, lf, "", throttle(lf.Info.Size, func(done int64) {
				m.post(uploadMsg{id: id, name: lf.Info.Name, size: lf.Info.Size, sent: done})
			}))
			m.post(uploadMsg{id: id, finish: true, err: err})
		}()
		return nil
	}
	// p2p: hash the file, then offer it.
	limit := m.o.MaxAttachment
	go func() {
		lf, err := client.PrepareFile(path, limit)
		m.post(offerReadyMsg{lf: lf, err: err})
	}()
	m.addSystem("preparing " + filepath.Base(path) + "…")
	return nil
}

// cmdGet handles /get <n>.
func (m *model) cmdGet(arg string) tea.Cmd {
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(arg), "#"))
	a := m.atts[n]
	switch {
	case err != nil:
		m.addError("usage: /get <n>  (the number shown on the file)")
		return nil
	case a == nil:
		m.addError(fmt.Sprintf("no file #%d", n))
		return nil
	case a.tooBig:
		m.addError(fmt.Sprintf("%s is over your size limit (%s)", a.info.Name, files.HumanSize(m.o.MaxAttachment)))
		return nil
	case a.state == attDownloading:
		m.addError(a.info.Name + " is already downloading")
		return nil
	case m.o.Mode == ModeP2P && a.own:
		m.addError("that is your own file")
		return nil
	}
	a.state, a.done, a.err = attDownloading, 0, ""
	m.refresh(false)
	dir := m.downloadDir()
	if a.room != "" {
		dir = filepath.Join(m.o.DownloadDir, files.SanitizeName(a.room))
	}
	fi := a.info

	if m.o.Mode == ModeP2P && !m.conn.CanDial() {
		// We are the p2p host: ask the joiner to push the file to us.
		m.wanted.Add(fi)
		m.send(proto.Frame{Type: proto.TypeGet, File: &proto.FileInfo{ID: fi.ID}})
		return nil
	}
	if m.notConnected() {
		return nil
	}
	conn, user, ctx, max := m.conn, m.o.User, m.ctx, m.o.MaxAttachment
	go func() {
		path, err := client.Download(ctx, conn, user, fi, dir, max, throttle(fi.Size, func(done int64) {
			m.post(progressMsg{fileID: fi.ID, done: done})
		}))
		m.post(transferDoneMsg{fileID: fi.ID, path: path, err: err})
	}()
	return nil
}

func (m *model) downloadDir() string {
	sub := m.room
	if m.o.Mode == ModeP2P {
		sub = "p2p-" + m.peer
	}
	return filepath.Join(m.o.DownloadDir, files.SanitizeName(sub))
}

// handleTransfer applies a transfer message.
func (m *model) handleTransfer(msg tea.Msg) {
	switch msg := msg.(type) {
	case uploadMsg:
		u := m.uploads[msg.id]
		if u == nil {
			return
		}
		if msg.finish {
			delete(m.uploads, msg.id)
			if msg.err != nil {
				m.addError(fmt.Sprintf("could not send %s: %v", u.name, msg.err))
			}
			// On success the hub broadcasts the file message to the room.
			m.layout()
			m.refresh(false)
			return
		}
		u.name, u.size, u.sent = msg.name, msg.size, msg.sent

	case offerReadyMsg:
		if msg.err != nil {
			m.addError("could not send file: " + msg.err.Error())
			return
		}
		fi := m.offers.Add(msg.lf)
		pm := proto.Message{From: m.o.User, TS: time.Now().UTC(), File: &fi}
		m.send(proto.Frame{Type: proto.TypeMsg, Msg: &pm})
		a := m.addAttachment(fi, true)
		a.state = attOffered
		m.addEntry(pm, a)

	case progressMsg:
		if v := m.viewer; v != nil && v.loading && v.att.info.ID == msg.fileID {
			v.done = msg.done
		}
		if a := m.attByID[msg.fileID]; a != nil {
			switch {
			case a.state == attDownloading || a.state == attSending:
			case a.own && a.state == attOffered:
				a.state = attSending
			default:
				return // a /view fetch: not shown in the bubble
			}
			a.done = msg.done
			m.refresh(false)
		}

	case transferDoneMsg:
		a := m.attByID[msg.fileID]
		if a == nil {
			return
		}
		switch {
		case msg.err != nil:
			a.state, a.err = attFailed, shortErr(msg.err)
		case a.own:
			a.state = attDelivered
		default:
			a.state, a.path = attSaved, msg.path
		}
		m.refresh(false)

	case hostTransferMsg:
		if msg.FileID == "" {
			return
		}
		m.handleTransfer(transferDoneMsg{fileID: msg.FileID, path: msg.Path, err: msg.Err})
	}
}

func shortErr(err error) string {
	s := err.Error()
	if r := []rune(s); len(r) > 80 {
		s = string(r[:79]) + "…"
	}
	return s
}

// p2pGet handles the host's request for one of our (the joiner's) offers.
func (m *model) p2pGet(fi *proto.FileInfo) {
	if fi == nil || !m.conn.CanDial() {
		return
	}
	lf, ok := m.offers.Get(fi.ID)
	a := m.attByID[fi.ID]
	if !ok || a == nil {
		return
	}
	a.state, a.done = attSending, 0
	m.refresh(false)
	conn, ctx := m.conn, m.ctx
	go func() {
		err := client.Push(ctx, conn, lf, throttle(lf.Info.Size, func(done int64) {
			m.post(progressMsg{fileID: lf.Info.ID, done: done})
		}))
		m.post(transferDoneMsg{fileID: lf.Info.ID, err: err})
	}()
}

// serveHost accepts transfer connections from the joiner (p2p host only).
func (m *model) serveHost(h *client.Host) {
	for {
		c, err := h.AcceptTransfer(m.ctx)
		if err != nil {
			return
		}
		go func() {
			ev := client.ServeHostTransfer(c, &m.offers, &m.wanted, m.downloadDir(), func(id string, done int64) {
				m.post(progressMsg{fileID: id, done: done})
			})
			m.post(hostTransferMsg(ev))
		}()
	}
}

// uploadLines renders hub uploads in progress.
func (m *model) uploadLines() []string {
	var out []string
	for i := 1; i <= m.nextUpload; i++ {
		u := m.uploads[i]
		if u == nil {
			continue
		}
		s := "↑ " + u.name + " · preparing…"
		if u.size > 0 {
			s = fmt.Sprintf("↑ %s · %d%% of %s", u.name, u.sent*100/u.size, files.HumanSize(u.size))
		}
		out = append(out, styleNotice.Render(padTrunc(" "+s, m.chatWidth())))
		if len(out) == 3 {
			break
		}
	}
	return out
}
