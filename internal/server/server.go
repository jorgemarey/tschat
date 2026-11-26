// Package server runs a hub on a tailcat listener.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/hub"
	"github.com/jorgemarey/tschat/internal/identity"
	"github.com/jorgemarey/tschat/internal/store"
)

// Options configures Run.
type Options struct {
	Config *config.Config
	Log    *slog.Logger
	// TailcatLogf receives tailcat's internal debug logs. Nil discards them.
	TailcatLogf logger.Logf
	// OnReady is called once the server is listening, with its address.
	OnReady func(addr tailcat.Addr)
	// Reload, if non-nil, delivers new configurations to apply.
	Reload <-chan *config.Config
}

// Run starts the hub and serves until ctx is cancelled.
func Run(ctx context.Context, o Options) error {
	cfg := o.Config
	log := o.Log
	logf := o.TailcatLogf
	if logf == nil {
		logf = logger.Discard
	}

	setup, ephemeral, err := serverKey(ctx, cfg)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.Server.Storage)
	if err != nil {
		return fmt.Errorf("opening %s storage: %w", cfg.Server.Storage.Type, err)
	}
	defer st.Close()

	h, err := hub.New(cfg, st, log)
	if err != nil {
		return err
	}
	ts := &tailcat.Server{
		AllowClient: h.AllowKey,
		Logf:        logf,
	}
	if setup != nil {
		ts.Key = setup.Key
		ts.PresharedKey = setup.PSK
		ts.Region = setup.Region
	}
	h.OnRevoke = func(k key.NodePublic) {
		ts.DisconnectClient(k)
	}

	ln, err := ts.Listen(ctx, "tcp", ":"+strconv.Itoa(int(cfg.Server.Port)))
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}
	defer ts.Close()

	addr := ts.TailcatAddr()
	if setup != nil {
		addr = setup.Addr
	}
	log.Info("listening",
		"port", cfg.Server.Port,
		"storage", cfg.Server.Storage.Type,
		"ephemeral_address", ephemeral,
		"rooms", cfg.RoomNames())
	if o.OnReady != nil {
		o.OnReady(addr)
	}

	var wg sync.WaitGroup
	defer wg.Wait()
	defer h.Close()

	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	if o.Reload != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case nc := <-o.Reload:
					if err := h.Reload(nc); err != nil {
						log.Error("config reload failed", "err", err)
					} else {
						log.Info("config reloaded", "rooms", nc.RoomNames())
					}
				}
			}
		}()
	}

	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		k, ok := ts.PeerKey(c.RemoteAddr())
		if !ok {
			log.Warn("connection from unknown peer", "remote", c.RemoteAddr())
			c.Close()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Serve(ctx, c, k)
		}()
	}
}

// serverKey returns the stable server identity from cfg.Server.KeyFile, or
// nil (ephemeral identity) if no key file is configured.
//
// A missing key file is generated, except in stateless mode (storage
// "none"), where the server never writes to disk.
func serverKey(ctx context.Context, cfg *config.Config) (setup *identity.ServerSetup, ephemeral bool, err error) {
	path := cfg.Server.KeyFile
	if path == "" {
		return nil, true, nil
	}
	pk, err := identity.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		if cfg.Server.Storage.Type == config.BackendNone {
			return nil, false, fmt.Errorf("key file %s does not exist and stateless mode never writes to disk; create it with `tschat genkey %s`", path, path)
		}
		pk, err = identity.NewServerKey(ctx)
		if err == nil {
			err = identity.Save(path, pk)
		}
	}
	if err != nil {
		return nil, false, err
	}
	setup, err = identity.PrepareServer(ctx, pk)
	return setup, false, err
}
