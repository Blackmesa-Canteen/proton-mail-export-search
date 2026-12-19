package deep

import (
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// cacheVersion is bumped whenever extraction changes in a way that makes
// previously cached documents stale (new fields, different HTML stripping…).
const cacheVersion = 2

// Index holds the deep-search documents of a set of messages, backed by an
// optional on-disk cache so a second run does not re-parse unchanged files.
type Index struct {
	cacheDir string // absolute, or "" for no cache
	workers  int
	// parse is ParseMessage; a field so tests can count or sabotage calls.
	parse func(*model.Message) (*Parsed, error)

	buildMu sync.Mutex // one Build at a time; Get never takes it

	mu   sync.RWMutex
	docs map[string]*model.DeepDoc
}

// Open returns an empty index. cacheDir is where cache files are kept; an
// empty string disables the cache. Nothing is read or written until Build.
func Open(cacheDir string) *Index {
	if cacheDir != "" {
		if abs, err := filepath.Abs(cacheDir); err == nil {
			cacheDir = abs
		}
	}
	return &Index{
		cacheDir: cacheDir,
		workers:  runtime.NumCPU(),
		parse:    ParseMessage,
		docs:     make(map[string]*model.DeepDoc),
	}
}

// Get returns the document for a message ID, or nil if it has not been
// indexed yet. It is safe to call while Build is running.
func (ix *Index) Get(id string) *model.DeepDoc {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.docs[id]
}

// fingerprint identifies the on-disk content a cached document was built
// from. Comparing size and mtime avoids reading the file at all on a hit.
type fingerprint struct {
	State int
	Size  int64
	MTime int64 // UnixNano
}

type cacheEntry struct {
	FP  fingerprint
	Doc model.DeepDoc
}

type cacheFile struct {
	Version  int
	Snapshot string
	Entries  map[string]cacheEntry
}

// snapshotCache is the cache of one snapshot directory during a Build.
type snapshotCache struct {
	snapshot string
	path     string
	old      map[string]cacheEntry // as loaded; read-only once workers start
	next     map[string]cacheEntry // what will be saved
	dirty    bool
}

type result struct {
	i         int
	doc       *model.DeepDoc
	fp        fingerprint
	cacheable bool
	fromCache bool
}

// Build indexes msgs, reusing cached documents whose source file is
// unchanged. progress may be nil; it is called from the calling goroutine.
// Individual unreadable or malformed messages never fail the build: they get
// a document with Err set. The returned error is ctx's when cancelled, or a
// cache write failure; in both cases everything indexed so far stays
// available through Get.
func (ix *Index) Build(ctx context.Context, msgs []*model.Message, progress func(done, total int)) error {
	ix.buildMu.Lock()
	defer ix.buildMu.Unlock()

	var cacheErrs []error
	caches := map[string]*snapshotCache{}
	if ix.cacheDir != "" {
		for _, m := range msgs {
			if m == nil || m.SnapshotDir == "" {
				continue
			}
			if _, ok := caches[m.SnapshotDir]; ok {
				continue
			}
			c, err := ix.openCache(m.SnapshotDir)
			if err != nil {
				cacheErrs = append(cacheErrs, err)
			}
			caches[m.SnapshotDir] = c // nil when unusable, so we do not retry
		}
	}

	total := len(msgs)
	jobs := make(chan int)
	results := make(chan result)

	go func() {
		defer close(jobs)
		for i := range msgs {
			select {
			case jobs <- i:
			case <-ctx.Done():
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for range max(1, min(ix.workers, total)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				m := msgs[i]
				if m == nil {
					results <- result{i: i}
					continue
				}
				r := ix.process(m, caches[m.SnapshotDir])
				r.i = i
				results <- r
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	processed := make([]bool, total)
	done := 0
	for r := range results {
		processed[r.i] = true
		if m := msgs[r.i]; m != nil {
			ix.mu.Lock()
			ix.docs[m.ID] = r.doc
			ix.mu.Unlock()

			if c := caches[m.SnapshotDir]; c != nil {
				if r.fromCache || r.cacheable {
					c.next[m.ID] = cacheEntry{FP: r.fp, Doc: *r.doc}
				}
				if !r.fromCache {
					c.dirty = true
				}
			}
		}
		done++
		if progress != nil {
			progress(done, total)
		}
	}

	// After a cancel, messages we did not get to keep their old entries so
	// the next run can still use them; they are present, just not rechecked.
	for i, m := range msgs {
		if processed[i] || m == nil {
			continue
		}
		if c := caches[m.SnapshotDir]; c != nil {
			if e, ok := c.old[m.ID]; ok {
				c.next[m.ID] = e
			}
		}
	}

	for _, c := range caches {
		if c == nil {
			continue
		}
		// Fewer entries than before means some messages are gone (or no
		// longer cacheable) and the file should shrink.
		if !c.dirty && len(c.next) == len(c.old) {
			continue
		}
		if err := c.save(ix.cacheDir); err != nil {
			cacheErrs = append(cacheErrs, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deep index build interrupted after %d of %d messages: %w", done, total, err)
	}
	if len(cacheErrs) > 0 {
		return fmt.Errorf("deep index cache: %w", errors.Join(cacheErrs...))
	}
	return nil
}

// process produces the document for one message, from cache when possible.
func (ix *Index) process(m *model.Message, c *snapshotCache) (r result) {
	fp, fpOK := statSource(m)
	r.fp = fp
	if c != nil && fpOK {
		if e, ok := c.old[m.ID]; ok && e.FP == fp {
			doc := e.Doc
			r.doc, r.fromCache = &doc, true
			return r
		}
	}

	// ParseMessage recovers on its own, but the hook used here may be
	// replaced and Doc runs outside it; a worker must never die.
	defer func() {
		if p := recover(); p != nil {
			r.doc = &model.DeepDoc{Err: fmt.Sprintf("parse message %s: panic: %v", m.ID, p)}
			r.cacheable = false
		}
	}()
	parsed, err := ix.parse(m)
	if parsed == nil {
		parsed = &Parsed{}
	}
	r.doc = parsed.Doc()
	if err != nil {
		r.doc.Err = err.Error()
	}
	// An unreadable source may be readable next time; a malformed one will
	// be malformed again, so that result is worth keeping.
	r.cacheable = fpOK && !isSourceError(err)
	return r
}

// statSource fingerprints whatever ParseMessage would read for m. ok is
// false when there is nothing on disk to fingerprint, in which case the
// result is not cached.
func statSource(m *model.Message) (fp fingerprint, ok bool) {
	fp.State = int(m.State)
	switch m.State {
	case model.StateMissing:
		return fp, false
	case model.StateUnassembled:
		if m.PartsDir == "" {
			return fp, false
		}
		dir, err := os.Stat(m.PartsDir)
		if err != nil {
			return fp, false
		}
		// The directory mtime moves when attachment files come or go; the
		// body file's own size and mtime cover edits in place.
		fp.MTime = dir.ModTime().UnixNano()
		if body, err := os.Stat(filepath.Join(m.PartsDir, "body.txt")); err == nil {
			fp.Size = body.Size()
			fp.MTime = max(fp.MTime, body.ModTime().UnixNano())
		}
		return fp, true
	}
	if m.EMLPath == "" {
		return fp, false
	}
	fi, err := os.Stat(m.EMLPath)
	if err != nil {
		return fp, false
	}
	fp.Size, fp.MTime = fi.Size(), fi.ModTime().UnixNano()
	return fp, true
}

// openCache loads the cache of one snapshot. A missing, corrupt or outdated
// file is not an error: the cache simply starts empty and gets rewritten.
// The only error is a cache directory that lies inside the snapshot, which
// would mean writing into the read-only source.
func (ix *Index) openCache(snapshotDir string) (*snapshotCache, error) {
	abs, err := filepath.Abs(snapshotDir)
	if err != nil {
		abs = snapshotDir
	}
	if isWithin(ix.cacheDir, abs) {
		return nil, fmt.Errorf("cache directory %s is inside snapshot %s; not caching there", ix.cacheDir, abs)
	}
	sum := sha1.Sum([]byte(abs))
	c := &snapshotCache{
		snapshot: abs,
		path:     filepath.Join(ix.cacheDir, hex.EncodeToString(sum[:])+".gob.gz"),
		next:     map[string]cacheEntry{},
	}
	c.old = loadCacheFile(c.path, abs)
	return c, nil
}

func isWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func loadCacheFile(path, snapshot string) (entries map[string]cacheEntry) {
	// gob can panic on adversarially corrupt input; treat that like any
	// other unreadable cache.
	defer func() {
		if recover() != nil {
			entries = nil
		}
	}()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var cf cacheFile
	if err := gob.NewDecoder(zr).Decode(&cf); err != nil {
		return nil
	}
	// gzip only checks its CRC at end of stream, and gob stops reading as
	// soon as the value is complete; drain so a damaged file is rejected.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return nil
	}
	if cf.Version != cacheVersion || cf.Snapshot != snapshot {
		return nil
	}
	return cf.Entries
}

// save writes the cache through a temp file and rename, so a crash or a
// concurrent pmf never leaves a half-written file behind.
func (c *snapshotCache) save(cacheDir string) (err error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	tmp, err := os.CreateTemp(cacheDir, filepath.Base(c.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create cache temp file: %w", err)
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	zw := gzip.NewWriter(tmp)
	cf := cacheFile{Version: cacheVersion, Snapshot: c.snapshot, Entries: c.next}
	if err := gob.NewEncoder(zw).Encode(&cf); err != nil {
		return fmt.Errorf("encode cache %s: %w", c.path, err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("write cache %s: %w", c.path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write cache %s: %w", c.path, err)
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		return fmt.Errorf("replace cache %s: %w", c.path, err)
	}
	return nil
}
