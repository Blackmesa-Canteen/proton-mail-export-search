package app

import (
	"fmt"
	"slices"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/i18n"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/scan"
)

// HealthReport renders what the scan found wrong with the export, grouped by
// kind of issue with every affected path listed, as plain lines that are safe
// to print (paths and details are sanitised: file names are as untrusted as
// the mail in them).
func (s *Session) HealthReport(t *i18n.Strings) []string {
	res := s.Scan
	lines := []string{
		fmt.Sprintf(t.HealthRoot, SanitizeLine(res.Root)),
		fmt.Sprintf(t.HealthSnapshots, len(res.Snapshots)),
	}
	for _, sn := range res.Snapshots {
		lines = append(lines, fmt.Sprintf(t.HealthSnapshot, SanitizeLine(sn.Name), SanitizeLine(sn.Account), sn.Messages))
	}
	lines = append(lines, fmt.Sprintf(t.HealthMessages, len(res.Messages), len(s.Threads), res.Duplicates), "")
	if len(res.Issues) == 0 {
		return append(lines, t.HealthNoIssues)
	}
	lines = append(lines, fmt.Sprintf(t.HealthIssues, len(res.Issues)))

	groups := map[scan.IssueKind][]scan.Issue{}
	var kinds []scan.IssueKind
	for _, is := range res.Issues {
		if _, ok := groups[is.Kind]; !ok {
			kinds = append(kinds, is.Kind)
		}
		groups[is.Kind] = append(groups[is.Kind], is)
	}
	// Declaration order, so two runs over the same folder give the same report.
	slices.Sort(kinds)
	for _, kind := range kinds {
		issues := groups[kind]
		desc := t.IssueKinds[kind.String()]
		if desc == "" {
			desc = t.IssueKinds["unknown"]
		}
		lines = append(lines, "", fmt.Sprintf(t.HealthIssueGroup, kind.String(), desc, len(issues)))
		for _, is := range issues {
			line := "  " + SanitizeLine(is.Path)
			if is.Path == "" {
				line = "  " + SanitizeLine(is.MessageID)
			}
			if is.Detail != "" {
				line += "  (" + SanitizeLine(is.Detail) + ")"
			}
			lines = append(lines, line)
		}
	}
	return lines
}
