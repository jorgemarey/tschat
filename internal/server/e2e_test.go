//go:build e2e

// End-to-end tests over real tailcat (public DERP relays). They need
// network access: go test -tags e2e ./internal/server/
package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

func writeTemp(t *testing.T, name string, size int) (string, []byte) {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*7 + i/1000)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, data
}

func checkFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: content differs (%d vs %d bytes)", path, len(got), len(want))
	}
}

func TestHubFilesOverTailcat(t *testing.T) {
	cfg, err := config.Parse([]byte(`room "general" {}`), "t.hcl")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ready := make(chan tailcat.Addr, 1)
	go Run(ctx, Options{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), OnReady: func(a tailcat.Addr) { ready <- a }})
	addr := <-ready

	ka, kb := key.NewNode(), key.NewNode()
	alice, err := client.Dial(ctx, addr, cfg.Server.Port, ka, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	bob, err := client.Dial(ctx, addr, cfg.Server.Port, kb, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Close()
	for _, c := range []struct {
		c    *client.Conn
		user string
	}{{alice, "alice"}, {bob, "bob"}} {
		c.c.Send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: c.user})
		recvType(t, c.c, proto.TypeWelcome)
		c.c.Send(proto.Frame{Type: proto.TypeJoin, Room: "general"})
		recvType(t, c.c, proto.TypeJoined)
	}

	path, data := writeTemp(t, "photo.jpg", 3<<20)
	lf, err := client.PrepareFile(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	m, err := client.Upload(ctx, alice, "alice", "general", lf, "", nil)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	t.Logf("uploaded 3 MB in %v", time.Since(start))
	got := recvType(t, bob, proto.TypeMsg).Msg
	if got.File == nil || got.File.ID != m.File.ID {
		t.Fatalf("bob got %+v", got)
	}
	dir := t.TempDir()
	saved, err := client.Download(ctx, bob, "bob", *got.File, dir, 0, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	checkFile(t, saved, data)
	// A second download never overwrites the first.
	saved2, err := client.Download(ctx, bob, "bob", *got.File, dir, 0, nil)
	if err != nil || saved2 == saved || filepath.Base(saved2) != "photo (1).jpg" {
		t.Fatalf("second download: %q %v", saved2, err)
	}
	// The receive limit is enforced before downloading.
	if _, err := client.Download(ctx, bob, "bob", *got.File, dir, 1<<20, nil); err == nil {
		t.Fatal("download over the limit succeeded")
	}
}

func TestP2PFilesOverTailcat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h, err := client.NewHost(ctx, 7777, key.NodePublic{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	accepted := make(chan *client.Conn, 1)
	go func() {
		c, _ := h.Accept(ctx)
		accepted <- c
	}()
	joiner, err := client.Dial(ctx, h.Addr(), 7777, key.NewNode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer joiner.Close()
	joiner.Send(proto.Frame{Type: proto.TypeHello, Proto: proto.Version, User: "bob"})
	host := <-accepted
	recvType(t, host, proto.TypeHello)

	var hostOffers, joinerOffers client.Offers
	var wanted client.Wanted
	hostDir := t.TempDir()
	events := make(chan client.HostTransferEvent, 4)
	go func() {
		for {
			c, err := h.AcceptTransfer(ctx)
			if err != nil {
				return
			}
			go func() { events <- client.ServeHostTransfer(c, &hostOffers, &wanted, hostDir, nil) }()
		}
	}()

	// Joiner fetches a file the host offered.
	hp, hdata := writeTemp(t, "from-host.bin", 1<<20)
	hlf, _ := client.PrepareFile(hp, 0)
	hfi := hostOffers.Add(hlf)
	saved, err := client.Download(ctx, joiner, "bob", hfi, t.TempDir(), 0, nil)
	if err != nil {
		t.Fatalf("joiner download: %v", err)
	}
	checkFile(t, saved, hdata)
	if ev := <-events; ev.Err != nil || ev.Incoming {
		t.Fatalf("host event: %+v", ev)
	}

	// Host fetches a file the joiner offered: host asks, joiner pushes.
	jp, jdata := writeTemp(t, "from-joiner.bin", 1<<20)
	jlf, _ := client.PrepareFile(jp, 0)
	jfi := joinerOffers.Add(jlf)
	jlf, _ = joinerOffers.Get(jfi.ID) // the stored offer carries the ID
	wanted.Add(jfi)
	if err := client.Push(ctx, joiner, jlf, nil); err != nil {
		t.Fatalf("push: %v", err)
	}
	ev := <-events
	if ev.Err != nil || !ev.Incoming {
		t.Fatalf("host event: %+v", ev)
	}
	checkFile(t, ev.Path, jdata)

	// Pushing something the host never asked for is refused.
	if err := client.Push(ctx, joiner, jlf, nil); err == nil {
		t.Fatal("unrequested push accepted")
	}
	<-events
}
