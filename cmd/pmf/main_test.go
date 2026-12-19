package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/fixture"
)

// Dates on screen are local time; pin the zone so expectations hold anywhere.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

// setup isolates config and cache and fixes the language.
func setup(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("PMF_LANG", "en")
}

func pmf(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// makeFixture runs "pmf fixture" and returns the export root.
func makeFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "export")
	code, out, errOut := pmf("fixture", dir)
	if code != exitOK || !strings.Contains(out, dir) {
		t.Fatalf("fixture: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	return dir
}

func TestUsageAndExitCodes(t *testing.T) {
	setup(t)
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"search", "-h"}, {"export", "--help"}} {
		code, out, errOut := pmf(args...)
		if code != exitOK || !strings.Contains(out, "Usage:") || errOut != "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	code, out, _ := pmf("version")
	if code != exitOK || !strings.HasPrefix(out, "pmf ") {
		t.Errorf("version: exit %d, %q", code, out)
	}

	usage := []struct {
		args []string
		want string
	}{
		{nil, "Usage:"}, // stdout is not a terminal: usage instead of the UI
		{[]string{"some-dir"}, "Usage:"},
		{[]string{"search"}, "missing export folder"},
		{[]string{"search", "-d", "x", "--bogus"}, "bogus"},
		{[]string{"search", "-d", "x", "stray"}, `unexpected argument "stray"`},
		{[]string{"search", "-d", "x", "-q", "is:nonsense"}, "is:nonsense"},
		{[]string{"export", "-d", "x", "-q", "a"}, "missing output directory"},
		{[]string{"export", "-o", "x", "-q", "a"}, "missing export folder"},
		{[]string{"export", "-d", "x", "-o", "y"}, "export needs a query"},
		{[]string{"check"}, "missing export folder"},
		{[]string{"fixture"}, "exactly one target directory"},
		{[]string{"fixture", "a", "b"}, "exactly one target directory"},
	}
	for _, c := range usage {
		code, out, errOut := pmf(c.args...)
		if code != exitUsage || out != "" || !strings.Contains(errOut, c.want) || !strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 2 mentioning %q", c.args, code, out, errOut, c.want)
		}
	}

	missing := filepath.Join(t.TempDir(), "absent")
	for _, args := range [][]string{
		{"search", "-d", missing, "-q", "a"},
		{"check", "-d", missing},
		{"export", "-d", missing, "-q", "a", "-o", t.TempDir()},
		{"search", "-d", missing, "-f", filepath.Join(missing, "terms.txt")},
	} {
		code, out, errOut := pmf(args...)
		if code != exitError || out != "" || !strings.HasPrefix(errOut, "pmf: ") || strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 1", args, code, out, errOut)
		}
	}
}

func TestUsageInChinese(t *testing.T) {
	setup(t)
	t.Setenv("PMF_LANG", "")
	t.Setenv("LC_ALL", "zh_TW.UTF-8")
	code, out, _ := pmf("help")
	if code != exitOK || !strings.Contains(out, "用法：") {
		t.Errorf("help under a zh locale: exit %d, %q", code, out)
	}
	code, _, errOut := pmf("check")
	if code != exitUsage || !strings.Contains(errOut, "缺少匯出資料夾") {
		t.Errorf("check under a zh locale: exit %d, %q", code, errOut)
	}
}

func TestFixtureThenCheck(t *testing.T) {
	setup(t)
	dir := makeFixture(t)
	if code, _, errOut := pmf("fixture", dir); code != exitError || !strings.Contains(errOut, "refusing to overwrite") {
		t.Errorf("second fixture into the same place: exit %d, %q", code, errOut)
	}
	for _, args := range [][]string{{"check", "-d", dir}, {"check", dir}} {
		code, out, errOut := pmf(args...)
		if code != exitOK {
			t.Fatalf("%v: exit %d, stderr %q", args, code, errOut)
		}
		for _, want := range []string{
			"Export folder: " + dir, "Snapshots: 2", fixture.SnapshotOld, fixture.SnapshotNew,
			"[bad-metadata]", "[missing-body]", "[orphan-eml]", "[unassembled]", ".metadata.json",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: report lacks %q:\n%s", args, want, out)
			}
		}
		if strings.Contains(errOut, "indexing") {
			t.Errorf("check indexed message bodies: %q", errOut)
		}
	}
}

