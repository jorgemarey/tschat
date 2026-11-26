// Package client provides the client-side transports: dialing a hub and
// hosting or joining a peer-to-peer chat, all over tailcat.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/jorgemarey/tschat/internal/proto"
)

// Conn is a framed protocol connection.
type Conn struct {
	nc     net.Conn
	enc    *proto.Encoder
	dec    *proto.Decoder
	closer func() error // extra cleanup (tailcat client/server)

	// PeerKey is the authenticated node key of the other end: the server's
	// key when dialing, the joiner's key when hosting.
	PeerKey key.NodePublic

	closeOnce sync.Once
}

func newConn(nc net.Conn, peer key.NodePublic, closer func() error) *Conn {
	return &Conn{
		nc:      nc,
		enc:     proto.NewEncoder(nc),
		dec:     proto.NewDecoder(nc, proto.DefaultMaxFrame),
		closer:  closer,
		PeerKey: peer,
	}
}

// Send writes a frame.
func (c *Conn) Send(f proto.Frame) error {
	c.nc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.enc.Encode(f)
}

// Recv reads the next frame.
func (c *Conn) Recv() (proto.Frame, error) { return c.dec.Decode() }

// Close closes the connection and the underlying tailcat node, flushing
// pending TCP data first.
func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.nc.Close()
		if c.closer != nil {
			err = errors.Join(err, c.closer())
		}
	})
	return err
}

// ErrDialTimeout is returned when the hub cannot be reached in time.
var ErrDialTimeout = errors.New("timed out connecting: the server may be down, or it does not allow your key (see `tschat id`)")

// Dial connects to the tailcat server at addr on port, using node key k.
func Dial(ctx context.Context, addr tailcat.Addr, port uint16, k key.NodePrivate, logf logger.Logf) (*Conn, error) {
	ci, err := tailcat.ParseAddr(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid tailcat address: %w", err)
	}
	if logf == nil {
		logf = logger.Discard
	}
	tc := &tailcat.Client{Server: addr, Key: k, Logf: logf}
	nc, err := tc.DialTCPPort(ctx, port)
	if err != nil {
		tc.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrDialTimeout
		}
		return nil, err
	}
	return newConn(nc, ci.ServerPublic.NodePublic, func() error {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		tc.DrainTCP(dctx)
		return tc.Close()
	}), nil
}

// Host is a peer-to-peer chat host: a tailcat server that admits exactly
// one peer.
type Host struct {
	ts *tailcat.Server
	ln net.Listener

	mu     sync.Mutex
	peer   key.NodePublic
	locked bool
}

// NewHost starts a p2p host on port. If peer is non-zero, only that key may
// connect; otherwise the first key to connect is the only one admitted.
func NewHost(ctx context.Context, port uint16, peer key.NodePublic, logf logger.Logf) (*Host, error) {
	if logf == nil {
		logf = logger.Discard
	}
	h := &Host{peer: peer, locked: !peer.IsZero()}
	h.ts = &tailcat.Server{Logf: logf, AllowClient: h.allow}
	ln, err := h.ts.Listen(ctx, "tcp", ":"+strconv.Itoa(int(port)))
	if err != nil {
		h.ts.Close()
		return nil, err
	}
	h.ln = ln
	return h, nil
}

func (h *Host) allow(k key.NodePublic) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.locked {
		h.peer, h.locked = k, true
	}
	return k == h.peer
}

// Addr returns the address to give to the peer.
func (h *Host) Addr() tailcat.Addr { return h.ts.TailcatAddr() }

// Accept waits for the peer to connect. The listener is closed afterwards,
// so the session is strictly one-to-one.
func (h *Host) Accept(ctx context.Context) (*Conn, error) {
	stop := context.AfterFunc(ctx, func() { h.ln.Close() })
	defer stop()
	for {
		nc, err := h.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		k, ok := h.ts.PeerKey(nc.RemoteAddr())
		h.mu.Lock()
		want := h.peer
		h.mu.Unlock()
		if !ok || k != want {
			nc.Close()
			continue
		}
		h.ln.Close()
		return newConn(nc, k, func() error {
			dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			h.ts.DrainTCP(dctx)
			return h.ts.Close()
		}), nil
	}
}

// Close shuts the host down (if Accept has not returned a connection).
func (h *Host) Close() error {
	h.ln.Close()
	return h.ts.Close()
}
