// Package hub implements the tschat chat hub: rooms, sessions, access
// control, history and broadcast. It is transport-agnostic: callers hand it
// authenticated stream connections together with the peer's node key.
//
// Every session is subscribed to all rooms its user may access, so it gets
// their messages and presence (for the sidebar's unread counts and
// previews). One subscribed room is the session's active room: the one on
// screen, where it sends messages.
//
// Lock order: room.sendMu before Hub.mu.
package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/proto"
	"github.com/jorgemarey/tschat/internal/store"
)

const (
	helloTimeout = 15 * time.Second
	writeTimeout = 10 * time.Second
	// outQueueLen is how many frames may wait for a slow client before it
	// is dropped. Sessions get traffic from every room they can access, so
	// this allows for bursts across rooms.
	outQueueLen = 1024
)

// Heartbeat: the welcome asks clients to ping every heartbeatInterval.
// Once a client has pinged, it is disconnected after heartbeatTimeout
// without any frame, so dead connections don't linger as "online".
// Clients that never ping (older versions) are not timed out.
var (
	heartbeatInterval = 15 * time.Second
	heartbeatTimeout  = 3 * heartbeatInterval
)

// Hub is a chat hub. Create one with New.
type Hub struct {
	log     *slog.Logger
	backend store.Store // persistent rooms + username bindings
	mem     store.Store // ephemeral rooms

	diskFiles files.Store   // attachments of persistent rooms; nil when stateless
	memFiles  *files.Memory // attachments of ephemeral rooms

	// OnRevoke, if set, is called (without locks held) with the key of a
	// client that is no longer allowed to connect after a config reload,
	// so the transport can drop it.
	OnRevoke func(key.NodePublic)

	mu        sync.RWMutex
	cfg       *config.Config
	rooms     map[string]*room
	sessions  map[*session]struct{}
	transfers map[key.NodePublic]int
}

type room struct {
	name    string
	cfg     *config.Room // guarded by Hub.mu
	sendMu  sync.Mutex   // serializes append+broadcast so order matches IDs
	members map[*session]struct{}
}

// New returns a hub for cfg using backend for persistent data. If the
// backend is a memory store (stateless mode) it is also used for ephemeral
// rooms. Attachments of persistent rooms are kept in
// cfg.Server.Attachments.Dir; all others in memory.
func New(cfg *config.Config, backend store.Store, log *slog.Logger) (*Hub, error) {
	h := &Hub{
		log:       log,
		backend:   backend,
		mem:       backend,
		memFiles:  files.NewMemory(cfg.Server.Attachments.MemoryLimit),
		cfg:       cfg,
		rooms:     map[string]*room{},
		sessions:  map[*session]struct{}{},
		transfers: map[key.NodePublic]int{},
	}
	if _, ok := backend.(*store.Memory); !ok {
		h.mem = store.NewMemory()
	}
	if dir := cfg.Server.Attachments.Dir; dir != "" {
		d, err := files.NewDisk(dir)
		if err != nil {
			return nil, fmt.Errorf("attachments dir: %w", err)
		}
		h.diskFiles = d
	}
	for name, rc := range cfg.Rooms {
		h.rooms[name] = newRoom(name, rc)
	}
	return h, nil
}

func newRoom(name string, rc *config.Room) *room {
	return &room{name: name, cfg: rc, members: map[*session]struct{}{}}
}

// AllowKey reports whether a client with key k may connect at all. It is
// suitable for tailcat.Server.AllowClient.
func (h *Hub) AllowKey(k key.NodePublic) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cfg.AllowKey(k)
}

// Config returns the current configuration.
func (h *Hub) Config() *config.Config {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cfg
}

func (h *Hub) storeFor(rc *config.Room) store.Store {
	if rc.Storage == config.StoragePersistent {
		return h.backend
	}
	return h.mem
}

// Close disconnects all sessions.
func (h *Hub) Close() {
	h.mu.Lock()
	ss := make([]*session, 0, len(h.sessions))
	for s := range h.sessions {
		ss = append(ss, s)
	}
	h.mu.Unlock()
	for _, s := range ss {
		s.close()
	}
}

