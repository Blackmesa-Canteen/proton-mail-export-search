package output

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// row is one line of the index.md table.
type row struct {
	seq     string
	msg     *model.Message
	outName string // file or directory created for the message, "" when nothing was copied
	srcName string
	sha256  string
}

type indexInfo struct {
	threadID   string
	subject    string
	query      string
	sourceRoot string
	now        time.Time
	loc        *time.Location
	exported   int // messages in this folder
	total      int // messages in the whole conversation
	matchNotes map[string]string
	rows       []row
	lang       string
}

const none = "—"

// indexStrings is every piece of prose written into index.md, so the file can
// be produced in the language the user runs pmf in.
type indexStrings struct {
	noSubject, query, source, exportedAt, threadID string // exportedAt: time, zone
	scopeFull, scopePartial                        string // exported, total[, rest]
	note, header                                   string
	emptyCode, unnamed, seeSums                    string
	stateOK, stateUnassembled, stateMissing        string
	stateOrphan                                    string
}

var indexZH = indexStrings{
	noSubject:    "（無主旨）",
	query:        "- 查詢：%s\n",
	source:       "- 來源：%s\n",
	exportedAt:   "- 匯出時間：%s（時區 %s）\n",
	threadID:     "- 對話 ID：%s\n",
	scopeFull:    "- 匯出範圍：完整對話（%d/%d 則）\n",
	scopePartial: "- 匯出範圍：**部分匯出**（%d/%d 則）——只包含命中查詢的訊息，對話中其餘 %d 則未匯出\n",
	note: "\n> 注意：`.eml` 是 Proton Mail Export Tool 解密後重新組成的檔案，" +
		"並非郵件傳輸時的原始位元組。本資料夾內的 `.eml` 與 metadata 是該匯出檔的逐位元組複本，" +
		"可用 `sha256sum -c SHA256SUMS` 驗證。\n\n",
	header:           "| # | 時間 | From | To | Cc | Bcc | 主旨 | 資料夾 | 附件 | 狀態 | 命中 | 輸出檔名 | 來源檔名 | SHA-256 |\n",
	emptyCode:        "（無）",
	unnamed:          "（未命名）",
	seeSums:          "見 ",
	stateOK:          "正常",
	stateUnassembled: "組信失敗（原樣複製 parts 目錄）",
	stateMissing:     "缺檔（只有 metadata，未匯出內容）",
	stateOrphan:      "無 metadata（僅 .eml）",
}

var indexEN = indexStrings{
	noSubject:    "(no subject)",
	query:        "- Query: %s\n",
	source:       "- Source: %s\n",
	exportedAt:   "- Exported at: %s (time zone %s)\n",
	threadID:     "- Thread ID: %s\n",
	scopeFull:    "- Scope: whole conversation (%d/%d messages)\n",
	scopePartial: "- Scope: **partial export** (%d/%d messages): only messages matching the query; the other %d of this conversation were not exported\n",
	note: "\n> Note: the `.eml` files were reassembled by the Proton Mail Export Tool after decryption; " +
		"they are not the bytes that travelled over the wire. The `.eml` and metadata files in this folder are " +
		"byte-for-byte copies of that export and can be verified with `sha256sum -c SHA256SUMS`.\n\n",
	header:           "| # | Time | From | To | Cc | Bcc | Subject | Folders | Attachments | State | Matched in | Output file | Source file | SHA-256 |\n",
	emptyCode:        "(none)",
	unnamed:          "(unnamed)",
	seeSums:          "see ",
	stateOK:          "ok",
	stateUnassembled: "not assembled (parts directory copied as is)",
	stateMissing:     "missing (metadata only, no content exported)",
	stateOrphan:      "no metadata (.eml only)",
}

// indexText picks the index.md language. Anything but "zh" is English so an
// unset or unknown Lang still yields a readable file.
func indexText(lang string) *indexStrings {
	if lang == "zh" {
		return &indexZH
	}
	return &indexEN
}

