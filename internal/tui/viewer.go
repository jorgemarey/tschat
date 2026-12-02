package tui

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/images"
)

// The image viewer (/view N) shows one image full screen using the kitty
// graphics protocol. Bubble Tea draws the frame (header, empty area,
// footer); once that frame is on screen the image is written directly to
// the terminal over the empty area. A generation counter discards draws
// that became stale (resize, switching images, closing).

const viewCacheSize = 3 // images whose bytes stay in memory

type viewer struct {
	att     *attachment
	img     *images.Image
	loading bool
	done    int64 // fetch progress
	err     string
	placed  bool // an image is currently drawn
}

// Viewer messages.
type (
	viewDataMsg struct {
		fileID string
		data   []byte
		err    error
	}
	viewDecodedMsg struct {
		fileID string
		img    *images.Image
		err    error
	}
	viewDrawMsg struct{ gen int } // the frame is on screen; render the image
	viewSeqMsg  struct {          // the encoded image, ready to write
		gen int
		seq string
	}
)

// imageRect is where the image goes: 1-based screen position and size in
// cells, centered in the area between the header and the footer.
func (m *model) imageRect(img *images.Image) (row, col, cols, rows int) {
	areaCols, areaRows := max(1, m.width-2), max(1, m.height-2)
	cw, ch := m.cellSize()
	cols, rows = images.Fit(img.Width, img.Height, areaCols, areaRows, cw, ch)
	row = 2 + (areaRows-rows)/2
	col = 1 + (m.width-cols)/2
	return row, col, cols, rows
}

func (m *model) cellSize() (int, int) {
	if m.o.CellSize != nil {
		return m.o.CellSize()
	}
	return 0, 0
}

// cmdView handles /view <n>.
func (m *model) cmdView(arg string) tea.Cmd {
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(arg), "#"))
	a := m.atts[n]
	switch {
	case err != nil:
		m.addError("usage: /view <n>  (the number shown on the image)")
		return nil
	case a == nil:
		m.addError(fmt.Sprintf("no file #%d", n))
		return nil
	case !a.image:
		m.addError(fmt.Sprintf("%s is not an image; use /get %d to download it", a.info.Name, n))
		return nil
	case !m.o.Images:
		m.addError(fmt.Sprintf("this terminal can't display images (no kitty graphics support); use /get %d to download it", n))
		return nil
	case a.tooBig:
		m.addError(fmt.Sprintf("%s is over your size limit (%s)", a.info.Name, files.HumanSize(m.o.MaxAttachment)))
		return nil
	}
	return m.openViewer(a)
}

// openViewer shows a, fetching it first if its bytes are not cached.
func (m *model) openViewer(a *attachment) tea.Cmd {
	m.clearImage()
	m.viewGen++
	m.viewer = &viewer{att: a}
	if a.data != nil {
		return decodeCmd(a.info.ID, a.data)
	}
	m.viewer.loading = true
	fi := a.info

	// Our own p2p offer: read it from disk.
	if a.own && m.o.Mode == ModeP2P {
		lf, ok := m.offers.Get(fi.ID)
		return func() tea.Msg {
			if !ok {
				return viewDataMsg{fileID: fi.ID, err: fmt.Errorf("offer not found")}
			}
			data, err := os.ReadFile(lf.Path)
			return viewDataMsg{fileID: fi.ID, data: data, err: err}
		}
	}
	// p2p host: ask the joiner to push it into memory.
	if m.o.Mode == ModeP2P && !m.conn.CanDial() {
		m.wanted.AddMem(fi)
		m.send(protoGet(fi.ID))
		return nil
	}
	if m.offline {
		return func() tea.Msg {
			return viewDataMsg{fileID: fi.ID, err: errors.New("not connected; try again once reconnected")}
		}
	}
	conn, user, ctx, max := m.conn, m.o.User, m.ctx, m.o.MaxAttachment
	go func() {
		data, err := client.Fetch(ctx, conn, user, fi, max, throttle(fi.Size, func(done int64) {
			m.post(progressMsg{fileID: fi.ID, done: done})
		}))
		m.post(viewDataMsg{fileID: fi.ID, data: data, err: err})
	}()
	return nil
}

func decodeCmd(id string, data []byte) tea.Cmd {
	return func() tea.Msg {
		img, err := images.Decode(data)
		return viewDecodedMsg{fileID: id, img: img, err: err}
	}
}

// cacheData keeps a's bytes, dropping the least recently viewed beyond
// viewCacheSize.
func (m *model) cacheData(a *attachment, data []byte) {
	a.data = data
	for i, id := range m.viewCache {
		if id == a.info.ID {
			m.viewCache = append(m.viewCache[:i], m.viewCache[i+1:]...)
			break
		}
	}
	m.viewCache = append(m.viewCache, a.info.ID)
	for len(m.viewCache) > viewCacheSize {
		if old := m.attByID[m.viewCache[0]]; old != nil {
			old.data = nil
		}
		m.viewCache = m.viewCache[1:]
	}
}

