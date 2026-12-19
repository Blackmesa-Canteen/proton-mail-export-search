// Package query parses the search language and matches it against messages.
//
// Grammar: whitespace separates clauses (AND), commas separate alternatives
// inside a clause (OR), a leading "-" negates the clause, double quotes protect
// spaces and commas, and an optional "field:" prefix restricts where every
// alternative of the clause is looked for. Matching is a case-insensitive
// substring test through model.Fold.
package query

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Loc is a place in a message where a term can match.
type Loc int

const (
	LocFrom Loc = iota
	LocTo
	LocCC
	LocBCC
	LocReplyTo
	LocHeader
	LocSubject
	LocBody
	LocNested
	LocAttName
	LocFolder
)

// String returns a short label suitable for a "matched in: Cc, body" note.
func (l Loc) String() string {
	switch l {
	case LocFrom:
		return "From"
	case LocTo:
		return "To"
	case LocCC:
		return "Cc"
	case LocBCC:
		return "Bcc"
	case LocReplyTo:
		return "Reply-To"
	case LocHeader:
		return "header"
	case LocSubject:
		return "Subject"
	case LocBody:
		return "body"
	case LocNested:
		return "nested"
	case LocAttName:
		return "attachment"
	case LocFolder:
		return "folder"
	}
	return "unknown"
}

// Hit says that Term was found at Loc. Detail narrows it down where that is
// useful: the header name for LocHeader, the folder or label name for
// LocFolder; empty otherwise.
type Hit struct {
	Term   string
	Loc    Loc
	Detail string
}

// Term is one alternative of a clause as the user typed it (quotes removed,
// case preserved). Field is the lowercased prefix, or "" for a bare term.
type Term struct {
	Text    string
	Field   string
	Negated bool
}

// Query is a parsed query. The zero value and a nil *Query are both the empty
// query, which matches every message.
type Query struct {
	Raw string

	clauses   []clause
	terms     []Term // positive text alternatives, in order of appearance
	needsDeep bool
}

type clause struct {
	neg  bool
	alts []alt
}

type altKind uint8

const (
	kindText altKind = iota
	kindHasAtt
	kindFailed
	kindSent
	kindReceived
	kindAfter
	kindBefore
)

type locMask uint16

func bit(l Loc) locMask { return 1 << uint(l) }

const (
	maskAddrFields = locMask(1<<LocFrom | 1<<LocTo | 1<<LocCC | 1<<LocBCC | 1<<LocReplyTo)
	maskDeep       = locMask(1<<LocBody | 1<<LocNested)
	maskAll        = maskAddrFields | maskDeep |
		locMask(1<<LocHeader|1<<LocSubject|1<<LocAttName)
)

type alt struct {
	kind     altKind
	locs     locMask   // kindText: where to look
	text     string    // kindText: folded needle
	when     time.Time // kindAfter / kindBefore
	term     Term
	countIdx int // index into Query.terms, -1 when this alternative is not counted
}

// textFields maps a field prefix to the locations it searches.
var textFields = map[string]locMask{
	"addr":    maskAddrFields | bit(LocHeader),
	"from":    bit(LocFrom),
	"to":      bit(LocTo),
	"cc":      bit(LocCC),
	"bcc":     bit(LocBCC),
	"rcpt":    bit(LocTo) | bit(LocCC) | bit(LocBCC),
	"subject": bit(LocSubject),
	"body":    maskDeep,
	"att":     bit(LocAttName),
	"in":      bit(LocFolder),
}

func isField(name string) bool {
	switch name {
	case "has", "is", "after", "before":
		return true
	}
	_, ok := textFields[name]
	return ok
}

// qchar remembers whether a character was inside quotes, because quoted
// characters lose their syntactic meaning ("-", ":" and "," become literal).
type qchar struct {
	r      rune
	quoted bool
}

// lex splits the input into clauses. An unterminated quote simply runs to the
// end of the input: the query is re-parsed on every keystroke, so a
// half-typed quote must not be an error.
func lex(s string) [][]qchar {
	var out [][]qchar
	var cur []qchar
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case !inQuote && unicode.IsSpace(r):
			if len(cur) > 0 {
				out = append(out, cur)
				cur = nil
			}
		default:
			cur = append(cur, qchar{r, inQuote})
		}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func text(cs []qchar) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteRune(c.r)
	}
	return b.String()
}

