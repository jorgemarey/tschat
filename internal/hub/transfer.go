package hub

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
)

const (
	// transferIdle is how long a transfer may stall before it is aborted.
	transferIdle = 60 * time.Second
	// maxTransfersPerKey bounds concurrent uploads+downloads per client.
	maxTransfersPerKey = 2
)

// idleConn applies a fresh deadline before every read and write, so a
// transfer may take as long as it needs but may not stall.
type idleConn struct {
	c net.Conn
	r io.Reader // buffered reader positioned after the request frame
}

func (ic idleConn) Read(p []byte) (int, error) {
	ic.c.SetReadDeadline(time.Now().Add(transferIdle))
	return ic.r.Read(p)
}

func (ic idleConn) Write(p []byte) (int, error) {
	ic.c.SetWriteDeadline(time.Now().Add(transferIdle))
	return ic.c.Write(p)
}

func validSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

// acquireTransfer reserves a transfer slot for k.
func (h *Hub) acquireTransfer(k key.NodePublic) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.transfers[k] >= maxTransfersPerKey {
		return false
	}
	h.transfers[k]++
	return true
}

func (h *Hub) releaseTransfer(k key.NodePublic) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.transfers[k]--; h.transfers[k] <= 0 {
		delete(h.transfers, k)
	}
}

func (h *Hub) filesFor(rc *config.Room) files.Store {
	if rc.Storage == config.StoragePersistent && h.diskFiles != nil {
		return h.diskFiles
	}
	return h.memFiles
}

// serveUpload handles an upload connection whose request frame is req.
func (h *Hub) serveUpload(conn net.Conn, enc *proto.Encoder, dec *proto.Decoder, req proto.Frame, k key.NodePublic, log *slog.Logger) {
	reply := func(f proto.Frame) {
		conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		enc.Encode(f)
	}
	fail := func(code, msg string) {
		reply(proto.ErrorFrame(code, msg))
		log.Info("upload rejected", "user", req.User, "room", req.Room, "code", code, "reason", msg)
	}
	if code, msg := h.checkIdentity(req.User, k, k.String()); code != "" {
		fail(code, msg)
		return
	}
	h.mu.RLock()
	r := h.rooms[req.Room]
	var rc *config.Room
	allowed := false
	if r != nil {
		rc = r.cfg
		allowed = h.cfg.Allowed(rc, k)
	}
	h.mu.RUnlock()
	switch {
	case r == nil:
		fail(proto.CodeNoRoom, fmt.Sprintf("no room %q", req.Room))
		return
	case !allowed:
		fail(proto.CodeForbidden, fmt.Sprintf("room %q is invite-only", req.Room))
		return
	case !rc.Attachments:
		fail(proto.CodeNoUploads, fmt.Sprintf("attachments are disabled in #%s", req.Room))
		return
	case req.File == nil || req.File.Size <= 0 || !validSHA256(req.File.SHA256):
		fail(proto.CodeBadFile, "missing or invalid file description")
		return
	case req.File.Size > rc.MaxAttachment:
		fail(proto.CodeTooLarge, fmt.Sprintf("file is %s; #%s allows up to %s",
			files.HumanSize(req.File.Size), req.Room, files.HumanSize(rc.MaxAttachment)))
		return
	}
	caption := proto.Sanitize(req.Body)
	if len(caption) > rc.MaxMessageSize {
		fail(proto.CodeTooLarge, "caption too long")
		return
	}
	if !h.acquireTransfer(k) {
		fail(proto.CodeBusy, "too many transfers in progress; try again shortly")
		return
	}
	defer h.releaseTransfer(k)

	meta := files.Meta{
		FileInfo: proto.FileInfo{
			ID:     files.NewID(),
			Name:   files.SanitizeName(req.File.Name),
			Size:   req.File.Size,
			SHA256: req.File.SHA256,
		},
		Room: req.Room,
	}
	store := h.filesFor(rc)
	reply(proto.Frame{Type: proto.TypeReady})
	if err := store.Put(meta, idleConn{c: conn, r: dec.Reader()}, nil); err != nil {
		code := proto.CodeBadFile
		switch {
		case errors.Is(err, files.ErrTooLarge):
			code = proto.CodeTooLarge
		case !errors.Is(err, files.ErrChecksum):
			log.Warn("upload failed", "user", req.User, "err", err)
		}
		fail(code, "upload failed: "+err.Error())
		return
	}
	conn.SetReadDeadline(time.Time{})

	fi := meta.FileInfo
	m, err := h.postMessage(r, proto.Message{From: req.User, Body: caption, File: &fi})
	if err != nil {
		store.Delete(meta.ID)
		fail(proto.CodeInternal, "could not post the file")
		return
	}
	log.Info("uploaded", "user", req.User, "room", req.Room, "file", meta.Name, "size", meta.Size)
	reply(proto.Frame{Type: proto.TypeDone, Msg: &m})
}

// serveDownload handles a download connection whose request frame is req.
func (h *Hub) serveDownload(conn net.Conn, enc *proto.Encoder, req proto.Frame, k key.NodePublic, log *slog.Logger) {
	fail := func(code, msg string) {
		conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		enc.Encode(proto.ErrorFrame(code, msg))
	}
	if code, msg := h.checkIdentity(req.User, k, k.String()); code != "" {
		fail(code, msg)
		return
	}
	if req.File == nil || !files.ValidID(req.File.ID) {
		fail(proto.CodeNoFile, "unknown file")
		return
	}
	meta, rd, err := h.openFile(req.File.ID)
	if err != nil {
		if !errors.Is(err, files.ErrNotFound) {
			log.Error("opening file", "id", req.File.ID, "err", err)
		}
		fail(proto.CodeNoFile, "file not found or expired")
		return
	}
	defer rd.Close()
	h.mu.RLock()
	r := h.rooms[meta.Room]
	allowed := r != nil && h.cfg.Allowed(r.cfg, k)
	h.mu.RUnlock()
	if !allowed {
		// Same answer as a missing file: don't reveal what exists.
		fail(proto.CodeNoFile, "file not found or expired")
		return
	}
	if !h.acquireTransfer(k) {
		fail(proto.CodeBusy, "too many transfers in progress; try again shortly")
		return
	}
	defer h.releaseTransfer(k)

	fi := meta.FileInfo
	conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := enc.Encode(proto.Frame{Type: proto.TypeReady, File: &fi}); err != nil {
		return
	}
	if _, err := files.CopyN(idleConn{c: conn}, rd, meta.Size, nil); err != nil {
		log.Debug("download aborted", "user", req.User, "file", meta.Name, "err", err)
		return
	}
	log.Info("downloaded", "user", req.User, "room", meta.Room, "file", meta.Name)
}

// openFile looks a file up in the disk store, then in memory.
func (h *Hub) openFile(id string) (files.Meta, io.ReadCloser, error) {
	if h.diskFiles != nil {
		m, rd, err := h.diskFiles.Open(id)
		if !errors.Is(err, files.ErrNotFound) {
			return m, rd, err
		}
	}
	return h.memFiles.Open(id)
}
