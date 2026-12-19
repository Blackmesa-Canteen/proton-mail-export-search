package deep

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// snapshot writes n small messages into a fresh snapshot directory.
func snapshot(t testing.TB, n int) (dir string, msgs []*model.Message) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "mail_20261201_090000")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		raw := eml([]string{"From: a@example.com", fmt.Sprintf("Subject: s%d", i), "Content-Type: text/plain; charset=utf-8"},
			fmt.Sprintf("Body Number %d", i))
		msgs = append(msgs, writeMsg(t, dir, fmt.Sprintf("id%d", i), raw))
	}
	return dir, msgs
}

// counting wraps ix.parse so tests can tell a cache hit from a re-parse.
func counting(ix *Index) *atomic.Int64 {
	var n atomic.Int64
	inner := ix.parse
	ix.parse = func(m *model.Message) (*Parsed, error) {
		n.Add(1)
		return inner(m)
	}
	return &n
}

// tree lists every file under dir with size and mtime, to prove the source
// was not touched.
func tree(t testing.TB, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%s %d %d %v", path, fi.Size(), fi.ModTime().UnixNano(), fi.Mode()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func cacheFiles(t testing.TB, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestBuildAndGet(t *testing.T) {
	src, msgs := snapshot(t, 25)
	msgs = append(msgs, nil, &model.Message{ID: "missing", SnapshotDir: src, State: model.StateMissing})
	before := tree(t, src)

	ix := Open("")
	if ix.Get("id0") != nil {
		t.Error("Get before Build should be nil")
	}
	var calls []int
	err := ix.Build(context.Background(), msgs, func(done, total int) {
		if total != len(msgs) {
			t.Errorf("total = %d", total)
		}
		calls = append(calls, done)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != len(msgs) || calls[len(calls)-1] != len(msgs) || !sort.IntsAreSorted(calls) {
		t.Errorf("progress calls = %v", calls)
	}
	for i := 0; i < 25; i++ {
		d := ix.Get(fmt.Sprintf("id%d", i))
		if d == nil || d.Body != fmt.Sprintf("body number %d", i) || d.Err != "" {
			t.Fatalf("doc %d = %+v", i, d)
		}
	}
	if d := ix.Get("missing"); d == nil || *d != (model.DeepDoc{}) {
		t.Errorf("missing doc = %+v, want empty", d)
	}
	if ix.Get("unknown") != nil {
		t.Error("unknown ID should be nil")
	}
	if after := tree(t, src); after != before {
		t.Errorf("source folder changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if err := ix.Build(context.Background(), nil, nil); err != nil {
		t.Errorf("empty Build: %v", err)
	}
}

func TestCacheHitSkipsParsing(t *testing.T) {
	src, msgs := snapshot(t, 20)
	cache := filepath.Join(t.TempDir(), "cache", "pmf")
	before := tree(t, src)

	ix1 := Open(cache)
	n1 := counting(ix1)
	if err := ix1.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if n1.Load() != 20 {
		t.Fatalf("first build parsed %d, want 20", n1.Load())
	}
	files := cacheFiles(t, cache)
	if len(files) != 1 || !strings.HasSuffix(files[0], ".gob.gz") || len(files[0]) != 40+len(".gob.gz") {
		t.Fatalf("cache files = %v, want one <sha1>.gob.gz", files)
	}
	if fi, err := os.Stat(filepath.Join(cache, files[0])); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("cache file mode = %v (err %v), want 0600: it holds mail text", fi.Mode(), err)
	}

	// Second process: parsing would now fail loudly, and is also counted.
	ix2 := Open(cache)
	var n2 atomic.Int64
	ix2.parse = func(m *model.Message) (*Parsed, error) {
		n2.Add(1)
		return nil, errors.New("must not be called on a cache hit")
	}
	stat0, _ := os.Stat(filepath.Join(cache, files[0]))
	if err := ix2.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if n2.Load() != 0 {
		t.Errorf("second build parsed %d messages, want 0", n2.Load())
	}
	for i := range 20 {
		if d := ix2.Get(fmt.Sprintf("id%d", i)); d == nil || d.Body != fmt.Sprintf("body number %d", i) || d.Err != "" {
			t.Fatalf("cached doc %d = %+v", i, d)
		}
	}
	// Nothing changed, so the cache file should not have been rewritten.
	if stat1, _ := os.Stat(filepath.Join(cache, files[0])); !stat1.ModTime().Equal(stat0.ModTime()) {
		t.Error("cache file rewritten although nothing changed")
	}
	if after := tree(t, src); after != before {
		t.Error("source folder changed")
	}
	if left := cacheFiles(t, cache); len(left) != 1 {
		t.Errorf("stray files in cache dir: %v", left)
	}
}

func TestCacheInvalidation(t *testing.T) {
	_, msgs := snapshot(t, 6)
	cache := t.TempDir()
	if err := Open(cache).Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}

	// id1: same size, new mtime. id2: new size, mtime restored.
	fi1, _ := os.Stat(msgs[1].EMLPath)
	raw1, _ := os.ReadFile(msgs[1].EMLPath)
	changed1 := strings.Replace(string(raw1), "Body Number 1", "Edit Number 1", 1)
	if len(changed1) != len(raw1) {
		t.Fatal("test bug: size must stay the same")
	}
	os.WriteFile(msgs[1].EMLPath, []byte(changed1), 0o600)
	os.Chtimes(msgs[1].EMLPath, time.Now(), fi1.ModTime().Add(3*time.Second))

	fi2, _ := os.Stat(msgs[2].EMLPath)
	raw2, _ := os.ReadFile(msgs[2].EMLPath)
	os.WriteFile(msgs[2].EMLPath, append(raw2, " plus appended"...), 0o600)
	os.Chtimes(msgs[2].EMLPath, time.Now(), fi2.ModTime())

	ix := Open(cache)
	n := counting(ix)
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Errorf("re-parsed %d messages, want exactly the 2 changed ones", n.Load())
	}
	if d := ix.Get("id1"); d.Body != "edit number 1" {
		t.Errorf("id1 = %q", d.Body)
	}
	if d := ix.Get("id2"); d.Body != "body number 2 plus appended" {
		t.Errorf("id2 = %q", d.Body)
	}
	if d := ix.Get("id3"); d.Body != "body number 3" {
		t.Errorf("id3 = %q", d.Body)
	}

	// The refreshed entries were saved.
	ix = Open(cache)
	n = counting(ix)
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 0 || ix.Get("id1").Body != "edit number 1" {
		t.Errorf("after refresh: parsed %d, id1 = %q", n.Load(), ix.Get("id1").Body)
	}
}

