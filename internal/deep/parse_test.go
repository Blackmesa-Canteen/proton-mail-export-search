package deep

import (
	"encoding/base64"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// eml joins header lines and a body with CRLF, the way Proton writes them.
func eml(headers []string, body string) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
	return strings.Join(headers, "\r\n") + "\r\n\r\n" + body
}

// multipart assembles parts (each a complete header+body entity) under the
// given boundary and returns the body.
func multipart(boundary string, parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString("--" + boundary + "\r\n" + p + "\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.String()
}

func b64(s string) string {
	enc := base64.StdEncoding.EncodeToString([]byte(s))
	var b strings.Builder
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc)
	return b.String()
}

// writeMsg writes raw as <dir>/<id>.eml and returns a message pointing at it.
func writeMsg(t testing.TB, dir, id, raw string) *model.Message {
	t.Helper()
	path := filepath.Join(dir, id+".eml")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return &model.Message{ID: id, SnapshotDir: dir, EMLPath: path, State: model.StateOK}
}

func parse(t *testing.T, raw string) (*Parsed, error) {
	t.Helper()
	p, err := ParseMessage(writeMsg(t, t.TempDir(), "msg", raw))
	if p == nil {
		t.Fatal("ParseMessage returned nil Parsed")
	}
	return p, err
}

func mustParse(t *testing.T, raw string) *Parsed {
	t.Helper()
	p, err := parse(t, raw)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	return p
}

func wantContains(t *testing.T, what, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("%s = %q, missing %q", what, got, s)
		}
	}
}

func wantNotContains(t *testing.T, what, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(got, s) {
			t.Errorf("%s = %q, should not contain %q", what, got, s)
		}
	}
}

func TestPlainText(t *testing.T) {
	p := mustParse(t, eml([]string{
		"From: alice@example.com", "To: me@example.org", "Subject: Hi",
		"Content-Type: text/plain; charset=utf-8",
	}, "Hello World\nSecond Line\n"))
	if p.Text != "Hello World\nSecond Line" {
		t.Errorf("Text = %q", p.Text)
	}
	if len(p.Nested) != 0 || len(p.Attachments) != 0 {
		t.Errorf("unexpected nested/attachments: %+v", p)
	}
	d := p.Doc()
	if d.Body != "hello world\nsecond line" || d.Nested != "" || d.AttNames != "" || d.Err != "" {
		t.Errorf("Doc = %+v", d)
	}
}

func TestNoContentTypeDefaultsToText(t *testing.T) {
	p := mustParse(t, eml([]string{"From: a@example.com"}, "bare body"))
	if p.Text != "bare body" {
		t.Errorf("Text = %q", p.Text)
	}
}

func TestMultipartAlternativeHTML(t *testing.T) {
	html := `<html><head><title>T</title><style>p { color: red; } .secretcss {}</style>
<script>var secretjs = "x";</script></head>
<body><p>First&nbsp;para &amp; more</p><p>Second</p><div>Third<br>Fourth</div>
<table><tr><td>cell1</td><td>cell2</td></tr></table>
<ul><li>one</li><li>two</li></ul>
in<span>line</span>
<a href="mailto:hidden@example.com?subject=x">Hidden Person</a>
<a href="mailto:shown@example.com">shown@example.com</a>
<!-- commentsecret -->
</body></html>`
	p := mustParse(t, eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/alternative; boundary="alt"`,
	}, multipart("alt",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nPlain version",
		"Content-Type: text/html; charset=utf-8\r\n\r\n"+html,
	)))
	wantContains(t, "Text", p.Text, "Plain version", "First para & more", "Second", "Third", "Fourth",
		"cell1 cell2", "inline", "Hidden Person <hidden@example.com>")
	wantNotContains(t, "Text", p.Text, "secretcss", "secretjs", "commentsecret", "color", "<p>", "&amp;",
		"paraSecond", "more\n\n", "ThirdFourth", "onetwo", "cell1cell2", "<shown@example.com>")
	// Words on either side of a block boundary must be separable.
	for _, pair := range [][2]string{{"more", "Second"}, {"Third", "Fourth"}, {"one", "two"}} {
		if strings.Contains(p.Text, pair[0]+pair[1]) {
			t.Errorf("%s and %s fused", pair[0], pair[1])
		}
	}
}

func TestStripHTMLMalformed(t *testing.T) {
	cases := map[string]string{
		"<p>a<p>b":                                "a\nb",
		"no tags at all":                          "no tags at all",
		"<div>unclosed <b>bold":                   "unclosed bold",
		"<script>never closed":                    "",
		"<STYLE>x</STYLE>Up<BR/>Down":             "Up\nDown",
		"a  \t b\n\n\n c":                         "a b\nc",
		"x<td>y</td>z":                            "x y z",
		"in​vo­ice":                               "invoice",
		`<a href="MAILTO:%41b@example.com">n</a>`: "n <Ab@example.com>",
		`<a href="https://example.com">n</a>`:     "n",
		"":                                        "",
	}
	for in, want := range cases {
		if got := stripHTML(in); got != want {
			t.Errorf("stripHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQuotedPrintableAndBase64Text(t *testing.T) {
	p := mustParse(t, eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/mixed; boundary="mix"`,
	}, multipart("mix",
		"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"+
			"Caf=C3=A9 soft=\r\nwrap =E4=BD=A0=E5=A5=BD",
		"Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n"+
			b64("Base64 內文 with a long enough line to be wrapped across several base64 lines, 第二段"),
	)))
	wantContains(t, "Text", p.Text, "Café softwrap 你好", "Base64 內文", "第二段")
}

