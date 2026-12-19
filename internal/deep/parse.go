// Package deep parses message bodies for deep search: the text of every
// readable part, the headers and text of forwarded-as-attachment messages, and
// the attachment names found in the MIME tree. It only ever reads from the
// export folder.
package deep

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/emersion/go-message"
	// Registers decoders for the non-UTF-8 charsets (ISO-8859-x, GBK, Big5…).
	_ "github.com/emersion/go-message/charset"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

const (
	// maxText is the per-message cap on extracted text (top level and
	// nested together), so one huge log attachment pasted inline cannot
	// dominate the index.
	maxText = 512 << 10

	// maxHTMLInput bounds how much markup is read from one part: stripped
	// text is far smaller than its HTML, so the text cap alone would not
	// bound memory.
	maxHTMLInput = 8 << 20

	// maxDepth stops a maliciously or accidentally deep nesting of
	// multipart / message/rfc822 parts from exhausting the stack.
	maxDepth = 32
)

// Parsed is the extracted content of one message, in original case, suitable
// for previewing. Doc gives the folded version for searching.
type Parsed struct {
	Text        string
	Nested      []NestedMessage
	Attachments []PartInfo
}

// NestedMessage is one message/rfc822 part (forwarded as attachment), at any
// depth. Header values have RFC 2047 words decoded.
type NestedMessage struct {
	From, To, Cc, Subject, Date, Text string
}

// PartInfo describes an attachment found in the MIME tree or parts directory.
type PartInfo struct {
	Name     string
	MIMEType string
	Size     int64 // decoded size in bytes
}

// sourceError marks a failure to open or stat the source file. Unlike a
// malformed message, that can be transient (permissions, unmounted disk), so
// the index must not cache the result.
type sourceError struct{ err error }

func (e *sourceError) Error() string { return e.err.Error() }
func (e *sourceError) Unwrap() error { return e.err }

// ParseMessage extracts the searchable content of m. The returned Parsed is
// never nil: when the error is non-nil it holds whatever was readable before
// the problem.
func ParseMessage(m *model.Message) (p *Parsed, err error) {
	p = &Parsed{}
	if m == nil {
		return p, errors.New("parse message: nil message")
	}
	// Third-party MIME code on hostile input: a panic must cost one message,
	// not the whole run.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("parse message %s: panic: %v", m.ID, r)
		}
	}()

	switch m.State {
	case model.StateMissing:
		return p, nil
	case model.StateUnassembled:
		if err := parsePartsDir(m, p); err != nil {
			return p, fmt.Errorf("parse parts of message %s: %w", m.ID, err)
		}
		return p, nil
	}

	if m.EMLPath == "" {
		return p, &sourceError{fmt.Errorf("parse message %s: no .eml path", m.ID)}
	}
	f, err := os.Open(m.EMLPath)
	if err != nil {
		return p, &sourceError{fmt.Errorf("parse message %s: %w", m.ID, err)}
	}
	defer f.Close()

	if err := parseReader(f, p); err != nil {
		return p, fmt.Errorf("parse message %s: %w", m.ID, err)
	}
	return p, nil
}

// parseReader parses one RFC 5322 message from r into p.
func parseReader(r io.Reader, p *Parsed) error {
	w := &walker{p: p, budget: maxText}
	e, err := message.Read(r)
	if err != nil && e == nil {
		return fmt.Errorf("read header: %w", err)
	}
	w.note(err)
	var text strings.Builder
	w.walk(e, &text, 0)
	p.Text = text.String()
	return w.err()
}

type walker struct {
	p      *Parsed
	budget int // text bytes still allowed
	errs   []error
}

// note records a non-fatal problem. Only the first few are kept: a broken
// message tends to produce the same complaint for every part.
func (w *walker) note(err error) {
	if err != nil && len(w.errs) < 4 {
		w.errs = append(w.errs, err)
	}
}

func (w *walker) err() error { return errors.Join(w.errs...) }

