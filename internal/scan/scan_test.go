package scan

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/fixture"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

func genFixture(t *testing.T) *fixture.Info {
	t.Helper()
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 42})
	if err != nil {
		t.Fatalf("fixture.Generate: %v", err)
	}
	return info
}

func load(t *testing.T, root string) *Result {
	t.Helper()
	res, err := Load(context.Background(), root, Options{})
	if err != nil {
		t.Fatalf("Load(%s): %v", root, err)
	}
	return res
}

func byID(res *Result) map[string]*model.Message {
	out := make(map[string]*model.Message, len(res.Messages))
	for _, m := range res.Messages {
		out[m.ID] = m
	}
	return out
}

func countIssues(res *Result) map[IssueKind]int {
	out := map[IssueKind]int{}
	for _, is := range res.Issues {
		out[is.Kind]++
	}
	return out
}

func issuesOf(res *Result, kind IssueKind) []Issue {
	var out []Issue
	for _, is := range res.Issues {
		if is.Kind == kind {
			out = append(out, is)
		}
	}
	return out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// metaJSON is a minimal valid metadata file; extra is spliced into Payload.
func metaJSON(id, extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"Version":1,"Payload":{"ID":%q,"Subject":"subject of %s","Time":1790000000,"LabelIDs":["0","5"]%s}}`, id, id, extra)
}

const minimalEML = "From: Dana <dana@example.org>\r\nTo: me@example.com\r\nSubject: hand-written\r\n" +
	"Date: Mon, 02 Nov 2026 10:00:00 +0000\r\nMessage-Id: <hand@example.org>\r\n\r\nbody\r\n"

func TestDiscover(t *testing.T) {
	info := genFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	write(t, filepath.Join(home, "exports", "mail_20260101_000000", "x.metadata.json"), "{}")

	renamed := filepath.Join(t.TempDir(), "my backup")
	write(t, filepath.Join(renamed, "a.metadata.json"), "{}")

	emptySnap := filepath.Join(t.TempDir(), "mail_20260102_030405")
	if err := os.MkdirAll(emptySnap, 0o755); err != nil {
		t.Fatal(err)
	}

	tooDeep := t.TempDir()
	write(t, filepath.Join(tooDeep, "a", "b", "mail_20260101_000000", "x.metadata.json"), "{}")

	nearMiss := t.TempDir()
	write(t, filepath.Join(nearMiss, "mail_2026_0101", "readme.txt"), "x")
	write(t, filepath.Join(nearMiss, "mail_20260101_000000"), "a file, not a directory")

	file := filepath.Join(t.TempDir(), "file.txt")
	write(t, file, "x")

	tests := []struct {
		name    string
		root    string
		want    []string
		wantErr string
	}{
		{name: "export root", root: info.Root, want: info.Snapshots},
		{name: "account directory", root: info.AccountDir, want: info.Snapshots},
		{name: "snapshot directory", root: info.Snapshots[1], want: info.Snapshots[1:]},
		{name: "trailing slash", root: info.Snapshots[0] + "/", want: info.Snapshots[:1]},
		{name: "tilde", root: "~/exports", want: []string{filepath.Join(home, "exports", "mail_20260101_000000")}},
		{name: "renamed snapshot with metadata", root: renamed, want: []string{renamed}},
		{name: "empty directory with a snapshot name", root: emptySnap, want: []string{emptySnap}},
		{name: "three levels down is too deep", root: tooDeep, wantErr: "no Proton Mail export found"},
		{name: "near-miss names", root: nearMiss, wantErr: "no Proton Mail export found"},
		{name: "empty directory", root: t.TempDir(), wantErr: "no Proton Mail export found"},
		{name: "not a directory", root: file, wantErr: "not a directory"},
		{name: "does not exist", root: filepath.Join(t.TempDir(), "nope"), wantErr: "no such file"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Discover(tc.root)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Discover: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
			for _, p := range got {
				if !filepath.IsAbs(p) {
					t.Errorf("%q is not absolute", p)
				}
			}
		})
	}

	t.Run("relative path", func(t *testing.T) {
		t.Chdir(info.AccountDir)
		got, err := Discover(".")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || !filepath.IsAbs(got[0]) || filepath.Base(got[0]) != fixture.SnapshotOld {
			t.Errorf("got %v", got)
		}
	})
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(context.Background(), t.TempDir(), Options{}); err == nil {
		t.Error("Load of an empty directory succeeded")
	}
	if _, err := Load(context.Background(), filepath.Join(t.TempDir(), "nope"), Options{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load of a missing directory: err = %v, want fs.ErrNotExist", err)
	}
}

// TestLoadFromEachLevel checks that the three entry points see the same mail.
func TestLoadFromEachLevel(t *testing.T) {
	info := genFixture(t)
	tests := []struct {
		name      string
		root      string
		snapshots int
		messages  int
		dups      int
	}{
		{"export root", info.Root, 2, len(info.IDs) - 1, 23},
		{"account directory", info.AccountDir, 2, len(info.IDs) - 1, 23},
		{"old snapshot", info.Snapshots[0], 1, 23, 0},
		{"new snapshot", info.Snapshots[1], 1, len(info.IDs) - 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := load(t, tc.root)
			if res.Root != tc.root {
				t.Errorf("Root = %q, want %q", res.Root, tc.root)
			}
			if len(res.Snapshots) != tc.snapshots || len(res.Messages) != tc.messages || res.Duplicates != tc.dups {
				t.Errorf("snapshots %d, messages %d, duplicates %d; want %d, %d, %d",
					len(res.Snapshots), len(res.Messages), res.Duplicates, tc.snapshots, tc.messages, tc.dups)
			}
			for _, s := range res.Snapshots {
				if s.Account != fixture.Account {
					t.Errorf("snapshot %s: Account = %q", s.Name, s.Account)
				}
			}
			for _, m := range res.Messages {
				if m.Account != fixture.Account {
					t.Errorf("message %s: Account = %q", m.ID, m.Account)
				}
			}
		})
	}
}

func TestLoadFixture(t *testing.T) {
	info := genFixture(t)
	res := load(t, info.Root)
	msgs := byID(res)

	t.Run("snapshots", func(t *testing.T) {
		if len(res.Snapshots) != 2 {
			t.Fatalf("got %d snapshots", len(res.Snapshots))
		}
		wantTimes := []time.Time{
			time.Date(2026, 12, 1, 10, 15, 0, 0, time.Local),
			time.Date(2026, 12, 8, 9, 30, 0, 0, time.Local),
		}
		wantCount := []int{23, len(info.IDs) - 1}
		for i, s := range res.Snapshots {
			if s.Path != info.Snapshots[i] || s.Name != filepath.Base(info.Snapshots[i]) {
				t.Errorf("snapshot %d: Path %q, Name %q", i, s.Path, s.Name)
			}
			if !s.Time.Equal(wantTimes[i]) || s.Time.Location() != time.Local {
				t.Errorf("snapshot %d: Time = %v, want %v local", i, s.Time, wantTimes[i])
			}
			if s.Messages != wantCount[i] {
				t.Errorf("snapshot %d: Messages = %d, want %d", i, s.Messages, wantCount[i])
			}
		}
	})

	t.Run("order", func(t *testing.T) {
		if !sort.SliceIsSorted(res.Messages, func(i, j int) bool {
			return res.Messages[i].Time.After(res.Messages[j].Time)
		}) {
			t.Error("Messages are not in descending Time order")
		}
		if res.Messages[0].ID != info.IDs[fixture.KeyNewOnly2] {
			t.Errorf("newest message is %q, want new-only-2", res.Messages[0].Subject)
		}
	})

	t.Run("temp is ignored", func(t *testing.T) {
		if m := msgs[info.IDs[fixture.KeyTempLeftover]]; m != nil {
			t.Errorf("message under temp/ was loaded: %+v", m)
		}
		for _, is := range res.Issues {
			if strings.Contains(is.Path, string(filepath.Separator)+"temp"+string(filepath.Separator)) {
				t.Errorf("issue raised for a file under temp/: %+v", is)
			}
		}
	})

	t.Run("states and paths", func(t *testing.T) {
		const oldSnap, newSnap = 0, 1
		tests := []struct {
			key   string
			state model.State
			snap  int
			eml   bool
			meta  bool
			parts bool
		}{
			{fixture.KeyPlain, model.StateOK, newSnap, true, true, false},
			{fixture.KeyThread2, model.StateOK, newSnap, true, true, false},
			{fixture.KeyNewOnly1, model.StateOK, newSnap, true, true, false},
			{fixture.KeyOldBetter, model.StateOK, oldSnap, true, true, false},
			{fixture.KeyUnassembled, model.StateUnassembled, newSnap, false, true, true},
			{fixture.KeyNoKey, model.StateUnassembled, newSnap, false, true, true},
			{fixture.KeyMissing, model.StateMissing, newSnap, false, true, false},
			{fixture.KeyOrphan, model.StateOrphan, newSnap, true, false, false},
			{fixture.KeyBadMetadata, model.StateOrphan, newSnap, true, false, false},
		}
		for _, tc := range tests {
			id := info.IDs[tc.key]
			m := msgs[id]
			if m == nil {
				t.Errorf("%s: not loaded", tc.key)
				continue
			}
			dir := info.Snapshots[tc.snap]
			if m.State != tc.state {
				t.Errorf("%s: State = %v, want %v", tc.key, m.State, tc.state)
			}
			if m.SnapshotDir != dir {
				t.Errorf("%s: SnapshotDir = %q, want %q", tc.key, m.SnapshotDir, dir)
			}
			want := func(present bool, p string) string {
				if present {
					return p
				}
				return ""
			}
			if w := want(tc.eml, filepath.Join(dir, id+".eml")); m.EMLPath != w {
				t.Errorf("%s: EMLPath = %q, want %q", tc.key, m.EMLPath, w)
			}
			if w := want(tc.meta, filepath.Join(dir, id+".metadata.json")); m.MetadataPath != w {
				t.Errorf("%s: MetadataPath = %q, want %q", tc.key, m.MetadataPath, w)
			}
			if w := want(tc.parts, filepath.Join(dir, id)); m.PartsDir != w {
				t.Errorf("%s: PartsDir = %q, want %q", tc.key, m.PartsDir, w)
			}
		}
		ok := 0
		for _, m := range res.Messages {
			if m.State == model.StateOK {
				ok++
			}
		}
		if want := len(res.Messages) - 5; ok != want {
			t.Errorf("%d messages are StateOK, want %d", ok, want)
		}
	})

	t.Run("issues", func(t *testing.T) {
		want := map[IssueKind]int{
			IssueBadMetadata: 1,
			IssueOrphanEML:   2, // the orphan, and the .eml recovered next to the corrupt metadata
			IssueMissingBody: 1, // not old-better: its complete copy won
			IssueUnassembled: 2,
		}
		if got := countIssues(res); !reflect.DeepEqual(got, want) {
			t.Errorf("issue counts = %v, want %v\n%+v", got, want, res.Issues)
		}
		expect := map[IssueKind][]string{
			IssueBadMetadata: {fixture.KeyBadMetadata},
			IssueOrphanEML:   {fixture.KeyBadMetadata, fixture.KeyOrphan},
			IssueMissingBody: {fixture.KeyMissing},
			IssueUnassembled: {fixture.KeyNoKey, fixture.KeyUnassembled},
		}
		for kind, keys := range expect {
			var got []string
			for _, is := range issuesOf(res, kind) {
				if is.Path == "" || is.Detail == "" {
					t.Errorf("%v issue lacks Path or Detail: %+v", kind, is)
				}
				for _, k := range keys {
					if is.MessageID == info.IDs[k] {
						got = append(got, k)
					}
				}
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, keys) {
				t.Errorf("%v issues are for %v, want %v", kind, got, keys)
			}
		}
	})

	t.Run("metadata fields", func(t *testing.T) {
		m := msgs[info.IDs[fixture.KeyThread2]]
		if m.Sender.Address != fixture.AddrMe || len(m.To) != 1 || m.To[0].Address != fixture.AddrAlice {
			t.Errorf("thread-2: Sender %v, To %v", m.Sender, m.To)
		}
		if !m.IsSent() || m.IsDraft() || m.Unread {
			t.Errorf("thread-2: flags %d, unread %v", m.Flags, m.Unread)
		}
		if m.NumAttachments != 2 || len(m.Attachments) != 2 ||
			m.Attachments[0].Name != fixture.AttInlineImage || m.Attachments[0].Disposition != "inline" ||
			m.Attachments[1].Name != fixture.AttPDF || m.Attachments[1].MIMEType != "application/pdf" ||
			m.Attachments[1].Size == 0 || m.Attachments[1].ID == "" {
			t.Errorf("thread-2 attachments: %+v", m.Attachments)
		}
		if want := time.Date(2026, 11, 3, 11, 26, 0, 0, time.UTC); !m.Time.Equal(want) {
			t.Errorf("thread-2: Time = %v, want %v", m.Time, want)
		}
		if m.MIMEType != "text/html" || m.Size == 0 || m.AddressID == "" || m.WriterType != model.WriterBuilt {
			t.Errorf("thread-2: MIMEType %q, Size %d, AddressID %q, WriterType %d", m.MIMEType, m.Size, m.AddressID, m.WriterType)
		}
		if got := m.Header("In-Reply-To"); !strings.Contains(got, "thread-1@") {
			t.Errorf("thread-2: In-Reply-To = %q; Prepare did not run or headers are wrong", got)
		}

		if m := msgs[info.IDs[fixture.KeyThread3]]; !m.Unread || m.IsSent() || len(m.CC) != 1 {
			t.Errorf("thread-3: unread %v, flags %d, CC %v", m.Unread, m.Flags, m.CC)
		}
		if m := msgs[info.IDs[fixture.KeyThread1]]; m.ExternalID == "" || m.ExternalID != strings.Trim(m.Header("Message-Id"), "<>") {
			t.Errorf("thread-1: ExternalID %q, Message-Id %q", m.ExternalID, m.Header("Message-Id"))
		}
		if m := msgs[info.IDs[fixture.KeyBccOnly]]; len(m.BCC) != 1 || m.BCC[0].Address != fixture.AddrBccOnly ||
			!strings.Contains(m.Search.BCC, fixture.AddrBccOnly) || strings.Contains(m.Search.Headers, fixture.AddrBccOnly) {
			t.Errorf("bcc-only: BCC %v, Search.BCC %q", m.BCC, m.Search.BCC)
		}
		if m := msgs[info.IDs[fixture.KeyCcOnly]]; !strings.Contains(m.Search.CC, fixture.AddrCcOnly) || strings.Contains(m.Search.To, fixture.AddrCcOnly) {
			t.Errorf("cc-only: Search.CC %q", m.Search.CC)
		}
		if m := msgs[info.IDs[fixture.KeyAlias]]; !strings.Contains(m.Search.From, fixture.AddrAliasOriginal) ||
			m.Header("X-Original-To") != fixture.AddrAliasOriginal || m.Sender.Address != fixture.AddrAliasReverse {
			t.Errorf("alias: Sender %v, X-Original-To %q", m.Sender, m.Header("X-Original-To"))
		}
		if m := msgs[info.IDs[fixture.KeyChinese]]; m.Sender.Name != fixture.KeywordChineseName ||
			!strings.Contains(m.Subject, fixture.KeywordChineseSubject) || !strings.Contains(m.Header("Subject"), fixture.KeywordChineseSubject) {
			t.Errorf("chinese: Sender %v, Subject %q, header %q", m.Sender, m.Subject, m.Header("Subject"))
		}
		if m := msgs[info.IDs[fixture.KeyDraft]]; !m.IsDraft() || m.To != nil || m.CC != nil || m.Sender.Address != fixture.AddrMe {
			t.Errorf("draft: flags %d, To %v, Sender %v", m.Flags, m.To, m.Sender)
		}
		if m := msgs[info.IDs[fixture.KeyDKIM]]; strings.Contains(m.Search.Headers, fixture.KeywordDKIM) || m.Header("DKIM-Signature") == "" {
			t.Errorf("dkim: keyword leaked into Search.Headers, or the header was lost")
		}
		if m := msgs[info.IDs[fixture.KeyUnassembled]]; m.WriterType != model.WriterFailedAssemble {
			t.Errorf("unassembled: WriterType = %d", m.WriterType)
		}
		if m := msgs[info.IDs[fixture.KeyNoKey]]; m.WriterType != model.WriterNoAddrKey {
			t.Errorf("no-key: WriterType = %d", m.WriterType)
		}
	})

	t.Run("orphan fields", func(t *testing.T) {
		m := msgs[info.IDs[fixture.KeyOrphan]]
		if m.Subject != "Keys for the storage room" {
			t.Errorf("Subject = %q", m.Subject)
		}
		if m.Sender != (model.Address{Name: "Bob Stone", Address: fixture.AddrBob}) {
			t.Errorf("Sender = %+v", m.Sender)
		}
		if len(m.To) != 1 || m.To[0].Address != fixture.AddrMe || len(m.CC) != 1 || m.CC[0].Address != fixture.AddrAlice {
			t.Errorf("To %v, CC %v", m.To, m.CC)
		}
		if want := time.Date(2026, 11, 15, 17, 25, 0, 0, time.UTC); !m.Time.Equal(want) {
			t.Errorf("Time = %v, want %v", m.Time, want)
		}
		if m.IsSent() || m.IsDraft() {
			t.Errorf("Flags = %d, want received", m.Flags)
		}
		if m.Size == 0 || m.MIMEType != "text/plain" {
			t.Errorf("Size %d, MIMEType %q", m.Size, m.MIMEType)
		}
		if m.Header("X-Pm-Internal-Id") != m.ID || m.Search.Subject != "keys for the storage room" ||
			!strings.Contains(m.Search.From, fixture.AddrBob) {
			t.Errorf("Prepare did not index the .eml headers: %+v", m.Search)
		}
		if m.Folders != nil || m.Labels != nil {
			t.Errorf("orphan has Folders %v, Labels %v", m.Folders, m.Labels)
		}
		// The body must not leak into RawHeaders.
		if strings.Contains(m.RawHeaders, "reception") {
			t.Error("RawHeaders contains body text")
		}
	})
}

func TestFoldersAndLabels(t *testing.T) {
	info := genFixture(t)
	msgs := byID(load(t, info.Root))
	tests := []struct {
		key     string
		folders []string
		labels  []string
	}{
		{fixture.KeyPlain, []string{"Inbox"}, nil},
		{fixture.KeyThread2, []string{"Sent"}, nil},
		{fixture.KeyNewsletter, []string{"Archive"}, nil},
		{fixture.KeySpam, []string{"Spam"}, nil},
		{fixture.KeyTrash, []string{"Trash"}, nil},
		{fixture.KeyDraft, []string{"Drafts"}, nil},
		// Nested custom folder; "5" and the unknown numeric "15" are ignored.
		{fixture.KeyCustomFolder, []string{fixture.FolderNested}, nil},
		// Starred and a custom label; the unknown opaque ID is ignored.
		{fixture.KeyCustomLabel, []string{"Inbox"}, []string{"Starred", fixture.LabelCustom}},
		{fixture.KeyMissing, []string{"Inbox"}, nil},
		{fixture.KeyUnassembled, []string{"Inbox"}, nil},
	}
	for _, tc := range tests {
		m := msgs[info.IDs[tc.key]]
		if !reflect.DeepEqual(m.Folders, tc.folders) || !reflect.DeepEqual(m.Labels, tc.labels) {
			t.Errorf("%s: Folders %v, Labels %v; want %v, %v (LabelIDs %v)",
				tc.key, m.Folders, m.Labels, tc.folders, tc.labels, m.LabelIDs)
		}
	}
}

func TestResolveLabels(t *testing.T) {
	snap := filepath.Join(t.TempDir(), "me@example.com", "mail_20260101_000000")
	write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[
		{"Path":"Work/Clients","ID":"fold==","ParentID":"p==","Name":"Clients","Color":"#fff","Type":3},
		{"Path":["Projects","2026","Q4"],"ID":"arr==","Name":"Q4","Type":3},
		{"Path":"","ID":"nopath==","Name":"Fallback","Type":1},
		{"Path":"Tag","ID":"tag==","Name":"Tag","Type":1},
		{"Path":"Contacts","ID":"group==","Name":"Contacts","Type":2},
		{"Path":"NoID","ID":"","Name":"NoID","Type":1}
	]}`)
	tests := []struct {
		name    string
		ids     string
		folders []string
		labels  []string
	}{
		{"every system folder", `["0","3","4","6","7","8","9","12"]`,
			[]string{"Inbox", "Trash", "Spam", "Archive", "Sent", "Drafts", "Outbox", "Scheduled"}, nil},
		{"starred is a label", `["10"]`, nil, []string{"Starred"}},
		{"ignored system views", `["1","2","5","15","99"]`, nil, nil},
		{"unknown opaque id", `["gone=="]`, nil, nil},
		{"custom folder path", `["fold==","5"]`, []string{"Work/Clients"}, nil},
		{"path as array", `["arr=="]`, []string{"Projects/2026/Q4"}, nil},
		{"empty path falls back to name", `["nopath=="]`, nil, []string{"Fallback"}},
		{"other label types ignored", `["group=="]`, nil, nil},
		{"mixed, order kept, duplicates dropped", `["tag==","0","fold==","10","0","tag=="]`,
			[]string{"Inbox", "Work/Clients"}, []string{"Tag", "Starred"}},
		{"none", `[]`, nil, nil},
		{"null", `null`, nil, nil},
	}
	for i, tc := range tests {
		write(t, filepath.Join(snap, fmt.Sprintf("m%02d.metadata.json", i)),
			fmt.Sprintf(`{"Version":1,"Payload":{"ID":"m%02d","Time":1790000000,"LabelIDs":%s}}`, i, tc.ids))
	}
	msgs := byID(load(t, snap))
	for i, tc := range tests {
		m := msgs[fmt.Sprintf("m%02d", i)]
		if m == nil {
			t.Errorf("%s: not loaded", tc.name)
			continue
		}
		if !reflect.DeepEqual(m.Folders, tc.folders) || !reflect.DeepEqual(m.Labels, tc.labels) {
			t.Errorf("%s: Folders %v, Labels %v; want %v, %v", tc.name, m.Folders, m.Labels, tc.folders, tc.labels)
		}
	}
}

