// Package identity loads and creates tailcat node keys.
//
// Key files use the same JSON format as `tailcat genkey`
// (a serialized tailcat.PrivateKey), so keys are interchangeable between
// tschat and the tailcat CLI.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// DefaultClientKeyPath returns ~/.config/tschat/identity.json (or the OS
// equivalent).
func DefaultClientKeyPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tschat", "identity.json"), nil
}

// Load reads a key file.
func Load(path string) (*tailcat.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var pk tailcat.PrivateKey
	if err := json.Unmarshal(b, &pk); err != nil {
		return nil, fmt.Errorf("parsing key file %s: %w", path, err)
	}
	if pk.Private.IsZero() {
		return nil, fmt.Errorf("key file %s has no private key", path)
	}
	return &pk, nil
}

// Save writes pk to path with 0600 permissions, creating parent directories
// with 0700. It refuses to overwrite an existing file.
func Save(path string, pk *tailcat.PrivateKey) error {
	b, err := json.MarshalIndent(pk, "", "\t")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// LoadOrCreateClient returns the client key at path, generating and saving
// a new one if the file does not exist. created reports whether a new key
// was written.
func LoadOrCreateClient(path string) (k key.NodePrivate, created bool, err error) {
	pk, err := Load(path)
	if err == nil {
		return pk.Private, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return key.NodePrivate{}, false, err
	}
	pk = tailcat.NewPrivateKey()
	if err := Save(path, pk); err != nil {
		return key.NodePrivate{}, false, err
	}
	return pk.Private, true, nil
}

// NewServerKey generates a server key bound to the lowest-latency DERP
// region, so that the server's address stays the same across restarts.
func NewServerKey(ctx context.Context) (*tailcat.PrivateKey, error) {
	pk := tailcat.NewPrivateKey()
	dm, err := tailcat.FetchDERPMap(ctx, tailcat.ExpandForServer)
	if err != nil {
		return nil, fmt.Errorf("fetching DERP map: %w", err)
	}
	id, err := tailcat.PickBestRegion(ctx, dm)
	if err != nil {
		return nil, fmt.Errorf("picking DERP region: %w", err)
	}
	if id == 0 {
		return nil, errors.New("could not determine the closest DERP region")
	}
	pk.Public.RegionID = id
	return pk, nil
}

// ServerSetup holds what is needed to start a tailcat.Server with a stable
// identity, plus the address clients should use.
type ServerSetup struct {
	Key    key.NodePrivate
	PSK    tailcat.PresharedKey
	Region *tailcfg.DERPRegion
	Addr   tailcat.Addr
}

// PrepareServer resolves pk's DERP region and computes the server's short,
// stable address (which references the region by ID).
func PrepareServer(ctx context.Context, pk *tailcat.PrivateKey) (*ServerSetup, error) {
	if pk.Public.PresharedKey.IsZero() {
		return nil, errors.New("key has no pre-shared key; tschat requires one (do not use genkey --psk=false)")
	}
	ci := pk.Public // copy
	embed := len(ci.Region) > 0
	if err := ci.Expand(ctx, tailcat.ExpandForServer); err != nil {
		return nil, fmt.Errorf("resolving DERP region: %w", err)
	}
	if len(ci.Region) == 0 {
		return nil, errors.New("key resolves to no DERP region")
	}
	reg := ci.Region[0]

	addrCI := tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: pk.Private.Public()},
		ServerDiscoPublic: tailcat.DiscoPublicForNode(pk.Private),
		PresharedKey:      pk.Public.PresharedKey,
	}
	if embed {
		addrCI.Region = []*tailcfg.DERPRegion{reg}
	} else {
		addrCI.RegionID = reg.RegionID
	}
	return &ServerSetup{
		Key:    pk.Private,
		PSK:    pk.Public.PresharedKey,
		Region: reg,
		Addr:   addrCI.Addr(),
	}, nil
}

// ParsePublic parses a "nodekey:..." public key.
func ParsePublic(s string) (key.NodePublic, error) {
	var k key.NodePublic
	err := k.UnmarshalText([]byte(s))
	return k, err
}
