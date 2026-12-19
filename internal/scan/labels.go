package scan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type systemLabel struct {
	name   string
	folder bool
}

// systemLabels are the fixed IDs Proton uses for built-in locations. Numeric
// IDs not listed here (1 All Drafts, 2 All Sent, 5 All Mail, ...) describe
// views rather than places and are ignored.
var systemLabels = map[string]systemLabel{
	"0":  {"Inbox", true},
	"3":  {"Trash", true},
	"4":  {"Spam", true},
	"6":  {"Archive", true},
	"7":  {"Sent", true},
	"8":  {"Drafts", true},
	"9":  {"Outbox", true},
	"12": {"Scheduled", true},
	"10": {"Starred", false},
}

const (
	labelTypeLabel  = 1
	labelTypeFolder = 3
)

type customLabel struct {
	path   string
	folder bool
}

// labelPath accepts the path as a "/"-joined string or as an array of
// segments; export tool versions have differed on this.
type labelPath string

func (p *labelPath) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*p = labelPath(s)
		return nil
	}
	var segs []string
	if err := json.Unmarshal(data, &segs); err != nil {
		return fmt.Errorf("label Path is neither a string nor a list of strings: %w", err)
	}
	*p = labelPath(strings.Join(segs, "/"))
	return nil
}

// loadLabels reads labels.json. Failure is not fatal: messages still load,
// only their custom folders stay unresolved.
func (s *snapshot) loadLabels() []Issue {
	path := filepath.Join(s.path, labelsFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return []Issue{{Kind: IssueNoLabels, Path: path, Detail: fmt.Sprintf("cannot read labels.json: %v", err)}}
	}
	var file struct {
		Version int
		Payload []struct {
			Path labelPath
			ID   string
			Name string
			Type int
		}
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return []Issue{{Kind: IssueNoLabels, Path: path, Detail: fmt.Sprintf("cannot parse labels.json: %v", err)}}
	}
	var issues []Issue
	if file.Version != 1 {
		issues = append(issues, Issue{Kind: IssueVersion, Path: path,
			Detail: fmt.Sprintf("labels.json has Version %d, expected 1; parsed on a best-effort basis", file.Version)})
	}
	s.labels = make(map[string]customLabel, len(file.Payload))
	for _, l := range file.Payload {
		if l.ID == "" || (l.Type != labelTypeLabel && l.Type != labelTypeFolder) {
			continue
		}
		p := string(l.Path)
		if p == "" {
			p = l.Name
		}
		if p == "" {
			continue
		}
		s.labels[l.ID] = customLabel{path: p, folder: l.Type == labelTypeFolder}
	}
	return issues
}

// resolve maps label IDs to folder and label names, in LabelIDs order.
func (s *snapshot) resolve(ids []string) (folders, labels []string) {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		var name string
		var folder bool
		if sys, ok := systemLabels[id]; ok {
			name, folder = sys.name, sys.folder
		} else if l, ok := s.labels[id]; ok {
			name, folder = l.path, l.folder
		} else {
			// Unknown numeric IDs are system views; unknown opaque IDs are
			// labels deleted since, or labels.json is missing.
			continue
		}
		key := name
		if folder {
			key = "/" + name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		if folder {
			folders = append(folders, name)
		} else {
			labels = append(labels, name)
		}
	}
	return folders, labels
}