func TestMetadataVariants(t *testing.T) {
	type check func(t *testing.T, m *model.Message)
	tests := []struct {
		name   string
		json   string
		kinds  []IssueKind // file-level issue kinds expected, besides IssueMissingBody
		loaded bool
		check  check
	}{
		{
			name:   "booleans as 0/1",
			json:   metaJSON("a", `"Unread":1,"IsReplied":0,"IsRepliedAll":1,"IsForwarded":0`),
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, true) },
		},
		{
			name:   "booleans as true/false",
			json:   metaJSON("a", `"Unread":true,"IsReplied":false,"IsRepliedAll":true,"IsForwarded":false`),
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, true) },
		},
		{
			name:   "unread 0",
			json:   metaJSON("a", `"Unread":0`),
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, false) },
		},
		{
			name:   "unread false",
			json:   metaJSON("a", `"Unread":false`),
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, false) },
		},
		{
			name:   "unread null",
			json:   metaJSON("a", `"Unread":null`),
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, false) },
		},
		{
			name:   "null sender and lists",
			json:   metaJSON("a", `"Sender":null,"ToList":null,"CCList":null,"BCCList":null,"ReplyTos":null,"Attachments":null`),
			loaded: true,
			check: func(t *testing.T, m *model.Message) {
				if m.Sender != (model.Address{}) || m.To != nil || m.CC != nil || m.BCC != nil || m.ReplyTo != nil || m.Attachments != nil {
					t.Errorf("want zero Sender and nil lists, got %+v", m)
				}
				if m.Search.From != "" || m.Search.To != "" {
					t.Errorf("Search = %+v", m.Search)
				}
			},
		},
		{
			name: "attachment headers of any shape",
			json: metaJSON("a", `"NumAttachments":3,"Attachments":[`+
				`{"ID":"1","Name":"a.pdf","Size":10,"MIMEType":"application/pdf","Disposition":"attachment","Headers":{"k":"v","l":["a","b"]}},`+
				`{"ID":"2","Name":"b.png","Headers":[]},`+
				`{"ID":"3","Name":"c.txt","Headers":null,"KeyPackets":"x","Signature":null}]`),
			loaded: true,
			check: func(t *testing.T, m *model.Message) {
				if len(m.Attachments) != 3 || m.Attachments[0].Size != 10 || m.Attachments[2].Name != "c.txt" ||
					m.Search.AttNames != "a.pdf\nb.png\nc.txt" {
					t.Errorf("Attachments = %+v, AttNames %q", m.Attachments, m.Search.AttNames)
				}
			},
		},
		{
			name:   "payload without ID takes the file name",
			json:   `{"Version":1,"Payload":{"Subject":"x"}}`,
			loaded: true,
			check: func(t *testing.T, m *model.Message) {
				if !m.Time.IsZero() {
					t.Errorf("Time = %v, want zero when the metadata has none", m.Time)
				}
			},
		},
		{
			name:   "version 2 is reported and still parsed",
			json:   strings.Replace(metaJSON("a", `"Unread":1`), `"Version":1`, `"Version":2`, 1),
			kinds:  []IssueKind{IssueVersion},
			loaded: true,
			check:  func(t *testing.T, m *model.Message) { wantUnread(t, m, true) },
		},
		{
			name:   "missing version",
			json:   `{"Payload":{"ID":"a"}}`,
			kinds:  []IssueKind{IssueVersion},
			loaded: true,
		},
		{
			name:   "mistyped field keeps the rest",
			json:   metaJSON("a", `"Size":"big","Unread":1`),
			kinds:  []IssueKind{IssueBadMetadata},
			loaded: true,
			check: func(t *testing.T, m *model.Message) {
				wantUnread(t, m, true)
				if m.Subject != "subject of a" {
					t.Errorf("Subject = %q", m.Subject)
				}
			},
		},
		{
			name:   "mistyped boolean keeps the rest",
			json:   metaJSON("a", `"Unread":"maybe","Size":7`),
			kinds:  []IssueKind{IssueBadMetadata},
			loaded: true,
			check: func(t *testing.T, m *model.Message) {
				if m.Size != 7 {
					t.Errorf("Size = %d, want 7", m.Size)
				}
			},
		},
		{name: "truncated", json: metaJSON("a", "")[:40], kinds: []IssueKind{IssueBadMetadata}},
		{name: "empty file", json: "", kinds: []IssueKind{IssueBadMetadata}},
		{name: "not an object", json: `[1,2,3]`, kinds: []IssueKind{IssueBadMetadata}},
		{name: "no payload", json: `{"Version":1}`, kinds: []IssueKind{IssueBadMetadata}},
		{name: "null payload", json: `{"Version":1,"Payload":null}`, kinds: []IssueKind{IssueBadMetadata}},
		{name: "payload of the wrong type", json: `{"Version":1,"Payload":"x"}`, kinds: []IssueKind{IssueBadMetadata}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := filepath.Join(t.TempDir(), "mail_20260101_000000")
			write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[]}`)
			write(t, filepath.Join(snap, "a.metadata.json"), tc.json)
			// A healthy neighbour proves one bad file does not stop the load.
			write(t, filepath.Join(snap, "good.metadata.json"), metaJSON("good", ""))
			write(t, filepath.Join(snap, "good.eml"), minimalEML)

			res := load(t, snap)
			msgs := byID(res)
			if msgs["good"] == nil || msgs["good"].State != model.StateOK {
				t.Fatal("the healthy neighbour was not loaded")
			}
			var kinds []IssueKind
			for _, is := range res.Issues {
				if is.Kind == IssueMissingBody {
					continue
				}
				kinds = append(kinds, is.Kind)
				if is.Path != filepath.Join(snap, "a.metadata.json") || is.MessageID != "a" || is.Detail == "" {
					t.Errorf("issue = %+v", is)
				}
			}
			if !reflect.DeepEqual(kinds, tc.kinds) {
				t.Errorf("issue kinds = %v, want %v (%+v)", kinds, tc.kinds, res.Issues)
			}
			m := msgs["a"]
			if (m != nil) != tc.loaded {
				t.Fatalf("loaded = %v, want %v", m != nil, tc.loaded)
			}
			if m != nil {
				if m.State != model.StateMissing || len(issuesOf(res, IssueMissingBody)) != 1 {
					t.Errorf("State = %v with %d missing-body issues", m.State, len(issuesOf(res, IssueMissingBody)))
				}
				if tc.check != nil {
					tc.check(t, m)
				}
			}
		})
	}
}

func wantUnread(t *testing.T, m *model.Message, want bool) {
	t.Helper()
	if m.Unread != want {
		t.Errorf("Unread = %v, want %v", m.Unread, want)
	}
}

func TestLabelsFileProblems(t *testing.T) {
	tests := []struct {
		name    string
		labels  *string // nil = no labels.json
		kind    IssueKind
		folders []string
	}{
		{"missing", nil, IssueNoLabels, []string{"Inbox"}},
		{"not json", ptr("{oops"), IssueNoLabels, []string{"Inbox"}},
		{"wrong shape", ptr(`{"Version":1,"Payload":{"a":1}}`), IssueNoLabels, []string{"Inbox"}},
		{"other version still used", ptr(`{"Version":3,"Payload":[{"Path":"F","ID":"f==","Name":"F","Type":3}]}`),
			IssueVersion, []string{"Inbox", "F"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := filepath.Join(t.TempDir(), "mail_20260101_000000")
			if tc.labels != nil {
				write(t, filepath.Join(snap, "labels.json"), *tc.labels)
			}
			write(t, filepath.Join(snap, "a.metadata.json"), `{"Version":1,"Payload":{"ID":"a","LabelIDs":["0","f=="]}}`)
			write(t, filepath.Join(snap, "a.eml"), minimalEML)
			res := load(t, snap)
			if len(res.Issues) != 1 || res.Issues[0].Kind != tc.kind || res.Issues[0].Path != filepath.Join(snap, "labels.json") {
				t.Errorf("issues = %+v, want one %v on labels.json", res.Issues, tc.kind)
			}
			// System folders must resolve even without labels.json.
			if len(res.Messages) != 1 || !reflect.DeepEqual(res.Messages[0].Folders, tc.folders) {
				t.Errorf("Folders = %v, want %v", res.Messages[0].Folders, tc.folders)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func TestPartsCompleteness(t *testing.T) {
	const att = `"WriterType":1,"NumAttachments":2,"Attachments":[` +
		`{"ID":"att1==","Name":"Q4: budget & plan?.xlsx"},{"ID":"-att2==","Name":"..notes.txt"}]`
	tests := []struct {
		name    string
		files   []string
		missing []string // substrings expected in the issue detail; nil = complete
	}{
		{"complete, decrypted", []string{"body.txt", "att1==_Q4 budget  plan.xlsx", "att2==_notes.txt"}, nil},
		{"complete, encrypted", []string{"body.pgp", "att1==_Q4 budget  plan.xlsx.pgp", "att2==_notes.txt.pgp"}, nil},
		{"name sanitised differently but ID prefix matches", []string{"body.txt", "att1==_Q4_budget_plan.xlsx", "att2==_notes.txt"}, nil},
		{"no body", []string{"att1==_Q4 budget  plan.xlsx", "att2==_notes.txt"}, []string{`"body"`}},
		{"one attachment gone", []string{"body.txt", "att2==_notes.txt"}, []string{"Q4: budget & plan?.xlsx"}},
		{"only the body", []string{"body.txt"}, []string{"Q4: budget", "..notes.txt"}},
		{"empty directory", nil, []string{`"body"`, "Q4: budget", "..notes.txt"}},
		{"unrelated files do not count", []string{"body.txt", "other==_Q4 budget  plan.xlsx", "att2==.txt"}, []string{"Q4: budget", "..notes.txt"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := filepath.Join(t.TempDir(), "mail_20260101_000000")
			write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[]}`)
			write(t, filepath.Join(snap, "a.metadata.json"), metaJSON("a", att))
			if err := os.MkdirAll(filepath.Join(snap, "a"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, f := range tc.files {
				write(t, filepath.Join(snap, "a", f), "x")
			}
			res := load(t, snap)
			if m := byID(res)["a"]; m == nil || m.State != model.StateUnassembled || m.PartsDir != filepath.Join(snap, "a") {
				t.Fatalf("message = %+v", m)
			}
			if n := len(issuesOf(res, IssueUnassembled)); n != 1 {
				t.Errorf("%d unassembled issues, want 1", n)
			}
			incomplete := issuesOf(res, IssueIncompleteParts)
			if tc.missing == nil {
				if len(incomplete) != 0 {
					t.Errorf("unexpected issue: %+v", incomplete)
				}
				return
			}
			if len(incomplete) != 1 {
				t.Fatalf("%d incomplete-parts issues, want 1", len(incomplete))
			}
			is := incomplete[0]
			if is.Path != filepath.Join(snap, "a") || is.MessageID != "a" {
				t.Errorf("issue = %+v", is)
			}
			for _, want := range tc.missing {
				if !strings.Contains(is.Detail, want) {
					t.Errorf("Detail %q does not mention %q", is.Detail, want)
				}
			}
		})
	}
}