func (w *walker) walk(e *message.Entity, sink *strings.Builder, depth int) {
	if depth > maxDepth {
		w.note(fmt.Errorf("MIME nesting deeper than %d, rest skipped", maxDepth))
		return
	}

	mediaType, params, _ := e.Header.ContentType()
	// On a malformed Content-Type the library hands back the raw value.
	mediaType, _, _ = strings.Cut(mediaType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	disp, dispParams, _ := e.Header.ContentDisposition()
	disp, _, _ = strings.Cut(disp, ";")
	disp = strings.ToLower(strings.TrimSpace(disp))
	name := cleanName(dispParams["filename"])
	if name == "" {
		name = cleanName(params["name"])
	}

	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				return
			}
			if part == nil {
				w.note(fmt.Errorf("read %s part: %w", mediaType, err))
				return
			}
			// Unknown charset or transfer encoding: the part is still
			// readable, just not decoded.
			w.note(err)
			w.walk(part, sink, depth+1)
		}
	}

	switch {
	case mediaType == "message/rfc822" || mediaType == "message/global":
		body := &countingReader{r: e.Body}
		w.nested(body, depth)
		_, err := io.Copy(io.Discard, body)
		if err != nil {
			w.note(fmt.Errorf("read %s part: %w", mediaType, err))
		}
		if name != "" || disp == "attachment" {
			w.p.Attachments = append(w.p.Attachments, PartInfo{Name: name, MIMEType: mediaType, Size: body.n})
		}

	case strings.HasPrefix(mediaType, "text/") && disp != "attachment":
		w.text(e.Body, mediaType == "text/html", sink)
		if name != "" {
			w.p.Attachments = append(w.p.Attachments, PartInfo{Name: name, MIMEType: mediaType})
		}

	default:
		n, err := io.Copy(io.Discard, e.Body)
		if err != nil {
			w.note(fmt.Errorf("read %s part %q: %w", mediaType, name, err))
		}
		if name != "" || disp == "attachment" {
			w.p.Attachments = append(w.p.Attachments, PartInfo{Name: name, MIMEType: mediaType, Size: n})
		}
	}
}

// nested parses a message/rfc822 body as a message of its own.
func (w *walker) nested(body io.Reader, depth int) {
	inner, err := message.Read(body)
	if inner == nil {
		w.note(fmt.Errorf("read nested message header: %w", err))
		return
	}
	w.note(err)

	text := func(k string) string {
		// On an undecodable word Text returns the raw value, which is
		// still worth searching.
		v, _ := inner.Header.Text(k)
		return strings.ToValidUTF8(strings.TrimSpace(v), "\uFFFD")
	}
	// Reserve the slot before recursing so an outer forwarded message is
	// listed before the ones nested inside it.
	idx := len(w.p.Nested)
	w.p.Nested = append(w.p.Nested, NestedMessage{
		From:    text("From"),
		To:      text("To"),
		Cc:      text("Cc"),
		Subject: text("Subject"),
		Date:    text("Date"),
	})
	var sink strings.Builder
	w.walk(inner, &sink, depth+1)
	w.p.Nested[idx].Text = sink.String()
}

// text reads one text part into sink, within the remaining budget.
func (w *walker) text(body io.Reader, isHTML bool, sink *strings.Builder) {
	if w.budget <= 0 {
		return
	}
	var s string
	if isHTML {
		raw, err := io.ReadAll(io.LimitReader(body, maxHTMLInput))
		if err != nil {
			w.note(fmt.Errorf("read text/html part: %w", err))
		}
		s = stripHTML(strings.ToValidUTF8(string(raw), "\uFFFD"))
	} else {
		// A few bytes over budget so truncation, not the reader, decides
		// where to cut and a multi-byte rune is not split.
		raw, err := io.ReadAll(io.LimitReader(body, int64(w.budget)+utf8.UTFMax))
		if err != nil {
			w.note(fmt.Errorf("read text part: %w", err))
		}
		s = strings.ToValidUTF8(string(raw), "\uFFFD")
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.TrimSpace(s)
	}
	if s == "" {
		return
	}
	if sink.Len() > 0 && w.budget > 1 {
		sink.WriteByte('\n')
		w.budget--
	}
	s = truncate(s, w.budget)
	sink.WriteString(s)
	w.budget -= len(s)
}

