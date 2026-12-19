package output

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

var taipei = time.FixedZone("Asia/Taipei", 8*3600)

// source is a hand-built export snapshot.
type source struct {
	t    *testing.T
	root string
	snap string
}

func newSource(t *testing.T) *source {
	t.Helper()
	root := filepath.Join(t.TempDir(), "export")
	snap := filepath.Join(root, "me@example.com", "mail_20261208_101500")
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	return &source{t: t, root: root, snap: snap}
}

func (s *source) write(rel string, data []byte) string {
	s.t.Helper()
	p := filepath.Join(s.snap, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		s.t.Fatal(err)
	}
	return p
}

// eml content deliberately includes CRLF, a NUL and invalid UTF-8: the copy
// must not normalise anything.
func emlBytes(id string) []byte {
	return []byte("From: a@example.com\r\nSubject: " + id + "\r\n\r\nbody \x00\xff\xfe of " + id + "\r\n")
}

func (s *source) message(id, from, subject string, when time.Time) *model.Message {
	s.t.Helper()
	m := &model.Message{
		ID:          id,
		Subject:     subject,
		Sender:      model.Address{Name: "Sender", Address: from},
		To:          []model.Address{{Address: "me@example.com"}},
		CC:          []model.Address{{Name: "Bob", Address: "bob@example.org"}},
		Time:        when,
		Folders:     []string{"Inbox"},
		Labels:      []string{"Starred"},
		SnapshotDir: s.snap,
		State:       model.StateOK,
	}
	m.EMLPath = s.write(id+".eml", emlBytes(id))
	m.MetadataPath = s.write(id+".metadata.json", []byte(`{"Version":1,"Payload":{"ID":"`+id+`"}}`))
	return m
}

func (s *source) unassembled(id, subject string, when time.Time) *model.Message {
	s.t.Helper()
	m := &model.Message{
		ID: id, Subject: subject, Sender: model.Address{Address: "bob@example.org"},
		Time: when, SnapshotDir: s.snap, State: model.StateUnassembled,
		WriterType: model.WriterFailedAssemble,
	}
	s.write(filepath.Join(id, "body.txt"), []byte("plain body\n"))
	s.write(filepath.Join(id, "att1_report.pdf"), []byte("%PDF-1.4 fake\x00\x01"))
	s.write(filepath.Join(id, "nested", "deep.bin"), []byte{0, 1, 2, 3})
	m.PartsDir = filepath.Join(s.snap, id)
	m.MetadataPath = s.write(id+".metadata.json", []byte(`{"Version":1,"Payload":{"ID":"`+id+`","WriterType":1}}`))
	return m
}

func thread(id string, msgs ...*model.Message) *model.Thread {
	return &model.Thread{ID: id, Messages: msgs}
}

type fileState struct {
	sum   string
	mode  fs.FileMode
	mtime time.Time
}