// TestFixturePartsBecomeIncomplete removes real files written by the fixture,
// which names them with its own copy of the sanitiser.
func TestFixturePartsBecomeIncomplete(t *testing.T) {
	for _, key := range []string{fixture.KeyUnassembled, fixture.KeyNoKey} {
		for _, victim := range []string{"body", "attachment"} {
			t.Run(key+"/"+victim, func(t *testing.T) {
				info := genFixture(t)
				id := info.IDs[key]
				dir := filepath.Join(info.Snapshots[1], id)
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				removed := 0
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), "body.") == (victim == "body") {
						if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
							t.Fatal(err)
						}
						removed++
					}
				}
				if removed != 1 {
					t.Fatalf("removed %d files, want 1", removed)
				}
				// Only the new snapshot, so the intact old copy cannot win.
				res := load(t, info.Snapshots[1])
				incomplete := issuesOf(res, IssueIncompleteParts)
				if len(incomplete) != 1 || incomplete[0].MessageID != id {
					t.Fatalf("incomplete-parts issues = %+v", incomplete)
				}
			})
		}
	}
}

func TestDedup(t *testing.T) {
	type shape int
	const (
		none shape = iota
		ok
		unassembled
		orphan
		missing
	)
	put := func(t *testing.T, snap string, s shape) {
		write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[]}`)
		switch s {
		case ok:
			write(t, filepath.Join(snap, "dup.metadata.json"), metaJSON("dup", ""))
			write(t, filepath.Join(snap, "dup.eml"), minimalEML)
		case unassembled:
			write(t, filepath.Join(snap, "dup.metadata.json"), metaJSON("dup", `"WriterType":1`))
			write(t, filepath.Join(snap, "dup", "body.txt"), "body")
		case orphan:
			write(t, filepath.Join(snap, "dup.eml"), minimalEML)
		case missing:
			write(t, filepath.Join(snap, "dup.metadata.json"), metaJSON("dup", ""))
		}
	}
	tests := []struct {
		name      string
		old, new  shape
		wantState model.State
		wantNew   bool
		kinds     map[IssueKind]int
	}{
		{"same state: newer wins (ok)", ok, ok, model.StateOK, true, map[IssueKind]int{}},
		{"same state: newer wins (missing)", missing, missing, model.StateMissing, true, map[IssueKind]int{IssueMissingBody: 1}},
		{"same state: newer wins (orphan)", orphan, orphan, model.StateOrphan, true, map[IssueKind]int{IssueOrphanEML: 1}},
		{"same state: newer wins (unassembled)", unassembled, unassembled, model.StateUnassembled, true, map[IssueKind]int{IssueUnassembled: 1}},
		{"ok beats newer unassembled", ok, unassembled, model.StateOK, false, map[IssueKind]int{}},
		{"ok beats newer orphan", ok, orphan, model.StateOK, false, map[IssueKind]int{}},
		{"ok beats newer missing", ok, missing, model.StateOK, false, map[IssueKind]int{}},
		{"newer ok beats unassembled", unassembled, ok, model.StateOK, true, map[IssueKind]int{}},
		{"unassembled beats newer orphan", unassembled, orphan, model.StateUnassembled, false, map[IssueKind]int{IssueUnassembled: 1}},
		{"unassembled beats newer missing", unassembled, missing, model.StateUnassembled, false, map[IssueKind]int{IssueUnassembled: 1}},
		{"orphan beats newer missing", orphan, missing, model.StateOrphan, false, map[IssueKind]int{IssueOrphanEML: 1}},
		{"newer orphan beats missing", missing, orphan, model.StateOrphan, true, map[IssueKind]int{IssueOrphanEML: 1}},
		{"newer unassembled beats orphan", orphan, unassembled, model.StateUnassembled, true, map[IssueKind]int{IssueUnassembled: 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			oldSnap := filepath.Join(root, "me@example.com", "mail_20260101_000000")
			newSnap := filepath.Join(root, "me@example.com", "mail_20260201_000000")
			put(t, oldSnap, tc.old)
			put(t, newSnap, tc.new)
			res := load(t, root)
			if len(res.Messages) != 1 || res.Duplicates != 1 {
				t.Fatalf("messages %d, duplicates %d; want 1, 1", len(res.Messages), res.Duplicates)
			}
			m := res.Messages[0]
			want := oldSnap
			if tc.wantNew {
				want = newSnap
			}
			if m.State != tc.wantState || m.SnapshotDir != want {
				t.Errorf("kept State %v from %s, want %v from %s", m.State, filepath.Base(m.SnapshotDir), tc.wantState, filepath.Base(want))
			}
			// Findings about the copy that lost must not be reported.
			if got := countIssues(res); !reflect.DeepEqual(got, tc.kinds) {
				t.Errorf("issues = %v, want %v", got, tc.kinds)
			}
			if res.Snapshots[0].Messages != 1 || res.Snapshots[1].Messages != 1 {
				t.Errorf("per-snapshot counts = %d, %d; want 1, 1", res.Snapshots[0].Messages, res.Snapshots[1].Messages)
			}
		})
	}

	t.Run("three snapshots", func(t *testing.T) {
		root := t.TempDir()
		a := filepath.Join(root, "mail_20260101_000000")
		b := filepath.Join(root, "mail_20260201_000000")
		c := filepath.Join(root, "mail_20260301_000000")
		put(t, a, missing)
		put(t, b, ok)
		put(t, c, missing)
		res := load(t, root)
		if len(res.Messages) != 1 || res.Duplicates != 2 || res.Messages[0].SnapshotDir != b {
			t.Errorf("messages %d, duplicates %d, kept %v", len(res.Messages), res.Duplicates, res.Messages)
		}
		if res.Messages[0].Account != "" {
			t.Errorf("Account = %q, want empty when the parent directory is not an address", res.Messages[0].Account)
		}
	})
}

func TestOrphanVariants(t *testing.T) {
	tests := []struct {
		name  string
		eml   string
		check func(t *testing.T, m *model.Message)
	}{
		{
			name: "rfc 2047 in a non-UTF-8 charset",
			// "測試信件" in Big5.
			eml: "From: =?big5?B?tPq41Q==?= <sender@example.org>\r\nSubject: =?big5?B?tPq41atIpfM=?=\r\n\r\nbody\r\n",
			check: func(t *testing.T, m *model.Message) {
				if m.Subject != "測試信件" || m.Sender.Name != "測試" || m.Sender.Address != "sender@example.org" {
					t.Errorf("Subject %q, Sender %+v", m.Subject, m.Sender)
				}
			},
		},
		{
			name: "LF line endings and folded headers",
			eml:  "From: a@example.org\nTo: b@example.org,\n c@example.org\nSubject: one\n two\nDate: Mon, 02 Nov 2026 10:00:00 +0100\n\nFrom: not-a-header@example.org\n",
			check: func(t *testing.T, m *model.Message) {
				if len(m.To) != 2 || m.To[1].Address != "c@example.org" || m.Subject != "one two" {
					t.Errorf("To %v, Subject %q", m.To, m.Subject)
				}
				if want := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC); !m.Time.Equal(want) {
					t.Errorf("Time = %v, want %v", m.Time, want)
				}
				if strings.Contains(m.RawHeaders, "not-a-header") {
					t.Error("body leaked into RawHeaders")
				}
			},
		},
		{
			name: "sent by the account owner",
			eml:  "From: Me <ME@example.com>\r\nTo: x@example.org\r\nBcc: hidden@example.org\r\nReply-To: r@example.org\r\n\r\n",
			check: func(t *testing.T, m *model.Message) {
				if !m.IsSent() {
					t.Errorf("Flags = %d, want sent", m.Flags)
				}
				if len(m.BCC) != 1 || len(m.ReplyTo) != 1 || m.ReplyTo[0].Address != "r@example.org" {
					t.Errorf("BCC %v, ReplyTo %v", m.BCC, m.ReplyTo)
				}
			},
		},
		{
			name: "date only in X-Pm-Date",
			eml:  "From: a@example.org\r\nX-Pm-Date: Tue, 03 Nov 2026 08:00:00 +0000\r\n\r\n",
			check: func(t *testing.T, m *model.Message) {
				if want := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC); !m.Time.Equal(want) {
					t.Errorf("Time = %v, want %v", m.Time, want)
				}
			},
		},
		{
			name: "malformed line does not lose the rest",
			eml:  "From: a@example.org\r\nthis line has no colon\r\nSubject: survived\r\n\r\nbody\r\n",
			check: func(t *testing.T, m *model.Message) {
				if m.Subject != "survived" || m.Sender.Address != "a@example.org" {
					t.Errorf("Subject %q, Sender %+v", m.Subject, m.Sender)
				}
			},
		},
		{
			name: "unparseable address is kept as text",
			eml:  "From: not really <an address\r\nSubject: s\r\n\r\n",
			check: func(t *testing.T, m *model.Message) {
				if !strings.Contains(m.Sender.Address, "not really") {
					t.Errorf("Sender = %+v", m.Sender)
				}
			},
		},
		{
			name: "empty file",
			eml:  "",
			check: func(t *testing.T, m *model.Message) {
				if m.Subject != "" || !m.Time.IsZero() || m.Size != 0 {
					t.Errorf("message = %+v", m)
				}
			},
		},
		{
			name: "headers without a body",
			eml:  "Subject: no terminating blank line",
			check: func(t *testing.T, m *model.Message) {
				if m.Subject != "no terminating blank line" {
					t.Errorf("Subject = %q", m.Subject)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := filepath.Join(t.TempDir(), "me@example.com", "mail_20260101_000000")
			write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[]}`)
			write(t, filepath.Join(snap, "orph==.eml"), tc.eml)
			res := load(t, snap)
			if len(res.Messages) != 1 {
				t.Fatalf("%d messages", len(res.Messages))
			}
			m := res.Messages[0]
			if m.ID != "orph==" || m.State != model.StateOrphan || m.MetadataPath != "" ||
				m.EMLPath != filepath.Join(snap, "orph==.eml") || m.Account != "me@example.com" {
				t.Errorf("message = %+v", m)
			}
			if got := countIssues(res); !reflect.DeepEqual(got, map[IssueKind]int{IssueOrphanEML: 1}) {
				t.Errorf("issues = %+v", res.Issues)
			}
			tc.check(t, m)
		})
	}
}

