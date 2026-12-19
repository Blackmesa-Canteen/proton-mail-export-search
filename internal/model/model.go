// Package model holds the types shared by every other package. It is the
// contract between scan, thread, deep, query, output and the UI: change it only
// with care, because all of them compile against it.
package model

import (
	"sort"
	"strings"
	"time"
)

// Address is one mailbox as stored in a Proton metadata file.
type Address struct {
	Name    string
	Address string
}

// String renders "Name <addr>" or just the address when there is no name.
func (a Address) String() string {
	if a.Name == "" || a.Name == a.Address {
		return a.Address
	}
	return a.Name + " <" + a.Address + ">"
}

// WriterType mirrors MessageWriterType in the export tool: how the message was
// written to disk.
type WriterType int

const (
	WriterBuilt          WriterType = 0 // decrypted and built into <id>.eml
	WriterFailedAssemble WriterType = 1 // <id>/ directory with body.txt|body.pgp and attachments
	WriterNoAddrKey      WriterType = 2 // <id>/ directory, everything still .pgp
)

// State is what we actually found on disk for a message.
type State int

const (
	StateOK          State = iota // <id>.eml exists
	StateUnassembled              // no .eml, but an <id>/ parts directory exists
	StateMissing                  // metadata only: neither .eml nor parts directory
	StateOrphan                   // .eml without a metadata file (fields come from the .eml headers)
)

func (s State) String() string {
	switch s {
	case StateOK:
		return "ok"
	case StateUnassembled:
		return "unassembled"
	case StateMissing:
		return "missing"
	case StateOrphan:
		return "orphan"
	}
	return "unknown"
}

// Attachment is the attachment record from the metadata file. The attachment
// bytes themselves live inside the .eml (or in the parts directory).
type Attachment struct {
	ID          string
	Name        string
	Size        int64
	MIMEType    string
	Disposition string // "attachment" or "inline"
}

// Message is one exported message.
type Message struct {
	// From <id>.metadata.json (Payload).
	ID             string
	AddressID      string
	ExternalID     string
	Subject        string
	Sender         Address
	To, CC, BCC    []Address
	ReplyTo        []Address
	Time           time.Time // Proton server time of the message
	Size           int
	LabelIDs       []string
	Flags          int64
	Unread         bool
	NumAttachments int
	Attachments    []Attachment
	MIMEType       string
	RawHeaders     string // original header block as stored by Proton
	WriterType     WriterType

	// Where it lives on disk. All absolute paths; empty when absent.
	Account      string // account directory name (usually the email address), may be empty
	SnapshotDir  string // the mail_YYYYMMDD_HHMMSS directory
	MetadataPath string
	EMLPath      string
	PartsDir     string
	State        State

	// Resolved from labels.json plus the built-in system label table.
	Folders []string // locations: Inbox, Sent, Trash, Spam, Archive, Drafts, custom folder paths
	Labels  []string // tags: custom labels, Starred

	// Derived.
	Headers  []HeaderField // parsed RawHeaders (set by Prepare)
	Search   SearchFields  // lowercased search blobs (set by Prepare)
	ThreadID string        // set by thread.Build
}

// IsSent reports whether the message was sent from this account.
func (m *Message) IsSent() bool { return m.Flags&(1<<1) != 0 }

// IsDraft reports whether the message is an unsent draft.
func (m *Message) IsDraft() bool { return m.Flags&(1<<0|1<<1) == 0 }

// Header returns the first value of the named header (case-insensitive), or "".
func (m *Message) Header(name string) string {
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// HeaderValues returns every value of the named header (case-insensitive).
func (m *Message) HeaderValues(name string) []string {
	var out []string
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, name) {
			out = append(out, h.Value)
		}
	}
	return out
}

// Recipients returns To, CC and BCC concatenated.
func (m *Message) Recipients() []Address {
	out := make([]Address, 0, len(m.To)+len(m.CC)+len(m.BCC))
	out = append(out, m.To...)
	out = append(out, m.CC...)
	out = append(out, m.BCC...)
	return out
}

// DeepDoc is the result of parsing a message body for deep search. Every field
// is already folded with Fold, so matching is a plain substring test.
type DeepDoc struct {
	Body     string // text/plain and tag-stripped text/html of the top-level message
	Nested   string // headers and text of message/rfc822 parts (forwarded-as-attachment), any depth
	AttNames string // attachment file names found in the MIME tree, one per line
	Err      string // non-empty when the message could not be fully parsed
}

// Thread is a reconstructed conversation.
type Thread struct {
	ID       string     // stable across runs for the same set of messages
	Messages []*Message // ascending by Time
	Related  []string   // IDs of threads that look related (same base subject, overlapping participants)
}

// Subject is the subject of the earliest message.
func (t *Thread) Subject() string {
	if len(t.Messages) == 0 {
		return ""
	}
	return t.Messages[0].Subject
}

// First and Last are the time bounds of the thread.
func (t *Thread) First() time.Time { return t.Messages[0].Time }
func (t *Thread) Last() time.Time  { return t.Messages[len(t.Messages)-1].Time }

// AttachmentCount sums the attachment counts of all messages.
func (t *Thread) AttachmentCount() int {
	n := 0
	for _, m := range t.Messages {
		n += m.NumAttachments
	}
	return n
}

// Participants returns the distinct lowercased addresses seen in the thread
// (senders and recipients), sorted.
func (t *Thread) Participants() []string {
	seen := map[string]bool{}
	for _, m := range t.Messages {
		if m.Sender.Address != "" {
			seen[strings.ToLower(m.Sender.Address)] = true
		}
		for _, a := range m.Recipients() {
			if a.Address != "" {
				seen[strings.ToLower(a.Address)] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// Folders returns the distinct folder names of all messages, sorted.
func (t *Thread) Folders() []string {
	seen := map[string]bool{}
	for _, m := range t.Messages {
		for _, f := range m.Folders {
			seen[f] = true
		}
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}