func renderIndex(in indexInfo) []byte {
	var b strings.Builder
	t := indexText(in.lang)
	fmt.Fprintf(&b, "# %s\n\n", cell(orDefault(in.subject, t.noSubject)))

	fmt.Fprintf(&b, t.query, codeSpan(in.query, t.emptyCode))
	fmt.Fprintf(&b, t.source, codeSpan(tildePath(in.sourceRoot), t.emptyCode))
	fmt.Fprintf(&b, t.exportedAt,
		in.now.In(in.loc).Format("2006-01-02 15:04:05 -07:00"), zoneName(in.now, in.loc))
	if in.threadID != "" {
		fmt.Fprintf(&b, t.threadID, codeSpan(in.threadID, t.emptyCode))
	}
	if in.exported >= in.total {
		fmt.Fprintf(&b, t.scopeFull, in.exported, in.total)
	} else {
		fmt.Fprintf(&b, t.scopePartial, in.exported, in.total, in.total-in.exported)
	}
	b.WriteString(t.note)

	b.WriteString(t.header)
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range in.rows {
		m := r.msg
		when := none
		if !m.Time.IsZero() {
			when = m.Time.In(in.loc).Format("2006-01-02 15:04:05 -07:00")
		}
		cols := []string{
			r.seq,
			when,
			m.Sender.String(),
			addresses(m.To),
			addresses(m.CC),
			addresses(m.BCC),
			m.Subject,
			strings.Join(append(append([]string(nil), m.Folders...), m.Labels...), ", "),
			attachments(m.Attachments, t.unnamed),
			stateLabel(m.State, t),
			in.matchNotes[m.ID],
			r.outName,
			r.srcName,
			r.sha256,
		}
		b.WriteByte('|')
		for _, c := range cols {
			b.WriteByte(' ')
			b.WriteString(cell(orDefault(c, none)))
			b.WriteString(" |")
		}
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// cell makes text safe inside a Markdown table cell: an unescaped "|" would
// start a new column and a line break would end the row.
func cell(s string) string {
	// "<" is escaped as well: "Name <addr>" would otherwise be read as an
	// autolink or raw HTML by a Markdown viewer, and mail text is untrusted.
	s = strings.NewReplacer("\\", "\\\\", "|", "\\|", "<", "\\<", "\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	return strings.TrimSpace(dropControl(s))
}

// dropControl removes control characters and bidirectional overrides. Mail
// headers are untrusted, and the index is often read with cat or less, where
// an escape sequence in a subject would reach the terminal.
func dropControl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, s)
}

// tildePath shortens the home directory to "~" so that an index shared with
// someone else does not carry the local user name.
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == string(filepath.Separator) {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return p
}

// zoneName names the time zone for the reader. time.Local prints as "Local",
// which says nothing once the file leaves this machine.
func zoneName(now time.Time, loc *time.Location) string {
	if name := loc.String(); name != "Local" {
		return name
	}
	abbr, _ := now.In(loc).Zone()
	return abbr
}

// codeSpan wraps s in a backtick fence long enough to survive backticks in s.
func codeSpan(s, empty string) string {
	s = dropControl(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s))
	if s == "" {
		return empty
	}
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if longest > 0 {
		// CommonMark strips one space on each side, which lets the content
		// start or end with a backtick.
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}

func addresses(as []model.Address) string {
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = a.String()
	}
	return strings.Join(parts, ", ")
}

func attachments(as []model.Attachment, unnamed string) string {
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = fmt.Sprintf("%s (%s)", orDefault(a.Name, unnamed), humanSize(a.Size))
	}
	return strings.Join(parts, "; ")
}

func humanSize(n int64) string {
	const unit = 1024
	switch {
	case n < unit:
		return fmt.Sprintf("%d B", n)
	case n < unit*unit:
		return fmt.Sprintf("%.1f KB", float64(n)/unit)
	case n < unit*unit*unit:
		return fmt.Sprintf("%.1f MB", float64(n)/(unit*unit))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(unit*unit*unit))
}

func stateLabel(s model.State, t *indexStrings) string {
	switch s {
	case model.StateOK:
		return t.stateOK
	case model.StateUnassembled:
		return t.stateUnassembled
	case model.StateMissing:
		return t.stateMissing
	case model.StateOrphan:
		return t.stateOrphan
	}
	return s.String()
}
