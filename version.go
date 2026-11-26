// Package tschat holds the release version. The commands live in cmd/.
package tschat

import (
	_ "embed"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/jorgemarey/tschat/internal/proto"
)

var (
	//go:embed VERSION
	fullVersion string

	// Version is the release version, e.g. "0.1.0", and VersionPrerelease
	// its pre-release part (after a "-" in VERSION), e.g. "rc1".
	Version, VersionPrerelease, _ = strings.Cut(strings.TrimSpace(fullVersion), "-")

	// VersionMetadata is build metadata (after "+"), set with -ldflags.
	VersionMetadata = ""

	// GitCommit can be set with -ldflags; otherwise the commit Go records
	// when building from a git checkout is used.
	GitCommit string
)

// HumanVersion composes the version for display, e.g. "0.1.0-rc1+meta".
func HumanVersion() string {
	v := Version
	if VersionPrerelease != "" {
		v += "-" + VersionPrerelease
	}
	if VersionMetadata != "" {
		v += "+" + VersionMetadata
	}
	// Strip off any single quotes added by the git information.
	return strings.ReplaceAll(v, "'", "")
}

// Commit returns the short git commit the binary was built from, or "" if
// unknown. A "-dirty" suffix marks uncommitted changes.
func Commit() string {
	if GitCommit != "" {
		return GitCommit
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if rev != "" && dirty {
		rev += "-dirty"
	}
	return rev
}

// Full returns the full version line, e.g.
// "tschat v0.2.0 (protocol 2, go1.27.4, commit abc1234)".
func Full() string {
	parts := []string{fmt.Sprintf("protocol %d", proto.Version), runtime.Version()}
	if c := Commit(); c != "" {
		parts = append(parts, "commit "+c)
	}
	return fmt.Sprintf("tschat v%s (%s)", HumanVersion(), strings.Join(parts, ", "))
}