// session is one connected client.
type session struct {
	h       *Hub
	conn    net.Conn
	enc     *proto.Encoder
	key     key.NodePublic
	keyStr  string
	user    string
	limiter *rate.Limiter
	log     *slog.Logger

	out       chan proto.Frame
	done      chan struct{}
	closeOnce sync.Once

	subs   map[*room]struct{} // guarded by Hub.mu
	active *room              // guarded by Hub.mu
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.conn.Close()
	})
}

// send queues f for delivery. A client that cannot keep up is dropped.
func (s *session) send(f proto.Frame) {
	select {
	case s.out <- f:
	case <-s.done:
	default:
		s.log.Warn("dropping slow client")
		s.close()
	}
}

func (s *session) writeLoop() {
	for {
		select {
		case f := <-s.out:
			s.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := s.enc.Encode(f); err != nil {
				s.close()
				return
			}
		case <-s.done:
			return
		}
	}
}

// Serve runs a session on conn for the client with node key k. It blocks
// until the session ends and always closes conn.
func (h *Hub) Serve(ctx context.Context, conn net.Conn, k key.NodePublic) {
	defer conn.Close()
	keyStr := k.String()
	log := h.log.With("key", keyStr, "remote", conn.RemoteAddr().String())
	cfg := h.Config()
	enc := proto.NewEncoder(conn)
	dec := proto.NewDecoder(conn, cfg.MaxFrame())

	// The first frame selects a chat session or a file transfer.
	conn.SetReadDeadline(time.Now().Add(helloTimeout))
	hello, err := dec.Decode()
	if err != nil {
		log.Debug("handshake read failed", "err", err)
		return
	}
	reject := func(code, msg string) {
		conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		enc.Encode(proto.ErrorFrame(code, msg))
		log.Info("rejected", "user", hello.User, "code", code, "reason", msg)
	}
	if hello.Proto != proto.Version {
		reject(proto.CodeProto, fmt.Sprintf("unsupported protocol version %d (server speaks %d)", hello.Proto, proto.Version))
		return
	}
	switch hello.Type {
	case proto.TypeHello:
	case proto.TypeUpload:
		h.serveUpload(conn, enc, dec, hello, k, log)
		return
	case proto.TypeDownload:
		h.serveDownload(conn, enc, hello, k, log)
		return
	default:
		reject(proto.CodeProto, "expected hello, upload or download")
		return
	}
	if code, msg := h.checkIdentity(hello.User, k, keyStr); code != "" {
		reject(code, msg)
		return
	}
	conn.SetReadDeadline(time.Time{})

	s := &session{
		h:       h,
		conn:    conn,
		enc:     enc,
		key:     k,
		keyStr:  keyStr,
		user:    hello.User,
		limiter: rate.NewLimiter(rate.Limit(cfg.Server.MessagesPerSecond), cfg.Server.Burst),
		log:     log.With("user", hello.User),
		out:     make(chan proto.Frame, outQueueLen),
		done:    make(chan struct{}),
		subs:    map[*room]struct{}{},
	}
	go s.writeLoop()
	stop := context.AfterFunc(ctx, s.close)
	defer stop()

	// The welcome is queued before any message of the subscribed rooms
	// can be, so the client always sees it first.
	infos := h.roomInfos(k)
	h.mu.Lock()
	h.sessions[s] = struct{}{}
	s.send(proto.Frame{Type: proto.TypeWelcome, User: s.user, Key: keyStr, Rooms: infos, ShowActive: h.cfg.Server.ShowActiveRoom,
		Heartbeat: int(heartbeatInterval / time.Second)})
	for _, r := range h.subscribeAllowedLocked(s) {
		h.broadcastPresenceLocked(r)
	}
	h.mu.Unlock()
	s.log.Info("connected")
	defer func() {
		h.mu.Lock()
		for r := range s.subs {
			delete(r.members, s)
			h.broadcastPresenceLocked(r)
		}
		s.subs, s.active = nil, nil
		delete(h.sessions, s)
		h.mu.Unlock()
		s.close()
		s.log.Info("disconnected")
	}()

	pinged := false
	for {
		if pinged {
			conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
		}
		f, err := dec.Decode()
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				s.log.Info("heartbeat timed out", "after", heartbeatTimeout)
			} else if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.log.Debug("read failed", "err", err)
				if errors.Is(err, proto.ErrFrameTooLarge) {
					s.send(proto.ErrorFrame(proto.CodeTooLarge, "frame too large"))
				}
			}
			return
		}
		if f.Type == proto.TypePing {
			pinged = true
			s.send(proto.Frame{Type: proto.TypePong})
			continue
		}
		h.handle(s, f)
	}
}

