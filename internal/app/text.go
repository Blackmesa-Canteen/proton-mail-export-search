package app

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Sanitize makes mail-derived text safe to print on a terminal. Subjects,
// names, header values and bodies are attacker-controlled: an ESC, CSI or OSC
// sequence in them could repaint the screen, retitle the window or write the
// clipboard, and bidi overrides can make an address read as a different one.
// Line feeds are kept and tabs become spaces; every other C0 control, DEL,
// the C1 range and the bidi override/isolate characters are dropped.
func Sanitize(s string) string { return sanitize(s, true) }

// SanitizeLine is Sanitize for text that must stay on one line: line breaks
// become spaces as well.
func SanitizeLine(s string) string { return sanitize(s, false) }

func sanitize(s string, keepNewlines bool) string {
	clean := true
	for i := 0; i < len(s) && clean; i++ {
		// Printable ASCII is by far the common case and needs no copy.
		clean = s[i] >= 0x20 && s[i] < 0x7f
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			if keepNewlines {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20, r >= 0x7f && r <= 0x9f:
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		default:
			b.WriteRune(r) // invalid bytes arrive as U+FFFD, which is harmless
		}
	}
	return b.String()
}

// Segment is a run of text that either is a search hit or is not.
type Segment struct {
	Text  string
	Match bool
}

// folded is text prepared for locating query terms the way query matching
// sees them, while still being able to cut the displayable text at the same
// places.
type folded struct {
	text  string // NFKC-normalised, original case: what gets displayed
	lower string // model.Fold(text)
	// starts[i] is the byte offset in text of the rune that produced byte i
	// of lower; lowercasing can change a rune's encoded length, so offsets in
	// the two strings differ. One extra entry maps len(lower) to len(text).
	starts []int
}

func fold(s string) *folded {
	// Normalising first means the only remaining difference between text and
	// lower is per-rune case mapping, which makes an exact offset map
	// possible. The result equals model.Fold(s) because NFKC is idempotent.
	f := &folded{text: norm.NFKC.String(s)}
	var lower strings.Builder
	lower.Grow(len(f.text))
	f.starts = make([]int, 0, len(f.text)+1)
	for i, r := range f.text {
		lr := unicode.ToLower(r)
		for n := utf8.RuneLen(lr); n > 0; n-- {
			f.starts = append(f.starts, i)
		}
		lower.WriteRune(lr)
	}
	f.starts = append(f.starts, len(f.text))
	f.lower = lower.String()
	return f
}

type span struct{ start, end int } // byte offsets into folded.text

// maxMatches bounds the work for a term that occurs thousands of times in a
// long body; the preview only ever shows the first few.
const maxMatches = 256

// find returns the merged, ordered places where any term occurs.
func (f *folded) find(terms []string) []span {
	var spans []span
	for _, term := range terms {
		needle := model.Fold(term)
		if needle == "" {
			continue
		}
		for off, n := 0, 0; off < len(f.lower) && n < maxMatches; n++ {
			i := strings.Index(f.lower[off:], needle)
			if i < 0 {
				break
			}
			i += off
			end := i + len(needle)
			s := span{start: f.starts[i], end: f.starts[end]}
			// A needle ending inside a multi-byte rune cannot happen for
			// valid UTF-8, but never return a span that splits one.
			for s.end < len(f.text) && !utf8.RuneStart(f.text[s.end]) {
				s.end++
			}
			if s.end == s.start {
				_, size := utf8.DecodeRuneInString(f.text[s.start:])
				s.end += size
			}
			spans = append(spans, s)
			off = end
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	merged := spans[:0]
	for _, s := range spans {
		if n := len(merged); n > 0 && s.start <= merged[n-1].end {
			merged[n-1].end = max(merged[n-1].end, s.end)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

// cut splits text[from:to] into segments along the given spans.
func (f *folded) cut(from, to int, spans []span) []Segment {
	var segs []Segment
	add := func(a, b int, match bool) {
		if b > a {
			segs = append(segs, Segment{Text: f.text[a:b], Match: match})
		}
	}
	pos := from
	for _, s := range spans {
		if s.end <= from || s.start >= to {
			continue
		}
		a, b := max(s.start, from), min(s.end, to)
		add(pos, a, false)
		add(a, b, true)
		pos = b
	}
	add(pos, to, false)
	return segs
}

// Highlight splits s into matching and non-matching runs for the given terms,
// compared the way queries compare (model.Fold on both sides). The text comes
// back NFKC-normalised.
func Highlight(s string, terms []string) []Segment {
	if len(terms) == 0 || s == "" {
		return []Segment{{Text: s}}
	}
	f := fold(s)
	return f.cut(0, len(f.text), f.find(terms))
}

// Snippets returns up to limit excerpts of text around occurrences of the
// terms, each roughly radius characters either side of a hit, with whitespace
// collapsed so an excerpt fits on one line.
func Snippets(text string, terms []string, limit, radius int) [][]Segment {
	if limit <= 0 || len(terms) == 0 || text == "" {
		return nil
	}
	f := fold(text)
	spans := f.find(terms)
	var out [][]Segment
	covered := 0
	for _, s := range spans {
		if len(out) == limit {
			break
		}
		if s.start < covered {
			continue // already visible in the previous excerpt
		}
		from, to := f.back(s.start, radius), f.forward(s.end, radius)
		from = max(from, covered)
		covered = to
		segs := collapse(f.cut(from, to, spans))
		if len(segs) == 0 {
			continue
		}
		if from > 0 {
			segs = append([]Segment{{Text: "…"}}, segs...)
		}
		if to < len(f.text) {
			segs = append(segs, Segment{Text: "…"})
		}
		out = append(out, segs)
	}
	return out
}

// back and forward move n runes from a byte offset without leaving the text
// or landing inside a rune.
func (f *folded) back(pos, n int) int {
	for ; n > 0 && pos > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(f.text[:pos])
		pos -= size
	}
	return pos
}

func (f *folded) forward(pos, n int) int {
	for ; n > 0 && pos < len(f.text); n-- {
		_, size := utf8.DecodeRuneInString(f.text[pos:])
		pos += size
	}
	return pos
}

// collapse squeezes runs of whitespace (including line breaks) to one space
// across segment boundaries and trims the ends.
func collapse(segs []Segment) []Segment {
	out := make([]Segment, 0, len(segs))
	space := true // true at the start trims leading whitespace
	for _, s := range segs {
		var b strings.Builder
		for _, r := range s.Text {
			if unicode.IsSpace(r) {
				if !space {
					b.WriteByte(' ')
				}
				space = true
				continue
			}
			space = false
			b.WriteRune(r)
		}
		if b.Len() > 0 {
			out = append(out, Segment{Text: b.String(), Match: s.Match})
		}
	}
	if n := len(out); n > 0 {
		out[n-1].Text = strings.TrimRight(out[n-1].Text, " ")
		if out[n-1].Text == "" {
			out = out[:n-1]
		}
	}
	return out
}

// FirstLines returns the first n non-blank lines of text, trimmed, for a
// preview of a message without body hits.
func FirstLines(text string, n int) []string {
	var out []string
	for len(out) < n && text != "" {
		line, rest, _ := strings.Cut(text, "\n")
		text = rest
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}