func TestSearchText(t *testing.T) {
	setup(t)
	dir := makeFixture(t)

	code, out, errOut := pmf("search", "-d", dir, "-q", fixture.AddrCcOnly)
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want a thread line and a message line, got:\n%s", out)
	}
	for _, want := range []string{"2026-11-05 → 2026-11-05", "1 msgs (1 matched)", "0 att",
		fixture.AddrAlice, fixture.AddrCcOnly, "Budget review notes", "[Inbox]"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("thread line lacks %q: %s", want, lines[0])
		}
	}
	if !strings.HasPrefix(lines[1], "    2026-11-05 ") || !strings.HasSuffix(lines[1], "— Cc") ||
		!strings.Contains(lines[1], "Alice Chen <"+fixture.AddrAlice+">") {
		t.Errorf("message line = %q", lines[1])
	}
	if !strings.Contains(errOut, "1 conversations, 1 messages match") || !strings.Contains(errOut, "indexing message bodies") {
		t.Errorf("stderr = %q", errOut)
	}

	// Body hits need the deep index, which search waits for by default.
	code, out, _ = pmf("search", "-d", dir, "-q", fixture.KeywordNestedBody)
	if code != exitOK || !strings.Contains(out, "Fwd: Contract renewal") || !strings.Contains(out, "— nested") {
		t.Errorf("nested body search: exit %d\n%s", code, out)
	}
	code, out, errOut = pmf("search", "-d", dir, "-q", fixture.KeywordNestedBody, "--no-deep")
	if code != exitOK || out != "" || !strings.Contains(errOut, "No matches.") || !strings.Contains(errOut, "--no-deep") {
		t.Errorf("--no-deep: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// No match is an answer, not an error.
	code, out, errOut = pmf("search", "-d", dir, "-q", fixture.KeywordHTMLHidden, "--no-cache")
	if code != exitOK || out != "" || !strings.Contains(errOut, "No matches.") {
		t.Errorf("no match: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// -f adds its terms as one OR clause.
	terms := filepath.Join(t.TempDir(), "terms.txt")
	if err := os.WriteFile(terms, []byte("# targets\n"+fixture.AddrCcOnly+"\n\n"+fixture.AddrBccOnly+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = pmf("search", "-d", dir, "-f", terms)
	if code != exitOK || !strings.Contains(out, "Budget review notes") || !strings.Contains(out, "Office move schedule") ||
		!strings.Contains(errOut, "2 conversations, 2 messages match") {
		t.Errorf("-f: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, _ = pmf("search", "-d", dir, "-f", terms, "-q", "is:sent")
	if code != exitOK || strings.Contains(out, "Budget review notes") || !strings.Contains(out, "— Bcc") {
		t.Errorf("-f with -q: exit %d\n%s", code, out)
	}
}

func TestSearchJSON(t *testing.T) {
	setup(t)
	dir := makeFixture(t)
	code, out, errOut := pmf("search", "-d", dir, "-q", "att:"+fixture.AttPDF+",absent-term", "--json")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var got jsonResult
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("stdout is not the documented JSON: %v\n%s", err, out)
	}
	if got.Query != "att:"+fixture.AttPDF+",absent-term" || got.Root != dir || !got.Deep || got.Threads != 1 || got.Messages != 1 {
		t.Errorf("header = %+v", got)
	}
	if len(got.TermCounts) != 2 || got.TermCounts[0].Count != 1 || got.TermCounts[0].Field != "att" || got.TermCounts[1].Count != 0 {
		t.Errorf("term_counts = %+v", got.TermCounts)
	}
	th := got.Results[0]
	if th.Subject != "Project Lighthouse kickoff" || th.Messages != 3 || th.Matched != 1 || th.Attachments != 2 ||
		len(th.Participants) != 3 || len(th.ID) != 10 || th.First.IsZero() || !th.Last.After(th.First) {
		t.Errorf("thread = %+v", th)
	}
	if len(th.Hits) != 1 {
		t.Fatalf("hits = %+v", th.Hits)
	}
	m := th.Hits[0]
	if m.From != "Morgan Example <"+fixture.AddrMe+">" || m.State != "ok" || !strings.HasSuffix(m.Path, ".eml") ||
		len(m.Attachments) != 2 || len(m.Hits) != 1 || m.Hits[0].Location != "attachment" || m.Hits[0].Term != fixture.AttPDF {
		t.Errorf("message = %+v", m)
	}

	// Scripts must be able to rely on arrays being arrays, also when empty.
	code, out, _ = pmf("search", "-d", dir, "-q", "is:sent "+fixture.KeywordHTMLHidden, "--json", "--no-deep")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{`"results": []`, `"deep": false`, `"threads": 0`} {
		if !strings.Contains(out, want) {
			t.Errorf("empty JSON result lacks %s:\n%s", want, out)
		}
	}
}

func TestExport(t *testing.T) {
	setup(t)
	dir := makeFixture(t)
	q := "att:" + fixture.AttPDF

	count := func(out string) (dirs []string, eml int) {
		t.Helper()
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		for _, d := range lines[1:] {
			dirs = append(dirs, d)
			entries, err := os.ReadDir(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".eml") {
					eml++
				}
			}
			for _, name := range []string{"index.md", "SHA256SUMS", "metadata"} {
				if _, err := os.Stat(filepath.Join(d, name)); err != nil {
					t.Errorf("export lacks %s: %v", name, err)
				}
			}
		}
		return dirs, eml
	}

	whole := filepath.Join(t.TempDir(), "whole")
	code, out, errOut := pmf("export", "-d", dir, "-q", q, "-o", whole)
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.HasPrefix(out, "Exported 1 conversations, ") || !strings.Contains(out, " to "+whole+"\n") {
		t.Errorf("summary = %q", out)
	}
	if !strings.Contains(errOut, "exporting: 3/3 messages") {
		t.Errorf("no progress on stderr: %q", errOut)
	}
	dirs, eml := count(out)
	if len(dirs) != 1 || eml != 3 || filepath.Dir(dirs[0]) != whole {
		t.Errorf("whole-thread export: dirs %v, %d .eml files", dirs, eml)
	}
	index, _ := os.ReadFile(filepath.Join(dirs[0], "index.md"))
	if !strings.Contains(string(index), "- Query: `"+q+"`") || !strings.Contains(string(index), "| attachment |") {
		t.Errorf("index.md is not the English one or lacks the match note:\n%s", index)
	}

	matched := filepath.Join(t.TempDir(), "matched")
	code, out, errOut = pmf("export", "-d", dir, "-q", q, "-o", matched, "--matched-only")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if dirs, eml := count(out); len(dirs) != 1 || eml != 1 {
		t.Errorf("matched-only export: dirs %v, %d .eml files", dirs, eml)
	}

	// The same output directory again: nothing is overwritten.
	code, out, _ = pmf("export", "-d", dir, "-q", q, "-o", matched, "--matched-only")
	if dirs, _ := count(out); code != exitOK || len(dirs) != 1 || !strings.HasSuffix(dirs[0], "_2") {
		t.Errorf("second export: exit %d, dirs %v", code, dirs)
	}

	nothing := filepath.Join(t.TempDir(), "nothing")
	code, out, errOut = pmf("export", "-d", dir, "-q", fixture.KeywordHTMLHidden, "-o", nothing)
	if code != exitOK || out != "" || !strings.Contains(errOut, "No matches.") {
		t.Errorf("export without matches: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(nothing); err == nil {
		t.Error("an export without matches created its output directory")
	}

	code, out, errOut = pmf("export", "-d", dir, "-q", q, "-o", filepath.Join(dir, "inside"))
	if code != exitError || out != "" || !strings.Contains(errOut, "read-only") {
		t.Errorf("export into the source: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "inside")); err == nil {
		t.Error("export created a directory inside the source")
	}

	// In Chinese the index follows.
	t.Setenv("PMF_LANG", "zh")
	zh := filepath.Join(t.TempDir(), "zh")
	code, out, _ = pmf("export", "-d", dir, "-q", q, "-o", zh)
	if code != exitOK || !strings.HasPrefix(out, "已匯出 1 個對話") {
		t.Fatalf("zh export: exit %d, %q", code, out)
	}
	dirs, _ = count(out)
	index, _ = os.ReadFile(filepath.Join(dirs[0], "index.md"))
	if !strings.Contains(string(index), "- 查詢：`"+q+"`") {
		t.Errorf("index.md is not Chinese:\n%s", index)
	}
}

// Mail is untrusted: escape sequences in a subject or a sender name must not
// reach the terminal through the text output. JSON keeps the raw value,
// which its own escaping neutralises.
func TestSearchStripsControlSequences(t *testing.T) {
	setup(t)
	dir := makeFixture(t)
	const evil = "\x1b[2J\x1b]0;pwned\x07"
	var meta string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && meta == "" && strings.HasSuffix(path, ".metadata.json") {
			data, rerr := os.ReadFile(path)
			if rerr == nil && bytes.Contains(data, []byte(`"Bakery order for Saturday"`)) &&
				strings.Contains(path, fixture.SnapshotNew) {
				meta = path
			}
		}
		return err
	})
	if err != nil || meta == "" {
		t.Fatalf("fixture message not found: %v", err)
	}
	data, _ := os.ReadFile(meta)
	esc, _ := json.Marshal(evil + "Bakery")
	name, _ := json.Marshal(evil + "Bob Stone")
	data = bytes.Replace(data, []byte(`"Bakery`), esc[:len(esc)-1], 1)
	data = bytes.Replace(data, []byte(`"Bob Stone"`), name, 1)
	if err := os.WriteFile(meta, data, 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := pmf("search", "-d", dir, "-q", "subject:bakery")
	if code != exitOK || !strings.Contains(out, "pwnedBakery order for Saturday") || !strings.Contains(out, "pwnedBob Stone") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	for name, s := range map[string]string{"stdout": out, "stderr": errOut} {
		if strings.ContainsAny(s, "\x1b\x07") {
			t.Errorf("search %s contains control characters: %q", name, s)
		}
	}
	code, out, _ = pmf("search", "-d", dir, "-q", "subject:bakery", "--json")
	if code != exitOK || strings.ContainsAny(out, "\x1b\x07") || !strings.Contains(out, `\u001b[2J\u001b]0;pwned\u0007Bakery`) {
		t.Errorf("JSON output: exit %d\n%s", code, out)
	}
	code, out, _ = pmf("check", "-d", dir)
	if code != exitOK || strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("check output: exit %d, %q", code, out)
	}
}
