// Package fixture writes a fake Proton Mail Export Tool folder covering every
// scenario in docs/DESIGN.md section 6. It exists for tests and for trying the
// tool without real mail, so it deliberately does not share code with
// internal/scan: a bug in the reader must not be mirrored by the writer.
package fixture

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Account is the account directory name and the mailbox owner's address.
const Account = "me@example.com"

// Snapshot directory names, oldest first.
const (
	SnapshotOld = "mail_20261201_101500"
	SnapshotNew = "mail_20261208_093000"
)

// Addresses the scenarios are built around. Each "target" address occurs in
// exactly one message, and inside that message only in the place its name says,
// so a search for it tells you precisely which matching path worked.
const (
	AddrMe    = Account
	AddrAlice = "alice@example.org"
	AddrBob   = "bob@example.net"

	// AddrCcOnly is in CCList and the Cc header of KeyCcOnly, nowhere else.
	AddrCcOnly = "carol.cc@example.net"
	// AddrBccOnly is in BCCList of KeyBccOnly only: not in its raw headers and
	// not in its .eml, as for a real sent message.
	AddrBccOnly = "brian.bcc@example.net"
	// AddrForwardedBody is only in the quoted "From:" line of the body of
	// KeyForwardInline (so only inside the .eml, never in metadata).
	AddrForwardedBody = "frank.forwarded@example.org"
	// AddrNested is only in the From header of the message/rfc822 attachment of
	// KeyForwardAttached.
	AddrNested = "nina.nested@example.org"
	// AddrAliasOriginal is only in the sender display name and in the
	// X-Original-To / X-Relay-Original-From headers of KeyAlias.
	AddrAliasOriginal = "oscar.original@example.net"
	// AddrAliasReverse is the reverse alias in the From address of KeyAlias.
	AddrAliasReverse = "ra+q7x2m9@relay.example.org"
	// AddrNewsletter is the sender of KeyNewsletter; it contains KeywordDKIM.
	AddrNewsletter = "vege@example.net"
	// AddrChinese is the sender of KeyChinese.
	AddrChinese = "wang.xiaoming@example.org"
)

// Keywords with a known, single home.
const (
	// KeywordDKIM legitimately matches KeyNewsletter (sender address) and also
	// occurs inside the base64 of the DKIM-Signature header of KeyDKIM, where
	// it must NOT count as a hit.
	KeywordDKIM = "vege"
	// KeywordBody is only in the text/plain body of KeyPlain.
	KeywordBody = "marzipan"
	// KeywordNestedBody is only in the body of the message/rfc822 attachment
	// of KeyForwardAttached.
	KeywordNestedBody = "wisteria"
	// KeywordChineseSubject is only in the RFC 2047 encoded subject of KeyChinese.
	KeywordChineseSubject = "報價單"
	// KeywordChineseName is the RFC 2047 encoded sender name of KeyChinese.
	KeywordChineseName = "王小明"
	// KeywordHTMLBody is only in the visible text/html body of KeyChinese.
	KeywordHTMLBody = "燈塔"
	// KeywordHTMLHidden is only inside <style> and <script> of KeyChinese and
	// must not be indexed.
	KeywordHTMLHidden = "donotindex"
	// KeywordUnassembledBody is only in body.txt of KeyUnassembled.
	KeywordUnassembledBody = "tangerine"
)

// Custom label paths written to labels.json.
const (
	FolderNested = "Work/Clients/Acme" // Type 3, three levels deep
	FolderParent = "Work/Clients"      // Type 3
	FolderTop    = "Work"              // Type 3
	LabelCustom  = "Follow-up"         // Type 1
	LabelOther   = "Receipts"          // Type 1
)

// Attachment names with a known home.
const (
	AttPDF         = "lighthouse-plan.pdf"      // KeyThread2, attachment
	AttInlineImage = "logo.png"                 // KeyThread2, inline
	AttNested      = "Contract renewal.eml"     // KeyForwardAttached, message/rfc822
	AttUnassembled = "Q4: budget & plan?.xlsx"  // KeyUnassembled; needs sanitising on disk
	AttNoKey       = "scan.pdf"                 // KeyNoKey; stored as .pgp
	UnknownLabelID = "bGFiZWwtdGhhdC1pcy1nb25l" // non-numeric ID absent from labels.json, on KeyCustomLabel
)