func TestLegacyCharsets(t *testing.T) {
	p := mustParse(t, eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/mixed; boundary="mix"`,
	}, multipart("mix",
		"Content-Type: text/plain; charset=ISO-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"+
			"Gr=FC=DFe aus K=F6ln",
		// "你好，世界" in GBK.
		"Content-Type: text/plain; charset=GBK\r\nContent-Transfer-Encoding: base64\r\n\r\n"+
			b64("\xc4\xe3\xba\xc3\xa3\xac\xca\xc0\xbd\xe7"),
		// Raw 8-bit ISO-8859-1 inside HTML.
		"Content-Type: text/html; charset=iso-8859-1\r\nContent-Transfer-Encoding: 8bit\r\n\r\n"+
			"<p>d\xe9j\xe0 vu</p>",
	)))
	wantContains(t, "Text", p.Text, "Grüße aus Köln", "你好，世界", "déjà vu")
}

func TestUnknownCharsetKeepsTextAndReports(t *testing.T) {
	p, err := parse(t, eml([]string{
		"From: a@example.com", "Content-Type: text/plain; charset=x-klingon",
	}, "still readable"))
	if err == nil {
		t.Error("want an error for an unknown charset")
	}
	if p.Text != "still readable" {
		t.Errorf("Text = %q", p.Text)
	}
}

func TestAttachmentNames(t *testing.T) {
	pdf := strings.Repeat("%PDF-binary\x00\x01", 100)
	p := mustParse(t, eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/mixed; boundary="mix"`,
	}, multipart("mix",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nSee attached",
		"Content-Type: application/pdf; name=\"Report Q3.pdf\"\r\nContent-Disposition: attachment; filename=\"Report Q3.pdf\"\r\n"+
			"Content-Transfer-Encoding: base64\r\n\r\n"+b64(pdf),
		// RFC 2231, percent-encoded with continuation.
		"Content-Type: application/pdf\r\nContent-Disposition: attachment;\r\n"+
			" filename*0*=UTF-8''%E5%A0%B1%E5%83%B9;\r\n filename*1*=%E5%96%AE.pdf\r\n"+
			"Content-Transfer-Encoding: base64\r\n\r\n"+b64("x"),
		// RFC 2047 encoded-word in a quoted parameter (what most clients send).
		"Content-Type: image/png; name=\""+mime.BEncoding.Encode("UTF-8", "發票掃描.png")+"\"\r\n"+
			"Content-Disposition: inline; filename=\""+mime.QEncoding.Encode("UTF-8", "發票掃描.png")+"\"\r\n"+
			"Content-Transfer-Encoding: base64\r\n\r\n"+b64("png"),
		// Name only on Content-Type, raw UTF-8, no disposition.
		"Content-Type: application/zip; name=\"合约.zip\"\r\nContent-Transfer-Encoding: base64\r\n\r\n"+b64("zip"),
		// A text file sent as an attachment is a file, not body text.
		"Content-Type: text/plain; charset=utf-8\r\nContent-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nattached-notes-text",
		// Inline image without a name: nothing to list.
		"Content-Type: image/gif\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: base64\r\n\r\n"+b64("gif"),
	)))

	var names []string
	for _, a := range p.Attachments {
		names = append(names, a.Name)
	}
	want := []string{"Report Q3.pdf", "報價單.pdf", "發票掃描.png", "合约.zip", "notes.txt"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("names = %q, want %q", names, want)
	}
	if a := p.Attachments[0]; a.MIMEType != "application/pdf" || a.Size != int64(len(pdf)) {
		t.Errorf("first attachment = %+v, want application/pdf size %d", a, len(pdf))
	}
	if a := p.Attachments[4]; a.MIMEType != "text/plain" || a.Size != int64(len("attached-notes-text")) {
		t.Errorf("text attachment = %+v", a)
	}
	wantNotContains(t, "Text", p.Text, "attached-notes-text", "PDF")
	wantContains(t, "Text", p.Text, "See attached")

	d := p.Doc()
	if d.AttNames != "report q3.pdf\n報價單.pdf\n發票掃描.png\n合约.zip\nnotes.txt" {
		t.Errorf("AttNames = %q", d.AttNames)
	}
}