// snapshotTree records everything observable about a tree so a test can prove
// the export left the source untouched.
func snapshotTree(t *testing.T, root string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := fileState{mode: info.Mode(), mtime: info.ModTime()}
		if d.Type().IsRegular() {
			st.sum = fileSum(t, p)
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = st
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func fileSum(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assertUnchanged(t *testing.T, root string, before map[string]fileState) {
	t.Helper()
	after := snapshotTree(t, root)
	if len(after) != len(before) {
		t.Errorf("source tree has %d entries, had %d", len(after), len(before))
	}
	for p, b := range before {
		a, ok := after[p]
		if !ok {
			t.Errorf("source entry %s disappeared", p)
			continue
		}
		if a.sum != b.sum || a.mode != b.mode || !a.mtime.Equal(b.mtime) {
			t.Errorf("source entry %s changed: %+v → %+v", p, b, a)
		}
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
		if e.IsDir() {
			names[i] += "/"
		}
	}
	return names
}

// parseSums reads a manifest the way sha256sum does, including the
// backslash-escaped form.
func parseSums(t *testing.T, data []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		escaped := strings.HasPrefix(line, `\`)
		line = strings.TrimPrefix(line, `\`)
		sum, name, ok := strings.Cut(line, "  ")
		if !ok || len(sum) != 64 {
			t.Fatalf("malformed manifest line %q", line)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			t.Fatalf("manifest line %q: %v", line, err)
		}
		if escaped {
			name = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r").Replace(name)
		}
		if _, dup := out[name]; dup {
			t.Fatalf("manifest lists %q twice", name)
		}
		out[name] = sum
	}
	return out
}

// verifyManifest checks that SHA256SUMS covers exactly the files in dir except
// itself, with correct hashes, and that the real tool agrees when available.
func verifyManifest(t *testing.T, dir string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, sumsName))
	if err != nil {
		t.Fatal(err)
	}
	sums := parseSums(t, data)
	onDisk := map[string]bool{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel != sumsName {
			onDisk[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range sums {
		if !onDisk[name] {
			t.Errorf("manifest lists %q which is not in %s", name, dir)
			continue
		}
		if got := fileSum(t, filepath.Join(dir, filepath.FromSlash(name))); got != want {
			t.Errorf("manifest hash for %q is %s, file has %s", name, want, got)
		}
	}
	for name := range onDisk {
		if _, ok := sums[name]; !ok {
			t.Errorf("file %q is missing from the manifest", name)
		}
	}
	// File names containing a backslash or line break use GNU's escaped line
	// format. Other sha256sum implementations (uutils on newer Ubuntu, the
	// macOS tool) reject those lines, so the external cross-check only runs
	// for ordinary names; the Go parser above covers the escaped form. The
	// Proton export tool strips both characters from names, so real exports
	// never produce such lines.
	raw, err := os.ReadFile(filepath.Join(dir, sumsName))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	escaped := bytes.HasPrefix(raw, []byte(`\`)) || bytes.Contains(raw, []byte("\n\\"))
	if bin, err := exec.LookPath("sha256sum"); err == nil && !escaped {
		cmd := exec.Command(bin, "-c", "--strict", sumsName)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("sha256sum -c failed: %v\n%s", err, out)
		}
	} else {
		t.Log("sha256sum not run (not installed, or escaped names); manifest verified by the Go parser only")
	}
	return sums
}

func when(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 30, 0, taipei)
}

func fixedNow() time.Time { return time.Date(2026, 12, 19, 9, 0, 0, 0, taipei) }

func TestExportThread(t *testing.T) {
	src := newSource(t)
	m1 := src.message("id1==", "alice@example.com", "Quarterly report question", when(9, 11, 26))
	m1.Attachments = []model.Attachment{{Name: "report|v2.pdf", Size: 122880}, {Name: "a.png", Size: 12}}
	m2 := src.message("id2==", "me@example.com", "RE: 主旨 a|b", when(9, 12, 1))
	m3 := src.unassembled("id3==", "主旨", when(10, 9, 0))
	m4 := &model.Message{
		ID: "id4==", Subject: "lost", Sender: model.Address{Address: "carol@example.org"},
		Time: when(11, 8, 0), SnapshotDir: src.snap, State: model.StateMissing,
	}
	m4.MetadataPath = src.write("id4==.metadata.json", []byte(`{"Version":1}`))
	th := thread("a1b2c3d4e5", m1, m2, m3, m4)
	before := snapshotTree(t, src.root)

	out := filepath.Join(t.TempDir(), "new", "out")
	var progress []string
	res, err := Export(context.Background(), []Item{{Thread: th, Messages: []*model.Message{m3, m1, m4, m2}}}, Options{
		OutDir:     out,
		Query:      "vege,acme.com `x`",
		SourceRoot: src.root,
		MatchNotes: map[string]string{"id1==": "Cc, body"},
		Loc:        taipei,
		Lang:       "zh",
		Now:        fixedNow,
		Progress:   func(done, total int) { progress = append(progress, fmt.Sprintf("%d/%d", done, total)) },
	})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if got := strings.Join(progress, " "); got != "1/4 2/4 3/4 4/4" {
		t.Errorf("progress = %q", got)
	}

	wantDir := filepath.Join(out, "2026-12-09_Quarterly_report_question_4msg_a1b2c3d4e5")
	if len(res.Threads) != 1 || res.Threads[0].Dir != wantDir {
		t.Fatalf("Threads = %+v, want dir %s", res.Threads, wantDir)
	}

	const (
		f1 = "01_2026-12-09_1126_alice@example.com_Quarterly_report_question"
		f2 = "02_2026-12-09_1201_me@example.com_RE_主旨_ab"
		f3 = "03_2026-12-10_0900_bob@example.org_主旨"
		f4 = "04_2026-12-11_0800_carol@example.org_lost"
	)
	wantTop := []string{f1 + ".eml", f2 + ".eml", f3 + "_UNASSEMBLED/", sumsName, "index.md", "metadata/"}
	if got := readDirNames(t, wantDir); !slices.Equal(got, wantTop) {
		t.Errorf("thread directory = %q\nwant %q", got, wantTop)
	}
	wantMeta := []string{f1 + metadataExt, f2 + metadataExt, f3 + metadataExt, f4 + metadataExt}
	if got := readDirNames(t, filepath.Join(wantDir, "metadata")); !slices.Equal(got, wantMeta) {
		t.Errorf("metadata directory = %q\nwant %q", got, wantMeta)
	}

	// Byte identity.
	pairs := map[string]string{
		f1 + ".eml": m1.EMLPath,
		f2 + ".eml": m2.EMLPath,
		filepath.Join("metadata", f1+metadataExt):           m1.MetadataPath,
		filepath.Join("metadata", f3+metadataExt):           m3.MetadataPath,
		filepath.Join("metadata", f4+metadataExt):           m4.MetadataPath,
		filepath.Join(f3+"_UNASSEMBLED", "body.txt"):        filepath.Join(m3.PartsDir, "body.txt"),
		filepath.Join(f3+"_UNASSEMBLED", "att1_report.pdf"): filepath.Join(m3.PartsDir, "att1_report.pdf"),
		filepath.Join(f3+"_UNASSEMBLED", "nested/deep.bin"): filepath.Join(m3.PartsDir, "nested", "deep.bin"),
	}
	for dst, srcPath := range pairs {
		got, err := os.ReadFile(filepath.Join(wantDir, dst))
		if err != nil {
			t.Errorf("%s: %v", dst, err)
			continue
		}
		want, _ := os.ReadFile(srcPath)
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from %s", dst, srcPath)
		}
	}

	sums := verifyManifest(t, wantDir)
	if len(sums) != 10 { // 2 .eml + 3 parts files + 4 metadata + index.md
		t.Errorf("manifest has %d entries, want 10", len(sums))
	}
	if sums[f1+".eml"] != fileSum(t, m1.EMLPath) {
		t.Error("manifest hash of the first .eml does not equal the source hash")
	}

	// Result accounting: every regular file including the manifest.
	files, size := 0, int64(0)
	_ = filepath.WalkDir(wantDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			info, _ := d.Info()
			files++
			size += info.Size()
		}
		return err
	})
	if res.Threads[0].Files != files || res.Threads[0].Bytes != size || res.Files != files || res.Bytes != size {
		t.Errorf("result counts %d files / %d bytes (total %d / %d), disk has %d / %d",
			res.Threads[0].Files, res.Threads[0].Bytes, res.Files, res.Bytes, files, size)
	}

	// Permissions and modification times.
	_ = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, _ := d.Info()
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", p, info.Mode().Perm(), want)
		}
		return nil
	})
	mtimes := map[string]time.Time{
		f1 + ".eml": m1.Time,
		f2 + ".eml": m2.Time,
		filepath.Join("metadata", f2+metadataExt):    m2.Time,
		filepath.Join(f3+"_UNASSEMBLED", "body.txt"): m3.Time,
	}
	for rel, want := range mtimes {
		info, err := os.Stat(filepath.Join(wantDir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(want) {
			t.Errorf("%s mtime = %v, want %v", rel, info.ModTime(), want)
		}
	}

	// Missing message: warning and index only.
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "id4==") {
		t.Errorf("Warnings = %q", res.Warnings)
	}

	index, err := os.ReadFile(filepath.Join(wantDir, "index.md"))
	if err != nil {
		t.Fatal(err)
	}
	idx := string(index)
	for _, want := range []string{
		"查詢：`` vege,acme.com `x` ``",
		"來源：`" + src.root + "`",
		"匯出時間：2026-12-19 09:00:00 +08:00（時區 Asia/Taipei）",
		"對話 ID：`a1b2c3d4e5`",
		"完整對話（4/4 則）",
		"非郵件傳輸時的原始位元組",
		"| # | 時間 | From | To | Cc | Bcc | 主旨 | 資料夾 | 附件 | 狀態 | 命中 | 輸出檔名 | 來源檔名 | SHA-256 |",
		"| 01 | 2026-12-09 11:26:30 +08:00 | Sender \\<alice@example.com> | me@example.com | Bob \\<bob@example.org> | — | Quarterly report question | Inbox, Starred | report\\|v2.pdf (120.0 KB); a.png (12 B) | 正常 | Cc, body | " +
			f1 + ".eml | id1==.eml | " + fileSum(t, m1.EMLPath) + " |",
		"RE: 主旨 a\\|b",
		f3 + "_UNASSEMBLED/ | id3==/ |",
		"| 04 | 2026-12-11 08:00:30 +08:00 | carol@example.org |",
		"缺檔",
		"| — | id4==.metadata.json | — |",
	} {
		if !strings.Contains(idx, want) {
			t.Errorf("index.md lacks %q", want)
		}
	}
	if strings.Contains(idx, "部分匯出") {
		t.Error("a complete export is described as partial")
	}
	// Escaped pipes must not change the column count of any row.
	for _, line := range strings.Split(idx, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if n := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|"); n != 15 {
			t.Errorf("table row has %d column separators, want 15: %s", n, line)
		}
	}

	assertUnchanged(t, src.root, before)
}

func TestExportMatchedOnlyIsMarkedPartial(t *testing.T) {
	src := newSource(t)
	m1 := src.message("a", "alice@example.com", "Hello", when(1, 10, 0))
	m2 := src.message("b", "bob@example.org", "Re: Hello", when(2, 10, 0))
	m3 := src.message("c", "alice@example.com", "Re: Hello", when(3, 10, 0))
	out := t.TempDir()
	res, err := Export(context.Background(), []Item{{Thread: thread("t1", m1, m2, m3), Messages: []*model.Message{m2}}},
		Options{OutDir: out, SourceRoot: src.root, Loc: taipei, Lang: "zh"})
	if err != nil {
		t.Fatal(err)
	}
	// The folder is named after the conversation (first message), but counts
	// what it actually contains.
	if got, want := filepath.Base(res.Threads[0].Dir), "2026-12-01_Hello_1msg_t1"; got != want {
		t.Errorf("dir = %q, want %q", got, want)
	}
	if got := readDirNames(t, res.Threads[0].Dir); !slices.Contains(got, "01_2026-12-02_1000_bob@example.org_Re_Hello.eml") || len(got) != 4 {
		t.Errorf("contents = %q", got)
	}
	index, _ := os.ReadFile(filepath.Join(res.Threads[0].Dir, "index.md"))
	if !strings.Contains(string(index), "**部分匯出**（1/3 則）") || !strings.Contains(string(index), "其餘 2 則未匯出") {
		t.Errorf("index.md does not flag the partial export:\n%s", index)
	}
	verifyManifest(t, res.Threads[0].Dir)
}

func TestExportNeverOverwrites(t *testing.T) {
	src := newSource(t)
	m := src.message("a", "alice@example.com", "Hello", when(1, 10, 0))
	items := []Item{{Thread: thread("t1", m), Messages: []*model.Message{m}}}
	out := t.TempDir()
	opt := Options{OutDir: out, SourceRoot: src.root, Loc: taipei}

	var dirs []string
	var firstIndex []byte
	for i := range 3 {
		res, err := Export(context.Background(), items, opt)
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, filepath.Base(res.Threads[0].Dir))
		if i == 0 {
			// Tamper with the first export; later runs must leave it alone.
			firstIndex = []byte("edited by the user")
			if err := os.WriteFile(filepath.Join(res.Threads[0].Dir, "index.md"), firstIndex, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := []string{"2026-12-01_Hello_1msg_t1", "2026-12-01_Hello_1msg_t1_2", "2026-12-01_Hello_1msg_t1_3"}
	if !slices.Equal(dirs, want) {
		t.Errorf("dirs = %q, want %q", dirs, want)
	}
	if got, _ := os.ReadFile(filepath.Join(out, want[0], "index.md")); !bytes.Equal(got, firstIndex) {
		t.Error("the first export was modified by a later one")
	}
	// A plain file occupying the name is not replaced either.
	blocker := filepath.Join(out, "2026-12-01_Hello_1msg_t1_4")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Export(context.Background(), items, opt)
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(res.Threads[0].Dir); got != "2026-12-01_Hello_1msg_t1_5" {
		t.Errorf("dir = %q, want the _5 variant", got)
	}
	if got, _ := os.ReadFile(blocker); string(got) != "x" {
		t.Error("blocking file was overwritten")
	}
	// The same thread twice in one call also gets separate directories.
	res, err = Export(context.Background(), append(items, items...), Options{OutDir: t.TempDir(), Loc: taipei})
	if err != nil || len(res.Threads) != 2 || res.Threads[0].Dir == res.Threads[1].Dir {
		t.Errorf("duplicate items: %+v, %v", res, err)
	}
}

func TestExportRefusesOutDirInsideSource(t *testing.T) {
	src := newSource(t)
	m := src.message("a", "alice@example.com", "Hello", when(1, 10, 0))
	items := []Item{{Thread: thread("t1", m), Messages: []*model.Message{m}}}
	before := snapshotTree(t, src.root)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(src.root, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]Options{
		"root itself":       {OutDir: src.root, SourceRoot: src.root},
		"subdirectory":      {OutDir: filepath.Join(src.root, "export"), SourceRoot: src.root},
		"deep new path":     {OutDir: filepath.Join(src.snap, "a", "b"), SourceRoot: src.root},
		"unclean path":      {OutDir: src.root + "/x/../y", SourceRoot: src.root + "/"},
		"through a symlink": {OutDir: filepath.Join(link, "out"), SourceRoot: src.root},
		"symlinked root":    {OutDir: filepath.Join(src.root, "out"), SourceRoot: link},
		"no SourceRoot":     {OutDir: filepath.Join(src.snap, "out")},
	}
	for name, opt := range cases {
		res, err := Export(context.Background(), items, opt)
		if err == nil || !strings.Contains(err.Error(), "inside the source") {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
		if res != nil {
			t.Errorf("%s: got a result despite the refusal", name)
		}
	}
	assertUnchanged(t, src.root, before)

	// A sibling whose name merely starts with the source name is fine, and
	// so is the parent of the source.
	for _, dir := range []string{src.root + "-out", filepath.Dir(src.root)} {
		if _, err := Export(context.Background(), items, Options{OutDir: dir, SourceRoot: src.root, Loc: taipei}); err != nil {
			t.Errorf("OutDir %s: %v", dir, err)
		}
	}
	assertUnchanged(t, src.root, before)

	if _, err := Export(context.Background(), items, Options{}); err == nil {
		t.Error("empty OutDir accepted")
	}
}

func TestExportThreadFailureIsCleanedUp(t *testing.T) {
	src := newSource(t)
	good1 := src.message("g1", "alice@example.com", "First", when(1, 10, 0))
	bad1 := src.message("b1", "alice@example.com", "Broken", when(2, 10, 0))
	bad2 := src.message("b2", "bob@example.org", "Re: Broken", when(2, 11, 0))
	good2 := src.message("g2", "alice@example.com", "Last", when(3, 10, 0))
	bad2.EMLPath = filepath.Join(src.snap, "vanished.eml") // fails after b1 was already copied
	before := snapshotTree(t, src.root)

	out := t.TempDir()
	var last string
	res, err := Export(context.Background(), []Item{
		{Thread: thread("t1", good1), Messages: []*model.Message{good1}},
		{Thread: thread("t2", bad1, bad2), Messages: []*model.Message{bad1, bad2}},
		{Thread: thread("t3", good2), Messages: []*model.Message{good2}},
	}, Options{OutDir: out, SourceRoot: src.root, Loc: taipei,
		Progress: func(done, total int) { last = fmt.Sprintf("%d/%d", done, total) }})

	if err == nil || !strings.Contains(err.Error(), "1 of 3 threads failed") {
		t.Fatalf("err = %v, want a summary of the failure", err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the cause should stay inspectable, got %v", err)
	}
	if res == nil || len(res.Threads) != 2 {
		t.Fatalf("result = %+v, want the two good threads", res)
	}
	want := []string{"2026-12-01_First_1msg_t1/", "2026-12-03_Last_1msg_t3/"}
	if got := readDirNames(t, out); !slices.Equal(got, want) {
		t.Errorf("output directory = %q, want %q (no partial thread)", got, want)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "t2") || !strings.Contains(res.Warnings[0], "b2") {
		t.Errorf("Warnings = %q", res.Warnings)
	}
	if last != "4/4" {
		t.Errorf("final progress = %s, want 4/4", last)
	}
	for _, tr := range res.Threads {
		verifyManifest(t, tr.Dir)
	}
	assertUnchanged(t, src.root, before)
}

func TestExportInconsistentMessages(t *testing.T) {
	src := newSource(t)
	noPath := &model.Message{ID: "x", Subject: "s", State: model.StateOK, Time: when(1, 1, 0)}
	noParts := &model.Message{ID: "y", Subject: "s", State: model.StateUnassembled, Time: when(1, 1, 0)}
	out := t.TempDir()
	res, err := Export(context.Background(), []Item{
		{Messages: []*model.Message{noPath}},
		{Messages: []*model.Message{noParts}},
		{Thread: thread("empty")},
		{Messages: []*model.Message{nil}},
	}, Options{OutDir: out, SourceRoot: src.root})
	if err == nil || !strings.Contains(err.Error(), "2 of 4") {
		t.Errorf("err = %v", err)
	}
	if len(res.Threads) != 0 || len(res.Warnings) != 4 {
		t.Errorf("result = %+v", res)
	}
	if got := readDirNames(t, out); len(got) != 0 {
		t.Errorf("leftovers: %q", got)
	}
}

func TestExportCancellation(t *testing.T) {
	src := newSource(t)
	a := src.message("a", "alice@example.com", "Done", when(1, 10, 0))
	b1 := src.message("b1", "alice@example.com", "Interrupted", when(2, 10, 0))
	b2 := src.message("b2", "bob@example.org", "Re: Interrupted", when(2, 11, 0))
	c := src.message("c", "alice@example.com", "Never started", when(3, 10, 0))
	before := snapshotTree(t, src.root)

	out := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := Export(ctx, []Item{
		{Thread: thread("t1", a), Messages: []*model.Message{a}},
		{Thread: thread("t2", b1, b2), Messages: []*model.Message{b1, b2}},
		{Thread: thread("t3", c), Messages: []*model.Message{c}},
	}, Options{OutDir: out, SourceRoot: src.root, Loc: taipei, Progress: func(done, total int) {
		if done == 2 { // b1 has been written, b2 has not
			cancel()
		}
	}})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if res == nil || len(res.Threads) != 1 {
		t.Fatalf("result = %+v, want the one completed thread", res)
	}
	want := []string{"2026-12-01_Done_1msg_t1/"}
	if got := readDirNames(t, out); !slices.Equal(got, want) {
		t.Errorf("output directory = %q, want %q", got, want)
	}
	verifyManifest(t, res.Threads[0].Dir)
	assertUnchanged(t, src.root, before)

	// Cancelled before starting: nothing at all is written.
	out2 := filepath.Join(t.TempDir(), "o")
	res, err = Export(ctx, []Item{{Thread: thread("t1", a), Messages: []*model.Message{a}}}, Options{OutDir: out2, Loc: taipei})
	if !errors.Is(err, context.Canceled) || len(res.Threads) != 0 {
		t.Errorf("pre-cancelled: %+v, %v", res, err)
	}
	if got := readDirNames(t, out2); len(got) != 0 {
		t.Errorf("pre-cancelled export wrote %q", got)
	}
}

func TestExportOrphanAndOddNames(t *testing.T) {
	src := newSource(t)
	orphan := &model.Message{
		ID: "orph", Subject: "", Sender: model.Address{}, SnapshotDir: src.snap, State: model.StateOrphan,
	}
	orphan.EMLPath = src.write("orph.eml", emlBytes("orph"))

	odd := src.unassembled("odd", `a/b\c:d*e?f"g<h>i|j`, when(5, 5, 5))
	// Names in a parts directory are kept as they are, so the manifest has to
	// cope with characters sha256sum escapes.
	src.write(filepath.Join("odd", "back\\slash.bin"), []byte("b"))
	src.write(filepath.Join("odd", "new\nline.bin"), []byte("n"))
	src.write(filepath.Join("odd", "空 白.txt"), []byte("s"))
	if err := os.Symlink(orphan.EMLPath, filepath.Join(src.snap, "odd", "link")); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, src.root)

	res, err := Export(context.Background(), []Item{
		{Messages: []*model.Message{orphan}},
		{Thread: thread("../../evil", odd), Messages: []*model.Message{odd}},
	}, Options{OutDir: t.TempDir(), SourceRoot: src.root, Loc: taipei})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := filepath.Base(res.Threads[0].Dir), "0000-00-00_no_subject_1msg"; got != want {
		t.Errorf("orphan dir = %q, want %q", got, want)
	}
	names := readDirNames(t, res.Threads[0].Dir)
	if want := []string{"01_0000-00-00_0000_unknown_sender_no_subject.eml", sumsName, "index.md"}; !slices.Equal(names, want) {
		t.Errorf("orphan contents = %q, want %q", names, want)
	}
	info, _ := os.Stat(filepath.Join(res.Threads[0].Dir, names[0]))
	if time.Since(info.ModTime()) > time.Hour {
		t.Error("a message without a time should keep the copy's own mtime")
	}

	if got, want := filepath.Base(res.Threads[1].Dir), "2026-12-05_abcdefghij_1msg_evil"; got != want {
		t.Errorf("odd dir = %q, want %q", got, want)
	}
	parts := filepath.Join(res.Threads[1].Dir, "01_2026-12-05_0505_bob@example.org_abcdefghij_UNASSEMBLED")
	got := readDirNames(t, parts)
	want := []string{"att1_report.pdf", "back\\slash.bin", "body.txt", "nested/", "new\nline.bin", "空 白.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("parts copy = %q, want %q", got, want)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "link") {
		t.Errorf("Warnings = %q, want one about the symlink", res.Warnings)
	}
	for _, tr := range res.Threads {
		verifyManifest(t, tr.Dir)
	}
	assertUnchanged(t, src.root, before)
}

func TestExportManyMessagesUsesThreeDigits(t *testing.T) {
	src := newSource(t)
	eml := src.write("shared.eml", emlBytes("shared"))
	msgs := make([]*model.Message, 120)
	for i := range msgs {
		// Identical time, sender and subject: only the sequence number can
		// keep the names apart.
		msgs[i] = &model.Message{
			ID: fmt.Sprintf("m%03d", i), Subject: "Same", Sender: model.Address{Address: "a@example.com"},
			Time: when(1, 10, 0), EMLPath: eml, SnapshotDir: src.snap, State: model.StateOK,
		}
	}
	res, err := Export(context.Background(), []Item{{Thread: thread("big", msgs...), Messages: msgs}},
		Options{OutDir: t.TempDir(), SourceRoot: src.root, Loc: taipei})
	if err != nil {
		t.Fatal(err)
	}
	names := readDirNames(t, res.Threads[0].Dir)
	if len(names) != 122 {
		t.Fatalf("%d entries, want 120 messages + index + manifest", len(names))
	}
	if names[0] != "001_2026-12-01_1000_a@example.com_Same.eml" || names[119] != "120_2026-12-01_1000_a@example.com_Same.eml" {
		t.Errorf("first = %q, 120th = %q", names[0], names[119])
	}
	// Equal times keep the caller's order.
	index, _ := os.ReadFile(filepath.Join(res.Threads[0].Dir, "index.md"))
	if !strings.Contains(string(index), "| 001 |") || !strings.Contains(string(index), "| 120 |") {
		t.Error("index.md does not use three-digit sequence numbers")
	}
	verifyManifest(t, res.Threads[0].Dir)
}

func TestSanitizeName(t *testing.T) {
	long := strings.Repeat("長", 100) // 300 bytes
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{"Hello World", 0, "Hello_World"},
		{"Quarterly report question", 0, "Quarterly_report_question"},
		{"RE: 主旨", 0, "RE_主旨"},
		{"回覆：關於 訂單 #123", 0, "回覆：關於_訂單_#123"},
		{`a/b\c:d*e?f"g<h>i|j`, 0, "abcdefghij"},
		{"tab\there\nnewline\r\n", 0, "tab_here_newline"},
		{"a\x00b\x1fc\x7fd", 0, "abcd"},
		{"  spaced   out  ", 0, "spaced_out"},
		{"a _ _ b__c", 0, "a_b_c"},
		{"full\u3000width\u00a0space", 0, "full_width_space"},
		{"evil\u202egpj.exe", 0, "evilgpj.exe"},
		{"zero\u200bwidth\ufeff", 0, "zerowidth"},
		{"bad\xffutf8", 0, "badutf8"},
		{"alice@example.com", 0, "alice@example.com"},
		{"../../etc/passwd", 0, "etcpasswd"},
		{"..", 0, ""},
		{".hidden.", 0, "hidden"},
		{"", 0, ""},
		{" / : ", 0, ""},
		{"???", 10, ""},
		{"abcdef", 3, "abc"},
		{"abcdef", 6, "abcdef"},
		{"abcdef", 100, "abcdef"},
		{"長長長", 3, "長"},
		{"長長長", 4, "長"},
		{"長長長", 5, "長"},
		{"長長長", 6, "長長"},
		{"長長長", 2, ""},
		{"a長", 3, "a"},
		{"ab cd", 3, "ab"}, // the cut must not leave a trailing separator
		{long, 200, strings.Repeat("長", 66)},
		{"emoji 👍🏽 ok", 0, "emoji_👍🏽_ok"},
		{"emoji 👍🏽 ok", 8, "emoji"},
	}
	for _, tc := range tests {
		got := SanitizeName(tc.in, tc.max)
		if got != tc.want {
			t.Errorf("SanitizeName(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("SanitizeName(%q, %d) is not valid UTF-8", tc.in, tc.max)
		}
		if tc.max > 0 && len(got) > tc.max {
			t.Errorf("SanitizeName(%q, %d) is %d bytes", tc.in, tc.max, len(got))
		}
	}
}

func TestMessageNames(t *testing.T) {
	at := when(9, 11, 26)
	msg := func(from, subject string) *model.Message {
		return &model.Message{Sender: model.Address{Address: from}, Subject: subject, Time: at}
	}
	tests := []struct {
		name string
		seq  int
		m    *model.Message
		want string
	}{
		{"plain", 1, msg("alice@example.com", "主旨"), "01_2026-12-09_1126_alice@example.com_主旨"},
		{"reply", 2, msg("me@example.com", "RE: 主旨"), "02_2026-12-09_1126_me@example.com_RE_主旨"},
		{"empty subject", 3, msg("a@example.com", ""), "03_2026-12-09_1126_a@example.com_no_subject"},
		{"subject of illegal characters only", 4, msg("a@example.com", `<|>:"?*`), "04_2026-12-09_1126_a@example.com_no_subject"},
		{"empty sender", 5, msg("", "Hi"), "05_2026-12-09_1126_unknown_sender_Hi"},
		{"hostile sender", 6, msg("../x/y@example.com", "Hi"), "06_2026-12-09_1126_xy@example.com_Hi"},
		{"other zone", 7, &model.Message{Sender: model.Address{Address: "a@example.com"}, Subject: "Z",
			Time: time.Date(2026, 12, 31, 18, 30, 0, 0, time.UTC)}, "07_2027-01-01_0230_a@example.com_Z"},
	}
	for _, tc := range tests {
		if got := messageBase(tc.seq, 2, tc.m, taipei); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	// Very long subjects and senders: every decorated name stays within the
	// limit, valid UTF-8, and distinct per message.
	longs := []*model.Message{
		msg("alice@example.com", strings.Repeat("超長主旨", 200)),
		msg("alice@example.com", strings.Repeat("超長主旨", 200)),
		msg(strings.Repeat("很長的寄件人", 40)+"@example.com", strings.Repeat("x", 1000)),
		msg("a@example.com", strings.Repeat("word ", 300)),
		msg("a@example.com", strings.Repeat("👍🏽", 100)),
	}
	seen := map[string]bool{}
	for i, m := range longs {
		for _, width := range []int{2, 3, 5} {
			base := messageBase(i+1, width, m, taipei)
			for _, name := range []string{base + ".eml", base + unassembledMark, base + metadataExt} {
				if len(name) > 200 {
					t.Errorf("name is %d bytes: %s", len(name), name)
				}
				if !utf8.ValidString(name) {
					t.Errorf("name is not valid UTF-8: %q", name)
				}
				if seen[name] {
					t.Errorf("name collision: %s", name)
				}
				seen[name] = true
			}
			if len(base) < 150 {
				t.Errorf("long subject truncated too eagerly: %d bytes", len(base))
			}
			if strings.HasSuffix(base, "_") {
				t.Errorf("name ends in a separator: %s", base)
			}
		}
	}
}

func TestThreadDirName(t *testing.T) {
	first := when(9, 11, 26)
	tests := []struct {
		subject, id string
		n           int
		want        string
	}{
		{"Quarterly report question", "a1b2c3d4e5", 3, "2026-12-09_Quarterly_report_question_3msg_a1b2c3d4e5"},
		{"中文主旨：報價單", "ffff000011", 1, "2026-12-09_中文主旨：報價單_1msg_ffff000011"},
		{"", "abc", 2, "2026-12-09_no_subject_2msg_abc"},
		{"x", "", 2, "2026-12-09_x_2msg"},
		{"x", "../up", 2, "2026-12-09_x_2msg_up"},
	}
	for _, tc := range tests {
		if got := threadDirName(first, tc.subject, tc.n, tc.id, taipei); got != tc.want {
			t.Errorf("threadDirName(%q) = %q, want %q", tc.subject, got, tc.want)
		}
	}
	long := threadDirName(first, strings.Repeat("超長主旨", 200), 12345, strings.Repeat("f", 100), taipei)
	if len(long)+len("_9999") > 200 || !utf8.ValidString(long) {
		t.Errorf("long thread name is %d bytes or invalid: %q", len(long), long)
	}
	if !strings.HasSuffix(long, "_12345msg_"+strings.Repeat("f", 32)) {
		t.Errorf("truncation damaged the tail: %q", long)
	}
}

func TestRenderSumsEscaping(t *testing.T) {
	got := string(renderSums(map[string]string{
		"b.eml":       "22",
		"a/x.txt":     "11",
		"c\\d\ne\r.x": "33",
	}))
	want := "11  a/x.txt\n22  b.eml\n\\33  c\\\\d\\ne\\r.x\n"
	if got != want {
		t.Errorf("renderSums = %q, want %q", got, want)
	}
}

func TestIndexCellEscaping(t *testing.T) {
	tests := map[string]string{
		"a|b":            `a\|b`,
		`a\|b`:           `a\\\|b`,
		"line1\r\nline2": "line1 line2",
		"  padded  ":     "padded",
		"中文|標題":          `中文\|標題`,
	}
	for in, want := range tests {
		if got := cell(in); got != want {
			t.Errorf("cell(%q) = %q, want %q", in, got, want)
		}
	}
	spans := map[string]string{
		"plain":   "`plain`",
		"a`b":     "`` a`b ``",
		"a``b`c":  "``` a``b`c ```",
		"":        "（無）",
		"two\nln": "`two ln`",
	}
	for in, want := range spans {
		if got := codeSpan(in, "（無）"); got != want {
			t.Errorf("codeSpan(%q) = %q, want %q", in, got, want)
		}
	}
}

// index.md follows Options.Lang; an empty or unknown Lang means English.
func TestExportIndexLanguage(t *testing.T) {
	src := newSource(t)
	m1 := src.message("a", "alice@example.com", "Hello", when(1, 10, 0))
	m2 := src.message("b", "bob@example.org", "Re: Hello", when(2, 10, 0))
	m3 := src.unassembled("c", "Re: Hello", when(3, 10, 0))
	th := thread("t1", m1, m2, m3)
	read := func(lang string, msgs ...*model.Message) string {
		t.Helper()
		res, err := Export(context.Background(), []Item{{Thread: th, Messages: msgs}},
			Options{OutDir: t.TempDir(), SourceRoot: src.root, Loc: taipei, Lang: lang})
		if err != nil {
			t.Fatal(err)
		}
		index, err := os.ReadFile(filepath.Join(res.Threads[0].Dir, "index.md"))
		if err != nil {
			t.Fatal(err)
		}
		verifyManifest(t, res.Threads[0].Dir)
		return string(index)
	}

	for _, lang := range []string{"", "en", "fr"} {
		idx := read(lang, m1, m2, m3)
		for _, want := range []string{
			"- Query: (none)",
			"- Source: `" + src.root + "`",
			"(time zone Asia/Taipei)",
			"- Thread ID: `t1`",
			"whole conversation (3/3 messages)",
			"not the bytes that travelled over the wire",
			"| # | Time | From | To | Cc | Bcc | Subject | Folders | Attachments | State | Matched in | Output file | Source file | SHA-256 |",
			"| ok |",
			"not assembled",
			"| see SHA256SUMS |",
		} {
			if !strings.Contains(idx, want) {
				t.Errorf("Lang %q: index.md lacks %q:\n%s", lang, want, idx)
			}
		}
		if strings.ContainsAny(idx, "查詢匯出對話") {
			t.Errorf("Lang %q: index.md contains Chinese prose:\n%s", lang, idx)
		}
	}
	if idx := read("en", m2); !strings.Contains(idx, "**partial export** (1/3 messages)") ||
		!strings.Contains(idx, "the other 2 of this conversation were not exported") {
		t.Errorf("English index.md does not flag the partial export:\n%s", idx)
	}
	if idx := read("zh", m1, m2, m3); !strings.Contains(idx, "完整對話（3/3 則）") || !strings.Contains(idx, "| 見 SHA256SUMS |") {
		t.Errorf("zh index.md:\n%s", idx)
	}
}

func TestIndexNeutralisesUntrustedText(t *testing.T) {
	got := cell("a\x1b[2Jb‮c <img src=x> | d")
	if strings.ContainsAny(got, "\x1b‮") {
		t.Errorf("control characters survived: %q", got)
	}
	if want := `a[2Jbc \<img src=x> \| d`; got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
	if got := codeSpan("q\x1b]0;x\x07", "-"); strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("codeSpan kept control characters: %q", got)
	}
}

func TestTildePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for in, want := range map[string]string{
		home:                         "~",
		filepath.Join(home, "mail"):  filepath.Join("~", "mail"),
		home + "-other":              home + "-other",
		filepath.Join("/srv", "exp"): filepath.Join("/srv", "exp"),
	} {
		if got := tildePath(in); got != want {
			t.Errorf("tildePath(%q) = %q, want %q", in, got, want)
		}
	}
}
