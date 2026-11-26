package emoji

import "testing"

func TestLookup(t *testing.T) {
	for code, want := range map[string]string{"thumbsup": "\U0001f44d", "+1": "\U0001f44d", "tada": "\U0001f389", "heart": "\u2764\ufe0f"} {
		if got, ok := Lookup(code); !ok || got != want {
			t.Errorf("Lookup(%q) = %q, %v; want %q", code, got, ok, want)
		}
	}
	if _, ok := Lookup("definitely_not_an_emoji"); ok {
		t.Error("unknown code found")
	}
	if n := Count(); n < 1800 {
		t.Errorf("only %d codes", n)
	}
}

func TestSearchRanking(t *testing.T) {
	got := Search("thu", 5)
	if len(got) == 0 || got[0].Code != "thumbsup" {
		t.Fatalf("Search(thu) = %+v", got)
	}
	// Exact match first even if longer matches exist.
	if got := Search("smile", 3); got[0].Code != "smile" {
		t.Errorf("Search(smile)[0] = %q", got[0].Code)
	}
	// Description matches are found too ("party popper" -> tada).
	found := false
	for _, e := range Search("popper", 10) {
		found = found || e.Code == "tada"
	}
	if !found {
		t.Error("description search failed")
	}
	if len(Search("e", 7)) != 7 || Search("", 5) != nil {
		t.Error("limit / empty query")
	}
}

func TestReplace(t *testing.T) {
	for in, want := range map[string]string{
		"nice :tada: work":      "nice \U0001f389 work",
		":+1::+1:":              "\U0001f44d\U0001f44d",
		"meet at 12:30:45":      "meet at 12:30:45",
		"unknown :foo_bar: ok":  "unknown :foo_bar: ok",
		"half :tada":            "half :tada",
		"Caps :TADA: untouched": "Caps :TADA: untouched",
		"no colons":             "no colons",
	} {
		if got := Replace(in); got != want {
			t.Errorf("Replace(%q) = %q, want %q", in, got, want)
		}
	}
}
