package tui

import "github.com/jorgemarey/tschat/internal/client"

// hostConnForTest returns a connection that, like a p2p host's, cannot
// open transfer connections.
func hostConnForTest() *client.Conn { return &client.Conn{} }
