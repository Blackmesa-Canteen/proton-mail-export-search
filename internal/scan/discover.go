package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var snapshotName = regexp.MustCompile(`^mail_\d{8}_\d{6}$`)

const (
	metadataSuffix = ".metadata.json"
	emlSuffix      = ".eml"
	labelsFile     = "labels.json"
	// tempDir is where the export tool stages files; an interrupted export
	// can leave half-written messages there.
	tempDir = "temp"
)

// Discover returns the absolute paths of the snapshot directories under root,
// sorted. root may be a snapshot itself, an account directory, or the export
// root above the account directories.
func Discover(root string) ([]string, error) {
	abs, err := expandPath(root)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("discover snapshots: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("discover snapshots: %s is not a directory", abs)
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("discover snapshots: %w", err)
	}
	// A directory holding metadata files is a snapshot whatever it is called,
	// so a renamed or copied snapshot still opens.
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), metadataSuffix) {
			return []string{abs}, nil
		}
	}
	if snapshotName.MatchString(filepath.Base(abs)) {
		return []string{abs}, nil
	}

	var found []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		child := filepath.Join(abs, e.Name())
		if snapshotName.MatchString(e.Name()) {
			found = append(found, child)
			continue
		}
		// One unreadable account directory must not hide the others.
		grand, err := os.ReadDir(child)
		if err != nil {
			continue
		}
		for _, g := range grand {
			if g.IsDir() && snapshotName.MatchString(g.Name()) {
				found = append(found, filepath.Join(child, g.Name()))
			}
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("discover snapshots: no Proton Mail export found in %s "+
			"(expected *%s files, or mail_YYYYMMDD_HHMMSS directories up to two levels down)", abs, metadataSuffix)
	}
	sort.Strings(found)
	return found, nil
}

// snapshot is the working state for one snapshot directory during Load.
type snapshot struct {
	path, account, name string
	time                time.Time
	index               int // position in time order; higher is newer
	messages            int

	labels map[string]customLabel
	emls   map[string]bool // stems that have an .eml
	dirs   map[string]bool // sub-directory names, i.e. candidate parts directories
}

func newSnapshot(path string) *snapshot {
	s := &snapshot{path: path, name: filepath.Base(path)}
	// The layout is <root>/<account email>/<snapshot>. When the parent does
	// not look like an address the user pointed us at something rearranged,
	// and a wrong account name would be worse than none.
	if parent := filepath.Base(filepath.Dir(path)); strings.Contains(parent, "@") {
		s.account = parent
	}
	if t, err := time.ParseInLocation("mail_20060102_150405", s.name, time.Local); err == nil {
		s.time = t
	} else if fi, err := os.Stat(path); err == nil {
		// Renamed snapshot: the directory mtime still orders it sensibly
		// against its siblings for de-duplication.
		s.time = fi.ModTime()
	}
	return s
}

// list reads the snapshot directory once and turns it into jobs. Everything a
// worker later needs to know about sibling files comes from this listing, so
// loading a message costs one file read and no extra stats.
func (s *snapshot) list() ([]Issue, []job) {
	entries, err := os.ReadDir(s.path)
	if err != nil {
		return []Issue{{Kind: IssueBadMetadata, Path: s.path,
			Detail: fmt.Sprintf("cannot read snapshot directory: %v", err)}}, nil
	}
	s.emls = make(map[string]bool)
	s.dirs = make(map[string]bool)
	var metas []string
	hasMeta := make(map[string]bool)
	hasLabels := false
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.IsDir():
			if name != tempDir {
				s.dirs[name] = true
			}
		case name == labelsFile:
			hasLabels = true
		case strings.HasSuffix(name, metadataSuffix):
			stem := strings.TrimSuffix(name, metadataSuffix)
			metas = append(metas, stem)
			hasMeta[stem] = true
		case strings.HasSuffix(name, emlSuffix):
			s.emls[strings.TrimSuffix(name, emlSuffix)] = true
		}
	}

	var issues []Issue
	if hasLabels {
		issues = s.loadLabels()
	} else {
		issues = []Issue{{Kind: IssueNoLabels, Path: filepath.Join(s.path, labelsFile),
			Detail: "labels.json not found; custom folders and labels cannot be resolved"}}
	}

	jobs := make([]job, 0, len(metas))
	for _, stem := range metas {
		jobs = append(jobs, job{snap: s, stem: stem})
	}
	orphans := make([]string, 0)
	for stem := range s.emls {
		if !hasMeta[stem] {
			orphans = append(orphans, stem)
		}
	}
	sort.Strings(orphans)
	for _, stem := range orphans {
		jobs = append(jobs, job{snap: s, stem: stem, orphan: true})
	}
	return issues, jobs
}
