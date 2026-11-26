// Package emoji maps :shortcode: names (the GitHub/Slack set from gemoji)
// to emoji.
package emoji

//go:generate sh -c "curl -sSfLO https://raw.githubusercontent.com/github/gemoji/master/db/emoji.json && go run ../../tools/genemoji emoji.json > table.go && rm emoji.json"

import (
	"regexp"
	"sort"
	"strings"
)

// Entry is one shortcode.
type Entry struct {
	Code  string // without colons, e.g. "thumbsup"
	Emoji string
	Desc  string // e.g. "thumbs up"
}

var byCode = func() map[string]Entry {
	m := make(map[string]Entry, len(table))
	for _, e := range table {
		m[e.Code] = e
	}
	return m
}()

// Lookup returns the emoji for code (without colons).
func Lookup(code string) (string, bool) {
	e, ok := byCode[code]
	return e.Emoji, ok
}

// Search returns up to limit entries matching query (without colons):
// exact code first, then codes starting with query (shortest first), then
// codes or descriptions containing it.
func Search(query string, limit int) []Entry {
	q := strings.ToLower(query)
	if q == "" {
		return nil
	}
	type scored struct {
		e     Entry
		score int
	}
	var hits []scored
	for _, e := range table {
		var s int
		switch {
		case e.Code == q:
			s = 0
		case strings.HasPrefix(e.Code, q):
			s = 1
		case strings.Contains(e.Code, q):
			s = 2
		case strings.Contains(e.Desc, q):
			s = 3
		default:
			continue
		}
		hits = append(hits, scored{e, s})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if len(hits[i].e.Code) != len(hits[j].e.Code) {
			return len(hits[i].e.Code) < len(hits[j].e.Code)
		}
		return hits[i].e.Code < hits[j].e.Code
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = h.e
	}
	return out
}

var codeRE = regexp.MustCompile(`:([a-z0-9_+\-]+):`)

// Replace turns complete, known :codes: in s into emoji. Unknown codes
// (and things like "12:30:45") are left as they are.
func Replace(s string) string {
	if !strings.Contains(s, ":") {
		return s
	}
	return codeRE.ReplaceAllStringFunc(s, func(m string) string {
		if e, ok := byCode[m[1:len(m)-1]]; ok {
			return e.Emoji
		}
		return m
	})
}

// Count returns the number of known shortcodes.
func Count() int { return len(table) }
