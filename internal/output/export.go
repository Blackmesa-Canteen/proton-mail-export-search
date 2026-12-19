// Package output writes selected conversations to disk as one folder per
// thread, containing byte-for-byte copies of the exported .eml files, their
// metadata, a human-readable index.md and a SHA256SUMS manifest.
//
// It only ever reads from the source export and refuses to write inside it.
package output

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Item is one conversation to export.
type Item struct {
	Thread   *model.Thread
	Messages []*model.Message // the messages actually exported: the whole thread or only the matching ones
}

// Options controls an export.
type Options struct {
	OutDir     string
	Query      string            // recorded in index.md
	SourceRoot string            // recorded in index.md; OutDir must not be inside it
	MatchNotes map[string]string // message ID → why it matched, e.g. "Cc, body"
	Loc        *time.Location    // nil = time.Local
	Now        func() time.Time  // nil = time.Now
	Lang       string            // language of index.md: "zh" = Traditional Chinese, anything else = English
	// Progress is called on the exporting goroutine after each message,
	// counting messages across all items.
	Progress func(done, total int)
}

// ThreadResult describes one thread directory that was written. Files and
// Bytes count every regular file in it, including index.md and SHA256SUMS.
type ThreadResult struct {
	Dir   string
	Files int
	Bytes int64
}

// Result summarises an export. Threads holds only the threads that were
// written completely.
type Result struct {
	Threads  []ThreadResult
	Files    int
	Bytes    int64
	Warnings []string
}

const (
	dirPerm  = 0o700 // the output is decrypted mail
	filePerm = 0o600

	indexName = "index.md"
	sumsName  = "SHA256SUMS"
)

// Export writes each item to its own directory under opt.OutDir.
//
// A thread that fails leaves nothing behind: its directory is removed, the
// failure is added to Result.Warnings, and the remaining threads are still
// exported; the returned error then says how many failed. Cancelling ctx
// stops the export the same way, keeping the threads already completed. The
// Result is non-nil whenever at least the destination could be prepared.
func Export(ctx context.Context, items []Item, opt Options) (*Result, error) {
	if opt.OutDir == "" {
		return nil, errors.New("export: no output directory given")
	}
	outDir, err := filepath.Abs(opt.OutDir)
	if err != nil {
		return nil, fmt.Errorf("export: resolve output directory %q: %w", opt.OutDir, err)
	}
	if err := refuseInsideSource(outDir, opt.SourceRoot, items); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, dirPerm); err != nil {
		return nil, fmt.Errorf("export: create output directory: %w", err)
	}

	e := &exporter{outDir: outDir, opt: opt, loc: opt.Loc, now: time.Now()}
	if e.loc == nil {
		e.loc = time.Local
	}
	if opt.Now != nil {
		e.now = opt.Now()
	}
	for _, it := range items {
		e.total += len(it.Messages)
	}

	res := &Result{}
	failed := 0
	var firstErr error
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return res, fmt.Errorf("export: cancelled after %d of %d threads: %w", i, len(items), err)
		}
		base := e.done
		tr, warns, err := e.exportThread(ctx, it)
		res.Warnings = append(res.Warnings, warns...)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return res, fmt.Errorf("export: cancelled after %d of %d threads: %w", i, len(items), ctxErr)
			}
			failed++
			if firstErr == nil {
				firstErr = err
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: not exported: %v", describe(it), err))
			// Keep the progress bar honest: the thread is finished, even
			// though unsuccessfully.
			e.done = base + len(it.Messages)
			e.report()
			continue
		}
		if tr.Dir == "" {
			continue // nothing to write, already explained in the warnings
		}
		res.Threads = append(res.Threads, tr)
		res.Files += tr.Files
		res.Bytes += tr.Bytes
	}
	if failed > 0 {
		return res, fmt.Errorf("export: %d of %d threads failed and were not written (first failure: %w)",
			failed, len(items), firstErr)
	}
	return res, nil
}

type exporter struct {
	outDir      string
	opt         Options
	loc         *time.Location
	now         time.Time
	done, total int
}

func (e *exporter) report() {
	if e.opt.Progress != nil {
		e.opt.Progress(e.done, e.total)
	}
}

func describe(it Item) string {
	id, subject := "", ""
	if it.Thread != nil {
		id, subject = it.Thread.ID, it.Thread.Subject()
	} else if len(it.Messages) > 0 && it.Messages[0] != nil {
		subject = it.Messages[0].Subject
	}
	return fmt.Sprintf("thread %s (%q)", orDefault(id, "?"), subject)
}

// threadWriter accumulates what has been written into one thread directory.
type threadWriter struct {
	dir   string
	sums  map[string]string // slash-separated path relative to dir → hex SHA-256
	files int
	bytes int64
}

func (w *threadWriter) record(rel, sum string, size int64) {
	w.sums[filepath.ToSlash(rel)] = sum
	w.files++
	w.bytes += size
}