func TestCacheDropsVanishedMessages(t *testing.T) {
	dir, msgs := snapshot(t, 10)
	cache := t.TempDir()
	if err := Open(cache).Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(dir)
	path := filepath.Join(cache, cacheFiles(t, cache)[0])
	if got := len(loadCacheFile(path, abs)); got != 10 {
		t.Fatalf("cache has %d entries, want 10", got)
	}

	ix := Open(cache)
	n := counting(ix)
	if err := ix.Build(context.Background(), msgs[:4], nil); err != nil {
		t.Fatal(err)
	}
	entries := loadCacheFile(path, abs)
	if len(entries) != 4 || n.Load() != 0 {
		t.Errorf("cache has %d entries after shrinking to 4 messages (parsed %d)", len(entries), n.Load())
	}
	if _, ok := entries["id9"]; ok {
		t.Error("entry for a message no longer present survived")
	}
}

func TestCorruptCacheIsRebuilt(t *testing.T) {
	_, msgs := snapshot(t, 5)
	cache := t.TempDir()
	if err := Open(cache).Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cache, cacheFiles(t, cache)[0])
	good, _ := os.ReadFile(path)

	for name, content := range map[string][]byte{
		"garbage":   []byte("this is not gzip"),
		"empty":     {},
		"truncated": good[:len(good)/2],
		"bitflip":   append(append([]byte{}, good[:len(good)-12]...), 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			ix := Open(cache)
			n := counting(ix)
			if err := ix.Build(context.Background(), msgs, nil); err != nil {
				t.Fatalf("a corrupt cache must not be an error: %v", err)
			}
			if n.Load() != 5 || ix.Get("id4").Body != "body number 4" {
				t.Errorf("parsed %d, id4 = %+v", n.Load(), ix.Get("id4"))
			}
			// And the rebuilt file is valid again.
			ix = Open(cache)
			n = counting(ix)
			if err := ix.Build(context.Background(), msgs, nil); err != nil || n.Load() != 0 {
				t.Errorf("after rebuild: err %v, parsed %d", err, n.Load())
			}
		})
	}

	t.Run("unreadable", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		os.Chmod(path, 0)
		defer os.Chmod(path, 0o600)
		ix := Open(cache)
		n := counting(ix)
		if err := ix.Build(context.Background(), msgs, nil); err != nil {
			t.Fatalf("an unreadable cache must not be an error: %v", err)
		}
		if n.Load() != 5 {
			t.Errorf("parsed %d, want 5", n.Load())
		}
	})
}

