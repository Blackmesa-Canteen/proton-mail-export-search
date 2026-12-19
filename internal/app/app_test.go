package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/fixture"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/i18n"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/query"
)

// isolate points config and cache at temp directories so tests never touch
// the real home directory.
func isolate(t *testing.T) (cacheHome string) {
	t.Helper()
	cacheHome = t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	return cacheHome
}

func openFixture(t *testing.T) (*Session, *fixture.Info) {
	t.Helper()
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), info.Root, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BuildDeep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	return s, info
}

func search(t *testing.T, s *Session, q string) *SearchResult {
	t.Helper()
	parsed, err := query.Parse(q)
	if err != nil {
		t.Fatalf("Parse(%q): %v", q, err)
	}
	return s.Search(parsed)
}

// matchedKeys returns the fixture scenario keys of the matching messages.
func matchedKeys(info *fixture.Info, res *SearchResult) []string {
	byID := map[string]string{}
	for key, id := range info.IDs {
		byID[id] = key
	}
	var keys []string
	for _, th := range res.Threads {
		for _, m := range th.Matched {
			keys = append(keys, byID[m.ID])
		}
	}
	sort.Strings(keys)
	return keys
}

func hitsOf(res *SearchResult, id string) []query.Hit {
	for _, th := range res.Threads {
		if h, ok := th.Hits[id]; ok {
			return h
		}
	}
	return nil
}

type tree map[string]string // relative path → "mode size mtime sha256"

