package app

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitize(t *testing.T) {
	cases := []struct{ in, line, multi string }{
		{"plain text", "plain text", "plain text"},
		{"報價單 📎", "報價單 📎", "報價單 📎"},
		{"\x1b[2J\x1b]0;pwned\x07Hello", "[2J]0;pwnedHello", "[2J]0;pwnedHello"},
		{"a\tb\r\nc", "a b c", "a b\nc"},
		{"del\x7f c1\u0085\u009b[31m end", "del c1[31m end", "del c1[31m end"},
		{"evil\u202egpj.exe \u2066x\u2069 \u202a\u202d", "evilgpj.exe x ", "evilgpj.exe x "},
		{"bad\xffutf8", "bad\ufffdutf8", "bad\ufffdutf8"},
		{"\x00\x01\x1f", "", ""},
	}
	for _, c := range cases {
		if got := SanitizeLine(c.in); got != c.line {
			t.Errorf("SanitizeLine(%q) = %q, want %q", c.in, got, c.line)
		}
		if got := Sanitize(c.in); got != c.multi {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.multi)
		}
	}
	for r := rune(0); r < 0x2100; r++ {
		out := SanitizeLine("a" + string(r) + "b")
		dropped := out == "ab"
		wantDropped := (r < 0x20 && r != '\t' && r != '\n') || (r >= 0x7f && r <= 0x9f) ||
			(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
		if dropped != wantDropped {
			t.Errorf("U+%04X: dropped = %v, want %v (%q)", r, dropped, wantDropped, out)
		}
	}
}

func join(segs []Segment) (all string, matches []string) {
	for _, s := range segs {
		all += s.Text
		if s.Match {
			matches = append(matches, s.Text)
		}
	}
	return all, matches
}

func TestHighlight(t *testing.T) {
	cases := []struct {
		text    string
		terms   []string
		matches string // joined with "|"
	}{
		{"Hello Marzipan cake", []string{"marzipan"}, "Marzipan"},
		{"vege@example.net and VEGE", []string{"vege"}, "vege|VEGE"},
		{"關於十二月報價單的確認", []string{"報價單"}, "報價單"},
		// Lowercasing ẞ (3 bytes) gives ß (2 bytes): offsets after it shift.
		{"ẞẞẞ then Marzipan", []string{"marzipan"}, "Marzipan"},
		{"STRAẞE end", []string{"straße"}, "STRAẞE"},
		// Full-width letters fold to ASCII, so they match and display as ASCII.
		{"ｖｅｇｅ box", []string{"VEGE"}, "vege"},
		// Decomposed accent in the text, composed in the term.
		{"cafe\u0301 au lait", []string{"café"}, "café"},
		{"abcabc", []string{"abc", "bca"}, "abcabc"}, // overlapping hits merge
		{"nothing here", []string{"zzz", ""}, ""},
	}
	for _, c := range cases {
		segs := Highlight(c.text, c.terms)
		all, matches := join(segs)
		if !utf8.ValidString(all) {
			t.Errorf("Highlight(%q) produced invalid UTF-8", c.text)
		}
		if got := strings.Join(matches, "|"); got != c.matches {
			t.Errorf("Highlight(%q, %q) matches = %q, want %q", c.text, c.terms, got, c.matches)
		}
		for _, s := range segs {
			if !utf8.ValidString(s.Text) || s.Text == "" {
				t.Errorf("Highlight(%q): bad segment %q", c.text, s.Text)
			}
		}
	}
	if all, _ := join(Highlight("Hello World", nil)); all != "Hello World" {
		t.Errorf("no terms: %q", all)
	}
}

func TestSnippets(t *testing.T) {
	text := strings.Repeat("Lorem ipsum dolor sit amet. ", 20) + "The MARZIPAN\ncake   is ready. " +
		strings.Repeat("以及後續追蹤事項", 30) + "燈塔專案" + strings.Repeat("ẞ", 80) + " marzipan again"
	sn := Snippets(text, []string{"marzipan", "燈塔"}, 5, 10)
	if len(sn) != 3 {
		t.Fatalf("got %d snippets, want 3: %+v", len(sn), sn)
	}
	want := []struct{ all, match string }{
		{"…amet. The MARZIPAN cake is…", "MARZIPAN"},
		{"…事項以及後續追蹤事項燈塔專案" + strings.Repeat("ẞ", 8) + "…", "燈塔"},
		{"…" + strings.Repeat("ẞ", 9) + " marzipan again", "marzipan"},
	}
	for i, w := range want {
		all, matches := join(sn[i])
		if all != w.all || strings.Join(matches, "|") != w.match {
			t.Errorf("snippet %d = %q (matches %q), want %q (%q)", i, all, matches, w.all, w.match)
		}
	}
	if got := Snippets(text, []string{"marzipan"}, 1, 10); len(got) != 1 {
		t.Errorf("limit 1 gave %d snippets", len(got))
	}
	// Hits close together share one excerpt instead of repeating the text.
	if got := Snippets("aa marzipan bb marzipan cc", []string{"marzipan"}, 5, 20); len(got) != 1 {
		t.Errorf("adjacent hits gave %d snippets: %+v", len(got), got)
	}
	if got := Snippets(text, []string{"absent"}, 3, 10); got != nil {
		t.Errorf("no hit gave %+v", got)
	}
	if got := Snippets("", []string{"x"}, 3, 10); got != nil {
		t.Errorf("empty text gave %+v", got)
	}
}

func TestFirstLines(t *testing.T) {
	got := FirstLines("\n\n  Hi Morgan,  \n\nThe cake is ready.\nBob\nmore\n", 3)
	if strings.Join(got, "|") != "Hi Morgan,|The cake is ready.|Bob" {
		t.Errorf("FirstLines = %q", got)
	}
	if got := FirstLines("", 3); len(got) != 0 {
		t.Errorf("FirstLines of nothing = %q", got)
	}
}