func TestErrorsAreRecordedNotFatal(t *testing.T) {
	_, msgs := snapshot(t, 4)
	// id1 is malformed (deterministic, so cacheable); id2's file is gone
	// (transient, so not cached); id3 makes the parser panic.
	os.WriteFile(msgs[1].EMLPath, []byte("Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nPartial Text"), 0o600)
	os.Remove(msgs[2].EMLPath)
	cache := t.TempDir()

	ix := Open(cache)
	inner := ix.parse
	ix.parse = func(m *model.Message) (*Parsed, error) {
		if m.ID == "id3" {
			panic("boom")
		}
		return inner(m)
	}
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatalf("per-message failures must not fail Build: %v", err)
	}
	if d := ix.Get("id0"); d == nil || d.Err != "" {
		t.Errorf("id0 = %+v", d)
	}
	if d := ix.Get("id1"); d == nil || d.Err == "" || d.Body != "partial text" {
		t.Errorf("malformed: %+v, want partial body and Err", d)
	}
	if d := ix.Get("id2"); d == nil || d.Err == "" {
		t.Errorf("unreadable: %+v, want Err", d)
	}
	if d := ix.Get("id3"); d == nil || !strings.Contains(d.Err, "boom") {
		t.Errorf("panic: %+v, want Err mentioning the panic", d)
	}

	ix = Open(cache)
	n := counting(ix)
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	// id2 (source error) and id3 (panic) are retried; id0 and id1 are cached.
	if n.Load() != 2 {
		t.Errorf("second build parsed %d, want 2", n.Load())
	}
	if d := ix.Get("id1"); d.Err == "" || d.Body != "partial text" {
		t.Errorf("cached malformed doc lost its Err: %+v", d)
	}
}

func TestUnreadableEMLOnCacheHit(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	_, msgs := snapshot(t, 3)
	cache := t.TempDir()
	if err := Open(cache).Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	// chmod changes ctime, not mtime or size: still a hit, and a hit must
	// not need to open the file.
	for _, m := range msgs {
		os.Chmod(m.EMLPath, 0)
	}
	ix := Open(cache)
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	for i := range msgs {
		if d := ix.Get(fmt.Sprintf("id%d", i)); d == nil || d.Err != "" || d.Body != fmt.Sprintf("body number %d", i) {
			t.Errorf("doc %d = %+v", i, d)
		}
	}
}

func TestUnassembledIsCachedAndInvalidated(t *testing.T) {
	snap := t.TempDir()
	parts := filepath.Join(snap, "U1")
	os.Mkdir(parts, 0o700)
	os.WriteFile(filepath.Join(parts, "body.txt"), []byte("Loose Body"), 0o600)
	os.WriteFile(filepath.Join(parts, "a1_one.pdf"), []byte("1"), 0o600)
	m := &model.Message{ID: "U1", SnapshotDir: snap, PartsDir: parts, State: model.StateUnassembled,
		Attachments: []model.Attachment{{ID: "a1", Name: "one.pdf"}}}
	msgs := []*model.Message{m}
	cache := t.TempDir()

	build := func() (*Index, int64) {
		ix := Open(cache)
		n := counting(ix)
		if err := ix.Build(context.Background(), msgs, nil); err != nil {
			t.Fatal(err)
		}
		return ix, n.Load()
	}
	ix, n := build()
	if d := ix.Get("U1"); n != 1 || d.Body != "loose body" || d.AttNames != "one.pdf" {
		t.Fatalf("first: parsed %d, doc %+v", n, d)
	}
	if _, n = build(); n != 0 {
		t.Errorf("second build parsed %d, want 0", n)
	}
	os.WriteFile(filepath.Join(parts, "body.txt"), []byte("Loose Body Edited"), 0o600)
	if ix, n = build(); n != 1 || ix.Get("U1").Body != "loose body edited" {
		t.Errorf("after body edit: parsed %d, doc %+v", n, ix.Get("U1"))
	}
}