func snapshotTree(t *testing.T, root string) tree {
	t.Helper()
	out := tree{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		desc := info.Mode().String()
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			desc += " " + info.ModTime().String() + " " + hex.EncodeToString(sum[:])
		}
		out[rel] = desc
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertUnchanged(t *testing.T, root string, before tree) {
	t.Helper()
	after := snapshotTree(t, root)
	for p, d := range before {
		if after[p] != d {
			t.Errorf("source changed: %s: %q -> %q", p, d, after[p])
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("source gained %s", p)
		}
	}
}

func TestTargetsAreFoundWhereExpected(t *testing.T) {
	s, info := openFixture(t)
	cases := []struct {
		query string
		key   string
		locs  []query.Loc
	}{
		{fixture.AddrCcOnly, fixture.KeyCcOnly, []query.Loc{query.LocCC}},
		{fixture.AddrBccOnly, fixture.KeyBccOnly, []query.Loc{query.LocBCC}},
		{fixture.AddrForwardedBody, fixture.KeyForwardInline, []query.Loc{query.LocBody}},
		{fixture.AddrNested, fixture.KeyForwardAttached, []query.Loc{query.LocNested}},
		{fixture.AddrAliasOriginal, fixture.KeyAlias, []query.Loc{query.LocFrom, query.LocHeader}},
		{fixture.KeywordDKIM, fixture.KeyNewsletter, []query.Loc{query.LocFrom}},
		{fixture.KeywordBody, fixture.KeyPlain, []query.Loc{query.LocBody}},
		{fixture.KeywordNestedBody, fixture.KeyForwardAttached, []query.Loc{query.LocNested}},
		{fixture.KeywordChineseSubject, fixture.KeyChinese, []query.Loc{query.LocSubject}},
		// Proton copies the sender into ReplyTos, so the name is there too.
		{fixture.KeywordChineseName, fixture.KeyChinese, []query.Loc{query.LocFrom, query.LocReplyTo}},
		{fixture.KeywordHTMLBody, fixture.KeyChinese, []query.Loc{query.LocBody}},
		{fixture.KeywordUnassembledBody, fixture.KeyUnassembled, []query.Loc{query.LocBody}},
	}
	for _, c := range cases {
		res := search(t, s, c.query)
		if got := matchedKeys(info, res); !slices.Equal(got, []string{c.key}) {
			t.Errorf("%q matched %v, want only %s", c.query, got, c.key)
			continue
		}
		if len(res.Threads) != 1 || res.Messages != 1 {
			t.Errorf("%q: %d threads, %d messages, want 1 and 1", c.query, len(res.Threads), res.Messages)
		}
		var locs []query.Loc
		for _, h := range hitsOf(res, info.IDs[c.key]) {
			locs = append(locs, h.Loc)
		}
		if !slices.Equal(locs, c.locs) {
			t.Errorf("%q hit %v, want %v", c.query, locs, c.locs)
		}
		if len(res.TermCounts) != 1 || res.TermCounts[0].Count != 1 {
			t.Errorf("%q: TermCounts = %+v", c.query, res.TermCounts)
		}
	}

	// The DKIM signature blob spells the keyword, but must not count.
	if slices.Contains(matchedKeys(info, search(t, s, fixture.KeywordDKIM)), fixture.KeyDKIM) {
		t.Errorf("%q matched the base64 of a DKIM signature", fixture.KeywordDKIM)
	}
	res := search(t, s, fixture.KeywordHTMLHidden)
	if len(res.Threads) != 0 || res.Messages != 0 {
		t.Errorf("%q (only inside <style>/<script>) matched %v", fixture.KeywordHTMLHidden, matchedKeys(info, res))
	}
	if res.TermCounts[0].Count != 0 {
		t.Errorf("TermCounts for a term without hits = %+v", res.TermCounts)
	}
}

func TestAliasHitNamesTheHeader(t *testing.T) {
	s, info := openFixture(t)
	res := search(t, s, fixture.AddrAliasOriginal)
	note := HitNote(hitsOf(res, info.IDs[fixture.KeyAlias]))
	if note != "From, header (X-Original-To)" {
		t.Errorf("HitNote = %q", note)
	}
	if got := MatchNotes(res.Threads); got[info.IDs[fixture.KeyAlias]] != note || len(got) != 1 {
		t.Errorf("MatchNotes = %v", got)
	}
}

func TestThreading(t *testing.T) {
	s, info := openFixture(t)
	msgs := map[string]*model.Message{}
	for _, m := range s.Scan.Messages {
		msgs[m.ID] = m
	}
	thread := func(key string) *model.Thread {
		t.Helper()
		m := msgs[info.IDs[key]]
		if m == nil {
			t.Fatalf("message %s was not loaded", key)
		}
		th := s.Thread(m.ThreadID)
		if th == nil {
			t.Fatalf("no thread for %s", key)
		}
		return th
	}

	conv := thread(fixture.KeyThread1)
	var ids []string
	for _, m := range conv.Messages {
		ids = append(ids, m.ID)
	}
	want := []string{info.IDs[fixture.KeyThread1], info.IDs[fixture.KeyThread2], info.IDs[fixture.KeyThread3]}
	if !slices.Equal(ids, want) {
		t.Errorf("three-message thread = %v, want %v", ids, want)
	}

	// A hit on one message brings the whole conversation into the result.
	res := search(t, s, "att:"+fixture.AttPDF)
	if len(res.Threads) != 1 || res.Threads[0].Thread != conv || len(res.Threads[0].Matched) != 1 ||
		res.Threads[0].Matched[0].ID != info.IDs[fixture.KeyThread2] {
		t.Errorf("attachment search: %+v", res.Threads)
	}

	a, b := thread(fixture.KeyNoRefsOriginal), thread(fixture.KeyNoRefsReply)
	if a == b {
		t.Fatal("a reply without References was merged by subject")
	}
	if !slices.Contains(a.Related, b.ID) || !slices.Contains(b.Related, a.ID) {
		t.Errorf("no-references pair is not mutually related: %v / %v", a.Related, b.Related)
	}
}

func TestBooleanQueries(t *testing.T) {
	s, info := openFixture(t)
	or := search(t, s, fixture.KeywordBody+","+fixture.KeywordNestedBody)
	if got, want := matchedKeys(info, or), []string{fixture.KeyForwardAttached, fixture.KeyPlain}; !slices.Equal(got, want) {
		t.Errorf("OR matched %v, want %v", got, want)
	}
	if len(or.TermCounts) != 2 || or.TermCounts[0].Count != 1 || or.TermCounts[1].Count != 1 {
		t.Errorf("OR TermCounts = %+v", or.TermCounts)
	}
	if got := matchedKeys(info, search(t, s, fixture.KeywordBody+" "+fixture.KeywordNestedBody)); len(got) != 0 {
		t.Errorf("AND of two terms from different messages matched %v", got)
	}
	if got := matchedKeys(info, search(t, s, "from:"+fixture.AddrBob+" "+fixture.KeywordBody)); !slices.Equal(got, []string{fixture.KeyPlain}) {
		t.Errorf("AND matched %v, want %s", got, fixture.KeyPlain)
	}
	if got := matchedKeys(info, search(t, s, fixture.KeywordBody+" -from:"+fixture.AddrBob)); len(got) != 0 {
		t.Errorf("negation matched %v", got)
	}
	all := search(t, s, "")
	if all.Messages != len(s.Scan.Messages) || len(all.Threads) != len(s.Threads) {
		t.Errorf("empty query: %d messages in %d threads, want %d in %d",
			all.Messages, len(all.Threads), len(s.Scan.Messages), len(s.Threads))
	}
}

func TestTermFile(t *testing.T) {
	s, info := openFixture(t)
	path := filepath.Join(t.TempDir(), "addresses.txt")
	content := "\ufeff# people of interest\n\n  " + fixture.AddrCcOnly + "  \r\n" + fixture.AddrBccOnly +
		"\n   # indented comment\nNina Nested\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	terms, err := ReadTermFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{fixture.AddrCcOnly, fixture.AddrBccOnly, "Nina Nested"}; !slices.Equal(terms, want) {
		t.Fatalf("terms = %q, want %q", terms, want)
	}
	merged := MergeTerms("", terms)
	if want := fixture.AddrCcOnly + "," + fixture.AddrBccOnly + `,"Nina Nested"`; merged != want {
		t.Errorf("MergeTerms = %q, want %q", merged, want)
	}
	got := matchedKeys(info, search(t, s, merged))
	if want := []string{fixture.KeyBccOnly, fixture.KeyCcOnly, fixture.KeyForwardAttached}; !slices.Equal(got, want) {
		t.Errorf("file query matched %v, want %v", got, want)
	}
	// Combined with a query the file is one more AND clause.
	got = matchedKeys(info, search(t, s, MergeTerms("is:sent", terms)))
	if !slices.Equal(got, []string{fixture.KeyBccOnly}) {
		t.Errorf("is:sent + file matched %v", got)
	}

	for in, want := range map[string]string{
		"plain@example.com": "plain@example.com",
		"a, b":              `"a, b"`,
		"-dash":             `"-dash"`,
		"from:x":            `"from:x"`,
		`say "hi"`:          `"say hi"`,
	} {
		if got := QuoteTerm(in); got != want {
			t.Errorf("QuoteTerm(%q) = %q, want %q", in, got, want)
		}
	}
	// Quoted terms must survive the parser as single literal alternatives.
	q, err := query.Parse(MergeTerms("x", []string{"a, b", "-dash", "from:x"}))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, term := range q.Terms() {
		texts = append(texts, term.Field+"|"+term.Text)
	}
	if want := []string{"|x", "|a, b", "|-dash", "|from:x"}; !slices.Equal(texts, want) {
		t.Errorf("parsed terms = %q, want %q", texts, want)
	}

	empty := filepath.Join(t.TempDir(), "empty.txt")
	os.WriteFile(empty, []byte("# nothing\n\n"), 0o600)
	if _, err := ReadTermFile(empty); err == nil {
		t.Error("a file without terms is not an error")
	}
	if _, err := ReadTermFile(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("a missing file is not an error")
	}
}