// splitField returns the field prefix of a clause, if it has a known one, and
// the rest. Anything else (URLs, "foo:bar", a quoted "from:x") stays literal.
func splitField(cs []qchar) (string, []qchar) {
	for i, c := range cs {
		if c.quoted || c.r == ',' {
			break
		}
		if c.r == ':' {
			name := strings.ToLower(text(cs[:i]))
			if isField(name) {
				return name, cs[i+1:]
			}
			break
		}
	}
	return "", cs
}

func splitAlternatives(cs []qchar) []string {
	var out []string
	start := 0
	flush := func(end int) {
		if s := text(cs[start:end]); s != "" {
			out = append(out, s)
		}
	}
	for i, c := range cs {
		if c.r == ',' && !c.quoted {
			flush(i)
			start = i + 1
		}
	}
	flush(len(cs))
	return out
}

// Parse compiles a query string. It fails only on values that cannot mean
// anything (a malformed date, an unknown has:/is: value). Incomplete clauses
// such as a lone "-" or "from:" are ignored rather than rejected so that a
// query being typed keeps working.
func Parse(s string) (*Query, error) {
	q := &Query{Raw: s}
	for _, cs := range lex(s) {
		neg := false
		if !cs[0].quoted && cs[0].r == '-' {
			neg = true
			cs = cs[1:]
		}
		field, rest := splitField(cs)
		values := splitAlternatives(rest)
		if len(values) == 0 {
			continue
		}
		c := clause{neg: neg, alts: make([]alt, 0, len(values))}
		for _, v := range values {
			a, err := newAlt(field, v, neg)
			if err != nil {
				return nil, err
			}
			if a.kind == kindText && !neg {
				a.countIdx = len(q.terms)
				q.terms = append(q.terms, a.term)
			}
			if (a.kind == kindText && a.locs&(maskDeep|bit(LocAttName)) != 0) || a.kind == kindHasAtt {
				q.needsDeep = true
			}
			c.alts = append(c.alts, a)
		}
		q.clauses = append(q.clauses, c)
	}
	return q, nil
}

func newAlt(field, value string, neg bool) (alt, error) {
	a := alt{term: Term{Text: value, Field: field, Negated: neg}, countIdx: -1}
	switch field {
	case "has":
		switch model.Fold(value) {
		case "att", "attachment", "attachments":
			a.kind = kindHasAtt
		default:
			return a, fmt.Errorf("has:%s: unknown value %q (the only supported form is has:att)", value, value)
		}
	case "is":
		switch model.Fold(value) {
		case "failed":
			a.kind = kindFailed
		case "sent":
			a.kind = kindSent
		case "received":
			a.kind = kindReceived
		default:
			return a, fmt.Errorf("is:%s: unknown value %q (use is:failed, is:sent or is:received)", value, value)
		}
	case "after", "before":
		t, err := parseDate(value)
		if err != nil {
			return a, fmt.Errorf("%s:%s: %w", field, value, err)
		}
		a.when = t
		a.kind = kindAfter
		if field == "before" {
			a.kind = kindBefore
		}
	default:
		a.kind = kindText
		a.text = model.Fold(value)
		a.locs = maskAll
		if field != "" {
			a.locs = textFields[field]
		}
	}
	return a, nil
}

// parseDate returns local midnight at the start of the given year, month or
// day. Both after: (inclusive) and before: (exclusive) compare against that
// instant.
func parseDate(v string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date %q (use YYYY, YYYY-MM or YYYY-MM-DD)", v)
}

// Empty reports whether the query has no clauses and therefore matches
// everything.
func (q *Query) Empty() bool { return q == nil || len(q.clauses) == 0 }

// Terms returns every positive text alternative in order of appearance.
// Predicates (has:, is:, after:, before:) and negated clauses are not included.
func (q *Query) Terms() []Term {
	if q == nil {
		return nil
	}
	return append([]Term(nil), q.terms...)
}

// NeedsDeep reports whether any clause consults the DeepDoc, i.e. whether
// results can change once deep indexing has finished.
func (q *Query) NeedsDeep() bool { return q != nil && q.needsDeep }
