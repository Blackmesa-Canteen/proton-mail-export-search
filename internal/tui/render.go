package tui

import (
	"os"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
)

// widths measures text for truncation. The package-level runewidth functions
// treat "ambiguous" characters (box drawing, arrows, the ellipsis) as double
// width under a CJK locale, but terminals draw them single width by default
// and lipgloss measures them that way too; a fixed condition keeps all three
// in agreement whatever LANG says.
var widths = func() *runewidth.Condition {
	c := runewidth.NewCondition()
	c.EastAsianWidth = false
	return c
}()

// clean is the gate every mail-derived string passes before it reaches the
// screen: no control sequence in a subject or a name may drive the terminal.
func clean(s string) string { return app.SanitizeLine(s) }

// width is the number of terminal cells s occupies, ignoring ANSI styling.
func width(s string) int { return lipgloss.Width(s) }

// trunc shortens plain (unstyled) text to at most w cells, ending in "…"
// when something was cut. It never splits a character.
func trunc(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) <= w && widths.StringWidth(s) <= w {
		return s
	}
	s = widths.Truncate(s, w, "…")
	// The two width tables can disagree on unusual emoji sequences; the
	// layout is measured with lipgloss, so that one has the last word.
	for width(s) > w {
		r := []rune(s)
		s = string(r[:len(r)-1])
	}
	return s
}

// pad makes s exactly w cells wide: styled text that is too long is cut
// (ANSI-aware), anything shorter is filled with spaces.
func pad(s string, w int) string {
	if w <= 0 {
		return ""
	}
	n := width(s)
	if n > w {
		s = lipgloss.NewStyle().MaxWidth(w).Render(s)
		n = width(s)
	}
	if n < w {
		s += strings.Repeat(" ", w-n)
	}
	return s
}

// leftRight lays out a left and a right part in w cells; the right part wins
// when both do not fit, because it holds the short, fixed-format numbers.
func leftRight(left, right string, w int) string {
	rw := min(width(right), w)
	lw := w - rw - 1
	if rw == 0 {
		return pad(left, w)
	}
	if lw <= 0 {
		return pad(right, w)
	}
	return pad(left, lw) + " " + pad(right, rw)
}

// chunk is a run of text with one style; nil means unstyled.
type chunk struct {
	text  string
	style *lipgloss.Style
}

func (c chunk) render(s string) string {
	if c.style == nil || s == "" {
		return s
	}
	return c.style.Render(s)
}

// wrap breaks chunks into lines of at most w cells, continuation lines
// starting with indent. Breaking is per character, which suits CJK text and
// long addresses equally.
func wrap(chunks []chunk, w int, indent string) []string {
	if w < 2 {
		return nil
	}
	if width(indent) >= w-1 {
		indent = ""
	}
	var lines []string
	var line strings.Builder
	used := 0
	for _, c := range chunks {
		var piece strings.Builder
		for _, r := range c.text {
			rw := widths.RuneWidth(r)
			if used+rw > w {
				line.WriteString(c.render(piece.String()))
				piece.Reset()
				lines = append(lines, line.String())
				line.Reset()
				line.WriteString(indent)
				used = width(indent)
				if r == ' ' {
					continue
				}
			}
			piece.WriteRune(r)
			used += rw
		}
		line.WriteString(c.render(piece.String()))
	}
	if line.Len() > 0 || len(lines) == 0 {
		lines = append(lines, line.String())
	}
	return lines
}

// styles are the few looks the UI uses. With NO_COLOR lipgloss renders all of
// them as plain text, so nothing may rely on a style alone to carry meaning:
// see mark and the explicit cursor and checkbox characters.
type styles struct {
	plain  bool
	dim    lipgloss.Style
	bold   lipgloss.Style
	warn   lipgloss.Style
	err    lipgloss.Style
	ok     lipgloss.Style
	match  lipgloss.Style
	cursor lipgloss.Style
	title  lipgloss.Style
}

// newStyles uses only the terminal's own 16 colours: they follow the user's
// theme, so they stay readable on light and dark backgrounds without relying
// on background detection, which not every terminal answers.
func newStyles() styles {
	c := func(n string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(n)) }
	return styles{
		plain:  os.Getenv("NO_COLOR") != "",
		dim:    c("8"),
		bold:   lipgloss.NewStyle().Bold(true),
		warn:   c("3"),
		err:    c("1"),
		ok:     c("2"),
		match:  lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("3")),
		cursor: lipgloss.NewStyle().Reverse(true),
		title:  lipgloss.NewStyle().Bold(true),
	}
}

// segments turns highlighted text into chunks. Without colour a hit is set
// off with guillemets instead, so it can still be found by eye.
func (st *styles) segments(segs []app.Segment, base *lipgloss.Style) []chunk {
	out := make([]chunk, 0, len(segs))
	for _, s := range segs {
		text := app.SanitizeLine(s.Text)
		switch {
		case !s.Match:
			out = append(out, chunk{text, base})
		case st.plain:
			out = append(out, chunk{"»" + text + "«", base})
		default:
			out = append(out, chunk{text, &st.match})
		}
	}
	return out
}

// thousands formats n with separators: 12345 → "12,345".
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// tildePath shortens a path under the home directory to "~/...", which keeps
// the title readable and the user name off shared screenshots.
func tildePath(p, home string) string {
	if home == "" || home == string(os.PathSeparator) {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(os.PathSeparator)); ok {
		return "~" + string(os.PathSeparator) + rest
	}
	return p
}

// expandHome resolves a leading "~" typed into a path field.
func expandHome(p, home string) string {
	p = strings.TrimSpace(p)
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~"+string(os.PathSeparator)); ok {
		return home + string(os.PathSeparator) + rest
	}
	return p
}