// subscribeAllowedLocked subscribes s to every room it may access and is
// not yet subscribed to, returning those rooms. Hub.mu must be held.
func (h *Hub) subscribeAllowedLocked(s *session) []*room {
	var added []*room
	for _, name := range h.cfg.RoomNames() {
		r := h.rooms[name]
		if _, ok := s.subs[r]; ok || !h.cfg.Allowed(r.cfg, s.key) {
			continue
		}
		s.subs[r] = struct{}{}
		r.members[s] = struct{}{}
		added = append(added, r)
	}
	return added
}

// broadcastPresenceLocked tells r's subscribers who is online and who is
// here. Hub.mu must be held.
func (h *Hub) broadcastPresenceLocked(r *room) {
	f := proto.Frame{Type: proto.TypePresence, Room: r.name, Users: roomUsers(r)}
	if h.cfg.Server.ShowActiveRoom {
		f.Here = roomHere(r)
	}
	for m := range r.members {
		m.send(f)
	}
}

// checkIdentity validates that the client with key k may use username name.
// It returns an error code and message, or "" if the name is acceptable.
func (h *Hub) checkIdentity(name string, k key.NodePublic, keyStr string) (code, msg string) {
	if !proto.ValidUsername(name) {
		return proto.CodeBadUser, "invalid username: use 1-32 characters of a-z A-Z 0-9 _ - ."
	}
	cfg := h.Config()
	if want, ok := cfg.Users[name]; ok {
		if want != k {
			return proto.CodeUserTaken, fmt.Sprintf("username %q is registered to another key", name)
		}
		return "", ""
	}
	if other, ok := cfg.UserKey(k); ok {
		return proto.CodeKeyBound, fmt.Sprintf("your key is registered as %q; connect with that username", other)
	}
	owner, err := h.backend.ClaimName(name, keyStr)
	if err != nil {
		h.log.Error("claiming name", "name", name, "err", err)
		return proto.CodeInternal, "internal error"
	}
	if owner != keyStr {
		return proto.CodeUserTaken, fmt.Sprintf("username %q is already taken", name)
	}
	return "", ""
}

func (h *Hub) handle(s *session, f proto.Frame) {
	switch f.Type {
	case proto.TypeJoin:
		h.join(s, f.Room)
	case proto.TypeSend:
		h.post(s, f.Body)
	case proto.TypeWho:
		h.who(s, f.Room)
	case proto.TypeRooms:
		s.send(proto.Frame{Type: proto.TypeRooms, Rooms: h.roomInfos(s.key)})
	default:
		s.send(proto.ErrorFrame(proto.CodeProto, fmt.Sprintf("unknown frame type %q", f.Type)))
	}
}