// exported lists the files of an export directory by relative path.
func exported(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		files[filepath.ToSlash(rel)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func emlHashes(files map[string][]byte) []string {
	var sums []string
	for name, data := range files {
		if strings.HasSuffix(name, ".eml") {
			sum := sha256.Sum256(data)
			sums = append(sums, hex.EncodeToString(sum[:]))
		}
	}
	sort.Strings(sums)
	return sums
}

func sourceHashes(t *testing.T, msgs []*model.Message) []string {
	t.Helper()
	var sums []string
	for _, m := range msgs {
		data, err := os.ReadFile(m.EMLPath)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		sums = append(sums, hex.EncodeToString(sum[:]))
	}
	sort.Strings(sums)
	return sums
}

// verifySums checks SHA256SUMS the way "sha256sum -c" would and that it
// covers every other file.
func verifySums(t *testing.T, files map[string][]byte) {
	t.Helper()
	manifest, ok := files["SHA256SUMS"]
	if !ok {
		t.Fatal("no SHA256SUMS")
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(manifest)), "\n") {
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			t.Fatalf("malformed SHA256SUMS line %q", line)
		}
		data, ok := files[name]
		if !ok {
			t.Errorf("SHA256SUMS lists %q, which does not exist", name)
			continue
		}
		if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
			t.Errorf("SHA256SUMS: wrong hash for %s", name)
		}
		listed[name] = true
	}
	for name := range files {
		if name != "SHA256SUMS" && !listed[name] {
			t.Errorf("SHA256SUMS does not cover %s", name)
		}
	}
}

