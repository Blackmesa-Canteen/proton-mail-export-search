package fixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

type metaFile struct {
	Version int
	Payload any
}

type metaAddr struct {
	Name    string
	Address string
}

type metaAtt struct {
	ID          string
	Name        string
	Size        int64
	MIMEType    string
	Disposition string
	Headers     json.RawMessage
	KeyPackets  string
	Signature   *string
}

// metaPayload lists the fields in the order the export tool writes them.
// Booleans are ints because that is how Proton's API serialises them.
type metaPayload struct {
	ID             string
	AddressID      string
	LabelIDs       []string
	ExternalID     string
	Subject        string
	Sender         *metaAddr
	ToList         []metaAddr
	CCList         []metaAddr
	BCCList        []metaAddr
	ReplyTos       []metaAddr
	Flags          int64
	Time           int64
	Size           int
	Unread         int
	IsReplied      int
	IsRepliedAll   int
	IsForwarded    int
	NumAttachments int
	Attachments    []metaAtt
	MIMEType       string
	Headers        string
	WriterType     int
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// The export tool does not HTML-escape; "<" in Message-Ids stays literal.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (g *gen) metadataJSON(m *message) ([]byte, error) {
	addrs := func(as []mail.Address) []metaAddr {
		if len(as) == 0 {
			if m.nullLists {
				return nil
			}
			return []metaAddr{}
		}
		out := make([]metaAddr, len(as))
		for i, a := range as {
			out[i] = metaAddr{Name: a.Name, Address: a.Address}
		}
		return out
	}
	size := len(m.eml)
	if size == 0 {
		size = len(m.text) + len(m.html)
		for _, a := range m.atts {
			size += len(a.data)
		}
	}
	p := metaPayload{
		ID:             m.id,
		AddressID:      g.addressID,
		LabelIDs:       m.labels,
		ExternalID:     m.externalID,
		Subject:        m.subject,
		ToList:         addrs(m.to),
		CCList:         addrs(m.cc),
		BCCList:        addrs(m.bcc),
		ReplyTos:       addrs(m.replyTo),
		Flags:          m.flags,
		Time:           m.when.Unix(),
		Size:           size,
		Unread:         b2i(m.unread),
		IsReplied:      b2i(m.replied),
		IsForwarded:    b2i(m.forwarded),
		NumAttachments: len(m.atts),
		Attachments:    []metaAtt{},
		MIMEType:       m.mimeType(),
		Headers:        rawHeaderString(m),
		WriterType:     m.writer,
	}
	if m.from != nil {
		p.Sender = &metaAddr{Name: m.from.Name, Address: m.from.Address}
	}
	for i, a := range m.atts {
		att := metaAtt{
			ID: a.id, Name: a.name, Size: int64(len(a.data)),
			MIMEType: a.mimeType, Disposition: a.disposition,
			KeyPackets: g.keyPackets(m, i),
		}
		// The real "Headers" object has no fixed shape: values are strings for
		// some headers and arrays for others. Emit both.
		hdr := map[string]any{"content-disposition": a.disposition}
		if a.contentID != "" {
			hdr["content-id"] = []string{"<" + a.contentID + ">"}
		}
		raw, err := json.Marshal(hdr)
		if err != nil {
			return nil, fmt.Errorf("attachment headers: %w", err)
		}
		att.Headers = raw
		p.Attachments = append(p.Attachments, att)
	}
	return marshal(metaFile{Version: 1, Payload: p})
}

// keyPackets derives a stable fake key packet from the attachment itself, so
// writing the same message into two snapshots gives identical metadata without
// consuming the shared random stream a second time.
func (g *gen) keyPackets(m *message, i int) string {
	return fmt.Sprintf("wcBMA%sAQf/%s", strings.Trim(m.atts[i].id[:24], "=-_"), strings.Trim(m.id[:40], "=-_"))
}