// join makes name the session's active room and sends its history.
func (h *Hub) join(s *session, name string) {
	h.mu.RLock()
	r := h.rooms[name]
	allowed := r != nil && h.cfg.Allowed(r.cfg, s.key)
	var rc *config.Room
	if r != nil {
		rc = r.cfg
	}
	histN := h.cfg.Server.HistoryOnJoin
	h.mu.RUnlock()
	if r == nil {
		s.send(proto.ErrorFrame(proto.CodeNoRoom, fmt.Sprintf("no room %q", name)))
		return
	}
	if !allowed {
		s.send(proto.ErrorFrame(proto.CodeForbidden, fmt.Sprintf("room %q is invite-only", name)))
		return
	}

	// Holding sendMu, no message can be posted to r between reading the
	// history and queueing the joined frame: the client sees every message
	// exactly once, either in the history or after it.
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	hist, err := h.storeFor(rc).History(name, histN)
	if err != nil {
		s.log.Error("loading history", "room", name, "err", err)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := s.subs[r]; !ok {
		s.subs[r] = struct{}{}
		r.members[s] = struct{}{}
	}
	prev := s.active
	s.active = r
	f := proto.Frame{Type: proto.TypeJoined, Room: name, History: hist, Users: roomUsers(r)}
	if h.cfg.Server.ShowActiveRoom {
		f.Here = roomHere(r)
	}
	s.send(f)
	s.log.Debug("active room", "room", name)
	if h.cfg.Server.ShowActiveRoom && prev != r {
		if prev != nil {
			h.broadcastPresenceLocked(prev)
		}
		h.broadcastPresenceLocked(r)
	}
}

func (h *Hub) post(s *session, body string) {
	h.mu.RLock()
	r := s.active
	var rc *config.Room
	if r != nil {
		rc = r.cfg
	}
	h.mu.RUnlock()
	if r == nil {
		s.send(proto.ErrorFrame(proto.CodeNotJoined, "join a room first"))
		return
	}
	if len(body) > rc.MaxMessageSize {
		s.send(proto.ErrorFrame(proto.CodeTooLarge, fmt.Sprintf("message is %d bytes; room limit is %d", len(body), rc.MaxMessageSize)))
		return
	}
	body = proto.Sanitize(body)
	if body == "" {
		s.send(proto.ErrorFrame(proto.CodeBadMessage, "empty message"))
		return
	}
	if !s.limiter.Allow() {
		s.send(proto.ErrorFrame(proto.CodeRateLimited, "slow down"))
		return
	}
	if _, err := h.postMessage(r, proto.Message{From: s.user, Body: body}); err != nil {
		s.log.Error("storing message", "room", r.name, "err", err)
		s.send(proto.ErrorFrame(proto.CodeInternal, "could not store message"))
	}
}

// postMessage stores m in r and sends it to every subscriber. Attachments
// of messages pruned by the room's max_messages are deleted.
func (h *Hub) postMessage(r *room, m proto.Message) (proto.Message, error) {
	h.mu.RLock()
	rc := r.cfg
	h.mu.RUnlock()
	m.TS = time.Now().UTC()

	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	m, pruned, err := h.storeFor(rc).Append(r.name, m, rc.MaxMessages)
	if err != nil {
		return m, err
	}
	for _, p := range pruned {
		if err := h.filesFor(rc).Delete(p.File.ID); err != nil {
			h.log.Warn("deleting pruned attachment", "id", p.File.ID, "err", err)
		}
	}
	f := proto.Frame{Type: proto.TypeMsg, Msg: &m}
	h.mu.RLock()
	for s := range r.members {
		s.send(f)
	}
	h.mu.RUnlock()
	return m, nil
}

func (h *Hub) who(s *session, name string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	r := s.active
	if name != "" {
		r = h.rooms[name]
		if r == nil {
			s.send(proto.ErrorFrame(proto.CodeNoRoom, fmt.Sprintf("no room %q", name)))
			return
		}
		if !h.cfg.Allowed(r.cfg, s.key) {
			s.send(proto.ErrorFrame(proto.CodeForbidden, fmt.Sprintf("room %q is invite-only", name)))
			return
		}
	}
	if r == nil {
		s.send(proto.ErrorFrame(proto.CodeNotJoined, "join a room first or name one"))
		return
	}
	f := proto.Frame{Type: proto.TypeWho, Room: r.name, Users: roomUsers(r)}
	if h.cfg.Server.ShowActiveRoom {
		f.Here = roomHere(r)
	}
	s.send(f)
}

// roomUsers returns the sorted distinct usernames subscribed to r: who is
// online with access to it. Hub.mu must be held.
func roomUsers(r *room) []string {
	users := make([]string, 0, len(r.members))
	for m := range r.members {
		users = append(users, m.user)
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// roomHere returns the sorted distinct usernames whose active room is r.
// Hub.mu must be held.
func roomHere(r *room) []string {
	var users []string
	for m := range r.members {
		if m.active == r {
			users = append(users, m.user)
		}
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// roomInfos describes every room for the user with key k, with the newest
// message of each room the user may access (for sidebar previews).
func (h *Hub) roomInfos(k key.NodePublic) []proto.RoomInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []proto.RoomInfo
	for _, name := range h.cfg.RoomNames() {
		r := h.rooms[name]
		rc := r.cfg
		ri := proto.RoomInfo{
			Name:           name,
			Description:    rc.Description,
			Storage:        rc.Storage,
			MaxMessages:    rc.MaxMessages,
			MaxMessageSize: rc.MaxMessageSize,
			Access:         rc.Access,
			Allowed:        h.cfg.Allowed(rc, k),
			Online:         len(roomUsers(r)),
			Attachments:    rc.Attachments,
		}
		if h.cfg.Server.ShowActiveRoom {
			ri.Here = len(roomHere(r))
		}
		if rc.Attachments {
			ri.MaxAttachment = rc.MaxAttachment
		}
		if rc.Access == config.AccessInvite && ri.Allowed {
			ri.Members = rc.Members
		}
		if ri.Allowed {
			if last, err := h.storeFor(rc).History(name, 1); err == nil && len(last) == 1 {
				ri.Last = &last[0]
			}
		}
		out = append(out, ri)
	}
	return out
}

// Reload applies a new configuration. The storage backend cannot change.
// Sessions are subscribed to rooms they gained access to and removed from
// rooms they lost; they get an updated room list. Sessions whose key or
// username is no longer valid are disconnected.
func (h *Hub) Reload(cfg *config.Config) error {
	var revoked []key.NodePublic
	var updated []*session
	h.mu.Lock()
	if cfg.Server.Storage != h.cfg.Server.Storage || cfg.Server.Attachments.Dir != h.cfg.Server.Attachments.Dir {
		h.mu.Unlock()
		return errors.New("storage backend and attachments dir cannot change on reload; restart the server")
	}
	h.cfg = cfg
	changed := map[*room]bool{}
	for name, r := range h.rooms {
		rc, ok := cfg.Rooms[name]
		if !ok {
			for m := range r.members {
				delete(m.subs, r)
				if m.active == r {
					m.active = nil
					m.send(proto.ErrorFrame(proto.CodeRemoved, fmt.Sprintf("room %q was removed", name)))
				}
				updated = append(updated, m)
			}
			delete(h.rooms, name)
			continue
		}
		r.cfg = rc
	}
	for name, rc := range cfg.Rooms {
		if _, ok := h.rooms[name]; !ok {
			h.rooms[name] = newRoom(name, rc)
		}
	}
	for s := range h.sessions {
		want, configured := cfg.Users[s.user]
		other, keyConfigured := cfg.UserKey(s.key)
		switch {
		case !cfg.AllowKey(s.key):
			revoked = append(revoked, s.key)
			s.close()
			continue
		case configured && want != s.key, !configured && keyConfigured:
			s.log.Info("disconnecting: username binding changed", "configured_as", other)
			s.close()
			continue
		}
		touched := false
		for r := range s.subs {
			if cfg.Allowed(r.cfg, s.key) {
				continue
			}
			delete(s.subs, r)
			delete(r.members, s)
			changed[r] = true
			touched = true
			if s.active == r {
				s.active = nil
				s.send(proto.ErrorFrame(proto.CodeRemoved, fmt.Sprintf("you no longer have access to room %q", r.name)))
			}
		}
		for _, r := range h.subscribeAllowedLocked(s) {
			changed[r] = true
			touched = true
		}
		if touched {
			updated = append(updated, s)
		}
	}
	for r := range changed {
		if _, ok := h.rooms[r.name]; ok {
			h.broadcastPresenceLocked(r)
		}
	}
	h.mu.Unlock()

	for _, s := range slices.Compact(updated) {
		s.send(proto.Frame{Type: proto.TypeRooms, Rooms: h.roomInfos(s.key)})
	}
	if h.OnRevoke != nil {
		for _, k := range slices.Compact(revoked) {
			h.OnRevoke(k)
		}
	}
	return nil
}
