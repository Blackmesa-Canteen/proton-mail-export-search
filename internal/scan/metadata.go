package scan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// parseBool reads a boolean the way Proton writes it (0/1) while also
// accepting true/false and null. ok is false for anything else.
//
// This is a plain function rather than a json.Unmarshaler because an error
// returned from an Unmarshaler stops the whole decode, and a garbled flag is
// no reason to lose the rest of the message.
func parseBool(raw json.RawMessage) (value, ok bool) {
	s := string(bytes.Trim(bytes.TrimSpace(raw), `"`))
	switch s {
	case "true":
		return true, true
	case "false", "null", "":
		return false, true
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return false, false
	}
	return n != 0, true
}

type rawAddress struct {
	Name    string
	Address string
}

func (a rawAddress) model() model.Address { return model.Address{Name: a.Name, Address: a.Address} }

type rawPayload struct {
	ID             string
	AddressID      string
	LabelIDs       []string
	ExternalID     string
	Subject        string
	Sender         *rawAddress
	ToList         []rawAddress
	CCList         []rawAddress
	BCCList        []rawAddress
	ReplyTos       []rawAddress
	Flags          int64
	Time           int64
	Size           int
	Unread         json.RawMessage
	NumAttachments int
	Attachments    []struct {
		ID          string
		Name        string
		Size        int64
		MIMEType    string
		Disposition string
		// Headers has no fixed shape; keep it out of the typed decode.
		Headers json.RawMessage
	}
	MIMEType   string
	Headers    string
	WriterType int
}

type rawMetadata struct {
	Version int
	Payload *rawPayload
}

func addresses(in []rawAddress) []model.Address {
	if len(in) == 0 {
		return nil
	}
	out := make([]model.Address, len(in))
	for i, a := range in {
		out[i] = a.model()
	}
	return out
}

// loadMetadata reads <stem>.metadata.json and works out what else exists on
// disk for that message.
func (s *snapshot) loadMetadata(stem string) loaded {
	path := filepath.Join(s.path, stem+metadataSuffix)
	bad := func(detail string) loaded {
		out := loaded{fileIssues: []Issue{{Kind: IssueBadMetadata, Path: path, MessageID: stem, Detail: detail}}}
		// The message itself may be intact: recover what the .eml headers
		// offer instead of losing it over a damaged side file.
		if s.emls[stem] {
			o := s.loadOrphan(stem, "metadata file is unusable")
			out.msg, out.msgIssues = o.msg, o.msgIssues
		}
		return out
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return bad(fmt.Sprintf("cannot read metadata: %v", err))
	}
	var out loaded
	var file rawMetadata
	if err := json.Unmarshal(data, &file); err != nil {
		// encoding/json keeps decoding past a mistyped field, so everything
		// else is still usable. Any other error means the document is broken.
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) || typeErr.Field == "Payload" || file.Payload == nil {
			return bad(fmt.Sprintf("cannot parse metadata: %v", err))
		}
		out.fileIssues = append(out.fileIssues, Issue{Kind: IssueBadMetadata, Path: path, MessageID: stem,
			Detail: fmt.Sprintf("field with unexpected type, loaded without it: %v", err)})
	}
	if file.Payload == nil {
		return bad("metadata has no Payload")
	}
	if file.Version != 1 {
		out.fileIssues = append(out.fileIssues, Issue{Kind: IssueVersion, Path: path, MessageID: stem,
			Detail: fmt.Sprintf("metadata has Version %d, expected 1; parsed on a best-effort basis", file.Version)})
	}

	p := file.Payload
	m := &model.Message{
		ID:             p.ID,
		AddressID:      p.AddressID,
		ExternalID:     p.ExternalID,
		Subject:        p.Subject,
		To:             addresses(p.ToList),
		CC:             addresses(p.CCList),
		BCC:            addresses(p.BCCList),
		ReplyTo:        addresses(p.ReplyTos),
		Size:           p.Size,
		LabelIDs:       p.LabelIDs,
		Flags:          p.Flags,
		NumAttachments: p.NumAttachments,
		MIMEType:       p.MIMEType,
		RawHeaders:     p.Headers,
		WriterType:     model.WriterType(p.WriterType),
		Account:        s.account,
		SnapshotDir:    s.path,
		MetadataPath:   path,
	}
	// The file name is what the .eml and parts directory are keyed on, so it
	// is the safer identity when the payload carries none.
	if m.ID == "" {
		m.ID = stem
	}
	if unread, ok := parseBool(p.Unread); ok {
		m.Unread = unread
	} else {
		out.fileIssues = append(out.fileIssues, Issue{Kind: IssueBadMetadata, Path: path, MessageID: stem,
			Detail: fmt.Sprintf("Unread is not a boolean (%s), treated as read", p.Unread)})
	}
	if p.Sender != nil {
		m.Sender = p.Sender.model()
	}
	if p.Time != 0 {
		m.Time = time.Unix(p.Time, 0)
	}
	for _, a := range p.Attachments {
		m.Attachments = append(m.Attachments, model.Attachment{
			ID: a.ID, Name: a.Name, Size: a.Size, MIMEType: a.MIMEType, Disposition: a.Disposition,
		})
	}
	m.Folders, m.Labels = s.resolve(m.LabelIDs)

	// State describes the disk, not WriterType: the two can disagree after a
	// partial copy, and what matters downstream is what can be read.
	if s.dirs[stem] {
		m.PartsDir = filepath.Join(s.path, stem)
	}
	switch {
	case s.emls[stem]:
		m.EMLPath = filepath.Join(s.path, stem+emlSuffix)
		m.State = model.StateOK
	case m.PartsDir != "":
		m.State = model.StateUnassembled
		out.msgIssues = append(out.msgIssues, Issue{Kind: IssueUnassembled, Path: m.PartsDir, MessageID: m.ID,
			Detail: fmt.Sprintf("no .eml; the export tool left a parts directory (WriterType %d)", p.WriterType)})
		if missing := checkParts(m.PartsDir, m.Attachments); len(missing) > 0 {
			out.msgIssues = append(out.msgIssues, Issue{Kind: IssueIncompleteParts, Path: m.PartsDir, MessageID: m.ID,
				Detail: "missing from the parts directory: " + joinQuoted(missing)})
		}
	default:
		m.State = model.StateMissing
		out.msgIssues = append(out.msgIssues, Issue{Kind: IssueMissingBody, Path: path, MessageID: m.ID,
			Detail: "metadata only: neither an .eml nor a parts directory exists"})
	}
	out.msg = m
	return out
}
