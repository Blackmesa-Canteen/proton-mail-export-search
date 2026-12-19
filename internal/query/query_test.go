package query

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// shape is a readable dump of the compiled clauses, so the grammar tests can
// assert on structure without reaching into every private field.
func shape(q *Query) []string {
	var out []string
	for _, c := range q.clauses {
		var alts []string
		for _, a := range c.alts {
			s := a.term.Text
			if a.term.Field != "" {
				s = a.term.Field + ":" + s
			}
			alts = append(alts, s)
		}
		s := strings.Join(alts, "|")
		if c.neg {
			s = "NOT " + s
		}
		out = append(out, s)
	}
	return out
}

func TestParseGrammar(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   \t\n ", nil},
		{"vege", []string{"vege"}},
		{"vege acme", []string{"vege", "acme"}},
		{"  vege \t  acme\n", []string{"vege", "acme"}},
		{"vege\u3000acme", []string{"vege", "acme"}}, // full-width space from a CJK IME
		{"vege,acme.com", []string{"vege|acme.com"}},
		{"vege,,acme,", []string{"vege|acme"}},
		{",", nil},
		{"-newsletter", []string{"NOT newsletter"}},
		{"-a,b", []string{"NOT a|b"}},
		{"-", nil},
		{"a-b", []string{"a-b"}},
		{"--x", []string{"NOT -x"}},
		{`"john smith"`, []string{"john smith"}},
		{`"a, b",c`, []string{"a, b|c"}},
		{`jo"hn sm"ith`, []string{"john smith"}},
		{`"-literal"`, []string{"-literal"}},
		{`-"john smith"`, []string{"NOT john smith"}},
		{`""`, nil},
		{`"unterminated quote, here`, []string{"unterminated quote, here"}},
		{`a "b c`, []string{"a", "b c"}},
		{"from:alice", []string{"from:alice"}},
		{"FROM:Alice", []string{"from:Alice"}},
		{"from:alice,bob", []string{"from:alice|from:bob"}},
		{`from:"john smith",bob`, []string{"from:john smith|from:bob"}},
		{"-from:alice", []string{"NOT from:alice"}},
		{"from:", nil},
		{"to:a cc:b bcc:c rcpt:d addr:e", []string{"to:a", "cc:b", "bcc:c", "rcpt:d", "addr:e"}},
		{"subject:x body:y att:z in:inbox", []string{"subject:x", "body:y", "att:z", "in:inbox"}},
		{"has:att is:failed is:sent is:received", []string{"has:att", "is:failed", "is:sent", "is:received"}},
		{"is:sent,failed", []string{"is:sent|is:failed"}},
		{"after:2026-11 before:2027", []string{"after:2026-11", "before:2027"}},
		{"foo:bar", []string{"foo:bar"}},
		{"-foo:bar", []string{"NOT foo:bar"}},
		{"http://example.com/x", []string{"http://example.com/x"}},
		{`"from:alice"`, []string{"from:alice"}},
		{"a,from:b", []string{"a|from:b"}},
		{"from:a:b", []string{"from:a:b"}},
		{"蔬菜,水果 -廣告 subject:訂單", []string{"蔬菜|水果", "NOT 廣告", "subject:訂單"}},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			q, err := Parse(tc.in)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.in, err)
			}
			if q.Raw != tc.in {
				t.Errorf("Raw = %q, want %q", q.Raw, tc.in)
			}
			if got := shape(q); !slices.Equal(got, tc.want) {
				t.Errorf("Parse(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if q.Empty() != (len(tc.want) == 0) {
				t.Errorf("Empty() = %v with %d clauses", q.Empty(), len(tc.want))
			}
		})
	}
}

