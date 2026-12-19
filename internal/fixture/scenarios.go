package fixture

import (
	"encoding/base64"
	"fmt"
	"math/rand"
	"net/mail"
	"strings"
	"time"
)

const (
	flagReceived int64 = 1 << 0
	flagSent     int64 = 1 << 1
	// flagsReceived/flagsSent carry one extra high bit, as real exports do
	// (the documented example value is 8193), so readers cannot get away with
	// comparing Flags for equality.
	flagsReceived = flagReceived | 1<<13
	flagsSent     = flagSent | 1<<13
)

// presence is what a snapshot holds for a message.
type presence int

const (
	absent   presence = iota
	full              // metadata plus .eml (WriterType 0) or parts directory (1, 2)
	metaOnly          // metadata, nothing else
	emlOnly           // .eml without metadata
	corrupt           // truncated metadata next to a valid .eml
)

type attachment struct {
	id          string
	name        string
	mimeType    string
	disposition string // "attachment" or "inline"
	contentID   string
	data        []byte
}

type message struct {
	key string
	id  string

	from          *mail.Address
	to, cc, bcc   []mail.Address
	replyTo       []mail.Address // metadata ReplyTos
	replyToHeader []mail.Address // explicit Reply-To header, if any
	subject       string
	when          time.Time
	labels        []string
	flags         int64
	unread        bool
	replied       bool
	forwarded     bool
	nullLists     bool // write absent address lists as JSON null instead of []

	msgID      string // without angle brackets; empty = the sender set none
	externalID string
	inReplyTo  string
	refs       []string
	extra      []header // original headers that precede From

	text, html string
	atts       []attachment
	writer     int // WriterType

	inOld, inNew presence
	tempOnly     bool // leftover of an interrupted export, lives under temp/

	eml []byte // built once so both snapshots hold identical bytes
}

func (m *message) mimeType() string {
	if m.html != "" {
		return "text/html"
	}
	return "text/plain"
}

type label struct {
	Path     string
	ID       string
	ParentID string
	Name     string
	Color    string
	Type     int
}

type gen struct {
	rng       *rand.Rand
	addressID string
	seq       int
}

func newGen(seed int64) *gen {
	g := &gen{rng: rand.New(rand.NewSource(seed))}
	g.addressID = g.newID()
	return g
}

func (g *gen) bytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(g.rng.Intn(256))
	}
	return b
}

// newID returns a Proton-style ID: 64 random bytes in base64url, 88 characters
// ending in "==".
func (g *gen) newID() string {
	for {
		id := base64.URLEncoding.EncodeToString(g.bytes(64))
		// IDs end up in headers (X-Pm-Internal-Id, References). One that
		// happened to spell a test keyword would make "must not match"
		// assertions fail for reasons unrelated to the code under test.
		if !strings.Contains(strings.ToLower(id), KeywordDKIM) {
			return id
		}
	}
}

func (g *gen) boundary() string { return fmt.Sprintf("%x", g.bytes(16)) }

func (g *gen) b64(n int) string { return base64.StdEncoding.EncodeToString(g.bytes(n)) }

// messageID builds an RFC 5322 Message-Id local@domain. Hex only, so it can
// never spell a keyword.
func (g *gen) messageID(key, domain string) string {
	g.seq++
	return fmt.Sprintf("%04d.%08x.%s@%s", g.seq, g.rng.Uint32(), key, domain)
}

func (g *gen) labels() []label {
	work, clients, acme := g.newID(), g.newID(), g.newID()
	return []label{
		{Path: FolderTop, ID: work, Name: "Work", Color: "#7272a7", Type: 3},
		{Path: FolderParent, ID: clients, ParentID: work, Name: "Clients", Color: "#8989ac", Type: 3},
		{Path: FolderNested, ID: acme, ParentID: clients, Name: "Acme", Color: "#cf5858", Type: 3},
		{Path: LabelCustom, ID: g.newID(), Name: LabelCustom, Color: "#c26cc7", Type: 1},
		{Path: LabelOther, ID: g.newID(), Name: LabelOther, Color: "#3cbb3a", Type: 1},
	}
}

func at(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
}

// pngPixel is a valid 1x1 transparent PNG.
var pngPixel = mustB64("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")

func mustB64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func (g *gen) fakePDF() []byte {
	// Random filler makes the base64 span several lines, like a real file.
	return []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n% " +
		g.b64(600) + "\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
}

