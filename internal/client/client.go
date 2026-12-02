// Package client provides the client-side transports: dialing a hub and
// hosting or joining a peer-to-peer chat, all over tailcat.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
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
	dial   func(ctx context.Context) (net.Conn, error)

	// PeerKey is the authenticated node key of the other end: the server's
	// key when dialing, the joiner's key when hosting.
	PeerKey key.NodePublic

	closeOnce   sync.Once
	readTimeout atomic.Int64 // nanoseconds; 0 = none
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

// NewConn wraps an established connection (without tailcat), e.g. one end
// of a net.Pipe in tests.
func NewConn(nc net.Conn) *Conn { return newConn(nc, key.NodePublic{}, nil) }

// Send writes a frame.
func (c *Conn) Send(f proto.Frame) error {
	c.nc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.enc.Encode(f)
}

// Recv reads the next frame. With a read timeout set, it fails with
// ErrSilent when nothing arrives in time.
func (c *Conn) Recv() (proto.Frame, error) {
	d := time.Duration(c.readTimeout.Load())
	if d > 0 {
		c.nc.SetReadDeadline(time.Now().Add(d))
	}
	f, err := c.dec.Decode()
	if d > 0 && errors.Is(err, os.ErrDeadlineExceeded) {
		return f, fmt.Errorf("%w for %s", ErrSilent, d)
	}
	return f, err
}

// ErrSilent is returned by Recv when the peer sent nothing within the read
// timeout: the connection is most likely dead.
var ErrSilent = errors.New("no response from the server")

// SetReadTimeout makes every following Recv fail if no frame arrives
// within d (0 disables it). It may be called while a Recv is waiting; it
// applies from the next Recv on.
func (c *Conn) SetReadTimeout(d time.Duration) { c.readTimeout.Store(int64(d)) }

// OpenTransfer opens another connection to the same peer over the existing
// tailcat tunnel, for a file transfer. Only the dialing side can do this
// (a hub client or a p2p joiner).
func (c *Conn) OpenTransfer(ctx context.Context) (*Conn, error) {
	if c.dial == nil {
		return nil, errors.New("this side cannot open connections")
	}
	nc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	return newConn(nc, c.PeerKey, nil), nil
}

// CanDial reports whether OpenTransfer is available.
func (c *Conn) CanDial() bool { return c.dial != nil }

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
	c := newConn(nc, ci.ServerPublic.NodePublic, func() error {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		tc.DrainTCP(dctx)
		return tc.Close()
	})
	c.dial = func(ctx context.Context) (net.Conn, error) { return tc.DialTCPPort(ctx, port) }
	return c, nil
}

// Host is a peer-to-peer chat host: a tailcat server that admits exactly
// one peer.
type Host struct {
	ts *tailcat.Server
	ln net.Listener

	mu     sync.Mutex
	peer   key.NodePublic
	locked bool

	closeOnce sync.Once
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

// Accept waits for the peer's chat connection. Only that one peer is ever
// admitted, so the session is strictly one-to-one; later connections from
// the same peer are file transfers (see AcceptTransfer).
func (h *Host) Accept(ctx context.Context) (*Conn, error) {
	stop := context.AfterFunc(ctx, func() { h.ln.Close() })
	defer stop()
	return h.accept(ctx, func() error {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		h.ts.DrainTCP(dctx)
		return h.Close()
	})
}

// AcceptTransfer waits for the next transfer connection from the peer. It
// returns an error once the host is closed.
func (h *Host) AcceptTransfer(ctx context.Context) (*Conn, error) {
	return h.accept(ctx, nil)
}

func (h *Host) accept(ctx context.Context, closer func() error) (*Conn, error) {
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
		return newConn(nc, k, closer), nil
	}
}

// Close shuts the host down.
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		h.ln.Close()
		h.ts.Close()
	})
	return nil
}
