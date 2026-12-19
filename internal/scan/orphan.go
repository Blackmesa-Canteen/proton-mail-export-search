package scan

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"github.com/emersion/go-message/charset"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// maxHeaderBytes bounds how much of an .eml we read looking for the end of
// the header block; real header blocks are a few KiB.
const maxHeaderBytes = 1 << 20

// wordDecoder decodes RFC 2047 words in any charset go-message knows, which
// matters for orphan mail in Big5 or GB2312.
var wordDecoder = &mime.WordDecoder{CharsetReader: charset.Reader}

// readHeaderBlock returns the raw header block of an .eml (without the blank
// line that ends it) and the file size. It never reads the body.
func readHeaderBlock(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	var block bytes.Buffer
	r := bufio.NewReader(io.LimitReader(f, maxHeaderBytes))
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimRight(line, "\r\n")) == 0 && len(line) > 0 {
			break
		}
		block.Write(line)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return block.String(), fi.Size(), err
		}
	}
	return block.String(), fi.Size(), nil
}

// loadOrphan builds a message from an .eml that has no usable metadata.
// reason says why the metadata is unavailable.
func (s *snapshot) loadOrphan(stem, reason string) loaded {
	path := filepath.Join(s.path, stem+emlSuffix)
	m := &model.Message{
		ID:          stem,
		Account:     s.account,
		SnapshotDir: s.path,
		EMLPath:     path,
		State:       model.StateOrphan,
	}
	if s.dirs[stem] {
		m.PartsDir = filepath.Join(s.path, stem)
	}
	issue := Issue{Kind: IssueOrphanEML, Path: path, MessageID: stem,
		Detail: reason + "; fields recovered from the .eml headers"}

	raw, size, err := readHeaderBlock(path)
	m.Size = int(size)
	if err != nil {
		issue.Detail = fmt.Sprintf("%s; cannot read the .eml headers: %v", reason, err)
	}
	m.RawHeaders = raw
	fillFromHeaders(m, raw)

	// Flags are unknowable without metadata. Guess the direction from the
	// sender so the message does not show up as a draft.
	m.Flags = 1 << 0
	if s.account != "" && strings.EqualFold(m.Sender.Address, s.account) {
		m.Flags = 1 << 1
	}
	return loaded{msg: m, msgIssues: []Issue{issue}}
}

// fillFromHeaders sets the envelope fields of m from a raw header block.
func fillFromHeaders(m *model.Message, raw string) {
	var get func(string) string
	if msg, err := mail.ReadMessage(strings.NewReader(raw + "\r\n\r\n")); err == nil {
		get = msg.Header.Get
	} else {
		// net/mail rejects the whole block over one malformed line; the
		// model's parser skips such lines instead.
		fields := model.ParseRawHeaders(raw)
		get = func(name string) string {
			for _, f := range fields {
				if strings.EqualFold(f.Name, name) {
					return f.Value
				}
			}
			return ""
		}
	}

	m.Subject = decodeWords(get("Subject"))
	if from := addressList(get("From")); len(from) > 0 {
		m.Sender = from[0]
	}
	m.To = addressList(get("To"))
	m.CC = addressList(get("Cc"))
	m.BCC = addressList(get("Bcc"))
	m.ReplyTo = addressList(get("Reply-To"))
	for _, name := range []string{"Date", "X-Pm-Date"} {
		if t, err := mail.ParseDate(get(name)); err == nil {
			m.Time = t
			break
		}
	}
	if mt, _, err := mime.ParseMediaType(get("Content-Type")); err == nil {
		m.MIMEType = mt
	}
}

func decodeWords(s string) string {
	if dec, err := wordDecoder.DecodeHeader(s); err == nil {
		return dec
	}
	return s
}

// addressList parses an address header. A value net/mail cannot parse is kept
// whole as one address so it stays searchable.
func addressList(value string) []model.Address {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parser := mail.AddressParser{WordDecoder: wordDecoder}
	list, err := parser.ParseList(value)
	if err != nil {
		return []model.Address{{Address: decodeWords(value)}}
	}
	out := make([]model.Address, len(list))
	for i, a := range list {
		out[i] = model.Address{Name: a.Name, Address: a.Address}
	}
	return out
}