func (e *exporter) exportThread(ctx context.Context, it Item) (tr ThreadResult, warns []string, err error) {
	msgs := make([]*model.Message, 0, len(it.Messages))
	for _, m := range it.Messages {
		if m != nil {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) == 0 {
		return tr, []string{describe(it) + ": no messages to export, skipped"}, nil
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Time.Before(msgs[j].Time) })

	first, subject, threadID, total := msgs[0].Time, msgs[0].Subject, "", len(msgs)
	if t := it.Thread; t != nil {
		threadID = t.ID
		if len(t.Messages) > 0 {
			first, subject = t.First(), t.Subject()
			total = max(total, len(t.Messages))
		}
	}

	dir, err := claimDir(e.outDir, threadDirName(first, subject, len(msgs), threadID, e.loc))
	if err != nil {
		return tr, nil, err
	}
	// From here on the directory is ours, so removing it on failure cannot
	// destroy anything that existed before.
	defer func() {
		if err == nil {
			return
		}
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			err = fmt.Errorf("%w (additionally, the partial directory %s could not be removed: %v)", err, dir, rmErr)
		}
	}()

	w := &threadWriter{dir: dir, sums: map[string]string{}}
	rows := make([]row, len(msgs))
	width := seqWidth(len(msgs))
	metaDirMade := false
	for i, m := range msgs {
		if err := ctx.Err(); err != nil {
			return tr, warns, err
		}
		base := messageBase(i+1, width, m, e.loc)
		r := row{seq: base[:strings.IndexByte(base, '_')], msg: m}

		switch {
		case m.State == model.StateMissing:
			if m.MetadataPath != "" {
				r.srcName = filepath.Base(m.MetadataPath)
			}
			warns = append(warns, fmt.Sprintf("%s: message %s (%q) has no .eml or parts directory in the source; listed in %s only",
				describe(it), m.ID, m.Subject, indexName))

		case m.State == model.StateUnassembled:
			if m.PartsDir == "" {
				return tr, warns, fmt.Errorf("message %s: unassembled but no parts directory is recorded", m.ID)
			}
			name := base + unassembledMark
			skipped, err := copyTree(ctx, w, m.PartsDir, name, m.Time)
			if err != nil {
				return tr, warns, fmt.Errorf("message %s: copy parts directory: %w", m.ID, err)
			}
			for _, s := range skipped {
				warns = append(warns, fmt.Sprintf("%s: message %s: %s is not a regular file, not copied", describe(it), m.ID, s))
			}
			r.outName, r.srcName, r.sha256 = name+"/", filepath.Base(m.PartsDir)+"/", indexText(e.opt.Lang).seeSums+sumsName

		default:
			if m.EMLPath == "" {
				return tr, warns, fmt.Errorf("message %s: state %s but no .eml path is recorded", m.ID, m.State)
			}
			name := base + ".eml"
			sum, err := copyFile(ctx, w, m.EMLPath, name, m.Time)
			if err != nil {
				return tr, warns, fmt.Errorf("message %s: %w", m.ID, err)
			}
			r.outName, r.srcName, r.sha256 = name, filepath.Base(m.EMLPath), sum
		}

		if m.MetadataPath != "" {
			if !metaDirMade {
				if err := os.Mkdir(filepath.Join(dir, "metadata"), dirPerm); err != nil {
					return tr, warns, fmt.Errorf("create metadata directory: %w", err)
				}
				metaDirMade = true
			}
			if _, err := copyFile(ctx, w, m.MetadataPath, filepath.Join("metadata", base+metadataExt), m.Time); err != nil {
				return tr, warns, fmt.Errorf("message %s: metadata: %w", m.ID, err)
			}
		}

		rows[i] = r
		e.done++
		e.report()
	}
	if err := ctx.Err(); err != nil {
		return tr, warns, err
	}

	index := renderIndex(indexInfo{
		threadID:   threadID,
		subject:    subject,
		query:      e.opt.Query,
		sourceRoot: e.opt.SourceRoot,
		now:        e.now,
		loc:        e.loc,
		exported:   len(msgs),
		total:      total,
		matchNotes: e.opt.MatchNotes,
		rows:       rows,
		lang:       e.opt.Lang,
	})
	if err := writeNew(filepath.Join(dir, indexName), index); err != nil {
		return tr, warns, err
	}
	sum := sha256.Sum256(index)
	w.record(indexName, hex.EncodeToString(sum[:]), int64(len(index)))

	manifest := renderSums(w.sums)
	if err := writeNew(filepath.Join(dir, sumsName), manifest); err != nil {
		return tr, warns, err
	}
	w.files++
	w.bytes += int64(len(manifest))

	return ThreadResult{Dir: dir, Files: w.files, Bytes: w.bytes}, warns, nil
}

// claimDir creates a new directory named name under parent, or name_2,
// name_3, … when that exists. os.Mkdir is the test and the claim in one
// step, so two exports racing for a name cannot end up sharing a directory.
func claimDir(parent, name string) (string, error) {
	for n := 1; n <= 9999; n++ {
		candidate := name
		if n > 1 {
			candidate = name + "_" + strconv.Itoa(n)
		}
		dir := filepath.Join(parent, candidate)
		err := os.Mkdir(dir, dirPerm)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("create thread directory: %w", err)
		}
	}
	return "", fmt.Errorf("create thread directory: %s and 9998 numbered variants already exist in %s", name, parent)
}

