package fixture

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

func generate(t *testing.T, seed int64) *Info {
	t.Helper()
	info, err := Generate(t.TempDir(), Options{Seed: seed})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return info
}

// tree maps every path under root (relative) to its content; directories map
// to nil.
func tree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			out[rel] = nil
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

// part is one leaf of a parsed MIME tree, with its content decoded.
type part struct {
	mediaType string
	params    map[string]string
	filename  string
	data      []byte
}

func decodeBody(t *testing.T, cte string, r io.Reader) []byte {
	t.Helper()
	switch strings.ToLower(cte) {
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("decode %s body: %v", cte, err)
	}
	return data
}

func walkMIME(t *testing.T, contentType, cte, disposition string, body io.Reader, out *[]part) {
	t.Helper()
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("parse Content-Type %q: %v", contentType, err)
	}
	if strings.HasPrefix(mt, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			// NextRawPart: we decode transfer encodings ourselves.
			p, err := mr.NextRawPart()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatalf("next part of %s: %v", mt, err)
			}
			walkMIME(t, p.Header.Get("Content-Type"), p.Header.Get("Content-Transfer-Encoding"),
				p.Header.Get("Content-Disposition"), p, out)
		}
	}
	pt := part{mediaType: mt, params: params, data: decodeBody(t, cte, body)}
	if disposition != "" {
		_, dp, err := mime.ParseMediaType(disposition)
		if err != nil {
			t.Fatalf("parse Content-Disposition %q: %v", disposition, err)
		}
		pt.filename = dp["filename"]
	}
	*out = append(*out, pt)
}

func parseEML(t *testing.T, data []byte) (*mail.Message, []part) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	var parts []part
	walkMIME(t, msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"),
		msg.Header.Get("Content-Disposition"), msg.Body, &parts)
	return msg, parts
}

func readEML(t *testing.T, info *Info, snap int, key string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(info.Snapshots[snap], info.IDs[key]+".eml"))
	if err != nil {
		t.Fatalf("read .eml of %s: %v", key, err)
	}
	return data
}

type payload struct {
	ID          string
	LabelIDs    []string
	ExternalID  string
	Subject     string
	Sender      *metaAddr
	ToList      []metaAddr
	CCList      []metaAddr
	BCCList     []metaAddr
	ReplyTos    []metaAddr
	Flags       int64
	Unread      json.RawMessage
	IsReplied   json.RawMessage
	Attachments []struct {
		ID, Name string
		Headers  json.RawMessage
	}
	Headers    string
	WriterType int
}

func readMeta(t *testing.T, info *Info, snap int, key string) (payload, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(info.Snapshots[snap], info.IDs[key]+".metadata.json"))
	if err != nil {
		t.Fatalf("read metadata of %s: %v", key, err)
	}
	var f struct {
		Version int
		Payload payload
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("metadata of %s: %v", key, err)
	}
	if f.Version != 1 {
		t.Errorf("metadata of %s: Version = %d, want 1", key, f.Version)
	}
	return f.Payload, raw
}

func TestDeterministic(t *testing.T) {
	a, b, c := generate(t, 7), generate(t, 7), generate(t, 8)
	ta, tb := tree(t, a.Root), tree(t, b.Root)
	if len(ta) != len(tb) {
		t.Fatalf("same seed gave %d and %d entries", len(ta), len(tb))
	}
	for path, data := range ta {
		other, ok := tb[path]
		if !ok {
			t.Errorf("%s missing from second run", path)
		} else if !bytes.Equal(data, other) {
			t.Errorf("%s differs between runs with the same seed", path)
		}
	}
	if a.IDs[KeyPlain] == c.IDs[KeyPlain] {
		t.Error("different seeds produced the same message ID")
	}
	for i := range a.Snapshots {
		fa, err := os.Stat(filepath.Join(a.Snapshots[i], "labels.json"))
		if err != nil {
			t.Fatal(err)
		}
		fb, err := os.Stat(filepath.Join(b.Snapshots[i], "labels.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !fa.ModTime().Equal(fb.ModTime()) {
			t.Errorf("snapshot %d: mtimes differ between runs", i)
		}
	}
}

func TestRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(dir, Options{}); err != nil {
		t.Fatalf("first Generate: %v", err)
	}
	if _, err := Generate(dir, Options{}); err == nil {
		t.Fatal("second Generate into the same directory succeeded, want an error")
	}
}