// TestEveryIssueKind builds one tree that triggers all seven kinds at once.
func TestEveryIssueKind(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "mail_20260101_000000") // no labels.json
	b := filepath.Join(root, "mail_20260201_000000")
	write(t, filepath.Join(a, "bad.metadata.json"), "{")
	write(t, filepath.Join(a, "v2.metadata.json"), `{"Version":2,"Payload":{"ID":"v2"}}`)
	write(t, filepath.Join(a, "v2.eml"), minimalEML)
	write(t, filepath.Join(b, "labels.json"), `{"Version":1,"Payload":[]}`)
	write(t, filepath.Join(b, "missing.metadata.json"), metaJSON("missing", ""))
	write(t, filepath.Join(b, "orphan.eml"), minimalEML)
	write(t, filepath.Join(b, "parts.metadata.json"), metaJSON("parts", `"WriterType":2`))
	if err := os.MkdirAll(filepath.Join(b, "parts"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := load(t, root)
	want := map[IssueKind]int{
		IssueBadMetadata: 1, IssueVersion: 1, IssueMissingBody: 1, IssueOrphanEML: 1,
		IssueUnassembled: 1, IssueNoLabels: 1, IssueIncompleteParts: 1,
	}
	if got := countIssues(res); !reflect.DeepEqual(got, want) {
		t.Errorf("issues = %v, want %v\n%+v", got, want, res.Issues)
	}
	if len(res.Messages) != 4 {
		t.Errorf("%d messages, want 4", len(res.Messages))
	}
	names := map[string]bool{}
	for k := IssueBadMetadata; k <= IssueIncompleteParts; k++ {
		s := k.String()
		if s == "unknown" || names[s] {
			t.Errorf("IssueKind(%d).String() = %q", int(k), s)
		}
		names[s] = true
	}
	if IssueKind(99).String() != "unknown" {
		t.Error("out-of-range IssueKind should be unknown")
	}
}

func TestSanitizeFileName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"report.pdf", "report.pdf"},
		{"  --report.pdf.. ", "report.pdf"},
		{"\t.hidden\n", "hidden"},
		{"a..b...c", "a.b.c"},
		{`a/b\c|d&e$f?g<h>i;j"k:l`, "abcdefghijkl"},
		{"x\x00y\x7fz", "xyz"},
		{"報告 2026.pdf", "報告2026.pdf"},
		{"id==_Q4: budget & plan?.xlsx", "id==_Q4budgetplan.xlsx"},
		{"-id==_name", "id==_name"},
		{"...", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := sanitizeFileName(tc.in); got != tc.want {
			t.Errorf("sanitizeFileName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type fileState struct {
	mode  fs.FileMode
	size  int64
	mtime time.Time
	sum   [sha256.Size]byte
}

func snapshotTree(t *testing.T, root string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		st := fileState{mode: fi.Mode(), mtime: fi.ModTime()}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			st.size, st.sum = fi.Size(), sha256.Sum256(data)
		}
		out[path] = st
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSourceIsReadOnly asserts Discover and Load leave the export tree
// byte-for-byte and mtime-for-mtime as they found it, directories included.
func TestSourceIsReadOnly(t *testing.T) {
	info := genFixture(t)
	// Every code path: broken parts directory, version mismatch, no labels.
	if err := os.Remove(filepath.Join(info.Snapshots[1], info.IDs[fixture.KeyUnassembled], "body.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(info.Snapshots[0], "labels.json")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(info.Snapshots[0], "v9.metadata.json"), `{"Version":9,"Payload":{"ID":"v9"}}`)

	before := snapshotTree(t, info.Root)
	for _, root := range []string{info.Root, info.AccountDir, info.Snapshots[0], info.Snapshots[1]} {
		for _, workers := range []int{0, 1, 16} {
			if _, err := Discover(root); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(context.Background(), root, Options{Workers: workers}); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = Load(ctx, info.Root, Options{})

	after := snapshotTree(t, info.Root)
	if len(after) != len(before) {
		t.Errorf("tree has %d entries after Load, %d before", len(after), len(before))
	}
	for path, b := range before {
		a, ok := after[path]
		switch {
		case !ok:
			t.Errorf("%s was deleted", path)
		case a.sum != b.sum || a.size != b.size:
			t.Errorf("%s: content changed", path)
		case !a.mtime.Equal(b.mtime):
			t.Errorf("%s: mtime changed from %v to %v", path, b.mtime, a.mtime)
		case a.mode != b.mode:
			t.Errorf("%s: mode changed from %v to %v", path, b.mode, a.mode)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s was created", path)
		}
	}
}

// TestReadOnlyPermissions loads a tree the process cannot write to, which
// fails loudly if anything tries.
func TestReadOnlyPermissions(t *testing.T) {
	info := genFixture(t)
	var dirs []string
	err := filepath.WalkDir(info.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		return os.Chmod(path, 0o444)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	// TempDir cleanup needs the directories writable again.
	t.Cleanup(func() {
		for _, d := range dirs {
			_ = os.Chmod(d, 0o755)
		}
	})
	res := load(t, info.Root)
	if len(res.Messages) != len(info.IDs)-1 {
		t.Errorf("%d messages, want %d", len(res.Messages), len(info.IDs)-1)
	}
}

func TestUnreadableFileDoesNotAbort(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	info := genFixture(t)
	id := info.IDs[fixture.KeyPlain]
	victim := filepath.Join(info.Snapshots[1], id+".metadata.json")
	if err := os.Chmod(victim, 0); err != nil {
		t.Fatal(err)
	}
	res := load(t, info.Snapshots[1])
	if len(res.Messages) != len(info.IDs)-1 {
		t.Errorf("%d messages, want %d", len(res.Messages), len(info.IDs)-1)
	}
	found := false
	for _, is := range issuesOf(res, IssueBadMetadata) {
		if is.Path == victim {
			found = true
		}
	}
	if !found {
		t.Errorf("no bad-metadata issue for the unreadable file: %+v", res.Issues)
	}
	// Its .eml is still there, so the message is recovered from it.
	if m := byID(res)[id]; m == nil || m.State != model.StateOrphan || m.Subject != "Bakery order for Saturday" {
		t.Errorf("message = %+v", m)
	}
}

func TestWorkersGiveIdenticalResults(t *testing.T) {
	info := genFixture(t)
	var base *Result
	for _, workers := range []int{1, 2, 8, 64, -1} {
		res, err := Load(context.Background(), info.Root, Options{Workers: workers})
		if err != nil {
			t.Fatalf("Workers %d: %v", workers, err)
		}
		if base == nil {
			base = res
			continue
		}
		if !reflect.DeepEqual(res, base) {
			t.Errorf("Workers %d gave a different Result than Workers 1", workers)
		}
	}
}

func TestProgress(t *testing.T) {
	info := genFixture(t)
	var calls [][2]int
	res, err := Load(context.Background(), info.Root, Options{Workers: 4, Progress: func(done, total int) {
		// No locking: Load promises to call this from one goroutine, and the
		// race detector checks that promise.
		calls = append(calls, [2]int{done, total})
	}})
	if err != nil {
		t.Fatal(err)
	}
	total := res.Snapshots[0].Messages + res.Snapshots[1].Messages
	if len(calls) != total+1 {
		t.Fatalf("%d progress calls, want %d", len(calls), total+1)
	}
	for i, c := range calls {
		if c[0] != i || c[1] != total {
			t.Fatalf("call %d = %v, want [%d %d]", i, c, i, total)
		}
	}
}

func TestCancellation(t *testing.T) {
	info := genFixture(t)

	t.Run("already cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := Load(ctx, info.Root, Options{})
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Errorf("res = %v, err = %v; want nil, context.Canceled", res, err)
		}
	})

	t.Run("cancelled midway", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		last := 0
		res, err := Load(ctx, info.Root, Options{Workers: 2, Progress: func(done, total int) {
			last = done
			if done == 5 {
				cancel()
			}
		}})
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Errorf("res = %v, err = %v; want nil, context.Canceled", res, err)
		}
		if last >= 52 {
			t.Errorf("progress reached %d after cancellation at 5", last)
		}
	})

	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		if _, err := Load(ctx, info.Root, Options{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestStrayFilesAreIgnored(t *testing.T) {
	snap := filepath.Join(t.TempDir(), "mail_20260101_000000")
	write(t, filepath.Join(snap, "labels.json"), `{"Version":1,"Payload":[]}`)
	write(t, filepath.Join(snap, "a.metadata.json"), metaJSON("a", ""))
	write(t, filepath.Join(snap, "a.eml"), minimalEML)
	write(t, filepath.Join(snap, "notes.txt"), "x")
	write(t, filepath.Join(snap, "a.eml.bak"), "x")
	write(t, filepath.Join(snap, "temp", "t.metadata.json"), metaJSON("t", ""))
	write(t, filepath.Join(snap, "temp", "t.eml"), minimalEML)
	write(t, filepath.Join(snap, "unrelated-dir", "body.txt"), "x")
	res := load(t, snap)
	if len(res.Messages) != 1 || res.Messages[0].ID != "a" || len(res.Issues) != 0 {
		t.Errorf("messages %v, issues %+v", res.Messages, res.Issues)
	}
	if res.Messages[0].PartsDir != "" {
		t.Errorf("PartsDir = %q", res.Messages[0].PartsDir)
	}
}

func TestSnapshotOrderAndRenamedSnapshot(t *testing.T) {
	root := t.TempDir()
	// Lexical order of the account directories is the reverse of time order.
	newer := filepath.Join(root, "a@example.com", "mail_20260301_120000")
	older := filepath.Join(root, "b@example.com", "mail_20260101_120000")
	for _, s := range []string{newer, older} {
		write(t, filepath.Join(s, "labels.json"), `{"Version":1,"Payload":[]}`)
		write(t, filepath.Join(s, "x.metadata.json"), metaJSON("x", ""))
		write(t, filepath.Join(s, "x.eml"), minimalEML)
	}
	res := load(t, root)
	if len(res.Snapshots) != 2 || res.Snapshots[0].Path != older || res.Snapshots[1].Path != newer {
		t.Fatalf("snapshots = %+v", res.Snapshots)
	}
	if res.Snapshots[0].Account != "b@example.com" || res.Snapshots[1].Account != "a@example.com" {
		t.Errorf("accounts = %q, %q", res.Snapshots[0].Account, res.Snapshots[1].Account)
	}
	if res.Messages[0].SnapshotDir != newer {
		t.Errorf("kept the copy from %s, want the newer snapshot", res.Messages[0].SnapshotDir)
	}

	renamed := filepath.Join(t.TempDir(), "backup")
	write(t, filepath.Join(renamed, "x.metadata.json"), metaJSON("x", ""))
	mtime := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(renamed, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	res = load(t, renamed)
	if s := res.Snapshots[0]; s.Name != "backup" || !s.Time.Equal(mtime) || s.Account != "" {
		t.Errorf("renamed snapshot = %+v", s)
	}
}