// forwarded wraps raw as a message/rfc822 attachment part.
func forwarded(name, raw string, base64Encoded bool) string {
	h := "Content-Type: message/rfc822; name=\"" + name + "\"\r\nContent-Disposition: attachment; filename=\"" + name + "\"\r\n"
	if base64Encoded {
		return h + "Content-Transfer-Encoding: base64\r\n\r\n" + b64(raw)
	}
	return h + "\r\n" + raw
}

func TestNestedRFC822TwoLevels(t *testing.T) {
	innermost := eml([]string{
		"From: " + mime.BEncoding.Encode("UTF-8", "王小明") + " <deep@example.net>",
		"To: mid@example.com",
		"Subject: " + mime.QEncoding.Encode("UTF-8", "最內層 Subject"),
		"Date: Mon, 01 Dec 2025 10:00:00 +0000",
		`Content-Type: multipart/mixed; boundary="in2"`,
	}, multipart("in2",
		"Content-Type: text/html; charset=utf-8\r\n\r\n<p>Innermost <b>Body</b></p>",
		"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"deep.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n"+b64("pdf"),
	))
	middle := eml([]string{
		"From: Mid Person <mid@example.com>",
		"To: outer@example.com",
		"Cc: Carol <carol@example.org>",
		"Subject: Fwd: middle",
		"Date: Tue, 02 Dec 2025 10:00:00 +0000",
		`Content-Type: multipart/mixed; boundary="in1"`,
	}, multipart("in1",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nMiddle Body",
		// base64-encoded message/rfc822 is against the RFC but seen in the wild.
		forwarded("inner.eml", innermost, true),
	))
	p := mustParse(t, eml([]string{
		"From: outer@example.com", "To: me@example.org", "Subject: see attached",
		`Content-Type: multipart/mixed; boundary="out"`,
	}, multipart("out",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nOuter Body",
		forwarded("middle.eml", middle, false),
		"Content-Type: text/plain; charset=utf-8\r\n\r\nOuter Trailer",
	)))

	if p.Text != "Outer Body\nOuter Trailer" {
		t.Errorf("Text = %q", p.Text)
	}
	if len(p.Nested) != 2 {
		t.Fatalf("Nested = %d, want 2: %+v", len(p.Nested), p.Nested)
	}
	mid, in := p.Nested[0], p.Nested[1]
	if mid.From != "Mid Person <mid@example.com>" || mid.To != "outer@example.com" ||
		mid.Cc != "Carol <carol@example.org>" || mid.Subject != "Fwd: middle" ||
		mid.Date != "Tue, 02 Dec 2025 10:00:00 +0000" || mid.Text != "Middle Body" {
		t.Errorf("middle = %+v", mid)
	}
	if in.From != "王小明 <deep@example.net>" || in.Subject != "最內層 Subject" || in.Text != "Innermost Body" {
		t.Errorf("innermost = %+v", in)
	}
	var names []string
	for _, a := range p.Attachments {
		names = append(names, a.Name)
	}
	if got := strings.Join(names, "|"); got != "deep.pdf|inner.eml|middle.eml" {
		t.Errorf("attachment names = %q", got)
	}

	d := p.Doc()
	wantContains(t, "Doc.Nested", d.Nested, "from: mid person <mid@example.com>", "cc: carol <carol@example.org>",
		"deep@example.net", "王小明", "最內層 subject", "middle body", "innermost body")
	wantNotContains(t, "Doc.Body", d.Body, "mid@example.com", "deep@example.net", "middle body")
	wantContains(t, "Doc.Body", d.Body, "outer body", "outer trailer")
}

func TestInlineForwardedBody(t *testing.T) {
	p := mustParse(t, eml([]string{
		"From: me@example.org", "To: bob@example.net", "Subject: Fwd: offer",
		"Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: quoted-printable",
	}, "FYI\n\n---------- Forwarded message ---------\nFrom: Someone <someone@example.com>\nDate: Mon, 1 Dec 2025\nSubject: offer\n\nOriginal text=\n continues"))
	d := p.Doc()
	wantContains(t, "Doc.Body", d.Body, "from: someone <someone@example.com>", "original text continues")
	if len(p.Nested) != 0 {
		t.Errorf("an inline forward is body text, not a nested message: %+v", p.Nested)
	}
}

