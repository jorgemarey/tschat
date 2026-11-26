//go:build e2e

// End-to-end tests over real tailcat (public DERP relays). They need
// network access: go test -tags e2e ./internal/server/
package server

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/proto"
)

func recvType(t *testing.T, c *client.Conn, typ string) proto.Frame {
	t.Helper()
	for {
		f, err := c.Recv()
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		if f.Type == typ {
			return f
		}
	}
}

func TestHubOverTailcat(t *testing.T) {
	ka, kb, kc := key.NewNode(), key.NewNode(), key.NewNode()
	cfg, err := config.Parse([]byte(`
user "alice" { key = "`+ka.Public().String()+`" }
user "bob"   { key = "`+kb.Public().String()+`" }
room "team" {
  access  = "invite"
  members = ["alice", "bob"]
}`), "t.hcl")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ready := make(chan tailcat.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Config:  cfg,
			Log:     slog.New(slog.NewTextHandler(os.Stderr, nil)),
			OnReady: func(a tailcat.Addr) { ready <- a },
		})
	}()
	var addr tailcat.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("server: %v", err)
	}
	t.Logf("address: %s", addr)

	dial := func(k key.NodePrivate, user string) *client.Conn {
		dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
		defer dcancel()
		c, err := client.Dial(dctx, addr, cfg.Server.Port, k, nil)
		if err != nil {
			t.Fatalf("dial %s: %v", user, err)
		}
		t.Cleanup(func() { c.Close() })
		if err := c.Send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: user}); err != nil {
			t.Fatal(err)
		}
		recvType(t, c, proto.TypeWelcome)
		c.Send(proto.Frame{Type: proto.TypeJoin, Room: "team"})
		recvType(t, c, proto.TypeJoined)
		return c
	}
	alice := dial(ka, "alice")
	bob := dial(kb, "bob")
	alice.Send(proto.Frame{Type: proto.TypeSend, Body: "hello over tailcat"})
	if m := recvType(t, bob, proto.TypeMsg).Msg; m.From != "alice" || m.Body != "hello over tailcat" {
		t.Fatalf("bob got %+v", m)
	}

	// A key that is in no invite list is not admitted at the tailcat level.
	sctx, scancel := context.WithTimeout(ctx, 8*time.Second)
	defer scancel()
	if c, err := client.Dial(sctx, addr, cfg.Server.Port, kc, nil); err == nil {
		c.Close()
		t.Fatal("stranger was admitted")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("server exit: %v", err)
	}
}

func TestP2POverTailcat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h, err := client.NewHost(ctx, 7777, key.NodePublic{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	addr := h.Addr()
	accepted := make(chan *client.Conn, 1)
	go func() {
		c, err := h.Accept(ctx)
		if err != nil {
			t.Errorf("accept: %v", err)
		}
		accepted <- c
	}()
	kb := key.NewNode()
	joiner, err := client.Dial(ctx, addr, 7777, kb, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer joiner.Close()
	joiner.Send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: "bob"})
	host := <-accepted
	if host == nil {
		t.FailNow()
	}
	defer host.Close()
	if host.PeerKey != kb.Public() {
		t.Fatalf("host sees peer key %v, want %v", host.PeerKey, kb.Public())
	}
	if f := recvType(t, host, proto.TypeHello); f.User != "bob" {
		t.Fatalf("hello = %+v", f)
	}

	// A second peer is refused.
	sctx, scancel := context.WithTimeout(ctx, 8*time.Second)
	defer scancel()
	if c, err := client.Dial(sctx, addr, 7777, key.NewNode(), nil); err == nil {
		c.Close()
		t.Fatal("second peer admitted")
	}
}
