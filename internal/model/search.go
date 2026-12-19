package model

import (
	"mime"
	"strings"

	"github.com/emersion/go-message/charset"
	"golang.org/x/text/unicode/norm"
)

// Fold is the single normalisation used for case-insensitive matching. Both
// the indexed text and the search term go through it. NFKC makes full-width
// Latin ("ｖｅｇｅ") and decomposed accents match their ordinary forms, which
// matters for text typed with a CJK input method.
func Fold(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

// HeaderField is one header line, unfolded and with RFC 2047 words decoded.
type HeaderField struct {
	Name  string
	Value string
}

// SearchFields holds pre-folded text for each place a term can match in the
// metadata. Multi-valued fields are joined with "\n".
type SearchFields struct {
	From     string // "name <addr>"
	To       string
	CC       string
	BCC      string
	ReplyTo  string
	Subject  string
	Headers  string // "name: value" lines of the raw headers, minus signature blobs
	AttNames string // attachment names from the metadata
}

// Prepare parses RawHeaders and fills Headers and Search. scan calls it once
// per message after loading; tests that build messages by hand should call it
// too.
func (m *Message) Prepare() {
	m.Headers = ParseRawHeaders(m.RawHeaders)

	join := func(as []Address) string {
		parts := make([]string, len(as))
		for i, a := range as {
			parts[i] = a.String()
		}
		return Fold(strings.Join(parts, "\n"))
	}

	var hb strings.Builder
	for _, h := range m.Headers {
		if skipHeaderForSearch(h.Name) {
			continue
		}
		hb.WriteString(h.Name)
		hb.WriteString(": ")
		hb.WriteString(h.Value)
		hb.WriteByte('\n')
	}

	names := make([]string, len(m.Attachments))
	for i, a := range m.Attachments {
		names[i] = a.Name
	}

	m.Search = SearchFields{
		From:     Fold(m.Sender.String()),
		To:       join(m.To),
		CC:       join(m.CC),
		BCC:      join(m.BCC),
		ReplyTo:  join(m.ReplyTo),
		Subject:  Fold(m.Subject),
		Headers:  Fold(hb.String()),
		AttNames: Fold(strings.Join(names, "\n")),
	}
}

// skipHeaderForSearch drops headers whose values are base64 or hash blobs: a
// short keyword would match them by accident.
func skipHeaderForSearch(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "dkim-signature", "x-google-dkim-signature", "domainkey-signature",
		"arc-seal", "arc-message-signature", "x-gm-message-state",
		"x-ms-exchange-antispam-messagedata", "x-microsoft-antispam-message-info",
		"x-pm-spam", "autocrypt":
		return true
	}
	return strings.HasPrefix(n, "x-ms-exchange-antispam-messagedata")
}

// Headers from East Asian senders are often encoded as Big5, GB2312 or
// Shift-JIS; the standard decoder alone only knows UTF-8 and Latin-1.
var wordDecoder = &mime.WordDecoder{CharsetReader: charset.Reader}

// ParseRawHeaders splits a raw header block into fields. It is deliberately
// forgiving: malformed lines are skipped rather than failing the message.
func ParseRawHeaders(raw string) []HeaderField {
	if raw == "" {
		return nil
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var out []HeaderField
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			if len(out) > 0 {
				break // end of header block
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(out) > 0 {
				out[len(out)-1].Value += " " + strings.TrimSpace(line)
			}
			continue
		}
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		out = append(out, HeaderField{
			Name:  strings.TrimSpace(line[:i]),
			Value: strings.TrimSpace(line[i+1:]),
		})
	}
	for i := range out {
		if strings.Contains(out[i].Value, "=?") {
			if dec, err := wordDecoder.DecodeHeader(out[i].Value); err == nil {
				out[i].Value = dec
			}
		}
	}
	return out
}
