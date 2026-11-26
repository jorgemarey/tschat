package tschat

import (
	"regexp"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Version) {
		t.Fatalf("VERSION %q is not MAJOR.MINOR.PATCH", Version)
	}
	if !strings.HasPrefix(Full(), "tschat v"+HumanVersion()+" (protocol ") {
		t.Errorf("Full() = %q", Full())
	}
}

func TestHumanVersion(t *testing.T) {
	v, pre, meta := Version, VersionPrerelease, VersionMetadata
	defer func() { Version, VersionPrerelease, VersionMetadata = v, pre, meta }()
	Version, VersionPrerelease, VersionMetadata = "1.2.3", "rc1", "'abc'"
	if got := HumanVersion(); got != "1.2.3-rc1+abc" {
		t.Errorf("HumanVersion() = %q", got)
	}
}
