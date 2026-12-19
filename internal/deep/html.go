package deep

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// blockAtoms are elements that end a line when rendered. Without a break
// between them "<p>foo</p><p>bar</p>" would index as "foobar".
var blockAtoms = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true,
	atom.Br: true, atom.Caption: true, atom.Dd: true, atom.Div: true, atom.Dl: true,
	atom.Dt: true, atom.Fieldset: true, atom.Figure: true, atom.Footer: true,
	atom.Form: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
	atom.H5: true, atom.H6: true, atom.Header: true, atom.Hr: true, atom.Li: true,
	atom.Main: true, atom.Nav: true, atom.Ol: true, atom.P: true, atom.Pre: true,
	atom.Section: true, atom.Table: true, atom.Tbody: true, atom.Tfoot: true,
	atom.Thead: true, atom.Title: true, atom.Tr: true, atom.Ul: true,
	atom.Body: true, atom.Head: true, atom.Html: true,
}

// cellAtoms separate words but stay on the same line.
var cellAtoms = map[atom.Atom]bool{atom.Td: true, atom.Th: true}

// stripHTML returns the visible text of an HTML document. It uses the
// tokenizer rather than building a tree: mail HTML is frequently malformed
// and often large, and no structure is needed beyond "is this a block".
func stripHTML(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	var skip atom.Atom // inside <script> or <style> when non-zero
	var mailto string  // address of the enclosing <a href="mailto:…">
	linkStart := 0

	for {
		switch z.Next() {
		case html.ErrorToken:
			// io.EOF or malformed input: either way keep what we have.
			return collapseSpace(b.String())

		case html.TextToken:
			if skip == 0 {
				b.Write(z.Text())
			}

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			a := atom.Lookup(name)
			switch {
			case skip != 0:
			case a == atom.Script || a == atom.Style:
				skip = a
			case blockAtoms[a]:
				b.WriteByte('\n')
			case cellAtoms[a]:
				b.WriteByte(' ')
			case a == atom.A && hasAttr:
				mailto, linkStart = mailtoAddress(z), b.Len()
			}

		case html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			switch {
			case skip != 0:
				if a == skip {
					skip = 0
				}
			case blockAtoms[a]:
				b.WriteByte('\n')
			case cellAtoms[a]:
				b.WriteByte(' ')
			case a == atom.A && mailto != "":
				// A link that shows only a display name hides the address
				// from text search; surface it the way a mail client would.
				shown := strings.ToLower(b.String()[linkStart:])
				if !strings.Contains(shown, strings.ToLower(mailto)) {
					b.WriteString(" <" + mailto + ">")
				}
				mailto = ""
			}
		}
	}
}

func mailtoAddress(z *html.Tokenizer) string {
	for {
		key, val, more := z.TagAttr()
		if string(key) == "href" {
			href := strings.TrimSpace(string(val))
			if len(href) < 7 || !strings.EqualFold(href[:7], "mailto:") {
				return ""
			}
			addr, _, _ := strings.Cut(href[7:], "?")
			if un, err := url.PathUnescape(addr); err == nil {
				addr = un
			}
			return strings.TrimSpace(addr)
		}
		if !more {
			return ""
		}
	}
}

// collapseSpace squeezes runs of whitespace: to one newline if the run
// contained a line break, otherwise to one space.
func collapseSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pending := byte(0)
	for _, r := range s {
		switch r {
		case '\n', '\r', '\f', '\v':
			pending = '\n'
		case ' ', '\t', '\u00a0':
			if pending == 0 {
				pending = ' '
			}
		case '\u200b', '\u200c', '\ufeff', '\u00ad':
			// Invisible padding that marketing mail scatters inside words;
			// keeping it would stop a search for "invoice" from matching.
		default:
			if pending != 0 && b.Len() > 0 {
				b.WriteByte(pending)
			}
			pending = 0
			b.WriteRune(r)
		}
	}
	return b.String()
}