func TestInfo(t *testing.T) {
	info := generate(t, 1)
	if !filepath.IsAbs(info.Root) {
		t.Errorf("Root %q is not absolute", info.Root)
	}
	if info.AccountDir != filepath.Join(info.Root, Account) {
		t.Errorf("AccountDir = %q", info.AccountDir)
	}
	want := []string{filepath.Join(info.AccountDir, SnapshotOld), filepath.Join(info.AccountDir, SnapshotNew)}
	if strings.Join(info.Snapshots, "|") != strings.Join(want, "|") {
		t.Errorf("Snapshots = %v, want %v", info.Snapshots, want)
	}
	keys := []string{
		KeyPlain, KeyThread1, KeyThread2, KeyThread3, KeyCcOnly, KeyBccOnly, KeyForwardInline,
		KeyForwardAttached, KeyAlias, KeyChinese, KeyNoRefsOriginal, KeyNoRefsReply, KeyUnassembled,
		KeyNoKey, KeyMissing, KeyOrphan, KeyBadMetadata, KeyNewOnly1, KeyNewOnly2, KeyOldBetter,
		KeyCustomFolder, KeyCustomLabel, KeySpam, KeyTrash, KeyDraft, KeyIllegalSubject,
		KeyLongSubject, KeyDKIM, KeyNewsletter, KeyTempLeftover,
	}
	if len(info.IDs) != len(keys) {
		t.Errorf("len(IDs) = %d, want %d", len(info.IDs), len(keys))
	}
	seen := map[string]string{}
	for _, k := range keys {
		id := info.IDs[k]
		if len(id) != 88 || !strings.HasSuffix(id, "==") {
			t.Errorf("IDs[%q] = %q: want 88 characters ending in ==", k, id)
		}
		if _, err := base64.URLEncoding.DecodeString(id); err != nil {
			t.Errorf("IDs[%q] is not base64url: %v", k, err)
		}
		if prev, dup := seen[id]; dup {
			t.Errorf("IDs[%q] and IDs[%q] are the same", k, prev)
		}
		seen[id] = k
	}
	for _, p := range []string{FolderTop, FolderParent, FolderNested, LabelCustom, LabelOther} {
		if info.LabelIDs[p] == "" {
			t.Errorf("LabelIDs[%q] is empty", p)
		}
	}
}

// TestLayout pins down which files each scenario leaves in each snapshot.
func TestLayout(t *testing.T) {
	info := generate(t, 1)
	const (
		eml = 1 << iota
		meta
		parts
	)
	tests := []struct {
		key      string
		old, new int
	}{
		{KeyPlain, eml | meta, eml | meta},
		{KeyThread2, eml | meta, eml | meta},
		{KeyUnassembled, meta | parts, meta | parts},
		{KeyNoKey, 0, meta | parts},
		{KeyMissing, 0, meta},
		{KeyOrphan, 0, eml},
		{KeyBadMetadata, 0, eml | meta},
		{KeyNewOnly1, 0, eml | meta},
		{KeyNewOnly2, 0, eml | meta},
		{KeyOldBetter, eml | meta, meta},
		{KeyTempLeftover, 0, 0},
	}
	exists := func(p string) bool {
		_, err := os.Lstat(p)
		return err == nil
	}
	for _, tc := range tests {
		for i, want := range []int{tc.old, tc.new} {
			base := filepath.Join(info.Snapshots[i], info.IDs[tc.key])
			got := 0
			if exists(base + ".eml") {
				got |= eml
			}
			if exists(base + ".metadata.json") {
				got |= meta
			}
			if exists(base) {
				got |= parts
			}
			if got != want {
				t.Errorf("%s in snapshot %d: files = %03b, want %03b (eml=1, meta=2, parts=4)", tc.key, i, got, want)
			}
		}
	}

	temp := filepath.Join(info.Snapshots[1], "temp")
	entries, err := os.ReadDir(temp)
	if err != nil {
		t.Fatalf("temp directory: %v", err)
	}
	if len(entries) == 0 {
		t.Error("temp directory is empty, want leftovers")
	}
	if exists(filepath.Join(info.Snapshots[0], "temp")) {
		t.Error("old snapshot has a temp directory")
	}

	// Scenario 15: most messages are in both snapshots, the new one has more.
	count := func(dir string) int {
		ms, _ := filepath.Glob(filepath.Join(dir, "*.metadata.json"))
		return len(ms)
	}
	if o, n := count(info.Snapshots[0]), count(info.Snapshots[1]); o < 20 || n <= o {
		t.Errorf("metadata files: old %d, new %d; want old >= 20 and new > old", o, n)
	}
}

