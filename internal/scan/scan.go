// Package scan finds the snapshots of a Proton Mail Export Tool folder, loads
// every message's metadata, resolves labels, de-duplicates across snapshots
// and reports anything unhealthy. It only ever reads from the export folder.
package scan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Options tunes Load.
type Options struct {
	Workers int // 0 = runtime.NumCPU()
	// Progress, when not nil, is called from the goroutine that called Load:
	// once with done == 0 and then after every file, so it needs no locking.
	Progress func(done, total int)
}

// Snapshot is one mail_YYYYMMDD_HHMMSS directory.
type Snapshot struct {
	Path, Account, Name string
	Time                time.Time // parsed from the directory name, local time zone
	// Messages counts the message records read from this snapshot before
	// de-duplication: parseable metadata files plus orphan .eml files.
	Messages int
}

// IssueKind classifies a health-check finding.
type IssueKind int

const (
	IssueBadMetadata     IssueKind = iota // metadata (or a snapshot directory) unreadable or not valid JSON
	IssueVersion                          // a file declares a Version other than 1
	IssueMissingBody                      // metadata only: no .eml and no parts directory
	IssueOrphanEML                        // .eml without usable metadata
	IssueUnassembled                      // the export tool left a parts directory instead of an .eml
	IssueNoLabels                         // labels.json missing or unusable; custom folders unresolved
	IssueIncompleteParts                  // parts directory lacks the body or an attachment
)

func (k IssueKind) String() string {
	switch k {
	case IssueBadMetadata:
		return "bad-metadata"
	case IssueVersion:
		return "version"
	case IssueMissingBody:
		return "missing-body"
	case IssueOrphanEML:
		return "orphan-eml"
	case IssueUnassembled:
		return "unassembled"
	case IssueNoLabels:
		return "no-labels"
	case IssueIncompleteParts:
		return "incomplete-parts"
	}
	return "unknown"
}

// Issue is one health-check finding.
type Issue struct {
	Kind                    IssueKind
	Path, MessageID, Detail string
}

// Result is everything Load found.
type Result struct {
	Root       string
	Snapshots  []Snapshot       // ascending by time
	Messages   []*model.Message // de-duplicated, Prepare()d, descending by Time
	Issues     []Issue
	Duplicates int // records dropped by de-duplication
}

// job is one file to load: a metadata file, or an .eml that has none.
type job struct {
	snap   *snapshot
	stem   string // file name without .metadata.json / .eml
	orphan bool
}

// loaded is the outcome of a job. Issues are split because findings about a
// file are always worth reporting, while findings about a message's state
// only matter for the copy that survives de-duplication.
type loaded struct {
	msg        *model.Message
	fileIssues []Issue
	msgIssues  []Issue
}

// Load reads every snapshot under root. Problems with individual files become
// Issues; only an unusable root or a cancelled context is an error.
func Load(ctx context.Context, root string, opt Options) (*Result, error) {
	abs, err := expandPath(root)
	if err != nil {
		return nil, err
	}
	dirs, err := Discover(abs)
	if err != nil {
		return nil, err
	}

	res := &Result{Root: abs}
	snaps := make([]*snapshot, len(dirs))
	for i, dir := range dirs {
		snaps[i] = newSnapshot(dir)
	}
	// Time order decides which duplicate is "newer", so fix it before loading.
	sort.SliceStable(snaps, func(i, j int) bool {
		if !snaps[i].time.Equal(snaps[j].time) {
			return snaps[i].time.Before(snaps[j].time)
		}
		return snaps[i].path < snaps[j].path
	})

	var jobs []job
	for i, s := range snaps {
		s.index = i
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan %s: %w", abs, err)
		}
		issues, snapJobs := s.list()
		res.Issues = append(res.Issues, issues...)
		jobs = append(jobs, snapJobs...)
	}

	results, err := runJobs(ctx, jobs, opt)
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", abs, err)
	}

	// De-duplicate: best state wins, then the newest snapshot.
	winner := make(map[string]int, len(results))
	for i, r := range results {
		if r.msg == nil {
			continue
		}
		jobs[i].snap.messages++
		prev, seen := winner[r.msg.ID]
		if !seen {
			winner[r.msg.ID] = i
			continue
		}
		res.Duplicates++
		if better(r.msg, jobs[i].snap, results[prev].msg, jobs[prev].snap) {
			winner[r.msg.ID] = i
		}
	}
	for i, r := range results {
		res.Issues = append(res.Issues, r.fileIssues...)
		if r.msg == nil || winner[r.msg.ID] != i {
			continue
		}
		res.Issues = append(res.Issues, r.msgIssues...)
		r.msg.Prepare()
		res.Messages = append(res.Messages, r.msg)
	}
	sort.SliceStable(res.Messages, func(i, j int) bool {
		a, b := res.Messages[i], res.Messages[j]
		if !a.Time.Equal(b.Time) {
			return a.Time.After(b.Time)
		}
		return a.ID < b.ID
	})

	for _, s := range snaps {
		res.Snapshots = append(res.Snapshots, Snapshot{
			Path: s.path, Account: s.account, Name: s.name, Time: s.time, Messages: s.messages,
		})
	}
	return res, nil
}

// stateRank orders states for de-duplication: lower is better.
func stateRank(s model.State) int {
	switch s {
	case model.StateOK:
		return 0
	case model.StateUnassembled:
		return 1
	case model.StateOrphan:
		return 2
	}
	return 3
}

// better reports whether candidate a should replace the current winner b.
func better(a *model.Message, as *snapshot, b *model.Message, bs *snapshot) bool {
	if ra, rb := stateRank(a.State), stateRank(b.State); ra != rb {
		return ra < rb
	}
	return as.index >= bs.index
}

// runJobs loads all jobs on a worker pool. Results are positional, so the
// outcome does not depend on scheduling.
func runJobs(ctx context.Context, jobs []job, opt Options) ([]loaded, error) {
	workers := opt.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	total := len(jobs)
	if opt.Progress != nil {
		opt.Progress(0, total)
	}
	results := make([]loaded, total)
	if total == 0 {
		return results, ctx.Err()
	}

	next := make(chan int)
	// Buffered to total so workers never block on a caller that stopped
	// listening after cancellation.
	finished := make(chan struct{}, total)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				results[i] = jobs[i].load()
				finished <- struct{}{}
			}
		}()
	}
	go func() {
		defer close(next)
		for i := range jobs {
			select {
			case next <- i:
			case <-ctx.Done():
				return
			}
		}
	}()

	for done := 0; done < total; {
		select {
		case <-finished:
			done++
			if opt.Progress != nil {
				opt.Progress(done, total)
			}
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
	}
	wg.Wait()
	// A cancellation that raced with the last file still counts: the caller
	// asked to stop and must not mistake this for a normal completion.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func (j job) load() loaded {
	if j.orphan {
		return j.snap.loadOrphan(j.stem, "no metadata file")
	}
	return j.snap.loadMetadata(j.stem)
}

// expandPath resolves a leading "~" and makes the path absolute.
func expandPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %q: %w", p, err)
		}
		p = filepath.Join(home, p[1:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", p, err)
	}
	return abs, nil
}
