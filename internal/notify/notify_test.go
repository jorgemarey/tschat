package notify

import (
	"bytes"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSequences(t *testing.T) {
	tests := []struct {
		mode string
		env  map[string]string
		want string
	}{
		{ModeOSC9, nil, "\x1b]9;bob in #team: hi\x1b\\"},
		{ModeOSC777, nil, "\x1b]777;notify;bob in #team;hi\x1b\\"},
		{ModeOSC99, nil, "\x1b]99;i=tschat:d=0:p=title;bob in #team\x1b\\\x1b]99;i=tschat:d=1:p=body;hi\x1b\\"},
		{ModeBell, nil, "\a"},
		{ModeOff, nil, ""},
		{ModeAuto, map[string]string{"KITTY_WINDOW_ID": "1"}, "\x1b]99;"},
		{ModeAuto, map[string]string{"VTE_VERSION": "7000"}, "\x1b]777;"},
		{ModeAuto, map[string]string{"TERM_PROGRAM": "rex"}, "\x1b]9;"},
		{ModeOSC9, map[string]string{"TMUX": "/tmp/x"}, "\x1bPtmux;\x1b\x1b]9;bob in #team: hi\x1b\x1b\\\x1b\\"},
	}
	for _, tc := range tests {
		var buf bytes.Buffer
		n, err := New(tc.mode, &buf, env(tc.env))
		if err != nil {
			t.Fatal(err)
		}
		n.Notify("bob in #team", "hi")
		if got := buf.String(); !bytes.HasPrefix([]byte(got), []byte(tc.want)) || (tc.mode != ModeAuto && got != tc.want) {
			t.Errorf("%s %v: got %q, want %q", tc.mode, tc.env, got, tc.want)
		}
	}
}

func TestCleanBlocksInjection(t *testing.T) {
	var buf bytes.Buffer
	n, _ := New(ModeOSC777, &buf, env(nil))
	n.Notify("ev;il\x1b\\title", "body\x07\x1b]0;pwned\x1b\\")
	got := buf.String()
	// Exactly one sequence: opening ESC ] and closing ESC \ only.
	if bytes.Count([]byte(got), []byte("\x1b")) != 2 || bytes.ContainsAny([]byte(got), "\a") {
		t.Fatalf("escape injection: %q", got)
	}
	if want := "\x1b]777;notify;ev,il \\title;body ]0,pwned \\\x1b\\"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestUnknownMode(t *testing.T) {
	if _, err := New("growl", nil, env(nil)); err == nil {
		t.Fatal("expected error")
	}
}
