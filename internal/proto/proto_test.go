package proto

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCodecRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.Encode(Frame{Type: TypeSend, Body: "a\nb"})
	enc.Encode(Frame{Type: TypeWho})
	dec := NewDecoder(&buf, 0)
	if f, err := dec.Decode(); err != nil || f.Body != "a\nb" {
		t.Fatalf("1: %+v %v", f, err)
	}
	if f, err := dec.Decode(); err != nil || f.Type != TypeWho {
		t.Fatalf("2: %+v %v", f, err)
	}
}

func TestDecoderLimit(t *testing.T) {
	big := `{"type":"send","body":"` + strings.Repeat("x", 10000) + `"}` + "\n"
	dec := NewDecoder(strings.NewReader(big), 1000)
	if _, err := dec.Decode(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"  hi  ":               "hi",
		"\x1b[2Jboom":          "[2Jboom",
		"a\u202Eb":             "ab",
		"line1\nline2\tx":      "line1\nline2\tx",
		"bad\xffutf8":          "bad\uFFFDutf8",
		"bell\a and \r return": "bell and  return",
	} {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidUsername(t *testing.T) {
	for name, ok := range map[string]bool{
		"alice": true, "a.b-c_d": true, "": false, "with space": false,
		strings.Repeat("x", 33): false, "ünï": false,
	} {
		if ValidUsername(name) != ok {
			t.Errorf("ValidUsername(%q) != %v", name, ok)
		}
	}
}