// handleViewer applies viewer messages.
func (m *model) handleViewer(msg tea.Msg) tea.Cmd {
	v := m.viewer
	switch msg := msg.(type) {
	case viewDataMsg:
		if v == nil || v.att.info.ID != msg.fileID {
			return nil
		}
		v.loading = false
		if msg.err != nil {
			v.err = shortErr(msg.err)
			return nil
		}
		m.cacheData(v.att, msg.data)
		return decodeCmd(msg.fileID, msg.data)

	case viewDecodedMsg:
		if v == nil || v.att.info.ID != msg.fileID {
			return nil
		}
		if msg.err != nil {
			v.err = shortErr(msg.err)
			return nil
		}
		v.img = msg.img
		return m.scheduleDraw()

	case viewDrawMsg:
		if v == nil || v.img == nil || msg.gen != m.viewGen {
			return nil
		}
		img, gen := v.img, m.viewGen
		row, col, cols, rows := m.imageRect(img)
		cw, ch := m.cellSize()
		if cw == 0 || ch == 0 {
			cw, ch = 10, 20
		}
		return func() tea.Msg {
			seq, err := images.KittyPlace(img.Scaled(cols*cw, rows*ch), cols, rows)
			if err != nil {
				return viewDecodedMsg{fileID: "", err: err}
			}
			return viewSeqMsg{gen: gen, seq: images.At(row, col, seq)}
		}

	case viewSeqMsg:
		if v == nil || msg.gen != m.viewGen {
			return nil
		}
		m.writeTerm(msg.seq)
		v.placed = true
	}
	return nil
}

// scheduleDraw draws the image once Bubble Tea has flushed the current
// frame (it renders at most every ~16ms).
func (m *model) scheduleDraw() tea.Cmd {
	gen := m.viewGen
	return tea.Tick(60*time.Millisecond, func(time.Time) tea.Msg { return viewDrawMsg{gen: gen} })
}

// clearImage removes a drawn image from the terminal.
func (m *model) clearImage() {
	if m.viewer != nil && m.viewer.placed {
		m.writeTerm(images.KittyDelete())
		m.viewer.placed = false
	}
}

func (m *model) writeTerm(s string) {
	if m.o.Out != nil {
		m.o.Out.Write([]byte(s))
	}
}

func (m *model) closeViewer() {
	m.clearImage()
	m.viewGen++
	m.viewer = nil
	m.refresh(false)
}

// viewableImages returns the images in the current conversation, in order.
func (m *model) viewableImages() []*attachment {
	var out []*attachment
	for _, e := range m.entries {
		if e.att != nil && e.att.image && !e.att.tooBig {
			out = append(out, e.att)
		}
	}
	return out
}

func (m *model) viewerKey(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc", "q":
		m.closeViewer()
	case "left", "h", "right", "l":
		list := m.viewableImages()
		d := 1
		if s := k.String(); s == "left" || s == "h" {
			d = -1
		}
		for i, a := range list {
			if a == m.viewer.att {
				if j := i + d; j >= 0 && j < len(list) {
					return m.openViewer(list[j])
				}
				break
			}
		}
	case "g":
		return m.cmdGet(strconv.Itoa(m.viewer.att.n))
	}
	return nil
}

// viewerResized redraws the image for the new window size.
func (m *model) viewerResized() tea.Cmd {
	if m.viewer == nil || m.viewer.img == nil {
		return nil
	}
	m.clearImage()
	m.viewGen++
	return m.scheduleDraw()
}

func (m *model) viewViewer() string {
	v := m.viewer
	a := v.att
	head := fmt.Sprintf(" tschat │ %s · %s", a.info.Name, files.HumanSize(a.info.Size))
	if v.img != nil {
		head += fmt.Sprintf(" · %d×%d", v.img.Width, v.img.Height)
	}
	if a.from != "" {
		head += " · from " + a.from
	}
	if !a.ts.IsZero() {
		head += " · " + a.ts.Local().Format("15:04")
	}
	var body string
	switch {
	case v.err != "":
		body = styleError.Render("✗ " + v.err)
	case v.loading:
		pct := int64(0)
		if a.info.Size > 0 {
			pct = v.done * 100 / a.info.Size
		}
		body = styleDim.Render(fmt.Sprintf("loading… %d%%", pct))
	case v.img == nil:
		body = styleDim.Render("decoding…")
	}
	area := lipgloss.Place(m.width, max(1, m.height-2), lipgloss.Center, lipgloss.Center, body)

	pos := ""
	list := m.viewableImages()
	for i, x := range list {
		if x == a {
			pos = fmt.Sprintf("%d/%d · ", i+1, len(list))
		}
	}
	footer := pos + "← → previous/next · g save to Downloads · esc back to chat"
	switch a.state {
	case attDownloading, attSaved, attFailed:
		footer = pos + a.status() + " · esc back to chat"
	}
	return styleHeader.Render(padTrunc(head+" ", m.width)) + "\n" + area + "\n" + styleDim.Render(padTrunc(" "+footer, m.width))
}
