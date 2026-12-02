package hub

import (
	"errors"
	"io"
	"testing"
	"time"

	"tailscale.com/types/key"

	"github.com/jorgemarey/tschat/internal/proto"
	"github.com/jorgemarey/tschat/internal/store"
)

func TestHeartbeat(t *testing.T) {
	old := heartbeatTimeout
	heartbeatTimeout = 300 * time.Millisecond
	t.Cleanup(func() { heartbeatTimeout = old })

	h := newHub(t, openCfg, store.NewMemory())
	ka, kb := key.NewNode().Public(), key.NewNode().Public()

	// The welcome advertises the interval; ping gets a pong.
	a, welcome := connect(t, h, ka, "alice")
	if welcome.Heartbeat != int(heartbeatInterval/time.Second) {
		t.Fatalf("welcome heartbeat = %d", welcome.Heartbeat)
	}
	a.send(proto.Frame{Type: proto.TypePing})
	a.recvType(proto.TypePong)

	// A client that never pings is not timed out (older clients).
	b, _ := connect(t, h, kb, "bob")
	time.Sleep(2 * heartbeatTimeout)
	b.send(proto.Frame{Type: proto.TypeWho, Room: "general"})
	if f := b.recvType(proto.TypeWho); len(f.Users) != 1 || f.Users[0] != "bob" {
		t.Fatalf("who = %v; alice should have timed out after going silent", f.Users)
	}

	// alice pinged, then went silent: the hub dropped her.
	a.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, err := a.dec.Decode()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("expected the hub to close the connection, got %v", err)
			}
			break
		}
	}
}