func TestMetadataFormat(t *testing.T) {
	info := generate(t, 1)
	for i, snap := range info.Snapshots {
		files, err := filepath.Glob(filepath.Join(snap, "*.metadata.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			id := strings.TrimSuffix(filepath.Base(f), ".metadata.json")
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Version int
				Payload map[string]json.RawMessage
			}
			err = json.Unmarshal(raw, &doc)
			if id == info.IDs[KeyBadMetadata] {
				if err == nil {
					t.Errorf("snapshot %d: bad-metadata parsed as valid JSON", i)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", f, err)
				continue
			}
			if doc.Version != 1 {
				t.Errorf("%s: Version = %d", f, doc.Version)
			}
			if got := string(doc.Payload["ID"]); got != `"`+id+`"` {
				t.Errorf("%s: Payload.ID = %s", f, got)
			}
			for _, k := range []string{"Unread", "IsReplied", "IsRepliedAll", "IsForwarded"} {
				if v := string(doc.Payload[k]); v != "0" && v != "1" {
					t.Errorf("%s: %s = %s, want 0 or 1", f, k, v)
				}
			}
			var headers string
			if err := json.Unmarshal(doc.Payload["Headers"], &headers); err != nil {
				t.Errorf("%s: Headers is not a string: %v", f, err)
			}
			if !strings.Contains(headers, "\r\n") || strings.Contains(strings.ReplaceAll(headers, "\r\n", ""), "\n") {
				t.Errorf("%s: Headers must be joined with CRLF only", f)
			}
			if strings.Contains(headers, "X-Pm-") || strings.Contains(headers, "protonmail.internalid") {
				t.Errorf("%s: Headers carries Bridge additions; those belong only in the .eml", f)
			}
		}

		raw, err := os.ReadFile(filepath.Join(snap, "labels.json"))
		if err != nil {
			t.Fatal(err)
		}
		var labels struct {
			Version int
			Payload []struct {
				Path, ID, ParentID, Name, Color string
				Type                            int
			}
		}
		if err := json.Unmarshal(raw, &labels); err != nil {
			t.Fatalf("labels.json: %v", err)
		}
		if labels.Version != 1 || len(labels.Payload) != 5 {
			t.Errorf("labels.json: Version %d, %d labels", labels.Version, len(labels.Payload))
		}
		byPath := map[string]int{}
		for _, l := range labels.Payload {
			byPath[l.Path] = l.Type
			if l.ID != info.LabelIDs[l.Path] {
				t.Errorf("label %q: ID does not match Info.LabelIDs", l.Path)
			}
		}
		if byPath[FolderNested] != 3 || byPath[LabelCustom] != 1 {
			t.Errorf("label types = %v", byPath)
		}
	}

	// Sender and absent lists: [] normally, null for the draft.
	_, raw := readMeta(t, info, 1, KeyDraft)
	if !bytes.Contains(raw, []byte(`"ToList":null`)) {
		t.Error("draft: want ToList null")
	}
	_, raw = readMeta(t, info, 1, KeyPlain)
	if !bytes.Contains(raw, []byte(`"CCList":[]`)) {
		t.Error("plain: want CCList []")
	}
}

func TestEMLsParse(t *testing.T) {
	info := generate(t, 1)
	idToKey := map[string]string{}
	for k, id := range info.IDs {
		idToKey[id] = k
	}
	total := 0
	for _, snap := range info.Snapshots {
		files, err := filepath.Glob(filepath.Join(snap, "*.eml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			total++
			id := strings.TrimSuffix(filepath.Base(f), ".eml")
			key := idToKey[id]
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			t.Run(key, func(t *testing.T) {
				for _, line := range bytes.Split(data, []byte("\r\n")) {
					if bytes.ContainsAny(line, "\r\n") {
						t.Fatalf("bare CR or LF in line %q", line)
					}
					if len(line) > 998 {
						t.Fatalf("line of %d bytes exceeds the RFC 5322 limit", len(line))
					}
				}
				msg, parts := parseEML(t, data)
				if got := msg.Header.Get("X-Pm-Internal-Id"); got != id {
					t.Errorf("X-Pm-Internal-Id = %q", got)
				}
				if msg.Header.Get("X-Pm-Date") == "" {
					t.Error("no X-Pm-Date")
				}
				if _, err := msg.Header.Date(); err != nil {
					t.Errorf("Date: %v", err)
				}
				if refs := msg.Header.Get("References"); !strings.HasSuffix(refs, "<"+id+"@protonmail.internalid>") {
					t.Errorf("References = %q, want internal ID last", refs)
				}
				if msg.Header.Get("Message-Id") == "" {
					t.Error("no Message-Id")
				}
				if key != KeyDraft {
					if _, err := msg.Header.AddressList("From"); err != nil {
						t.Errorf("From: %v", err)
					}
				}
				if len(parts) == 0 {
					t.Error("no MIME leaf parts")
				}
			})
		}
	}
	if total < 40 {
		t.Errorf("only %d .eml files checked", total)
	}
}

func TestThreadScenario(t *testing.T) {
	info := generate(t, 1)
	msgID := func(key string) string {
		msg, _ := parseEML(t, readEML(t, info, 1, key))
		return msg.Header.Get("Message-Id")
	}
	id1, id2 := msgID(KeyThread1), msgID(KeyThread2)

	msg2, parts := parseEML(t, readEML(t, info, 1, KeyThread2))
	if got := msg2.Header.Get("In-Reply-To"); got != id1 {
		t.Errorf("thread-2 In-Reply-To = %q, want %q", got, id1)
	}
	ct, _, _ := mime.ParseMediaType(msg2.Header.Get("Content-Type"))
	if ct != "multipart/mixed" {
		t.Errorf("thread-2 Content-Type = %q, want multipart/mixed", ct)
	}
	types := map[string]part{}
	for _, p := range parts {
		types[p.mediaType] = p
	}
	for _, want := range []string{"text/plain", "text/html", "image/png", "application/pdf"} {
		if _, ok := types[want]; !ok {
			t.Errorf("thread-2 has no %s part", want)
		}
	}
	if p := types["application/pdf"]; p.filename != AttPDF || !bytes.HasPrefix(p.data, []byte("%PDF-")) {
		t.Errorf("pdf part: filename %q, %d bytes", p.filename, len(p.data))
	}
	if p := types["image/png"]; !bytes.Equal(p.data, pngPixel) {
		t.Error("inline image does not decode to the original bytes")
	}

	msg3, _ := parseEML(t, readEML(t, info, 1, KeyThread3))
	if got := msg3.Header.Get("In-Reply-To"); got != id2 {
		t.Errorf("thread-3 In-Reply-To = %q, want %q", got, id2)
	}
	refs := msg3.Header.Get("References")
	if !strings.Contains(refs, id1) || !strings.Contains(refs, id2) {
		t.Errorf("thread-3 References = %q", refs)
	}

	meta, _ := readMeta(t, info, 1, KeyThread2)
	if len(meta.Attachments) != 2 || meta.Flags&2 == 0 {
		t.Errorf("thread-2 metadata: %d attachments, flags %d", len(meta.Attachments), meta.Flags)
	}

	// Scenario 9: the reply must carry no link to the original.
	reply, _ := readMeta(t, info, 1, KeyNoRefsReply)
	if strings.Contains(reply.Headers, "In-Reply-To") || strings.Contains(reply.Headers, "References") {
		t.Error("norefs-reply has threading headers in metadata")
	}
	replyMsg, _ := parseEML(t, readEML(t, info, 1, KeyNoRefsReply))
	if replyMsg.Header.Get("In-Reply-To") != "" ||
		replyMsg.Header.Get("References") != "<"+info.IDs[KeyNoRefsReply]+"@protonmail.internalid>" {
		t.Error("norefs-reply .eml links to another message")
	}
}

// TestTargetsAreIsolated checks that every target address and keyword lives
// only where its documentation says, across the whole tree.
func TestTargetsAreIsolated(t *testing.T) {
	info := generate(t, 1)
	files := tree(t, info.Root)

	// owners returns the scenario keys whose files contain needle, split by
	// file kind.
	type where struct{ meta, eml, parts bool }
	find := func(needle string) map[string]*where {
		out := map[string]*where{}
		for path, data := range files {
			if data == nil || !bytes.Contains(data, []byte(needle)) {
				continue
			}
			key := "?" + path
			for k, id := range info.IDs {
				if strings.Contains(path, id) {
					key = k
				}
			}
			w := out[key]
			if w == nil {
				w = &where{}
				out[key] = w
			}
			switch {
			case strings.HasSuffix(path, ".metadata.json"):
				w.meta = true
			case strings.HasSuffix(path, ".eml"):
				w.eml = true
			default:
				w.parts = true
			}
		}
		return out
	}

	tests := []struct {
		needle string
		key    string
		want   where
	}{
		{AddrCcOnly, KeyCcOnly, where{meta: true, eml: true}},
		{AddrBccOnly, KeyBccOnly, where{meta: true}},
		{AddrForwardedBody, KeyForwardInline, where{eml: true}},
		{AddrNested, KeyForwardAttached, where{eml: true}},
		{AddrAliasOriginal, KeyAlias, where{meta: true, eml: true}},
		{KeywordBody, KeyPlain, where{eml: true}},
		{KeywordNestedBody, KeyForwardAttached, where{eml: true}},
		{KeywordUnassembledBody, KeyUnassembled, where{parts: true}},
		{KeywordHTMLHidden, KeyChinese, where{eml: true}},
	}
	for _, tc := range tests {
		got := find(tc.needle)
		if len(got) != 1 || got[tc.key] == nil {
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			t.Errorf("%q found in %v, want only %s", tc.needle, keys, tc.key)
			continue
		}
		if *got[tc.key] != tc.want {
			t.Errorf("%q in %s: found in %+v, want %+v", tc.needle, tc.key, *got[tc.key], tc.want)
		}
	}

	cc, _ := readMeta(t, info, 1, KeyCcOnly)
	if len(cc.CCList) != 1 || cc.CCList[0].Address != AddrCcOnly {
		t.Errorf("cc-only CCList = %v", cc.CCList)
	}
	bcc, _ := readMeta(t, info, 1, KeyBccOnly)
	if len(bcc.BCCList) != 1 || bcc.BCCList[0].Address != AddrBccOnly || strings.Contains(bcc.Headers, AddrBccOnly) {
		t.Errorf("bcc-only: BCCList = %v, or the address leaked into Headers", bcc.BCCList)
	}
	alias, _ := readMeta(t, info, 1, KeyAlias)
	if alias.Sender == nil || !strings.Contains(alias.Sender.Name, AddrAliasOriginal) ||
		alias.Sender.Address != AddrAliasReverse || strings.Contains(alias.Sender.Address, AddrAliasOriginal) {
		t.Errorf("alias Sender = %+v", alias.Sender)
	}
	if !strings.Contains(alias.Headers, "X-Original-To: "+AddrAliasOriginal) {
		t.Error("alias: no X-Original-To header with the original address")
	}
	for _, a := range alias.ReplyTos {
		if strings.Contains(a.Name+a.Address, AddrAliasOriginal) {
			t.Error("alias: original address leaked into ReplyTos")
		}
	}

	// Forward-as-attachment: a real, separately parseable message/rfc822.
	_, parts := parseEML(t, readEML(t, info, 1, KeyForwardAttached))
	var nested *part
	for i := range parts {
		if parts[i].mediaType == "message/rfc822" {
			nested = &parts[i]
		}
	}
	if nested == nil {
		t.Fatal("forward-attached has no message/rfc822 part")
	}
	inner, innerParts := parseEML(t, nested.data)
	from, err := inner.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Address != AddrNested {
		t.Errorf("nested From = %v, %v", from, err)
	}
	if len(innerParts) != 1 || !bytes.Contains(innerParts[0].data, []byte(KeywordNestedBody)) {
		t.Error("nested body does not contain KeywordNestedBody")
	}

	// Forwarded inline: the address survives quoted-printable decoding in a
	// "From:" line of the body.
	_, parts = parseEML(t, readEML(t, info, 1, KeyForwardInline))
	if !bytes.Contains(parts[0].data, []byte("From: Frank Forwarded <"+AddrForwardedBody+">")) {
		t.Error("forward-inline body lacks the quoted From line")
	}
}

func TestChineseScenario(t *testing.T) {
	info := generate(t, 1)
	data := readEML(t, info, 1, KeyChinese)
	if bytes.Contains(data, []byte(KeywordChineseSubject)) || bytes.Contains(data, []byte(KeywordChineseName)) {
		t.Error("raw .eml contains unencoded Chinese; headers must be RFC 2047 and the body quoted-printable")
	}
	if !bytes.Contains(data, []byte("=?UTF-8?b?")) && !bytes.Contains(data, []byte("=?UTF-8?B?")) {
		t.Error("no RFC 2047 encoded word in the .eml")
	}
	msg, parts := parseEML(t, data)
	dec := new(mime.WordDecoder)
	subject, err := dec.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || !strings.Contains(subject, KeywordChineseSubject) {
		t.Errorf("decoded Subject = %q, %v", subject, err)
	}
	from, err := msg.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != KeywordChineseName || from[0].Address != AddrChinese {
		t.Errorf("From = %v, %v", from, err)
	}
	if len(parts) != 1 || parts[0].mediaType != "text/html" || !bytes.Contains(parts[0].data, []byte(KeywordHTMLBody)) {
		t.Errorf("want a single text/html part containing %q", KeywordHTMLBody)
	}

	meta, _ := readMeta(t, info, 1, KeyChinese)
	if !strings.Contains(meta.Subject, KeywordChineseSubject) || meta.Sender.Name != KeywordChineseName {
		t.Errorf("metadata Subject %q, Sender %+v", meta.Subject, meta.Sender)
	}
	// The raw header string must round-trip through the shared parser.
	m := model.Message{RawHeaders: meta.Headers}
	m.Prepare()
	if got := m.Header("Subject"); got != meta.Subject {
		t.Errorf("model header Subject = %q, want %q", got, meta.Subject)
	}
}

func TestSubjectsRoundTrip(t *testing.T) {
	info := generate(t, 1)
	for _, key := range []string{KeyIllegalSubject, KeyLongSubject, KeyPlain} {
		meta, _ := readMeta(t, info, 1, key)
		m := model.Message{RawHeaders: meta.Headers}
		m.Prepare()
		if got := m.Header("Subject"); got != meta.Subject {
			t.Errorf("%s: folded header decodes to %q, want %q", key, got, meta.Subject)
		}
	}
	long, _ := readMeta(t, info, 1, KeyLongSubject)
	if len(long.Subject) < 300 {
		t.Errorf("long subject is only %d bytes", len(long.Subject))
	}
	illegal, _ := readMeta(t, info, 1, KeyIllegalSubject)
	for _, c := range `/\:*?"<>|` {
		if !strings.ContainsRune(illegal.Subject, c) {
			t.Errorf("illegal subject lacks %q", c)
		}
	}
}

func TestDKIMScenario(t *testing.T) {
	info := generate(t, 1)
	meta, _ := readMeta(t, info, 1, KeyDKIM)
	if !strings.Contains(meta.Headers, "DKIM-Signature:") || !strings.Contains(strings.ToLower(meta.Headers), KeywordDKIM) {
		t.Fatal("dkim message: signature header does not contain the keyword")
	}
	m := model.Message{ID: meta.ID, Subject: meta.Subject, RawHeaders: meta.Headers}
	m.Prepare()
	if strings.Contains(m.Search.Headers, KeywordDKIM) || strings.Contains(m.Search.Subject, KeywordDKIM) {
		t.Error("keyword is visible outside the signature blob, so the scenario proves nothing")
	}
	if strings.Contains(strings.ToLower(meta.ID), KeywordDKIM) {
		t.Error("message ID spells the keyword")
	}
	nl, _ := readMeta(t, info, 1, KeyNewsletter)
	if nl.Sender == nil || !strings.Contains(nl.Sender.Address, KeywordDKIM) {
		t.Error("newsletter sender should contain the keyword")
	}
}

func TestPartsDirectories(t *testing.T) {
	info := generate(t, 1)
	names := func(key string) []string {
		entries, err := os.ReadDir(filepath.Join(info.Snapshots[1], info.IDs[key]))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}

	meta, _ := readMeta(t, info, 1, KeyUnassembled)
	if meta.WriterType != 1 || len(meta.Attachments) != 1 {
		t.Fatalf("unassembled: WriterType %d, %d attachments", meta.WriterType, len(meta.Attachments))
	}
	got := names(KeyUnassembled)
	wantAtt := sanitizeFileName(meta.Attachments[0].ID + "_" + AttUnassembled)
	if !strings.HasSuffix(wantAtt, "_Q4budgetplan.xlsx") {
		t.Errorf("sanitised attachment name = %q", wantAtt)
	}
	sort.Strings(got)
	want := []string{wantAtt, "body.txt"}
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("unassembled parts = %v, want %v", got, want)
	}

	meta, _ = readMeta(t, info, 1, KeyNoKey)
	if meta.WriterType != 2 {
		t.Errorf("no-key: WriterType %d", meta.WriterType)
	}
	got = names(KeyNoKey)
	if len(got) != 2 {
		t.Errorf("no-key parts = %v", got)
	}
	for _, n := range got {
		if !strings.HasSuffix(n, ".pgp") {
			t.Errorf("no-key: %q is not .pgp", n)
		}
	}
}

func TestSanitizeFileName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"report.pdf", "report.pdf"},
		{"  --report.pdf.. ", "report.pdf"},
		{"a..b...c", "a.b.c"},
		{`a/b\c|d&e$f?g<h>i;j"k:l`, "abcdefghijkl"},
		{"x\x00y\x7fz", "xyz"},
		{"...", ""},
	}
	for _, tc := range tests {
		if got := sanitizeFileName(tc.in); got != tc.want {
			t.Errorf("sanitizeFileName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestReservedDomainsOnly guards against a real address slipping into the
// generated mail.
func TestReservedDomainsOnly(t *testing.T) {
	info := generate(t, 1)
	re := regexp.MustCompile(`[A-Za-z0-9._%+=-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)`)
	for path, data := range tree(t, info.Root) {
		if !strings.HasSuffix(path, ".eml") && !strings.HasSuffix(path, ".metadata.json") {
			continue
		}
		for _, m := range re.FindAllSubmatch(data, -1) {
			dom := strings.ToLower(string(m[1]))
			ok := dom == "protonmail.internalid"
			for _, reserved := range []string{"example.com", "example.org", "example.net"} {
				if dom == reserved || strings.HasSuffix(dom, "."+reserved) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s: address %q is outside the reserved domains", path, m[0])
			}
		}
	}
}

func TestSystemFolderScenarios(t *testing.T) {
	info := generate(t, 1)
	has := func(ids []string, id string) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	tests := []struct{ key, label string }{
		{KeySpam, "4"},
		{KeyTrash, "3"},
		{KeyDraft, "8"},
		{KeyCustomFolder, info.LabelIDs[FolderNested]},
		{KeyCustomLabel, info.LabelIDs[LabelCustom]},
		{KeyCustomLabel, "10"},
		{KeyCustomLabel, UnknownLabelID},
	}
	for _, tc := range tests {
		meta, _ := readMeta(t, info, 1, tc.key)
		if !has(meta.LabelIDs, tc.label) {
			t.Errorf("%s: LabelIDs %v lacks %q", tc.key, meta.LabelIDs, tc.label)
		}
	}
	draft, _ := readMeta(t, info, 1, KeyDraft)
	if draft.Flags&3 != 0 {
		t.Errorf("draft flags = %d, want neither received nor sent", draft.Flags)
	}
}