func TestTwoSnapshotsTwoCacheFiles(t *testing.T) {
	_, a := snapshot(t, 3)
	_, b := snapshot(t, 3)
	for i, m := range b {
		m.ID = fmt.Sprintf("other%d", i)
	}
	cache := t.TempDir()
	if err := Open(cache).Build(context.Background(), append(a, b...), nil); err != nil {
		t.Fatal(err)
	}
	if files := cacheFiles(t, cache); len(files) != 2 {
		t.Errorf("cache files = %v, want one per snapshot", files)
	}
}

func TestNoCacheDirWritesNothing(t *testing.T) {
	src, msgs := snapshot(t, 3)
	before := tree(t, filepath.Dir(src))
	wd, _ := os.Getwd()
	wdBefore := tree(t, wd)
	if err := Open("").Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if tree(t, filepath.Dir(src)) != before || tree(t, wd) != wdBefore {
		t.Error("Build without a cache dir created files")
	}
}

func TestCacheDirInsideSourceIsRefused(t *testing.T) {
	src, msgs := snapshot(t, 3)
	before := tree(t, src)
	ix := Open(filepath.Join(src, "cache"))
	err := ix.Build(context.Background(), msgs, nil)
	if err == nil {
		t.Error("want an error when the cache dir lies inside the snapshot")
	}
	if tree(t, src) != before {
		t.Error("wrote into the source snapshot")
	}
	// The index itself is still built.
	if d := ix.Get("id0"); d == nil || d.Body != "body number 0" {
		t.Errorf("id0 = %+v", d)
	}
}

func TestCacheWriteFailureIsReported(t *testing.T) {
	_, msgs := snapshot(t, 2)
	// A regular file where the cache directory should be.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	os.WriteFile(blocker, nil, 0o600)
	ix := Open(blocker)
	if err := ix.Build(context.Background(), msgs, nil); err == nil {
		t.Error("want the cache write failure returned")
	}
	if d := ix.Get("id1"); d == nil || d.Body != "body number 1" {
		t.Errorf("index should still be usable: %+v", d)
	}
}

func TestBuildHonoursContext(t *testing.T) {
	_, msgs := snapshot(t, 200)
	cache := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ix := Open(cache)
	if err := ix.Build(ctx, msgs, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("pre-cancelled: err = %v", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	ix = Open(cache)
	n := counting(ix)
	err := ix.Build(ctx, msgs, func(done, total int) {
		if done == 20 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	parsed := n.Load()
	if parsed >= 200 {
		t.Errorf("parsed all %d messages despite cancellation", parsed)
	}

	// Partial work was saved, so the next run only parses the remainder.
	ix = Open(cache)
	n = counting(ix)
	if err := ix.Build(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if n.Load() >= 200 || n.Load() == 0 {
		t.Errorf("resumed build parsed %d, want only what the first run missed (it did %d)", n.Load(), parsed)
	}
	for i := range 200 {
		if ix.Get(fmt.Sprintf("id%d", i)) == nil {
			t.Fatalf("id%d missing after resume", i)
		}
	}
}

func TestConcurrentGetDuringBuild(t *testing.T) {
	_, msgs := snapshot(t, 300)
	ix := Open(t.TempDir())

	stop := make(chan struct{})
	var seen atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				if d := ix.Get(fmt.Sprintf("id%d", (i*7+g)%300)); d != nil {
					if !strings.HasPrefix(d.Body, "body number ") {
						t.Errorf("torn read: %+v", d)
						return
					}
					seen.Add(1)
				}
			}
		}(g)
	}
	// Two builds back to back, with a second one racing the first: both
	// must be safe alongside the readers.
	var bwg sync.WaitGroup
	for b := 0; b < 2; b++ {
		bwg.Add(1)
		go func() {
			defer bwg.Done()
			if err := ix.Build(context.Background(), msgs, func(int, int) {}); err != nil {
				t.Errorf("Build: %v", err)
			}
		}()
	}
	bwg.Wait()
	close(stop)
	wg.Wait()
	for i := range 300 {
		if ix.Get(fmt.Sprintf("id%d", i)) == nil {
			t.Fatalf("id%d not indexed", i)
		}
	}
	t.Logf("%d successful concurrent reads", seen.Load())
}