// sanitizeFileName mirrors the export tool's file name clean-up on Unix: drop
// characters that are unsafe in a path, drop empty dot-separated segments, and
// trim surrounding whitespace, dots and dashes.
func sanitizeFileName(name string) string {
	// Order matters and follows the export tool: trim the ends first, then
	// drop characters, then clean each dot-separated segment.
	edge := func(r rune) bool { return unicode.IsSpace(r) || r == '.' || r == '-' }
	name = strings.TrimFunc(name, edge)
	name = strings.Map(func(r rune) rune {
		switch r {
		case ':', 0x7f, '/', '\\', '|', '&', '$', '?', '<', '>', ';', '"':
			return -1
		}
		// The tool also removes every whitespace, control and non-printable
		// character, so "my file.pdf" is stored as "myfile.pdf".
		if r <= 31 || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, name)
	segs := strings.Split(name, ".")
	kept := segs[:0]
	for _, s := range segs {
		if s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, ".")
}

func fakeArmor(data []byte) []byte {
	return []byte("-----BEGIN PGP MESSAGE-----\n\n" + string(base64Wrap(data)) + "-----END PGP MESSAGE-----\n")
}

type writer struct{ files []string }

func (w *writer) file(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	w.files = append(w.files, path)
	return nil
}

func (g *gen) writeParts(w *writer, dir string, m *message) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return fmt.Errorf("create parts directory: %w", err)
	}
	encrypted := m.writer == 2
	body, bodyName := []byte(m.text+m.html), "body.txt"
	if encrypted {
		body, bodyName = fakeArmor(body), "body.pgp"
	}
	if err := w.file(filepath.Join(dir, bodyName), body); err != nil {
		return err
	}
	for _, a := range m.atts {
		name, data := a.id+"_"+a.name, a.data
		if encrypted {
			name += ".pgp"
		}
		name = sanitizeFileName(name)
		if err := w.file(filepath.Join(dir, name), data); err != nil {
			return err
		}
	}
	return nil
}

func (g *gen) writeSnapshot(dir string, newest bool, labels []label, msgs []*message) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create snapshot directory: %w", err)
	}
	// Give every file the time encoded in the directory name, so the tree is
	// reproducible down to mtimes.
	mtime, err := time.ParseInLocation("mail_20060102_150405", filepath.Base(dir), time.UTC)
	if err != nil {
		return fmt.Errorf("parse snapshot name: %w", err)
	}
	w := &writer{}

	lj, err := marshal(metaFile{Version: 1, Payload: labels})
	if err != nil {
		return fmt.Errorf("encode labels: %w", err)
	}
	if err := w.file(filepath.Join(dir, "labels.json"), lj); err != nil {
		return err
	}

	for _, m := range msgs {
		p := m.inOld
		if newest {
			p = m.inNew
		}
		if p == absent {
			continue
		}
		emlPath := filepath.Join(dir, m.id+".eml")
		metaPath := filepath.Join(dir, m.id+".metadata.json")
		if p == emlOnly || p == corrupt || (p == full && m.writer == 0) {
			if err := w.file(emlPath, m.eml); err != nil {
				return err
			}
		}
		if p == emlOnly {
			continue
		}
		meta, err := g.metadataJSON(m)
		if err != nil {
			return fmt.Errorf("encode metadata for %s: %w", m.key, err)
		}
		if p == corrupt {
			// Cut mid-document, as a crash or full disk during export would.
			meta = meta[:len(meta)/2]
		}
		if err := w.file(metaPath, meta); err != nil {
			return err
		}
		if p == full && m.writer != 0 {
			if err := g.writeParts(w, filepath.Join(dir, m.id), m); err != nil {
				return err
			}
		}
	}

	if newest {
		temp := filepath.Join(dir, "temp")
		if err := os.Mkdir(temp, 0o755); err != nil {
			return fmt.Errorf("create temp directory: %w", err)
		}
		for _, m := range msgs {
			if !m.tempOnly {
				continue
			}
			// A complete metadata file inside temp/ is the nasty case: a
			// reader that recurses would load it as a real message.
			meta, err := g.metadataJSON(m)
			if err != nil {
				return fmt.Errorf("encode metadata for %s: %w", m.key, err)
			}
			if err := w.file(filepath.Join(temp, m.id+".metadata.json"), meta); err != nil {
				return err
			}
			if err := w.file(filepath.Join(temp, m.id+".eml"), m.eml[:len(m.eml)/2]); err != nil {
				return err
			}
		}
	}

	for _, f := range w.files {
		if err := os.Chtimes(f, mtime, mtime); err != nil {
			return fmt.Errorf("set mtime of %s: %w", f, err)
		}
	}
	return nil
}