func TestParseLiteralVersusField(t *testing.T) {
	// A quoted "from:alice" and an unknown prefix must be bare terms, not
	// field clauses; shape() alone cannot tell these apart.
	for _, in := range []string{`"from:alice"`, "foo:bar", "a,from:b"} {
		q, err := Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, tm := range q.Terms() {
			if tm.Field != "" {
				t.Errorf("Parse(%q): term %+v has a field, want literal", in, tm)
			}
		}
	}
	q, _ := Parse("from:a:b")
	if got := q.Terms(); len(got) != 1 || got[0] != (Term{Text: "a:b", Field: "from"}) {
		t.Errorf("from:a:b terms = %+v", got)
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{
		"after:notadate", "before:2026-13", "after:2026-02-30", "after:26", "after:2026-1",
		"before:2026/01/02", "x after:2026,nope", "has:foo", "is:starred", "-after:soon",
	} {
		q, err := Parse(in)
		if err == nil {
			t.Errorf("Parse(%q) = %v, want an error", in, shape(q))
			continue
		}
		if q != nil {
			t.Errorf("Parse(%q) returned a query together with an error", in)
		}
		// The message must point at the offending clause.
		field, _, _ := strings.Cut(strings.TrimLeft(in[strings.LastIndex(in, " ")+1:], "-"), ":")
		if !strings.Contains(err.Error(), field+":") {
			t.Errorf("Parse(%q) error %q does not name the clause", in, err)
		}
	}
	if _, err := Parse("after:notadate"); !strings.Contains(err.Error(), "YYYY-MM-DD") {
		t.Errorf("date error should explain the accepted forms, got %q", err)
	}
}

func TestTerms(t *testing.T) {
	q, err := Parse(`Vege,acme.com -newsletter from:Alice has:att after:2026-11 in:inbox "John Smith"`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Term{
		{Text: "Vege"}, {Text: "acme.com"}, {Text: "Alice", Field: "from"},
		{Text: "inbox", Field: "in"}, {Text: "John Smith"},
	}
	if got := q.Terms(); !reflect.DeepEqual(got, want) {
		t.Errorf("Terms() = %+v\nwant %+v", got, want)
	}
}

func TestNeedsDeep(t *testing.T) {
	tests := map[string]bool{
		"":             false,
		"vege":         true,
		"-vege":        true,
		"body:x":       true,
		"att:x":        true,
		"has:att":      true,
		"from:a":       false,
		"addr:a":       false,
		"subject:a":    false,
		"in:inbox":     false,
		"is:sent":      false,
		"after:2026":   false,
		"from:a to:b":  false,
		"from:a body:": false,
		"from:a x":     true,
	}
	for in, want := range tests {
		q, err := Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := q.NeedsDeep(); got != want {
			t.Errorf("NeedsDeep(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestNilQuery(t *testing.T) {
	var q *Query
	if !q.Empty() || q.NeedsDeep() || q.Terms() != nil {
		t.Error("nil query should behave as the empty query")
	}
	if ok, hits := q.Match(&model.Message{}, nil); !ok || hits != nil {
		t.Error("nil query should match everything without hits")
	}
	if res := Run(q, []*model.Message{{ID: "a"}}, nil); len(res.Hits) != 1 {
		t.Errorf("Run(nil) hits = %v", res.Hits)
	}
}

func TestLocString(t *testing.T) {
	want := map[Loc]string{
		LocFrom: "From", LocTo: "To", LocCC: "Cc", LocBCC: "Bcc", LocReplyTo: "Reply-To",
		LocHeader: "header", LocSubject: "Subject", LocBody: "body", LocNested: "nested",
		LocAttName: "attachment", LocFolder: "folder",
	}
	for l, s := range want {
		if l.String() != s {
			t.Errorf("Loc(%d).String() = %q, want %q", l, l.String(), s)
		}
	}
}

func addr(name, a string) model.Address { return model.Address{Name: name, Address: a} }

// sample has one distinctive token per location so each test can tell exactly
// where a term was found.
func sample() (*model.Message, *model.DeepDoc) {
	m := &model.Message{
		ID:      "m1",
		Subject: "Quarterly SUBJTOKEN 訂單確認",
		Sender:  addr("Alice Fromtoken", "alice@example.com"),
		To:      []model.Address{addr("", "totoken@example.org"), addr("Me", "me@example.net")},
		CC:      []model.Address{addr("", "cctoken@example.org")},
		BCC:     []model.Address{addr("", "blindtoken@example.org")},
		ReplyTo: []model.Address{addr("", "replytoken@example.org")},
		Time:    time.Date(2026, 11, 15, 10, 30, 0, 0, time.Local),
		Flags:   1,
		Attachments: []model.Attachment{
			{Name: "Report-ATTTOKEN.pdf", Size: 10},
		},
		NumAttachments: 1,
		RawHeaders: "Received: from mx.example.com by mail.example.net\r\n" +
			"From: Alice Fromtoken <alice@example.com>\r\n" +
			"To: totoken@example.org, Me <me@example.net>\r\n" +
			"Cc: cctoken@example.org\r\n" +
			"Reply-To: replytoken@example.org\r\n" +
			"Subject: Quarterly SUBJTOKEN\r\n" +
			"X-Original-To: hdrtoken@example.com\r\n" +
			"DKIM-Signature: v=1; b=dkimtokenAAAA\r\n" +
			"Message-Id: <abc@example.com>\r\n",
		Folders: []string{"Inbox", "Work/Clients"},
		Labels:  []string{"Starred", "重要客戶"},
		State:   model.StateOK,
	}
	m.Prepare()
	d := &model.DeepDoc{
		Body:     model.Fold("Hello,\nthis is the BODYTOKEN text 內文關鍵字.\n"),
		Nested:   model.Fold("From: nestedtoken@example.com\nSubject: forwarded\n"),
		AttNames: model.Fold("Report-ATTTOKEN.pdf\ninline-MIMETOKEN.png"),
	}
	return m, d
}

func mustParse(t testing.TB, s string) *Query {
	t.Helper()
	q, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return q
}

func hitString(hs []Hit) string {
	parts := make([]string, len(hs))
	for i, h := range hs {
		parts[i] = h.Term + "@" + h.Loc.String()
		if h.Detail != "" {
			parts[i] += "(" + h.Detail + ")"
		}
	}
	return strings.Join(parts, " ")
}

func TestMatchLocations(t *testing.T) {
	m, d := sample()
	tests := []struct {
		q    string
		ok   bool
		hits string
	}{
		// Bare terms: every location, exactly one hit each.
		{"fromtoken", true, "fromtoken@From"},
		{"ALICE@EXAMPLE.COM", true, "ALICE@EXAMPLE.COM@From"},
		{"totoken", true, "totoken@To"},
		{"cctoken", true, "cctoken@Cc"},
		{"blindtoken", true, "blindtoken@Bcc"},
		{"replytoken", true, "replytoken@Reply-To"},
		{"hdrtoken", true, "hdrtoken@header(X-Original-To)"},
		{"subjtoken", true, "subjtoken@Subject"},
		{"訂單", true, "訂單@Subject"},
		{"bodytoken", true, "bodytoken@body"},
		{"內文關鍵字", true, "內文關鍵字@body"},
		{"nestedtoken", true, "nestedtoken@nested"},
		{"atttoken", true, "atttoken@attachment"},
		{"mimetoken", true, "mimetoken@attachment"},
		{"example.com", true, "example.com@From example.com@header(Received) example.com@nested"},
		{"nowhere", false, ""},
		// Signature blobs are dropped by Prepare and must stay unfindable.
		{"dkimtoken", false, ""},
		// Header names are not searched, only values.
		{"x-original-to", false, ""},
		{"addr:received", false, ""},

		// Field clauses.
		{"from:fromtoken", true, "fromtoken@From"},
		{"from:totoken", false, ""},
		{"to:totoken", true, "totoken@To"},
		{"to:cctoken", false, ""},
		{"cc:cctoken", true, "cctoken@Cc"},
		{"bcc:blindtoken", true, "blindtoken@Bcc"},
		{"rcpt:totoken", true, "totoken@To"},
		{"rcpt:cctoken", true, "cctoken@Cc"},
		{"rcpt:blindtoken", true, "blindtoken@Bcc"},
		{"rcpt:fromtoken", false, ""},
		{"addr:replytoken", true, "replytoken@Reply-To"},
		{"addr:hdrtoken", true, "hdrtoken@header(X-Original-To)"},
		{"addr:bodytoken", false, ""},
		{"addr:example.org", true, "example.org@To example.org@Cc example.org@Bcc example.org@Reply-To"},
		{"subject:subjtoken", true, "subjtoken@Subject"},
		{"subject:fromtoken", false, ""},
		{"body:bodytoken", true, "bodytoken@body"},
		{"body:nestedtoken", true, "nestedtoken@nested"},
		{"body:subjtoken", false, ""},
		{"att:atttoken", true, "atttoken@attachment"},
		{"att:mimetoken", true, "mimetoken@attachment"},
		{"att:bodytoken", false, ""},
		{"in:inbox", true, "inbox@folder(Inbox)"},
		{"in:WORK/cl", true, "WORK/cl@folder(Work/Clients)"},
		{"in:starred", true, "starred@folder(Starred)"},
		{"in:客戶", true, "客戶@folder(重要客戶)"},
		{"in:trash", false, ""},
		{"from:alice,nobody", true, "alice@From"},
		{"from:nobody,bob", false, ""},
		{`"alice fromtoken"`, true, "alice fromtoken@From"},
		{`"alice  fromtoken"`, false, ""},

		// Predicates never produce hits.
		{"has:att", true, ""},
		{"is:received", true, ""},
		{"is:sent", false, ""},
		{"is:failed", false, ""},
		{"-is:failed", true, ""},

		// AND / OR / NOT.
		{"fromtoken subjtoken", true, "fromtoken@From subjtoken@Subject"},
		{"fromtoken nowhere", false, ""},
		{"nowhere,subjtoken", true, "subjtoken@Subject"},
		{"cctoken,subjtoken", true, "cctoken@Cc subjtoken@Subject"},
		{"-nowhere", true, ""},
		{"-fromtoken", false, ""},
		{"subjtoken -cctoken", false, ""},
		{"subjtoken -nowhere", true, "subjtoken@Subject"},
		{"-nowhere,fromtoken", false, ""},
		{"-from:cctoken", true, ""},
		{"-body:bodytoken", false, ""},
		{"foo:bar", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.q, func(t *testing.T) {
			ok, hits := mustParse(t, tc.q).Match(m, d)
			if ok != tc.ok {
				t.Fatalf("Match(%q) = %v, want %v", tc.q, ok, tc.ok)
			}
			if got := hitString(hits); got != tc.hits {
				t.Errorf("Match(%q) hits = %q, want %q", tc.q, got, tc.hits)
			}
		})
	}
}

func TestUnknownFieldIsLiteral(t *testing.T) {
	m := &model.Message{ID: "x", Subject: "see foo:bar for details"}
	m.Prepare()
	ok, hits := mustParse(t, "foo:bar").Match(m, nil)
	if !ok || hitString(hits) != "foo:bar@Subject" {
		t.Errorf("foo:bar: ok=%v hits=%q", ok, hitString(hits))
	}
}

func TestHeaderHitNotDuplicated(t *testing.T) {
	m, d := sample()

	// Present in the From field and in the From: header line only.
	if _, hits := mustParse(t, "alice@example.com").Match(m, d); hitString(hits) != "alice@example.com@From" {
		t.Errorf("address reported twice: %q", hitString(hits))
	}
	// Present in a structured field and in an unrelated header: both count.
	m2 := *m
	m2.RawHeaders += "Delivered-To: cctoken@example.org\r\n"
	m2.Prepare()
	if _, hits := mustParse(t, "cctoken").Match(&m2, d); hitString(hits) != "cctoken@Cc cctoken@header(Delivered-To)" {
		t.Errorf("extra header hit lost: %q", hitString(hits))
	}
	// A header that disagrees with the metadata is still worth reporting.
	m3 := *m
	m3.RawHeaders = "From: Shadow <shadow@example.org>\r\n"
	m3.Prepare()
	if _, hits := mustParse(t, "shadow").Match(&m3, d); hitString(hits) != "shadow@header(From)" {
		t.Errorf("header-only From: %q", hitString(hits))
	}
}

func TestHitsDeduplicated(t *testing.T) {
	m, d := sample()
	_, hits := mustParse(t, "example.org example.org,example.org rcpt:example.org").Match(m, d)
	want := "example.org@To example.org@Cc example.org@Bcc example.org@Reply-To"
	if got := hitString(hits); got != want {
		t.Errorf("hits = %q, want %q", got, want)
	}
	seen := map[string]bool{}
	for _, h := range hits {
		k := fmt.Sprint(h.Term, h.Loc)
		if seen[k] {
			t.Errorf("duplicate hit %v", h)
		}
		seen[k] = true
	}
}

func TestNilDeepDoc(t *testing.T) {
	m, d := sample()
	for _, s := range []string{"bodytoken", "body:bodytoken", "nestedtoken", "mimetoken", "att:mimetoken"} {
		q := mustParse(t, s)
		if ok, _ := q.Match(m, d); !ok {
			t.Errorf("%q should match with a DeepDoc", s)
		}
		if ok, hits := q.Match(m, nil); ok || hits != nil {
			t.Errorf("%q matched without a DeepDoc", s)
		}
	}
	// Metadata locations keep working, and a negated body clause passes
	// because nothing can be shown to match.
	for _, s := range []string{"fromtoken", "atttoken", "has:att", "-body:bodytoken", "subjtoken -bodytoken"} {
		if ok, _ := mustParse(t, s).Match(m, nil); !ok {
			t.Errorf("%q should match without a DeepDoc", s)
		}
	}
	// has:att falls back to the MIME tree when the metadata lists nothing.
	bare := &model.Message{ID: "o", State: model.StateOrphan}
	bare.Prepare()
	q := mustParse(t, "has:att")
	if ok, _ := q.Match(bare, nil); ok {
		t.Error("has:att matched a message without attachments")
	}
	if ok, _ := q.Match(bare, &model.DeepDoc{AttNames: "a.pdf"}); !ok {
		t.Error("has:att ignored attachments found in the MIME tree")
	}
}

func TestStatePredicates(t *testing.T) {
	mk := func(state model.State, flags int64) *model.Message {
		m := &model.Message{ID: "x", State: state, Flags: flags}
		m.Prepare()
		return m
	}
	tests := []struct {
		q    string
		m    *model.Message
		want bool
	}{
		{"is:failed", mk(model.StateOK, 1), false},
		{"is:failed", mk(model.StateUnassembled, 1), true},
		{"is:failed", mk(model.StateMissing, 1), true},
		{"is:failed", mk(model.StateOrphan, 1), true},
		{"is:sent", mk(model.StateOK, 2), true},
		{"is:sent", mk(model.StateOK, 1), false},
		{"is:received", mk(model.StateOK, 1), true},
		{"is:received", mk(model.StateOK, 2), false},
		{"is:received", mk(model.StateOK, 8193), true},
		{"is:sent,received", mk(model.StateOK, 2), true},
		{"is:sent is:received", mk(model.StateOK, 3), true},
		{"is:sent is:received", mk(model.StateOK, 2), false},
		{"IS:SENT", mk(model.StateOK, 2), true},
	}
	for _, tc := range tests {
		if got, _ := mustParse(t, tc.q).Match(tc.m, nil); got != tc.want {
			t.Errorf("%q on state=%v flags=%d: got %v, want %v", tc.q, tc.m.State, tc.m.Flags, got, tc.want)
		}
	}
}

func TestDateBoundaries(t *testing.T) {
	at := func(y int, mo time.Month, d, h, mi, s int) time.Time {
		return time.Date(y, mo, d, h, mi, s, 0, time.Local)
	}
	tests := []struct {
		q    string
		when time.Time
		want bool
	}{
		{"after:2026", at(2026, 1, 1, 0, 0, 0), true},
		{"after:2026", at(2025, 12, 31, 23, 59, 59), false},
		{"before:2026", at(2025, 12, 31, 23, 59, 59), true},
		{"before:2026", at(2026, 1, 1, 0, 0, 0), false},
		{"after:2026-11", at(2026, 11, 1, 0, 0, 0), true},
		{"after:2026-11", at(2026, 10, 31, 23, 59, 59), false},
		{"before:2026-11", at(2026, 10, 31, 23, 59, 59), true},
		{"before:2026-11", at(2026, 11, 1, 0, 0, 0), false},
		{"after:2026-12-09", at(2026, 12, 9, 0, 0, 0), true},
		{"after:2026-12-09", at(2026, 12, 8, 23, 59, 59), false},
		{"before:2026-12-09", at(2026, 12, 8, 23, 59, 59), true},
		{"before:2026-12-09", at(2026, 12, 9, 0, 0, 0), false},
		{"after:2026-11 before:2026-12", at(2026, 11, 30, 23, 59, 59), true},
		{"after:2026-11 before:2026-12", at(2026, 12, 1, 0, 0, 0), false},
		{"-after:2026", at(2025, 6, 1, 0, 0, 0), true},
		{"before:2025,2027", at(2026, 6, 1, 0, 0, 0), true},
		{"after:2024-02-29", at(2024, 2, 29, 12, 0, 0), true},
	}
	for _, tc := range tests {
		// The same instant expressed in UTC must give the same answer: the
		// boundary is local midnight, not a property of the stored zone.
		for _, when := range []time.Time{tc.when, tc.when.UTC()} {
			m := &model.Message{ID: "x", Time: when}
			if got, _ := mustParse(t, tc.q).Match(m, nil); got != tc.want {
				t.Errorf("%q at %v: got %v, want %v", tc.q, when, got, tc.want)
			}
		}
	}
}

func TestDateUsesLocalZone(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	time.Local = time.FixedZone("UTC+8", 8*3600)

	q := mustParse(t, "after:2026-12-09")
	// 2026-12-08 16:00 UTC is local midnight on the 9th.
	in := &model.Message{Time: time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)}
	out := &model.Message{Time: time.Date(2026, 12, 8, 15, 59, 59, 0, time.UTC)}
	if ok, _ := q.Match(in, nil); !ok {
		t.Error("local midnight should be included by after:")
	}
	if ok, _ := q.Match(out, nil); ok {
		t.Error("the second before local midnight should be excluded by after:")
	}
}

func TestContainsFold(t *testing.T) {
	tests := []struct {
		h, n string
		want bool
	}{
		{"Inbox", "inbox", true},
		{"Inbox", "box", true},
		{"Inbox", "", true},
		{"", "", true},
		{"", "a", false},
		{"In", "inbox", false},
		{"Work/Clients", "k/c", true},
		{"重要客戶", "客戶", true},
		{"ÉCOLE", "école", true},
		{"Inbox", "收件", false},
	}
	for _, tc := range tests {
		if got := containsFold(tc.h, tc.n); got != tc.want {
			t.Errorf("containsFold(%q, %q) = %v, want %v", tc.h, tc.n, got, tc.want)
		}
		if ref := strings.Contains(model.Fold(tc.h), tc.n); ref != tc.want {
			t.Errorf("test table disagrees with model.Fold for (%q, %q)", tc.h, tc.n)
		}
	}
}

func TestHeaderHit(t *testing.T) {
	blob := "received: from to.example.com\nto: bob@example.com\nx-note: to: carol\nempty: \n"
	tests := []struct {
		term     string
		suppress locMask
		name     string
		ok       bool
	}{
		{"bob", 0, "to", true},
		{"bob", bit(LocTo), "", false},
		{"to.example", bit(LocTo), "received", true},
		{"to: carol", 0, "x-note", true},
		{"to: bob", 0, "", false}, // starts in the name
		{"to", bit(LocTo), "received", true},
		{"carol", bit(LocTo), "x-note", true},
		{"x-note", 0, "", false},
		{"empty", 0, "", false},
		{"zzz", 0, "", false},
	}
	for _, tc := range tests {
		name, ok := headerHit(blob, tc.term, tc.suppress)
		if name != tc.name || ok != tc.ok {
			t.Errorf("headerHit(%q, %b) = %q, %v; want %q, %v", tc.term, tc.suppress, name, ok, tc.name, tc.ok)
		}
	}
	if _, ok := headerHit("", "a", 0); ok {
		t.Error("empty blob matched")
	}
	// A name that also occurs in its own value must still be found.
	if name, ok := headerHit("list-id: list-id.example.com\n", "list-id", 0); !ok || name != "list-id" {
		t.Errorf("value after a matching name: %q, %v", name, ok)
	}
}

// corpus builds n deterministic messages. Every 10th mentions "vege" in the
// subject, every 7th is from alice, every 4th has an attachment, and so on, so
// the expected counts can be derived arithmetically.
func corpus(n int) ([]*model.Message, map[string]*model.DeepDoc) {
	msgs := make([]*model.Message, n)
	docs := make(map[string]*model.DeepDoc, n)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	for i := range n {
		m := &model.Message{
			ID:      fmt.Sprintf("id%06d", i),
			Subject: fmt.Sprintf("Message number %d about invoices", i),
			Sender:  addr(fmt.Sprintf("Sender %d", i%97), fmt.Sprintf("user%d@example.com", i%97)),
			To:      []model.Address{addr("Me", "me@example.net")},
			Time:    base.Add(time.Duration(i) * time.Hour),
			Flags:   1,
			Folders: []string{"Inbox"},
			State:   model.StateOK,
		}
		if i%10 == 0 {
			m.Subject = fmt.Sprintf("Vege box %d", i)
		}
		if i%7 == 0 {
			m.Sender = addr("Alice", "alice@acme.com")
		}
		if i%4 == 0 {
			m.Attachments = []model.Attachment{{Name: "invoice.pdf"}}
			m.NumAttachments = 1
		}
		if i%5 == 0 {
			m.CC = []model.Address{addr("", "billing@acme.com")}
		}
		if i%3 == 0 {
			m.Folders = []string{"Archive"}
		}
		m.RawHeaders = "Received: from mx1.example.com (mx1.example.com [192.0.2.1]) by mail.example.net with ESMTPS id abc123\r\n" +
			"Received: from localhost (localhost [127.0.0.1]) by mx1.example.com with ESMTP id def456\r\n" +
			"From: " + m.Sender.String() + "\r\n" +
			"To: Me <me@example.net>\r\n" +
			"Subject: " + m.Subject + "\r\n" +
			"Message-Id: <" + m.ID + "@example.com>\r\n" +
			"Authentication-Results: mail.example.net; dkim=pass header.d=example.com; spf=pass; dmarc=pass\r\n" +
			"List-Unsubscribe: <https://lists.example.com/unsubscribe/" + m.ID + ">\r\n" +
			"Content-Type: multipart/alternative; boundary=\"b-" + m.ID + "\"\r\n" +
			"X-Mailer: synthetic generator 1.0\r\n"
		m.Prepare()
		msgs[i] = m

		body := strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit. ", 30)
		if i%11 == 0 {
			body += "please unsubscribe from this newsletter"
		}
		docs[m.ID] = &model.DeepDoc{Body: model.Fold(body)}
	}
	return msgs, docs
}

func TestRun(t *testing.T) {
	const n = 5000
	msgs, docs := corpus(n)
	lookup := func(id string) *model.DeepDoc { return docs[id] }

	q := mustParse(t, "vege,acme.com -newsletter has:att nosuchterm,alice")
	res := Run(q, msgs, lookup)

	count := func(pred func(i int) bool) int {
		c := 0
		for i := range n {
			if pred(i) {
				c++
			}
		}
		return c
	}
	wantCounts := []TermCount{
		{Term{Text: "vege"}, count(func(i int) bool { return i%10 == 0 })},
		{Term{Text: "acme.com"}, count(func(i int) bool { return i%7 == 0 || i%5 == 0 })},
		{Term{Text: "nosuchterm"}, 0},
		{Term{Text: "alice"}, count(func(i int) bool { return i%7 == 0 })},
	}
	if !reflect.DeepEqual(res.TermCounts, wantCounts) {
		t.Errorf("TermCounts = %+v\nwant %+v", res.TermCounts, wantCounts)
	}

	// Run must agree with Match message by message.
	want := 0
	for _, m := range msgs {
		ok, hits := q.Match(m, docs[m.ID])
		got, present := res.Hits[m.ID]
		if ok != present {
			t.Fatalf("%s: Match=%v but present in Run=%v", m.ID, ok, present)
		}
		if ok {
			want++
			if !reflect.DeepEqual(hits, got) {
				t.Fatalf("%s: hits differ: %v vs %v", m.ID, hits, got)
			}
		}
	}
	arith := count(func(i int) bool {
		return (i%10 == 0 || i%7 == 0 || i%5 == 0) && i%11 != 0 && i%4 == 0 && i%7 == 0
	})
	if want != arith || len(res.Hits) != arith {
		t.Errorf("matched %d messages (Match says %d), want %d", len(res.Hits), want, arith)
	}

	// Without a lookup the negated body clause cannot exclude anything, and
	// counts of metadata terms are unchanged.
	noDeep := Run(q, msgs, nil)
	if !reflect.DeepEqual(noDeep.TermCounts, wantCounts) {
		t.Errorf("TermCounts without lookup = %+v", noDeep.TermCounts)
	}
	if len(noDeep.Hits) <= len(res.Hits) {
		t.Errorf("nil lookup should match more (%d) than with bodies (%d)", len(noDeep.Hits), len(res.Hits))
	}
}

func TestRunTermCountsIgnoreOtherClauses(t *testing.T) {
	msgs, _ := corpus(1000)
	// The two clauses never hold together, yet each term has its own count.
	res := Run(mustParse(t, "in:inbox in:archive vege -vege"), msgs, nil)
	if len(res.Hits) != 0 {
		t.Errorf("contradictory query matched %d messages", len(res.Hits))
	}
	got := map[string]int{}
	for _, tc := range res.TermCounts {
		got[tc.Term.Field+":"+tc.Term.Text] = tc.Count
	}
	want := map[string]int{"in:inbox": 666, "in:archive": 334, ":vege": 100}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("TermCounts = %v, want %v", got, want)
	}
}

func TestRunEmptyQuery(t *testing.T) {
	msgs, _ := corpus(100)
	msgs = append(msgs, nil)
	for _, s := range []string{"", "   ", "-", `""`} {
		res := Run(mustParse(t, s), msgs, func(string) *model.DeepDoc {
			t.Error("lookup called for an empty query")
			return nil
		})
		if len(res.Hits) != 100 {
			t.Fatalf("%q: matched %d of 100", s, len(res.Hits))
		}
		for id, h := range res.Hits {
			if h != nil {
				t.Fatalf("%q: hits for %s = %v, want nil", s, id, h)
			}
		}
		if len(res.TermCounts) != 0 {
			t.Errorf("%q: TermCounts = %v", s, res.TermCounts)
		}
	}
}

func TestRunEdgeCases(t *testing.T) {
	q := mustParse(t, "vege")
	if res := Run(q, nil, nil); len(res.Hits) != 0 || len(res.TermCounts) != 1 || res.TermCounts[0].Count != 0 {
		t.Errorf("no messages: %+v", res)
	}
	// Metadata-only queries must not pay for deep lookups.
	msgs, _ := corpus(50)
	Run(mustParse(t, "from:alice is:received"), msgs, func(string) *model.DeepDoc {
		t.Error("lookup called for a query that does not need it")
		return nil
	})
	// Predicate-only matches are present with nil hits.
	res := Run(mustParse(t, "has:att"), msgs, nil)
	if len(res.Hits) != 13 {
		t.Errorf("has:att matched %d, want 13", len(res.Hits))
	}
	for _, h := range res.Hits {
		if h != nil {
			t.Errorf("predicate produced hits: %v", h)
		}
	}
}

func BenchmarkRun50k(b *testing.B) {
	msgs, docs := corpus(50000)
	lookup := func(id string) *model.DeepDoc { return docs[id] }
	for _, s := range []string{
		"from:alice",
		"vege,acme.com -newsletter has:att after:2026-03",
		"nosuchterm",
		`addr:billing@acme.com in:archive "lorem ipsum"`,
	} {
		q := mustParse(b, s)
		b.Run(s, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Run(q, msgs, lookup)
			}
		})
	}
}

func BenchmarkParse(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Parse(`vege,acme.com -newsletter from:alice has:att after:2026-11 in:inbox "john smith"`); err != nil {
			b.Fatal(err)
		}
	}
}
