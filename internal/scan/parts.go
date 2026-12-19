package scan

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// sanitizeFileName reproduces the export tool's file name clean-up on Unix,
// which is how attachment names end up on disk: unsafe characters removed,
// empty dot-separated segments dropped, surrounding whitespace, dots and
// dashes trimmed.
func sanitizeFileName(name string) string {
	// Order matters and follows the export tool: trim the ends first, then
	// drop characters, then clean each dot-separated segment.
	edge := func(r rune) bool { return unicode.IsSpace(r) || r == '.' || r == '-' }
	name = strings.TrimFunc(name, edge)
	name = strings.Map(func(r rune) rune {
		switch r {
		case ':', 0x7f, '/', '\\', '|', '&', '$', '?', '<', '>', ';', '"':
			return -1
		}
		// The tool also removes every whitespace, control and non-printable
		// character, so "my file.pdf" is stored as "myfile.pdf".
		if r <= 31 || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, name)
	segs := strings.Split(name, ".")
	kept := segs[:0]
	for _, s := range segs {
		if s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, ".")
}

// checkParts reports what a parts directory lacks: the body and each
// attachment listed in the metadata. An empty result means complete.
func checkParts(dir string, atts []model.Attachment) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{fmt.Sprintf("everything (cannot read directory: %v)", err)}
	}
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names[e.Name()] = true
		}
	}

	var missing []string
	if !names["body.txt"] && !names["body.pgp"] {
		missing = append(missing, "body")
	}
	for _, a := range atts {
		// The tool appends ".pgp" before sanitising, which matters when the
		// attachment name ends in a dot or dash.
		if names[sanitizeFileName(a.ID+"_"+a.Name)] || names[sanitizeFileName(a.ID+"_"+a.Name+".pgp")] {
			continue
		}
		// The name part is user-controlled and our copy of the sanitiser may
		// not match every export tool version exactly; the attachment ID
		// prefix alone is unique, so accept it rather than raise a false alarm.
		prefix := sanitizeFileName(a.ID + "_x")
		prefix = prefix[:len(prefix)-1]
		found := false
		for n := range names {
			if strings.HasPrefix(n, prefix) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, "attachment "+a.Name)
		}
	}
	return missing
}

func joinQuoted(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return strings.Join(quoted, ", ")
}
