package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
)

const transferIdle = 60 * time.Second

// idleConn applies a fresh deadline before every read and write, so a
// transfer may take as long as it needs but may not stall.
type idleConn struct{ c *Conn }

func (ic idleConn) Read(p []byte) (int, error) {
	ic.c.nc.SetReadDeadline(time.Now().Add(transferIdle))
	return ic.c.dec.Reader().Read(p)
}

func (ic idleConn) Write(p []byte) (int, error) {
	ic.c.nc.SetWriteDeadline(time.Now().Add(transferIdle))
	return ic.c.nc.Write(p)
}

// recvReply reads one frame, turning error frames into Go errors.
func recvReply(c *Conn, want string) (proto.Frame, error) {
	c.nc.SetReadDeadline(time.Now().Add(transferIdle))
	f, err := c.Recv()
	if err != nil {
		return f, err
	}
	if f.Type == proto.TypeError {
		return f, errors.New(f.Error)
	}
	if f.Type != want {
		return f, fmt.Errorf("unexpected %q reply", f.Type)
	}
	return f, nil
}

// LocalFile describes a file about to be sent.
type LocalFile struct {
	Path string
	Info proto.FileInfo // Name, Size, SHA256 (ID set for p2p offers)
}

// PrepareFile stats and hashes the file at path, checking it against max
// (0 = no limit).
func PrepareFile(path string, max int64) (LocalFile, error) {
	st, err := os.Stat(path)
	if err != nil {
		return LocalFile{}, err
	}
	if !st.Mode().IsRegular() {
		return LocalFile{}, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() == 0 {
		return LocalFile{}, errors.New("file is empty")
	}
	if max > 0 && st.Size() > max {
		return LocalFile{}, fmt.Errorf("file is %s; the limit is %s", files.HumanSize(st.Size()), files.HumanSize(max))
	}
	size, sum, err := files.HashFile(path)
	if err != nil {
		return LocalFile{}, err
	}
	return LocalFile{Path: path, Info: proto.FileInfo{Name: files.SanitizeName(st.Name()), Size: size, SHA256: sum}}, nil
}

// sendBytes streams lf's contents, failing if the file changed since it
// was hashed (the receiver would reject it anyway).
func sendBytes(c *Conn, lf LocalFile, progress files.Progress) error {
	f, err := os.Open(lf.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	sum, err := files.CopyN(idleConn{c}, f, lf.Info.Size, progress)
	if err != nil {
		return err
	}
	if sum != lf.Info.SHA256 {
		return errors.New("file changed while sending")
	}
	return nil
}

// Upload sends lf to room on the hub as user, with an optional caption.
func Upload(ctx context.Context, chat *Conn, user, room string, lf LocalFile, caption string, progress files.Progress) (proto.Message, error) {
	c, err := chat.OpenTransfer(ctx)
	if err != nil {
		return proto.Message{}, err
	}
	defer c.Close()
	info := lf.Info
	if err := c.Send(proto.Frame{Type: proto.TypeUpload, Proto: proto.Version, User: user, Room: room, File: &info, Body: caption}); err != nil {
		return proto.Message{}, err
	}
	if _, err := recvReply(c, proto.TypeReady); err != nil {
		return proto.Message{}, err
	}
	if err := sendBytes(c, lf, progress); err != nil {
		return proto.Message{}, err
	}
	done, err := recvReply(c, proto.TypeDone)
	if err != nil {
		return proto.Message{}, err
	}
	if done.Msg == nil {
		return proto.Message{}, errors.New("server sent no message")
	}
	return *done.Msg, nil
}

// Download fetches file fi (by ID) into dir and returns the saved path. It
// works against a hub and, in p2p, against the host.
func Download(ctx context.Context, chat *Conn, user string, fi proto.FileInfo, dir string, max int64, progress files.Progress) (string, error) {
	var path string
	err := download(ctx, chat, user, fi, max, func(r io.Reader) error {
		var err error
		path, err = files.Receive(r, dir, fi.Name, fi.Size, fi.SHA256, progress)
		return err
	})
	return path, err
}

// Fetch is like Download but returns the file's contents instead of saving
// them (for viewing images).
func Fetch(ctx context.Context, chat *Conn, user string, fi proto.FileInfo, max int64, progress files.Progress) ([]byte, error) {
	var data []byte
	err := download(ctx, chat, user, fi, max, func(r io.Reader) error {
		var err error
		data, err = readVerified(r, fi, progress)
		return err
	})
	return data, err
}

func download(ctx context.Context, chat *Conn, user string, fi proto.FileInfo, max int64, receive func(io.Reader) error) error {
	if max > 0 && fi.Size > max {
		return fmt.Errorf("file is %s; your limit is %s", files.HumanSize(fi.Size), files.HumanSize(max))
	}
	c, err := chat.OpenTransfer(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Send(proto.Frame{Type: proto.TypeDownload, Proto: proto.Version, User: user, File: &proto.FileInfo{ID: fi.ID}}); err != nil {
		return err
	}
	ready, err := recvReply(c, proto.TypeReady)
	if err != nil {
		return err
	}
	got := ready.File
	if got == nil || got.Size != fi.Size || got.SHA256 != fi.SHA256 {
		return errors.New("the sender's file does not match what was announced")
	}
	return receive(idleConn{c})
}

// readVerified reads exactly fi.Size bytes and checks their SHA-256.
func readVerified(r io.Reader, fi proto.FileInfo, progress files.Progress) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(int(fi.Size))
	sum, err := files.CopyN(&buf, r, fi.Size, progress)
	if err != nil {
		return nil, err
	}
	if sum != fi.SHA256 {
		return nil, files.ErrChecksum
	}
	return buf.Bytes(), nil
}

// --- peer-to-peer ---

// Offers tracks files this side has offered in a p2p chat.
type Offers struct {
	mu sync.Mutex
	m  map[string]LocalFile
}

// Add registers lf under a new ID and returns its FileInfo.
func (o *Offers) Add(lf LocalFile) proto.FileInfo {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]LocalFile{}
	}
	lf.Info.ID = files.NewID()
	o.m[lf.Info.ID] = lf
	return lf.Info
}

