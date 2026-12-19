package fixture

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
)

const crlf = "\r\n"

// dateLayout is the RFC 5322 date form Bridge writes.
const dateLayout = "Mon, 02 Jan 2006 15:04:05 -0700"

type header struct{ name, value string }

// entity is one MIME entity: its content headers and its encoded body.
type entity struct {
	headers []header
	body    []byte
}

// foldHeader renders one header line, folding at spaces so lines stay within
// the 78-column recommendation. Folding only ever replaces a single space with
// CRLF+space, so unfolding gives back the exact value.
func foldHeader(h header) string {
	if len(h.name)+2+len(h.value) <= 78 {
		return h.name + ": " + h.value
	}
	var b strings.Builder
	b.WriteString(h.name)
	b.WriteByte(':')
	n := b.Len()
	for i, w := range strings.Split(h.value, " ") {
		if i > 0 && n+1+len(w) > 78 {
			b.WriteString(crlf)
			n = 0
		}
		b.WriteByte(' ')
		b.WriteString(w)
		n += 1 + len(w)
	}
	return b.String()
}

func writeHeaders(buf *bytes.Buffer, hs []header) {
	for _, h := range hs {
		buf.WriteString(foldHeader(h))
		buf.WriteString(crlf)
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// formatAddr renders a mailbox. Non-ASCII names use B-encoding, which is what
// CJK mail in the wild overwhelmingly uses; net/mail would pick Q-encoding.
func formatAddr(a mail.Address) string {
	if a.Name != "" && !isASCII(a.Name) {
		return mime.BEncoding.Encode("UTF-8", a.Name) + " <" + a.Address + ">"
	}
	return a.String()
}

func formatAddrs(as []mail.Address) string {
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = formatAddr(a)
	}
	return strings.Join(parts, ", ")
}

func mediaType(t string, params map[string]string) (string, error) {
	s := mime.FormatMediaType(t, params)
	if s == "" {
		return "", fmt.Errorf("cannot format media type %q with %v", t, params)
	}
	return s, nil
}

func qpEncode(s string) []byte {
	var b bytes.Buffer
	w := quotedprintable.NewWriter(&b)
	// Writes to a bytes.Buffer cannot fail.
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func base64Wrap(data []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(data)
	var b bytes.Buffer
	for len(enc) > 76 {
		b.WriteString(enc[:76])
		b.WriteString(crlf)
		enc = enc[76:]
	}
	b.WriteString(enc)
	b.WriteString(crlf)
	return b.Bytes()
}

func textEntity(subtype, text string) (entity, error) {
	ct, err := mediaType("text/"+subtype, map[string]string{"charset": "utf-8"})
	if err != nil {
		return entity{}, err
	}
	return entity{
		headers: []header{
			{"Content-Type", ct},
			{"Content-Transfer-Encoding", "quoted-printable"},
		},
		body: qpEncode(text),
	}, nil
}

func fileEntity(a attachment) (entity, error) {
	ct, err := mediaType(a.mimeType, map[string]string{"name": a.name})
	if err != nil {
		return entity{}, err
	}
	cd, err := mediaType(a.disposition, map[string]string{"filename": a.name})
	if err != nil {
		return entity{}, err
	}
	e := entity{headers: []header{{"Content-Type", ct}}}
	if a.mimeType == "message/rfc822" {
		// RFC 2046 forbids base64/quoted-printable on message/rfc822, and a
		// parser only recurses into it when it is left unencoded.
		e.headers = append(e.headers, header{"Content-Transfer-Encoding", "7bit"})
		e.body = a.data
	} else {
		e.headers = append(e.headers, header{"Content-Transfer-Encoding", "base64"})
		e.body = base64Wrap(a.data)
	}
	e.headers = append(e.headers, header{"Content-Disposition", cd})
	if a.contentID != "" {
		e.headers = append(e.headers, header{"Content-Id", "<" + a.contentID + ">"})
	}
	return e, nil
}

func (g *gen) multipart(subtype string, parts ...entity) (entity, error) {
	boundary := g.boundary()
	ct, err := mediaType("multipart/"+subtype, map[string]string{"boundary": boundary})
	if err != nil {
		return entity{}, err
	}
	var buf bytes.Buffer
	for _, p := range parts {
		buf.WriteString("--" + boundary + crlf)
		writeHeaders(&buf, p.headers)
		buf.WriteString(crlf)
		buf.Write(p.body)
		if !bytes.HasSuffix(p.body, []byte(crlf)) {
			buf.WriteString(crlf)
		}
	}
	buf.WriteString("--" + boundary + "--" + crlf)
	return entity{headers: []header{{"Content-Type", ct}}, body: buf.Bytes()}, nil
}

// bodyEntity builds the MIME tree the way Bridge does: alternative text
// innermost, wrapped in related when there are inline parts, wrapped in mixed
// when there are attachments.
func (g *gen) bodyEntity(m *message) (entity, error) {
	var content entity
	var err error
	switch {
	case m.html != "" && m.text != "":
		var plain, html entity
		if plain, err = textEntity("plain", m.text); err != nil {
			return entity{}, err
		}
		if html, err = textEntity("html", m.html); err != nil {
			return entity{}, err
		}
		content, err = g.multipart("alternative", plain, html)
	case m.html != "":
		content, err = textEntity("html", m.html)
	default:
		content, err = textEntity("plain", m.text)
	}
	if err != nil {
		return entity{}, err
	}

	var inline, attached []entity
	for _, a := range m.atts {
		e, err := fileEntity(a)
		if err != nil {
			return entity{}, fmt.Errorf("attachment %q: %w", a.name, err)
		}
		if a.disposition == "inline" {
			inline = append(inline, e)
		} else {
			attached = append(attached, e)
		}
	}
	if len(inline) > 0 {
		if content, err = g.multipart("related", append([]entity{content}, inline...)...); err != nil {
			return entity{}, err
		}
	}
	if len(attached) > 0 {
		if content, err = g.multipart("mixed", append([]entity{content}, attached...)...); err != nil {
			return entity{}, err
		}
	}
	return content, nil
}

// originalHeaders are the headers as the sending system wrote them, which is
// what Proton stores in the metadata "Headers" string.
func originalHeaders(m *message) []header {
	var hs []header
	if m.flags&flagReceived != 0 && m.from != nil {
		dom := m.from.Address[strings.LastIndexByte(m.from.Address, '@')+1:]
		hs = append(hs, header{"Received", fmt.Sprintf(
			"from mail.%s (mail.%s [192.0.2.10]) by mx.example.com with ESMTPS; %s",
			dom, dom, m.when.Add(2*time.Second).Format(dateLayout))})
	}
	hs = append(hs, m.extra...)
	if m.from != nil {
		hs = append(hs, header{"From", formatAddr(*m.from)})
	}
	if len(m.to) > 0 {
		hs = append(hs, header{"To", formatAddrs(m.to)})
	}
	if len(m.cc) > 0 {
		hs = append(hs, header{"Cc", formatAddrs(m.cc)})
	}
	// No Bcc: neither Proton's stored headers nor the rebuilt .eml carry it.
	if len(m.replyToHeader) > 0 {
		hs = append(hs, header{"Reply-To", formatAddrs(m.replyToHeader)})
	}
	hs = append(hs, header{"Subject", mime.BEncoding.Encode("UTF-8", m.subject)})
	hs = append(hs, header{"Date", m.when.Format(dateLayout)})
	if m.msgID != "" {
		hs = append(hs, header{"Message-Id", "<" + m.msgID + ">"})
	}
	if m.inReplyTo != "" {
		hs = append(hs, header{"In-Reply-To", "<" + m.inReplyTo + ">"})
	}
	if len(m.refs) > 0 {
		hs = append(hs, header{"References", angleJoin(m.refs)})
	}
	return hs
}

func angleJoin(ids []string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<" + id + ">"
	}
	return strings.Join(parts, " ")
}

// emlHeaders applies the changes Bridge makes when it rebuilds a message:
// X-Pm-* headers, a synthetic Message-Id when there is none, and the internal
// ID appended to References.
func emlHeaders(m *message) []header {
	internal := m.id + "@protonmail.internalid"
	var hs []header
	sawMsgID, sawRefs := false, false
	for _, h := range originalHeaders(m) {
		switch h.name {
		case "Message-Id":
			sawMsgID = true
		case "References":
			sawRefs = true
			h.value += " <" + internal + ">"
		}
		hs = append(hs, h)
	}
	if !sawMsgID {
		id := internal
		if m.externalID != "" {
			id = m.externalID
		}
		hs = append(hs, header{"Message-Id", "<" + id + ">"})
	}
	if !sawRefs {
		hs = append(hs, header{"References", "<" + internal + ">"})
	}
	hs = append(hs, header{"X-Pm-Date", m.when.Format(dateLayout)})
	if m.externalID != "" {
		hs = append(hs, header{"X-Pm-External-Id", "<" + m.externalID + ">"})
	}
	hs = append(hs, header{"X-Pm-Internal-Id", m.id})
	return hs
}

// rawHeaderString is the metadata "Headers" value: CRLF-joined header lines.
func rawHeaderString(m *message) string {
	var buf bytes.Buffer
	writeHeaders(&buf, originalHeaders(m))
	writeHeaders(&buf, []header{
		{"Mime-Version", "1.0"},
		{"Content-Type", m.mimeType() + "; charset=utf-8"},
	})
	return buf.String()
}

func (g *gen) buildEML(m *message) ([]byte, error) {
	body, err := g.bodyEntity(m)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writeHeaders(&buf, emlHeaders(m))
	writeHeaders(&buf, []header{{"Mime-Version", "1.0"}})
	writeHeaders(&buf, body.headers)
	buf.WriteString(crlf)
	buf.Write(body.body)
	return buf.Bytes(), nil
}

// plainMessage renders a standalone message as some other mail system would
// have produced it; used for the message/rfc822 attachment.
func plainMessage(from mail.Address, to []mail.Address, subject, msgID string, when time.Time, text string) ([]byte, error) {
	body, err := textEntity("plain", text)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writeHeaders(&buf, []header{
		{"From", formatAddr(from)},
		{"To", formatAddrs(to)},
		{"Subject", mime.BEncoding.Encode("UTF-8", subject)},
		{"Date", when.Format(dateLayout)},
		{"Message-Id", "<" + msgID + ">"},
		{"Mime-Version", "1.0"},
	})
	writeHeaders(&buf, body.headers)
	buf.WriteString(crlf)
	buf.Write(body.body)
	return buf.Bytes(), nil
}
