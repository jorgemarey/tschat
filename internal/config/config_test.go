package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"tailscale.com/types/key"
)

func TestParseFull(t *testing.T) {
	ka := key.NewNode().Public()
	src := `
server {
  key_file         = "./data/server.key"
  port             = 9000
  max_message_size = 2048
  history_on_join  = 20

  storage "bolt" {
    path = "./data/tschat.db"
  }
}

user "alice" { key = "` + ka.String() + `" }

room "general" {
  description = "Everyone welcome"
}

room "team" {
  storage          = "persistent"
  max_messages     = 1000
  max_message_size = 8192
  access           = "invite"
  members          = ["alice", "alice"]
}
`
	c, err := Parse([]byte(src), "t.hcl")
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.Port != 9000 || c.Server.Storage.Type != BackendBolt || c.Server.HistoryOnJoin != 20 {
		t.Errorf("server = %+v", c.Server)
	}
	g := c.Rooms["general"]
	if g.Storage != StorageEphemeral || g.Access != AccessOpen || g.MaxMessageSize != 2048 {
		t.Errorf("general = %+v", g)
	}
	tm := c.Rooms["team"]
	if tm.MaxMessageSize != 8192 || len(tm.Members) != 1 {
		t.Errorf("team = %+v", tm)
	}
	if c.MaxFrame() < 8192 {
		t.Errorf("MaxFrame too small")
	}
}

func TestParseErrors(t *testing.T) {
	ka := key.NewNode().Public().String()
	tests := map[string]struct{ src, want string }{
		"persistent stateless": {`room "a" { storage = "persistent" }`, "stateless"},
		"unknown member":       {"room \"a\" {\n access = \"invite\"\n members = [\"bob\"]\n}", "no user block"},
		"bad key":              {`user "a" { key = "nope" }` + "\n" + `room "a" {}`, "invalid key"},
		"no rooms":             {``, "no rooms"},
		"bad backend":          {"server {\n storage \"redis\" {}\n}\nroom \"a\" {}", "unknown storage backend"},
		"members on open":      {`user "u" { key = "` + ka + `" }` + "\n" + `room "a" { members = ["u"] }`, "invite rooms"},
		"bad access":           {`room "a" { access = "secret" }`, "unknown access"},
		"unknown attribute":    {`room "a" { colour = "red" }`, "Unsupported argument"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src), "t.hcl")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestExampleConfig(t *testing.T) {
	c, err := Load("../../examples/rooms.hcl")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Rooms) != 2 || len(c.Users) != 2 || c.Server.Storage.Type != BackendBolt {
		t.Fatalf("unexpected example config: %+v", c)
	}
}

// TestReadmeExamples parses every ```hcl block in the README, so the
// documented examples cannot go stale.
func TestReadmeExamples(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```hcl\n(.*?)```").FindAllStringSubmatch(string(readme), -1)
	if len(blocks) < 2 {
		t.Fatalf("found %d hcl blocks in the README", len(blocks))
	}
	for i, b := range blocks {
		if _, err := Parse([]byte(b[1]), fmt.Sprintf("README block %d", i+1)); err != nil {
			t.Errorf("README hcl block %d: %v", i+1, err)
		}
	}
}