func domainOf(addr string) string { return addr[strings.LastIndexByte(addr, '@')+1:] }

func (g *gen) scenarios(labels []label) []*message {
	me := mail.Address{Name: "Morgan Example", Address: AddrMe}
	alice := mail.Address{Name: "Alice Chen", Address: AddrAlice}
	bob := mail.Address{Name: "Bob Stone", Address: AddrBob}
	labelID := func(path string) string {
		for _, l := range labels {
			if l.Path == path {
				return l.ID
			}
		}
		panic("fixture: unknown label " + path)
	}

	var out []*message
	recv := func(key string, from mail.Address, subject string, when time.Time, text string) *message {
		m := &message{
			key: key, id: g.newID(), from: &from, to: []mail.Address{me},
			replyTo: []mail.Address{from}, subject: subject, when: when,
			labels: []string{"0", "5"}, flags: flagsReceived, text: text,
			inOld: full, inNew: full,
		}
		m.msgID = g.messageID(key, "mail."+domainOf(from.Address))
		m.externalID = m.msgID
		out = append(out, m)
		return m
	}
	sent := func(key string, to []mail.Address, subject string, when time.Time, text string) *message {
		m := &message{
			key: key, id: g.newID(), from: &me, to: to,
			replyTo: []mail.Address{me}, subject: subject, when: when,
			labels: []string{"7", "2", "5"}, flags: flagsSent, text: text,
			inOld: full, inNew: full,
		}
		// Proton assigns its own Message-Id and leaves ExternalID empty.
		m.msgID = g.messageID(key, "example.com")
		out = append(out, m)
		return m
	}

	// 1. Single plain-text message.
	recv(KeyPlain, bob, "Bakery order for Saturday", at(11, 2, 8, 15),
		"Hi Morgan,\n\nThe "+KeywordBody+" cake is ready for pickup on Saturday.\n\nBob\n")

	// 2. Three-message conversation chained by In-Reply-To/References.
	t1 := recv(KeyThread1, alice, "Project Lighthouse kickoff", at(11, 3, 9, 0),
		"Hi Morgan,\n\nCan you send me the plan before Thursday?\n\nAlice\n")
	t1.replied = true
	t2 := sent(KeyThread2, []mail.Address{alice}, "Re: Project Lighthouse kickoff", at(11, 3, 11, 26),
		"Hi Alice,\n\nPlan attached.\n\nMorgan\n")
	t2.html = `<html><body><p>Hi Alice,</p><p>Plan attached.</p>` +
		`<p><img src="cid:logo@example.com" alt="logo"></p><p>Morgan</p></body></html>` + "\n"
	t2.inReplyTo = t1.msgID
	t2.refs = []string{t1.msgID}
	t2.atts = []attachment{
		{id: g.newID(), name: AttInlineImage, mimeType: "image/png", disposition: "inline",
			contentID: "logo@example.com", data: pngPixel},
		{id: g.newID(), name: AttPDF, mimeType: "application/pdf", disposition: "attachment",
			data: g.fakePDF()},
	}
	t3 := recv(KeyThread3, alice, "RE: Project Lighthouse kickoff", at(11, 4, 14, 2),
		"Thanks, this is exactly what I needed.\n\nAlice\n")
	t3.cc = []mail.Address{bob}
	t3.inReplyTo = t2.msgID
	t3.refs = []string{t1.msgID, t2.msgID}
	t3.unread = true

	// 3. Target address only in Cc.
	m := recv(KeyCcOnly, alice, "Budget review notes", at(11, 5, 10, 30),
		"Notes from today's budget review are below.\n\n- travel is over by 4%\n- hardware is fine\n")
	m.cc = []mail.Address{{Name: "Carol Copy", Address: AddrCcOnly}}

	// 4. Target address only in Bcc of a message the account owner sent.
	m = sent(KeyBccOnly, []mail.Address{bob}, "Office move schedule", at(11, 6, 16, 45),
		"Bob,\n\nThe movers come on the 20th. Please label your boxes.\n\nMorgan\n")
	m.bcc = []mail.Address{{Name: "Brian Blind", Address: AddrBccOnly}}

	// 5. Manual forward: target only in the quoted "From:" line of the body.
	m = recv(KeyForwardInline, alice, "Fwd: Venue booking", at(11, 7, 9, 12),
		"Morgan, forwarding this so you have the details.\n\n"+
			"---------- Forwarded message ---------\n"+
			"From: Frank Forwarded <"+AddrForwardedBody+">\n"+
			"Date: Fri, 6 Nov 2026 at 17:40\n"+
			"Subject: Venue booking\n"+
			"To: Alice Chen\n\n"+
			"The hall is booked from 18:00. Deposit is due next week.\n")

	// 6. Forwarded as attachment: target only in the nested message headers.
	m = recv(KeyForwardAttached, bob, "Fwd: Contract renewal", at(11, 8, 13, 5),
		"See the attached message from the supplier.\n\nBob\n")
	nested, err := plainMessage(
		mail.Address{Name: "Nina Nested", Address: AddrNested},
		[]mail.Address{{Name: "Purchasing", Address: "purchasing@example.net"}},
		"Contract renewal", g.messageID("nested", "mail.example.org"), at(11, 7, 18, 30),
		"Hello,\n\nThe renewal terms are unchanged; the "+KeywordNestedBody+" clause stays.\n\nNina\n")
	if err != nil {
		panic(err) // constant input; cannot fail at run time
	}
	m.atts = []attachment{{id: g.newID(), name: AttNested, mimeType: "message/rfc822",
		disposition: "attachment", data: nested}}

	// 7. Alias forwarding: From is a reverse alias; the real sender is only in
	// the display name and in relay headers.
	m = recv(KeyAlias, mail.Address{Name: AddrAliasOriginal + " via Relay", Address: AddrAliasReverse},
		"Your parcel is on its way", at(11, 9, 7, 50),
		"Your order has shipped and should arrive within three working days.\n")
	// Proton copies the sender into ReplyTos; keep the bare address so the
	// original address really is confined to the display name and headers.
	m.replyTo = []mail.Address{{Address: AddrAliasReverse}}
	m.extra = []header{
		{"X-Original-To", AddrAliasOriginal},
		{"X-Relay-Original-From", "Oscar Original <" + AddrAliasOriginal + ">"},
		{"X-Relay-Type", "Forward"},
	}

	// 8. Chinese subject and sender name (RFC 2047), text/html body.
	m = recv(KeyChinese, mail.Address{Name: KeywordChineseName, Address: AddrChinese},
		"關於十二月"+KeywordChineseSubject+"的確認", at(11, 10, 3, 20), "")
	m.html = "<html><head><style>." + KeywordHTMLHidden + " { color: red; }</style>" +
		"<script>var " + KeywordHTMLHidden + " = 1;</script></head>" +
		"<body><p>您好，</p><p>附上<b>" + KeywordHTMLBody + "</b>專案的文件，請於週五前確認。</p><p>謝謝</p></body></html>\n"

	// 9. Reply without In-Reply-To/References: same subject, same people.
	recv(KeyNoRefsOriginal, bob, "Lunch on Friday at the harbour", at(11, 11, 10, 0),
		"Are you free for lunch on Friday?\n\nBob\n")
	sent(KeyNoRefsReply, []mail.Address{bob}, "Re: Lunch on Friday at the harbour", at(11, 11, 10, 40),
		"Yes, noon works for me.\n\nMorgan\n")

	// 10. WriterType=1: assembly failed, parts directory with body.txt.
	m = recv(KeyUnassembled, alice, "Quarterly numbers", at(11, 12, 15, 0),
		"The "+KeywordUnassembledBody+" spreadsheet is attached.\n\nAlice\n")
	m.writer = 1
	m.atts = []attachment{{id: g.newID(), name: AttUnassembled,
		mimeType:    "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		disposition: "attachment", data: g.bytes(300)}}

	// 11. WriterType=2: no address key, everything still encrypted.
	m = recv(KeyNoKey, bob, "Signed lease", at(11, 13, 9, 30), "(encrypted)\n")
	m.writer = 2
	m.inOld = absent
	m.atts = []attachment{{id: g.newID(), name: AttNoKey, mimeType: "application/pdf",
		disposition: "attachment", data: g.bytes(300)}}

	// 12. Metadata only.
	m = recv(KeyMissing, alice, "Parking permit", at(11, 14, 8, 0), "Your permit is ready.\n")
	m.inOld, m.inNew = absent, metaOnly

	// 13. Orphan .eml.
	m = recv(KeyOrphan, bob, "Keys for the storage room", at(11, 15, 17, 25),
		"I left the keys at reception.\n\nBob\n")
	m.cc = []mail.Address{alice}
	m.inOld, m.inNew = absent, emlOnly

	// 14. Corrupt metadata JSON.
	m = recv(KeyBadMetadata, alice, "Printer toner", at(11, 16, 11, 11), "We are out of toner again.\n")
	m.inOld, m.inNew = absent, corrupt

	// 15. Two snapshots: the newer one has two more messages, and one message
	// the old snapshot holds completely has lost its .eml in the new one.
	m = recv(KeyNewOnly1, alice, "Agenda for Monday", at(12, 3, 9, 0), "Agenda attached below.\n\n1. Roadmap\n2. Hiring\n")
	m.inOld = absent
	m = recv(KeyNewOnly2, bob, "Receipt for the projector", at(12, 5, 12, 30), "Receipt is in the shared drive.\n")
	m.inOld = absent
	m = recv(KeyOldBetter, bob, "Fire drill on Wednesday", at(11, 17, 8, 45), "Reminder: fire drill at 10:00.\n")
	m.inNew = metaOnly

	// 16. Custom nested folder, custom label, Spam, Trash, Drafts.
	m = recv(KeyCustomFolder, alice, "Acme onboarding checklist", at(11, 18, 10, 10),
		"Checklist for the new client is ready.\n")
	// "15" is a numeric ID missing from the system table: must be ignored.
	m.labels = []string{labelID(FolderNested), "5", "15"}
	m = recv(KeyCustomLabel, bob, "Invoice 4471 needs approval", at(11, 19, 14, 0),
		"Please approve invoice 4471 by Friday.\n")
	m.labels = []string{"0", "5", "10", labelID(LabelCustom), UnknownLabelID}
	m = recv(KeySpam, mail.Address{Name: "Prize Team", Address: "winner@example.net"},
		"You have won a cruise", at(11, 20, 2, 2), "Click to claim your prize.\n")
	m.labels = []string{"4", "5"}
	m.unread = true
	m = recv(KeyTrash, alice, "Old seating chart", at(11, 21, 9, 9), "Ignore this, it is outdated.\n")
	m.labels = []string{"3", "5"}
	m = sent(KeyDraft, nil, "Holiday plans", at(11, 22, 20, 0), "Thinking about the last week of December...\n")
	m.labels = []string{"8", "1", "5"}
	m.flags = 0
	m.msgID = ""
	m.nullLists = true

	// 17. Subject with characters illegal in file names; very long subject.
	recv(KeyIllegalSubject, bob, `Invoice 2026/12: "final" <v2> | a\b * what?`, at(11, 23, 13, 13),
		"Final version attached to the ticket.\n")
	recv(KeyLongSubject, alice,
		"Minutes of the quarterly planning meeting "+strings.Repeat("以及後續追蹤事項", 20)+" final",
		at(11, 24, 16, 0), "Minutes are in the wiki.\n")

	// 18. DKIM-Signature whose base64 happens to contain a search keyword,
	// next to a message that matches the same keyword legitimately.
	m = recv(KeyDKIM, mail.Address{Name: "Billing", Address: "billing@example.org"},
		"Your November statement", at(11, 25, 6, 0), "Your statement is available online.\n")
	sig := g.b64(96)
	m.extra = []header{{"DKIM-Signature", "v=1; a=rsa-sha256; c=relaxed/relaxed; d=example.org; s=sel2026; " +
		"h=from:to:subject:date:message-id; bh=" + g.b64(32) + "; " +
		"b=" + sig[:40] + " " + sig[40:60] + KeywordDKIM + sig[60:80] + " " + sig[80:]}}
	m = recv(KeyNewsletter, mail.Address{Name: "Weekly Box", Address: AddrNewsletter},
		"Weekly box: what is in season", at(11, 26, 5, 30), "This week: leeks, kale and apples.\n")
	m.replyToHeader = []mail.Address{{Address: "no-reply@example.net"}}
	m.replyTo = m.replyToHeader
	m.extra = []header{{"List-Unsubscribe", "<https://example.net/unsubscribe?u=1001>"}}
	m.labels = []string{"6", "5"}

	// 19. Leftover of an interrupted export under temp/.
	m = recv(KeyTempLeftover, bob, "Half-written message", at(12, 7, 23, 59), "This one never finished exporting.\n")
	m.inOld, m.inNew = absent, absent
	m.tempOnly = true

	return out
}

func (g *gen) build(m *message) error {
	if m.writer != 0 {
		return nil // no .eml was ever assembled for these
	}
	eml, err := g.buildEML(m)
	if err != nil {
		return err
	}
	m.eml = eml
	return nil
}