func TestTruncatedMIME(t *testing.T) {
	full := eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/mixed; boundary="mix"`,
	}, multipart("mix",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nReadable first part",
		"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"cut.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n"+
			b64(strings.Repeat("0123456789", 500)),
	))
	cut := strings.Index(full, "cut.pdf") + 300
	for _, tc := range []struct{ name, raw string }{
		{"mid-attachment", full[:cut]},
		{"mid-part-header", full[:strings.Index(full, "cut.pdf")-20]},
		{"mid-text", full[:strings.Index(full, "first part")+5]},
		{"no-closing-boundary", strings.TrimSuffix(full, "--mix--\r\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := parse(t, tc.raw)
			if err == nil {
				t.Error("want an error for a truncated message")
			}
			wantContains(t, "Text", p.Text, "Readable first")
		})
	}

	t.Run("garbage", func(t *testing.T) {
		for _, raw := range []string{"", "\x00\x01\x02 not a message", "no colon line\r\n\r\nbody",
			"Content-Type: multipart/mixed\r\n\r\nno boundary param",
			"Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\nnothing that looks like a part",
			"Content-Type: message/rfc822\r\n\r\n",
			"Content-Type: ;;;===\r\nContent-Disposition: \"\"\"\r\n\r\nbody after bad headers"} {
			p, err := parse(t, raw) // must not panic
			if p == nil {
				t.Errorf("nil Parsed for %q (err %v)", raw, err)
			}
		}
	})
}

func TestNestingDepthIsBounded(t *testing.T) {
	raw := "Content-Type: text/plain\r\n\r\ncore"
	for i := 0; i < 200; i++ {
		raw = "Content-Type: message/rfc822\r\n\r\n" + raw
	}
	p, err := parse(t, raw)
	if err == nil || !strings.Contains(err.Error(), "nesting") {
		t.Errorf("err = %v, want a nesting-depth error", err)
	}
	if len(p.Nested) == 0 || len(p.Nested) > maxDepth+1 {
		t.Errorf("Nested = %d", len(p.Nested))
	}
}

func TestTextCap(t *testing.T) {
	// 3-byte runes, so the cap falls inside a rune unless handled.
	big := strings.Repeat("字", maxText/3+1000)
	p := mustParse(t, eml([]string{
		"From: a@example.com",
		`Content-Type: multipart/mixed; boundary="mix"`,
	}, multipart("mix",
		"Content-Type: text/plain; charset=utf-8\r\n\r\nhead "+big,
		"Content-Type: text/plain; charset=utf-8\r\n\r\nAFTERCAP",
		forwarded("f.eml", "From: nested@example.com\r\nSubject: n\r\n\r\nNESTEDAFTERCAP", false),
		"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"after.pdf\"\r\n\r\nx",
	)))
	if len(p.Text) > maxText {
		t.Errorf("len(Text) = %d, cap is %d", len(p.Text), maxText)
	}
	if len(p.Text) < maxText-3 {
		t.Errorf("len(Text) = %d, expected to fill the cap", len(p.Text))
	}
	if !strings.HasPrefix(p.Text, "head 字") || strings.ContainsRune(p.Text, '�') {
		t.Error("text was cut inside a rune or lost its start")
	}
	wantNotContains(t, "Text", p.Text[len(p.Text)-100:], "AFTERCAP")
	// The cap limits text, not structure: headers and names still come through.
	if len(p.Nested) != 1 || p.Nested[0].From != "nested@example.com" || p.Nested[0].Text != "" {
		t.Errorf("Nested = %+v", p.Nested)
	}
	if len(p.Attachments) != 2 || p.Attachments[1].Name != "after.pdf" {
		t.Errorf("Attachments = %+v", p.Attachments)
	}

	t.Run("html", func(t *testing.T) {
		p := mustParse(t, eml([]string{"Content-Type: text/html; charset=utf-8"},
			"<p>"+strings.Repeat("word ", maxText/4)+"</p>"))
		if len(p.Text) > maxText || len(p.Text) < maxText-8 {
			t.Errorf("len(Text) = %d", len(p.Text))
		}
	})

	t.Run("shared with nested", func(t *testing.T) {
		half := strings.Repeat("a", maxText/2+100)
		p := mustParse(t, eml([]string{`Content-Type: multipart/mixed; boundary="mix"`}, multipart("mix",
			"Content-Type: text/plain\r\n\r\n"+half,
			forwarded("f.eml", "From: n@example.com\r\n\r\n"+half, false),
		)))
		if total := len(p.Text) + len(p.Nested[0].Text); total > maxText || total < maxText-8 {
			t.Errorf("top %d + nested %d bytes, cap %d", len(p.Text), len(p.Nested[0].Text), maxText)
		}
	})
}

func TestUnassembledPartsDir(t *testing.T) {
	snap := t.TempDir()
	dir := filepath.Join(snap, "MSG_1=")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("body.txt", "Unassembled Body\r\nFrom: quoted@example.com")
	write("att_1-x=_報告 final.pdf", "12345")
	write("att_2=_secret.docx.pgp", "ciphertext")
	write("stray.bin", "1")

	m := &model.Message{
		ID: "MSG_1=", SnapshotDir: snap, PartsDir: dir, State: model.StateUnassembled,
		MIMEType: "text/plain",
		Attachments: []model.Attachment{
			{ID: "att_1-x=", Name: "報告 final.pdf", MIMEType: "application/pdf"},
			{ID: "att_2=", Name: "secret.docx", MIMEType: "application/msword"},
		},
	}
	p, err := ParseMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if p.Text != "Unassembled Body\nFrom: quoted@example.com" {
		t.Errorf("Text = %q", p.Text)
	}
	want := []PartInfo{
		{Name: "報告 final.pdf", MIMEType: "application/pdf", Size: 5},
		{Name: "secret.docx", MIMEType: "application/msword", Size: 10},
		{Name: "stray.bin", Size: 1},
	}
	if len(p.Attachments) != len(want) {
		t.Fatalf("Attachments = %+v", p.Attachments)
	}
	for i, w := range want {
		if p.Attachments[i] != w {
			t.Errorf("Attachments[%d] = %+v, want %+v", i, p.Attachments[i], w)
		}
	}

	t.Run("html body", func(t *testing.T) {
		write("body.txt", "<div>Html <b>Body</b></div><script>x()</script>")
		hm := *m
		hm.MIMEType = "text/html"
		p, err := ParseMessage(&hm)
		if err != nil || p.Text != "Html Body" {
			t.Errorf("Text = %q, err = %v", p.Text, err)
		}
	})

	t.Run("pgp only", func(t *testing.T) {
		if err := os.Remove(filepath.Join(dir, "body.txt")); err != nil {
			t.Fatal(err)
		}
		write("body.pgp", "-----BEGIN PGP MESSAGE-----\nciphertextneedle")
		p, err := ParseMessage(m)
		if err != nil {
			t.Fatalf("encrypted body must not be an error: %v", err)
		}
		if p.Text != "" || len(p.Attachments) != 3 {
			t.Errorf("Text = %q, Attachments = %+v", p.Text, p.Attachments)
		}
		wantNotContains(t, "Doc.AttNames", p.Doc().AttNames, "body.pgp")
	})

	t.Run("directory gone", func(t *testing.T) {
		gone := *m
		gone.PartsDir = filepath.Join(snap, "nope")
		p, err := ParseMessage(&gone)
		if err == nil || p == nil {
			t.Errorf("p = %v, err = %v; want empty Parsed and an error", p, err)
		}
	})
}

func TestMissingAndUnreadable(t *testing.T) {
	p, err := ParseMessage(&model.Message{ID: "gone", State: model.StateMissing})
	if err != nil || p == nil || p.Text != "" || len(p.Nested)+len(p.Attachments) != 0 {
		t.Errorf("missing: p = %+v, err = %v", p, err)
	}
	if d := p.Doc(); *d != (model.DeepDoc{}) {
		t.Errorf("missing Doc = %+v", d)
	}

	p, err = ParseMessage(&model.Message{ID: "x", State: model.StateOK, EMLPath: filepath.Join(t.TempDir(), "absent.eml")})
	if err == nil || p == nil || !strings.Contains(err.Error(), "x") {
		t.Errorf("absent file: p = %v, err = %v", p, err)
	}
	if p, err = ParseMessage(nil); err == nil || p == nil {
		t.Errorf("nil message: p = %v, err = %v", p, err)
	}

	// Orphans are read exactly like assembled messages.
	m := writeMsg(t, t.TempDir(), "orphan", "Subject: o\r\n\r\norphan body")
	m.State = model.StateOrphan
	if p, err = ParseMessage(m); err != nil || p.Text != "orphan body" {
		t.Errorf("orphan: Text = %q, err = %v", p.Text, err)
	}
}