// Keys of Info.IDs, one per generated message. The comment gives the DESIGN.md
// section 6 scenario number.
const (
	KeyPlain           = "plain"            // 1: single text/plain message
	KeyThread1         = "thread-1"         // 2: conversation, first message
	KeyThread2         = "thread-2"         // 2: reply with PDF attachment and inline image
	KeyThread3         = "thread-3"         // 2: reply to the reply
	KeyCcOnly          = "cc-only"          // 3
	KeyBccOnly         = "bcc-only"         // 4: sent by the account owner
	KeyForwardInline   = "forward-inline"   // 5
	KeyForwardAttached = "forward-attached" // 6
	KeyAlias           = "alias"            // 7
	KeyChinese         = "chinese"          // 8
	KeyNoRefsOriginal  = "norefs-original"  // 9: first message
	KeyNoRefsReply     = "norefs-reply"     // 9: reply without In-Reply-To/References
	KeyUnassembled     = "unassembled"      // 10: WriterType=1, parts directory
	KeyNoKey           = "no-key"           // 11: WriterType=2, parts directory, all .pgp
	KeyMissing         = "missing"          // 12: metadata only
	KeyOrphan          = "orphan"           // 13: .eml only
	KeyBadMetadata     = "bad-metadata"     // 14: truncated metadata JSON next to a valid .eml
	KeyNewOnly1        = "new-only-1"       // 15: only in the newer snapshot
	KeyNewOnly2        = "new-only-2"       // 15: only in the newer snapshot
	KeyOldBetter       = "old-better"       // 15: complete in the old snapshot, metadata-only in the new one
	KeyCustomFolder    = "custom-folder"    // 16: in FolderNested
	KeyCustomLabel     = "custom-label"     // 16: Inbox + LabelCustom + Starred
	KeySpam            = "spam"             // 16
	KeyTrash           = "trash"            // 16
	KeyDraft           = "draft"            // 16: no recipients, no Message-Id
	KeyIllegalSubject  = "illegal-subject"  // 17
	KeyLongSubject     = "long-subject"     // 17
	KeyDKIM            = "dkim"             // 18
	KeyNewsletter      = "newsletter"       // 18: the legitimate KeywordDKIM hit
	KeyTempLeftover    = "temp-leftover"    // 19: exists only under temp/, must never be loaded
)

// Options controls generation.
type Options struct {
	// Seed drives every random choice (message IDs, MIME boundaries, filler
	// bytes). The same seed always yields a byte-identical tree.
	Seed int64
}

// Info describes what Generate wrote, so tests can assert on it.
type Info struct {
	Root       string            // absolute path of the directory passed to Generate
	Account    string            // account directory name, always Account
	AccountDir string            // Root/Account
	Snapshots  []string          // absolute snapshot paths, oldest first
	IDs        map[string]string // scenario key (Key* constants) -> message ID
	LabelIDs   map[string]string // custom label path (Folder*/Label* constants) -> label ID
}

// Generate writes the fake export tree <dir>/<Account>/mail_*/... and reports
// what it contains. It refuses to touch an existing account directory.
func Generate(dir string, opt Options) (*Info, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("fixture: resolve %q: %w", dir, err)
	}
	accountDir := filepath.Join(root, Account)
	if _, err := os.Lstat(accountDir); err == nil {
		return nil, fmt.Errorf("fixture: %s already exists, refusing to overwrite", accountDir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("fixture: check %s: %w", accountDir, err)
	}

	g := newGen(opt.Seed)
	labels := g.labels()
	msgs := g.scenarios(labels)
	for _, m := range msgs {
		if err := g.build(m); err != nil {
			return nil, fmt.Errorf("fixture: build %s: %w", m.key, err)
		}
	}

	info := &Info{
		Root:       root,
		Account:    Account,
		AccountDir: accountDir,
		IDs:        make(map[string]string, len(msgs)),
		LabelIDs:   make(map[string]string, len(labels)),
	}
	for _, m := range msgs {
		info.IDs[m.key] = m.id
	}
	for _, l := range labels {
		info.LabelIDs[l.Path] = l.ID
	}

	for i, name := range []string{SnapshotOld, SnapshotNew} {
		snap := filepath.Join(accountDir, name)
		if err := g.writeSnapshot(snap, i == 1, labels, msgs); err != nil {
			return nil, fmt.Errorf("fixture: write %s: %w", name, err)
		}
		info.Snapshots = append(info.Snapshots, snap)
	}
	return info, nil
}