// truncate cuts s to at most max bytes without splitting a rune.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// cleanName normalises a decoded attachment file name. AttNames is
// line-separated, so a name must not contain a line break itself.
func cleanName(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return strings.TrimSpace(s)
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

// parsePartsDir handles a message the export tool could not assemble: the
// body and attachments are loose files in <id>/.
func parsePartsDir(m *model.Message, p *Parsed) error {
	if m.PartsDir == "" {
		return &sourceError{errors.New("no parts directory")}
	}
	entries, err := os.ReadDir(m.PartsDir)
	if err != nil {
		return &sourceError{err}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	var errs []error
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		switch ent.Name() {
		case "body.pgp":
			// Still encrypted: nothing to index, and not a failure.
			continue
		case "body.txt":
			text, err := readBodyTxt(filepath.Join(m.PartsDir, ent.Name()), m.MIMEType)
			p.Text = text
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		info := partFileInfo(ent.Name(), m.Attachments)
		if fi, err := ent.Info(); err == nil {
			info.Size = fi.Size()
		}
		p.Attachments = append(p.Attachments, info)
	}
	return errors.Join(errs...)
}

func readBodyTxt(path, mimeType string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", &sourceError{err}
	}
	defer f.Close()

	isHTML := strings.EqualFold(mimeType, "text/html")
	limit := int64(maxText + utf8.UTFMax)
	if isHTML {
		limit = maxHTMLInput
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		err = fmt.Errorf("read body.txt: %w", err)
	}
	s := strings.ToValidUTF8(string(raw), "\uFFFD")
	if isHTML {
		s = stripHTML(s)
	} else {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	}
	return truncate(s, maxText), err
}

// partFileInfo recovers the attachment name from a "<attID>_<name>[.pgp]"
// file name. Attachment IDs are base64url and may contain '_' themselves, so
// the split point comes from the metadata rather than from the first '_'.
// The export tool strips whitespace and some punctuation from the name on
// disk (and leading dashes from the ID), so the metadata name is the
// authoritative one whenever the ID matches.
func partFileInfo(file string, atts []model.Attachment) PartInfo {
	for _, a := range atts {
		id := strings.TrimLeft(a.ID, "-.")
		if id == "" || !strings.HasPrefix(file, id+"_") {
			continue
		}
		name := a.Name
		if name == "" {
			name = strings.TrimSuffix(file[len(id)+1:], ".pgp")
		}
		return PartInfo{Name: name, MIMEType: a.MIMEType}
	}
	return PartInfo{Name: file}
}

// Doc returns the folded, search-ready form of p.
func (p *Parsed) Doc() *model.DeepDoc {
	var nested strings.Builder
	for _, n := range p.Nested {
		for _, f := range [...]struct{ label, value string }{
			{"From", n.From}, {"To", n.To}, {"Cc", n.Cc}, {"Subject", n.Subject}, {"Date", n.Date},
		} {
			if f.value != "" {
				nested.WriteString(f.label)
				nested.WriteString(": ")
				nested.WriteString(f.value)
				nested.WriteByte('\n')
			}
		}
		if n.Text != "" {
			nested.WriteString(n.Text)
			nested.WriteByte('\n')
		}
	}
	names := make([]string, 0, len(p.Attachments))
	for _, a := range p.Attachments {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	return &model.DeepDoc{
		Body:     model.Fold(p.Text),
		Nested:   model.Fold(nested.String()),
		AttNames: model.Fold(strings.Join(names, "\n")),
	}
}

// isSourceError reports whether err stems from the source being unreadable
// rather than from its content.
func isSourceError(err error) bool {
	var se *sourceError
	if errors.As(err, &se) {
		return true
	}
	// Belt and braces for I/O failures surfacing mid-read.
	var pe *fs.PathError
	return errors.As(err, &pe)
}