func TestExportModesAndReadOnlySource(t *testing.T) {
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, info.Root)

	ctx := context.Background()
	s, err := Open(ctx, info.Root, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s.CacheDir == "" || within(s.CacheDir, info.Root) {
		t.Fatalf("CacheDir = %q (%s)", s.CacheDir, s.CacheNote)
	}
	if err := s.BuildDeep(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(s.CacheDir); len(entries) == 0 {
		t.Error("the deep index cache was not written")
	}

	res := search(t, s, "att:"+fixture.AttPDF)
	if len(res.Threads) != 1 {
		t.Fatalf("threads = %d", len(res.Threads))
	}
	th := res.Threads[0]
	if n := CountMessages(res.Threads, false); n != 3 {
		t.Errorf("whole-thread message count = %d", n)
	}
	if n := CountMessages(res.Threads, true); n != 1 {
		t.Errorf("matched-only message count = %d", n)
	}

	for _, c := range []struct {
		name        string
		matchedOnly bool
		want        []*model.Message
		scope       string
	}{
		{"whole", false, th.Thread.Messages, "whole conversation (3/3 messages)"},
		{"matched", true, th.Matched, "**partial export** (1/3 messages)"},
	} {
		out := filepath.Join(t.TempDir(), c.name)
		var last [2]int
		result, err := s.Export(ctx, res.Threads, ExportOptions{
			OutDir: out, Query: res.Query.Raw, Lang: "en", MatchedOnly: c.matchedOnly,
			Progress: func(done, total int) { last = [2]int{done, total} },
		})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(result.Threads) != 1 || len(result.Warnings) != 0 {
			t.Fatalf("%s: result = %+v", c.name, result)
		}
		if last != [2]int{len(c.want), len(c.want)} {
			t.Errorf("%s: final progress = %v", c.name, last)
		}
		files := exported(t, result.Threads[0].Dir)
		if got, want := emlHashes(files), sourceHashes(t, c.want); !slices.Equal(got, want) {
			t.Errorf("%s: exported .eml files differ from the %d source messages (%d exported)", c.name, len(want), len(got))
		}
		metadata := 0
		for name := range files {
			if strings.HasPrefix(name, "metadata/") {
				metadata++
			}
		}
		if metadata != len(c.want) {
			t.Errorf("%s: %d metadata files, want %d", c.name, metadata, len(c.want))
		}
		verifySums(t, files)
		index := string(files["index.md"])
		for _, want := range []string{c.scope, "att:" + fixture.AttPDF, "| attachment |", info.Root} {
			if !strings.Contains(index, want) {
				t.Errorf("%s: index.md lacks %q", c.name, want)
			}
		}
	}

	// The read-only rule holds for exports too.
	if _, err := s.Export(ctx, res.Threads, ExportOptions{OutDir: filepath.Join(info.Root, "out")}); err == nil {
		t.Error("export into the source folder was not refused")
	}
	if items := Items([]ThreadHit{{Thread: th.Thread}}, true); len(items) != 1 || len(items[0].Messages) != 3 {
		t.Errorf("a hand-picked thread without hits is not exported whole: %+v", items)
	}
	if lines := s.HealthReport(i18n.For(i18n.EN)); len(lines) == 0 {
		t.Error("empty health report")
	}

	assertUnchanged(t, info.Root, before)
}

func TestCacheNeverInsideSource(t *testing.T) {
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, info.Root)

	// A symlink outside the export pointing into it must be seen through.
	link := filepath.Join(t.TempDir(), "cache-link")
	if err := os.Symlink(info.AccountDir, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	for _, cacheHome := range []string{filepath.Join(info.Root, "nested", "cache"), info.Root, link} {
		t.Setenv("XDG_CACHE_HOME", cacheHome)
		s, err := Open(context.Background(), info.Root, OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if s.CacheDir != "" || s.CacheNote == "" {
			t.Errorf("XDG_CACHE_HOME=%s: CacheDir = %q, note %q", cacheHome, s.CacheDir, s.CacheNote)
		}
		if err := s.BuildDeep(context.Background(), nil); err != nil {
			t.Errorf("BuildDeep without cache: %v", err)
		}
		if got := matchedKeys(info, search(t, s, fixture.KeywordBody)); !slices.Equal(got, []string{fixture.KeyPlain}) {
			t.Errorf("search without cache matched %v", got)
		}
	}
	assertUnchanged(t, info.Root, before)

	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s, err := Open(context.Background(), info.Root, OpenOptions{NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.CacheDir != "" || s.CacheNote != "" {
		t.Errorf("NoCache: CacheDir = %q, note %q", s.CacheDir, s.CacheNote)
	}
	if _, err := Open(context.Background(), filepath.Join(t.TempDir(), "absent"), OpenOptions{}); err == nil {
		t.Error("opening a missing folder is not an error")
	}
}

func TestHealthReport(t *testing.T) {
	s, _ := openFixture(t)
	for _, lang := range []i18n.Lang{i18n.EN, i18n.ZH} {
		tr := i18n.For(lang)
		report := strings.Join(s.HealthReport(tr), "\n")
		for _, kind := range []string{"bad-metadata", "missing-body", "orphan-eml", "unassembled"} {
			if !strings.Contains(report, "["+kind+"] "+tr.IssueKinds[kind]) {
				t.Errorf("%s report lacks the %s group:\n%s", lang, kind, report)
			}
		}
		if !strings.Contains(report, fixture.SnapshotNew) || !strings.Contains(report, ".metadata.json") {
			t.Errorf("%s report lacks snapshot names or paths:\n%s", lang, report)
		}
	}
}