// Get returns the offer with id.
func (o *Offers) Get(id string) (LocalFile, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	lf, ok := o.m[id]
	return lf, ok
}

// Wanted tracks files the p2p host has asked the joiner to push.
type Wanted struct {
	mu sync.Mutex
	m  map[string]want
}

type want struct {
	fi  proto.FileInfo
	mem bool // keep in memory (viewing) instead of saving to disk
}

// Add records that fi was requested, to be saved to disk.
func (w *Wanted) Add(fi proto.FileInfo) { w.add(fi, false) }

// AddMem records that fi was requested, to be kept in memory.
func (w *Wanted) AddMem(fi proto.FileInfo) { w.add(fi, true) }

func (w *Wanted) add(fi proto.FileInfo, mem bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m = map[string]want{}
	}
	w.m[fi.ID] = want{fi: fi, mem: mem}
}

// take removes and returns the request for id.
func (w *Wanted) take(id string) (want, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	x, ok := w.m[id]
	delete(w.m, id)
	return x, ok
}

// Push answers a p2p host's get request: the joiner opens a transfer
// connection and uploads the offered file.
func Push(ctx context.Context, chat *Conn, lf LocalFile, progress files.Progress) error {
	if lf.Info.ID == "" {
		return errors.New("push: file has no offer ID (use the LocalFile from Offers.Get)")
	}
	c, err := chat.OpenTransfer(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	info := lf.Info
	if err := c.Send(proto.Frame{Type: proto.TypeUpload, Proto: proto.Version, File: &info}); err != nil {
		return err
	}
	if _, err := recvReply(c, proto.TypeReady); err != nil {
		return err
	}
	if err := sendBytes(c, lf, progress); err != nil {
		return err
	}
	_, err = recvReply(c, proto.TypeDone)
	return err
}

// HostTransferEvent reports the outcome of a transfer handled by
// ServeHostTransfer.
type HostTransferEvent struct {
	FileID   string
	Incoming bool   // the host received a file
	Path     string // where an incoming file was saved
	Data     []byte // an incoming file requested with Wanted.AddMem
	Err      error
}

// ServeHostTransfer handles one transfer connection accepted by a p2p
// host: the joiner either downloads one of the host's offers, or pushes a
// file the host asked for (saved into dir). progress may be nil.
func ServeHostTransfer(c *Conn, offers *Offers, wanted *Wanted, dir string, progress func(id string, done int64)) HostTransferEvent {
	defer c.Close()
	c.nc.SetReadDeadline(time.Now().Add(transferIdle))
	req, err := c.Recv()
	if err != nil {
		return HostTransferEvent{Err: err}
	}
	if req.Proto != proto.Version || req.File == nil {
		c.Send(proto.ErrorFrame(proto.CodeProto, "bad transfer request"))
		return HostTransferEvent{Err: errors.New("bad transfer request")}
	}
	id := req.File.ID
	prog := func(done int64) {
		if progress != nil {
			progress(id, done)
		}
	}
	switch req.Type {
	case proto.TypeDownload:
		lf, ok := offers.Get(id)
		if !ok {
			c.Send(proto.ErrorFrame(proto.CodeNoFile, "no such offer"))
			return HostTransferEvent{FileID: id, Err: errors.New("peer asked for an unknown file")}
		}
		info := lf.Info
		if err := c.Send(proto.Frame{Type: proto.TypeReady, File: &info}); err != nil {
			return HostTransferEvent{FileID: id, Err: err}
		}
		return HostTransferEvent{FileID: id, Err: sendBytes(c, lf, prog)}
	case proto.TypeUpload:
		want, ok := wanted.take(id)
		if !ok {
			c.Send(proto.ErrorFrame(proto.CodeNoFile, "that file was not requested"))
			return HostTransferEvent{FileID: id, Incoming: true, Err: errors.New("peer pushed a file that was not requested")}
		}
		// Trust the announced offer, not the upload frame.
		if err := c.Send(proto.Frame{Type: proto.TypeReady}); err != nil {
			return HostTransferEvent{FileID: id, Incoming: true, Err: err}
		}
		ev := HostTransferEvent{FileID: id, Incoming: true}
		if want.mem {
			ev.Data, err = readVerified(idleConn{c}, want.fi, prog)
		} else {
			ev.Path, err = files.Receive(idleConn{c}, dir, want.fi.Name, want.fi.Size, want.fi.SHA256, prog)
		}
		if err != nil {
			c.Send(proto.ErrorFrame(proto.CodeBadFile, err.Error()))
			ev.Err = err
			return ev
		}
		c.Send(proto.Frame{Type: proto.TypeDone})
		return ev
	}
	c.Send(proto.ErrorFrame(proto.CodeProto, "bad transfer request"))
	return HostTransferEvent{Err: fmt.Errorf("unexpected %q request", req.Type)}
}