// ctxReader makes a long copy stop soon after cancellation; attachments can
// make a single .eml tens of megabytes.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// copyFile copies src to rel under the thread directory and verifies the
// result by reading the destination back: the hash of what landed on disk
// must equal the hash of what was read from the source.
func copyFile(ctx context.Context, w *threadWriter, src, rel string, mtime time.Time) (sum string, err error) {
	dst := filepath.Join(w.dir, rel)
	in, err := os.Open(src)
	if err != nil {
		return "", fmt.Errorf("open source: %w", err)
	}
	defer in.Close()

	// O_EXCL: an existing file is never replaced.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return "", fmt.Errorf("create destination: %w", err)
	}
	srcHash := sha256.New()
	n, err := io.Copy(out, io.TeeReader(ctxReader{ctx, in}, srcHash))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}

	back, err := os.Open(dst)
	if err != nil {
		return "", fmt.Errorf("re-open %s for verification: %w", dst, err)
	}
	defer back.Close()
	dstHash := sha256.New()
	if _, err := io.Copy(dstHash, ctxReader{ctx, back}); err != nil {
		return "", fmt.Errorf("re-read %s for verification: %w", dst, err)
	}
	want, got := hex.EncodeToString(srcHash.Sum(nil)), hex.EncodeToString(dstHash.Sum(nil))
	if want != got {
		return "", fmt.Errorf("verification failed: %s has SHA-256 %s but the source %s has %s", dst, got, src, want)
	}

	if !mtime.IsZero() {
		if err := os.Chtimes(dst, mtime, mtime); err != nil {
			return "", fmt.Errorf("set modification time of %s: %w", dst, err)
		}
	}
	w.record(rel, want, n)
	return want, nil
}

// copyTree copies the directory src to rel under the thread directory,
// keeping the original names. Entries that are neither regular files nor
// directories (symlinks, devices) are not followed; they are returned so the
// caller can warn about them.
func copyTree(ctx context.Context, w *threadWriter, src, rel string, mtime time.Time) (skipped []string, err error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", src)
	}
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		sub, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(rel, sub)
		switch {
		case d.IsDir():
			if err := os.Mkdir(filepath.Join(w.dir, target), dirPerm); err != nil {
				return fmt.Errorf("create directory: %w", err)
			}
		case d.Type().IsRegular():
			if _, err := copyFile(ctx, w, path, target, mtime); err != nil {
				return err
			}
		default:
			skipped = append(skipped, sub)
		}
		return nil
	})
	return skipped, err
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return fmt.Errorf("create %s: %w", filepath.Base(path), err)
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// renderSums produces the manifest in the format GNU sha256sum reads:
// "<hex>  <path>", with a leading backslash and escaped name for the rare
// paths containing a backslash or line break (possible for attachment names
// in a parts directory, which are copied unchanged).
func renderSums(sums map[string]string) []byte {
	paths := make([]string, 0, len(sums))
	for p := range sums {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		if strings.ContainsAny(p, "\\\n\r") {
			b.WriteByte('\\')
			b.WriteString(sums[p])
			b.WriteString("  ")
			b.WriteString(strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\r", "\\r").Replace(p))
		} else {
			b.WriteString(sums[p])
			b.WriteString("  ")
			b.WriteString(p)
		}
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// refuseInsideSource enforces the read-only rule for the source export. The
// snapshot directories of the messages are checked as well as SourceRoot, so
// a wrong or missing SourceRoot cannot defeat it.
func refuseInsideSource(outDir, sourceRoot string, items []Item) error {
	out, err := resolvePath(outDir)
	if err != nil {
		return fmt.Errorf("export: resolve output directory: %w", err)
	}
	roots := map[string]bool{}
	if sourceRoot != "" {
		roots[sourceRoot] = true
	}
	for _, it := range items {
		for _, m := range it.Messages {
			if m != nil && m.SnapshotDir != "" {
				roots[m.SnapshotDir] = true
			}
		}
	}
	for root := range roots {
		abs, err := filepath.Abs(root)
		if err != nil {
			return fmt.Errorf("export: resolve source directory %q: %w", root, err)
		}
		src, err := resolvePath(abs)
		if err != nil {
			return fmt.Errorf("export: resolve source directory %q: %w", root, err)
		}
		if rel, err := filepath.Rel(src, out); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("export: output directory %s is inside the source export %s; the source is read-only, choose a directory outside it", outDir, src)
		}
	}
	return nil
}

// resolvePath resolves symlinks in the longest existing prefix of an absolute
// path. The output directory usually does not exist yet, but a symlinked
// parent could still lead into the source.
func resolvePath(p string) (string, error) {
	p = filepath.Clean(p)
	rest := ""
	for {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest), nil
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}
