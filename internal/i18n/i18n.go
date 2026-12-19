// Package i18n holds every user-facing string of the command line and the
// terminal UI, in English and Traditional Chinese. Keeping them in one table
// makes a missing translation a test failure instead of a surprise.
package i18n

import (
	"os"
	"strings"
)

// Lang is a supported interface language.
type Lang string

const (
	EN Lang = "en"
	ZH Lang = "zh"
)

// Detect picks the language: PMF_LANG wins, then the usual locale variables
// in POSIX precedence order, then English.
func Detect() Lang {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PMF_LANG"))) {
	case "en":
		return EN
	case "zh":
		return ZH
	}
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(name); v != "" {
			// The first one that is set decides, as in setlocale(3).
			if strings.HasPrefix(strings.ToLower(v), "zh") {
				return ZH
			}
			return EN
		}
	}
	return EN
}

// For returns the string table of a language; unknown languages get English.
func For(l Lang) *Strings {
	if l == ZH {
		return &zh
	}
	return &en
}

// Strings is the table. Fields containing % verbs are fmt formats; the
// comment gives the arguments.
type Strings struct {
	Lang Lang

	// Command line.
	Usage            string
	ErrNeedDir       string
	ErrNeedQuery     string
	ErrNeedOut       string
	ErrExtraArg      string // argument
	ErrNeedFixture   string
	ErrPrefix        string // message
	WarnPrefix       string // message
	CLIScanning      string // done, total
	CLIIndexing      string // done, total
	CLINoDeep        string
	CLISearchSummary string // threads, messages
	CLINoMatch       string
	CLIExporting     string // done, total
	CLIExportSummary string // threads, files, size, directory
	CLIFixtureDone   string // directory, directory
	CLIThreadLine    string // first, last, messages, matched, attachments
	NoSubject        string
	Truncated        string // omitted count

	// Health report (pmf check and the "!" view).
	HealthTitle      string
	HealthRoot       string // path
	HealthSnapshots  string // count
	HealthSnapshot   string // name, account, messages
	HealthMessages   string // messages, threads, duplicates
	HealthNoIssues   string
	HealthIssues     string // count
	HealthIssueGroup string // kind, description, count
	IssueKinds       map[string]string

	// Terminal UI: frame.
	TitleSnapshots   string // count
	TitleMessages    string // formatted count
	TitleLatest      string // date
	DeepPercent      string // percent
	DeepReady        string
	QueryPrompt      string
	QueryPlaceholder string
	ResultSummary    string // threads, messages
	SelectedCount    string // count
	ModeWhole        string
	ModeMatched      string
	Incomplete       string
	ParseError       string // error
	NoResults        string
	TooSmall         string // width, height
	HintsQuery       string
	HintsList        string
	HintsPreview     string
	HintsOverlay     string

	// Terminal UI: list and preview.
	Me            string
	Pinned        string
	LabelSubject  string
	PreviewRange  string // first, last, messages, attachments
	LabelFolders  string
	RelatedCount  string // count
	LabelHits     string
	LabelNested   string
	LabelNoBody   string
	PreviewWait   string
	ParseWarning  string // error
	MessageStates map[string]string

	// Terminal UI: status line.
	StatusSaved       string // name
	StatusLoaded      string // name
	StatusSaveFailed  string // error
	StatusConfig      string // error
	StatusOpened      string // path
	StatusOpenFailed  string // error
	StatusNoFile      string
	StatusDeepWarning string // error
	StatusNoCache     string // reason
	StatusRelated     string // count
	StatusNoRelated   string
	StatusNothing     string
	StatusMode        string // mode name

	// Terminal UI: loading and folder picker.
	LoadingTitle   string // path
	LoadingScan    string // done, total
	PickerTitle    string
	PickerPrompt   string
	PickerRecent   string
	PickerNoRecent string
	PickerHint     string
	OpenFailed     string // error

	// Terminal UI: dialogs.
	ExportTitle    string
	ExportCount    string // threads, messages
	ExportScopeSel string
	ExportScopeAll string
	ExportMode     string // mode name
	ExportOutDir   string
	ExportHint     string
	ExportRunning  string // done, total
	ExportDone     string // threads, files, size
	ExportWarnings string // count
	ExportFailed   string // error
	ExportClose    string
	SaveTitle      string
	SavePrompt     string
	SaveHint       string
	LoadTitle      string
	LoadEmpty      string
	LoadHint       string
	HelpTitle      string
	Help           string
}

var en = Strings{
	Lang: EN,

	Usage: `pmf - search a Proton Mail Export Tool folder and export conversations as .eml

Usage:
  pmf [--no-cache] [DIR]                  open the terminal UI (no DIR: pick a recent folder)
  pmf search  -d DIR [-q QUERY] [-f FILE] [--json] [--no-deep] [--no-cache]
                                          list matching conversations
  pmf export  -d DIR -q QUERY -o OUT [-f FILE] [--matched-only] [--no-deep] [--no-cache]
                                          copy matching conversations to OUT
  pmf check   -d DIR                      health report of the export folder
  pmf fixture [--seed N] DIR              write a fake export folder to try pmf with
  pmf version                             print the version
  pmf help                                show this text

Options:
  -d DIR          export folder (the export root, an account folder or one mail_* snapshot)
  -q QUERY        search query
  -f FILE         read terms (addresses) from FILE, one per line; they are added
                  to the query as one OR clause. Blank lines and # comments are ignored
  -o OUT          output directory; must be outside the export folder
  --matched-only  export only the matching messages instead of whole conversations
  --json          machine-readable output (search)
  --no-deep       do not parse message bodies: faster, but body:, bare-term body
                  matches and MIME attachment names are not searched
  --no-cache      do not read or write the body index cache

Query syntax:
  alice,acme.com -newsletter from:bob has:att after:2026-11 in:inbox "john smith"
  Spaces separate clauses (AND), commas separate alternatives (OR), a leading "-"
  excludes, double quotes keep spaces and commas. Matching ignores case.
  Fields: addr: from: to: cc: bcc: rcpt: subject: body: att: in:
          has:att  is:failed  is:sent  is:received  after:DATE  before:DATE

Environment:
  PMF_LANG=en|zh  interface language (default: from LC_ALL / LC_MESSAGES / LANG)
  NO_COLOR        disable colours

The export folder is only ever read. Exit status: 0 ok, 1 error, 2 usage error.
`,
	ErrNeedDir:       "missing export folder (-d DIR)",
	ErrNeedQuery:     "export needs a query (-q QUERY and/or -f FILE)",
	ErrNeedOut:       "missing output directory (-o OUT)",
	ErrExtraArg:      "unexpected argument %q",
	ErrNeedFixture:   "fixture needs exactly one target directory",
	ErrPrefix:        "pmf: %s",
	WarnPrefix:       "pmf: warning: %s",
	CLIScanning:      "scanning metadata: %d/%d",
	CLIIndexing:      "indexing message bodies: %d/%d",
	CLINoDeep:        "message bodies were not searched (--no-deep)",
	CLISearchSummary: "%d conversations, %d messages match",
	CLINoMatch:       "No matches.",
	CLIExporting:     "exporting: %d/%d messages",
	CLIExportSummary: "Exported %d conversations, %d files, %s to %s",
	CLIFixtureDone:   "Wrote a fake export to %s\nTry: pmf %s",
	CLIThreadLine:    "%s → %s  %d msgs (%d matched)  %d att",
	NoSubject:        "(no subject)",
	Truncated:        "… and %d more",

	HealthTitle:      "Health report",
	HealthRoot:       "Export folder: %s",
	HealthSnapshots:  "Snapshots: %d",
	HealthSnapshot:   "  %s  %s  %d messages",
	HealthMessages:   "Messages: %d in %d conversations (%d duplicates across snapshots dropped)",
	HealthNoIssues:   "No issues found.",
	HealthIssues:     "Issues: %d",
	HealthIssueGroup: "[%s] %s: %d",
	IssueKinds: map[string]string{
		"bad-metadata":     "metadata unreadable or not valid JSON",
		"version":          "unexpected format version",
		"missing-body":     "metadata only, no .eml and no parts directory",
		"orphan-eml":       ".eml without usable metadata",
		"unassembled":      "not assembled by the export tool (parts directory)",
		"no-labels":        "labels.json missing or unusable",
		"incomplete-parts": "parts directory lacks the body or an attachment",
		"unknown":          "other",
	},

	TitleSnapshots:   "%d snapshots",
	TitleMessages:    "%s msgs",
	TitleLatest:      "latest %s",
	DeepPercent:      "indexing bodies %d%%",
	DeepReady:        "bodies indexed",
	QueryPrompt:      "Query> ",
	QueryPlaceholder: "type to filter, e.g. alice,acme.com has:att after:2026-11",
	ResultSummary:    "Results: %d threads / %d msgs",
	SelectedCount:    "%d selected",
	ModeWhole:        "whole thread",
	ModeMatched:      "matched only",
	Incomplete:       "body matches incomplete while indexing",
	ParseError:       "query not applied: %s",
	NoResults:        "No conversations match.",
	TooSmall:         "Terminal too small: pmf needs at least 80x20 (now %dx%d).",
	HintsQuery:       "Enter/↓ list  Tab switch  Ctrl+S save  Ctrl+R load  Ctrl+C quit",
	HintsList:        "/ query  ↑↓ move  space select  a all  t mode  r related  e export  o open  ! health  ? help  q quit",
	HintsPreview:     "↑↓ message  PgUp/PgDn scroll  o open  Tab switch  / query  ? help  q quit",
	HintsOverlay:     "↑↓ PgUp PgDn scroll  Esc close",

	Me:           "me",
	Pinned:       "not in results",
	LabelSubject: "Subject: ",
	PreviewRange: "%s → %s · %d msgs · %d attachments",
	LabelFolders: "Folders: ",
	RelatedCount: "Related conversations: %d (r selects them)",
	LabelHits:    "Hits: ",
	LabelNested:  "attached message: ",
	LabelNoBody:  "(no text)",
	PreviewWait:  "reading…",
	ParseWarning: "not fully readable: %s",
	MessageStates: map[string]string{
		"unassembled": "not assembled (parts directory)",
		"missing":     "content missing (metadata only)",
		"orphan":      "no metadata (.eml only)",
	},

	StatusSaved:       "Saved query %q.",
	StatusLoaded:      "Loaded query %q.",
	StatusSaveFailed:  "Could not save settings: %s",
	StatusConfig:      "Settings: %s",
	StatusOpened:      "Opened %s",
	StatusOpenFailed:  "Could not open the message: %s",
	StatusNoFile:      "This message has no file to open.",
	StatusDeepWarning: "Body index warning: %s",
	StatusNoCache:     "Running without index cache: %s",
	StatusRelated:     "Selected this conversation and %d related.",
	StatusNoRelated:   "No related conversations.",
	StatusNothing:     "Nothing to export.",
	StatusMode:        "Export mode: %s",

	LoadingTitle:   "Opening %s",
	LoadingScan:    "Scanning metadata… %d / %d",
	PickerTitle:    "Open a Proton Mail export folder",
	PickerPrompt:   "Folder> ",
	PickerRecent:   "Recent folders",
	PickerNoRecent: "(none yet)",
	PickerHint:     "↑↓ pick a recent folder  Enter open  Ctrl+C quit",
	OpenFailed:     "Could not open: %s",

	ExportTitle:    "Export",
	ExportCount:    "%d conversations, %d messages",
	ExportScopeSel: "selected conversations",
	ExportScopeAll: "all results (nothing is selected)",
	ExportMode:     "Mode: %s",
	ExportOutDir:   "Output directory> ",
	ExportHint:     "Enter export  Ctrl+T switch mode  Esc cancel",
	ExportRunning:  "Exporting… %d / %d messages",
	ExportDone:     "Exported %d conversations, %d files (%s) to:",
	ExportWarnings: "Warnings: %d",
	ExportFailed:   "Export error: %s",
	ExportClose:    "Press Enter or Esc to close.",
	SaveTitle:      "Save query",
	SavePrompt:     "Name> ",
	SaveHint:       "Enter save  Esc cancel",
	LoadTitle:      "Saved queries",
	LoadEmpty:      "(none yet: Ctrl+S saves the current query)",
	LoadHint:       "↑↓ choose  Enter load  d delete  Esc close",
	HelpTitle:      "Help",
	Help: `Query
  alice,acme.com -newsletter from:bob has:att after:2026-11 in:inbox "john smith"
  space = AND, comma = OR, leading - = NOT, "quotes" keep spaces and commas.
  Fields: addr: from: to: cc: bcc: rcpt: subject: body: att: in:
          has:att  is:failed  is:sent  is:received  after:DATE  before:DATE
  A bare term is looked for in addresses, headers, subject, attachment
  names, the body and attached messages.
  The bar under the query shows how many messages each term matches on
  its own; a term with 0 is probably a typo.

Moving around
  Tab / Shift+Tab   switch between query, list and preview
  Enter or ↓        from the query to the list
  /                 back to the query
  ↑↓ j k            move          PgUp PgDn   page
  g G               first / last

List
  space             select / unselect the conversation
  a                 select all results / clear the selection
  r                 also select related conversations (same subject and
                    people, but not linked by reply headers)
  t                 export mode: whole thread / matched messages only
  e                 export the selection (all results when nothing is selected)
  o                 open the current message with the system mail viewer
  Ctrl+S            save the query        Ctrl+R   load a saved query
  !                 health report of the export folder
  ?                 this help             q, Ctrl+C   quit

Preview
  ↑↓ j k            choose the message (marked ▶) that o opens
  PgUp PgDn g G     scroll

The export folder is never modified. Exports are byte-for-byte copies with
an index.md and a SHA256SUMS file per conversation.`,
}

var zh = Strings{
	Lang: ZH,

	Usage: `pmf - 搜尋 Proton Mail Export Tool 匯出的資料夾，並把對話匯出成 .eml

用法：
  pmf [--no-cache] [DIR]                  開啟終端機介面（未給 DIR 時從最近的資料夾挑選）
  pmf search  -d DIR [-q QUERY] [-f FILE] [--json] [--no-deep] [--no-cache]
                                          列出命中的對話
  pmf export  -d DIR -q QUERY -o OUT [-f FILE] [--matched-only] [--no-deep] [--no-cache]
                                          把命中的對話複製到 OUT
  pmf check   -d DIR                      匯出資料夾的健康檢查報告
  pmf fixture [--seed N] DIR              產生假的匯出資料夾供試用
  pmf version                             顯示版本
  pmf help                                顯示這份說明

選項：
  -d DIR          匯出資料夾（匯出根目錄、帳號資料夾，或單一 mail_* 快照）
  -q QUERY        查詢字串
  -f FILE         從 FILE 讀取詞彙（地址），每行一個，合成一個 OR 子句加到查詢；
                  空行與 # 開頭的註解會略過
  -o OUT          輸出目錄，必須在匯出資料夾之外
  --matched-only  只匯出命中的訊息，而不是整個對話
  --json          機器可讀的輸出（search）
  --no-deep       不解析信件內文：較快，但不會搜尋 body:、一般詞彙的內文命中
                  與 MIME 內的附件檔名
  --no-cache      不讀寫內文索引快取

查詢語法：
  alice,acme.com -newsletter from:bob has:att after:2026-11 in:inbox "john smith"
  空白分隔子句（AND），逗號分隔選項（OR），開頭的 "-" 表示排除，
  雙引號內可含空白與逗號。比對不分大小寫。
  欄位：addr: from: to: cc: bcc: rcpt: subject: body: att: in:
        has:att  is:failed  is:sent  is:received  after:日期  before:日期

環境變數：
  PMF_LANG=en|zh  介面語言（預設依 LC_ALL / LC_MESSAGES / LANG）
  NO_COLOR        停用色彩

匯出資料夾全程唯讀。結束狀態：0 成功、1 錯誤、2 用法錯誤。
`,
	ErrNeedDir:       "缺少匯出資料夾（-d DIR）",
	ErrNeedQuery:     "export 需要查詢（-q QUERY 或 -f FILE）",
	ErrNeedOut:       "缺少輸出目錄（-o OUT）",
	ErrExtraArg:      "多餘的參數 %q",
	ErrNeedFixture:   "fixture 需要剛好一個目標目錄",
	ErrPrefix:        "pmf：%s",
	WarnPrefix:       "pmf：警告：%s",
	CLIScanning:      "掃描 metadata：%d/%d",
	CLIIndexing:      "索引信件內文：%d/%d",
	CLINoDeep:        "未搜尋信件內文（--no-deep）",
	CLISearchSummary: "命中 %d 個對話、%d 封",
	CLINoMatch:       "沒有命中。",
	CLIExporting:     "匯出中：%d/%d 封",
	CLIExportSummary: "已匯出 %d 個對話、%d 個檔案、%s 到 %s",
	CLIFixtureDone:   "已在 %s 產生假的匯出資料\n試試：pmf %s",
	CLIThreadLine:    "%s → %s  %d 封（命中 %d）  %d 附件",
	NoSubject:        "（無主旨）",
	Truncated:        "…還有 %d 筆",

	HealthTitle:      "健康檢查報告",
	HealthRoot:       "匯出資料夾：%s",
	HealthSnapshots:  "快照：%d",
	HealthSnapshot:   "  %s  %s  %d 封",
	HealthMessages:   "訊息：%d 封，共 %d 個對話（已去除跨快照重複 %d 筆）",
	HealthNoIssues:   "沒有發現問題。",
	HealthIssues:     "問題：%d",
	HealthIssueGroup: "[%s] %s：%d",
	IssueKinds: map[string]string{
		"bad-metadata":     "metadata 無法讀取或不是合法 JSON",
		"version":          "非預期的格式版本",
		"missing-body":     "只有 metadata，沒有 .eml 也沒有 parts 目錄",
		"orphan-eml":       "沒有可用 metadata 的 .eml",
		"unassembled":      "匯出工具組信失敗（parts 目錄）",
		"no-labels":        "labels.json 遺失或無法使用",
		"incomplete-parts": "parts 目錄缺少內文或附件",
		"unknown":          "其他",
	},

	TitleSnapshots:   "%d 快照",
	TitleMessages:    "%s 封",
	TitleLatest:      "最新 %s",
	DeepPercent:      "內文索引 %d%%",
	DeepReady:        "內文索引完成",
	QueryPrompt:      "查詢> ",
	QueryPlaceholder: "輸入即篩選，例如 alice,acme.com has:att after:2026-11",
	ResultSummary:    "結果：%d 對話 / %d 封",
	SelectedCount:    "已選 %d",
	ModeWhole:        "整串",
	ModeMatched:      "僅命中",
	Incomplete:       "索引進行中，內文命中尚不完整",
	ParseError:       "查詢未套用：%s",
	NoResults:        "沒有符合的對話。",
	TooSmall:         "終端機太小：pmf 至少需要 80x20（目前 %dx%d）。",
	HintsQuery:       "Enter/↓ 清單  Tab 切換  Ctrl+S 儲存  Ctrl+R 載入  Ctrl+C 離開",
	HintsList:        "/ 查詢  ↑↓ 移動  空白 選取  a 全選  t 整串/僅命中  r 相關對話  e 匯出  o 開啟  ! 健檢  ? 說明  q 離開",
	HintsPreview:     "↑↓ 選訊息  PgUp/PgDn 捲動  o 開啟  Tab 切換  / 查詢  ? 說明  q 離開",
	HintsOverlay:     "↑↓ PgUp PgDn 捲動  Esc 關閉",

	Me:           "我",
	Pinned:       "不在結果中",
	LabelSubject: "主旨：",
	PreviewRange: "%s → %s · %d 封 · %d 附件",
	LabelFolders: "資料夾：",
	RelatedCount: "相關對話：%d（按 r 一併選取）",
	LabelHits:    "命中：",
	LabelNested:  "附件內信件：",
	LabelNoBody:  "（無文字內容）",
	PreviewWait:  "讀取中…",
	ParseWarning: "無法完整讀取：%s",
	MessageStates: map[string]string{
		"unassembled": "組信失敗（parts 目錄）",
		"missing":     "缺少內容（只有 metadata）",
		"orphan":      "無 metadata（僅 .eml）",
	},

	StatusSaved:       "已儲存查詢 %q。",
	StatusLoaded:      "已載入查詢 %q。",
	StatusSaveFailed:  "無法儲存設定：%s",
	StatusConfig:      "設定：%s",
	StatusOpened:      "已開啟 %s",
	StatusOpenFailed:  "無法開啟信件：%s",
	StatusNoFile:      "這封信沒有可開啟的檔案。",
	StatusDeepWarning: "內文索引警告：%s",
	StatusNoCache:     "未使用索引快取：%s",
	StatusRelated:     "已選取此對話與 %d 個相關對話。",
	StatusNoRelated:   "沒有相關對話。",
	StatusNothing:     "沒有可匯出的內容。",
	StatusMode:        "匯出模式：%s",

	LoadingTitle:   "開啟 %s",
	LoadingScan:    "掃描 metadata… %d / %d",
	PickerTitle:    "開啟 Proton Mail 匯出資料夾",
	PickerPrompt:   "資料夾> ",
	PickerRecent:   "最近用過的資料夾",
	PickerNoRecent: "（尚無）",
	PickerHint:     "↑↓ 選擇最近的資料夾  Enter 開啟  Ctrl+C 離開",
	OpenFailed:     "無法開啟：%s",

	ExportTitle:    "匯出",
	ExportCount:    "%d 個對話、%d 封",
	ExportScopeSel: "已選取的對話",
	ExportScopeAll: "全部結果（未選取任何對話）",
	ExportMode:     "模式：%s",
	ExportOutDir:   "輸出目錄> ",
	ExportHint:     "Enter 匯出  Ctrl+T 切換模式  Esc 取消",
	ExportRunning:  "匯出中… %d / %d 封",
	ExportDone:     "已匯出 %d 個對話、%d 個檔案（%s）到：",
	ExportWarnings: "警告：%d",
	ExportFailed:   "匯出錯誤：%s",
	ExportClose:    "按 Enter 或 Esc 關閉。",
	SaveTitle:      "儲存查詢",
	SavePrompt:     "名稱> ",
	SaveHint:       "Enter 儲存  Esc 取消",
	LoadTitle:      "已存查詢",
	LoadEmpty:      "（尚無：按 Ctrl+S 儲存目前的查詢）",
	LoadHint:       "↑↓ 選擇  Enter 載入  d 刪除  Esc 關閉",
	HelpTitle:      "說明",
	Help: `查詢
  alice,acme.com -newsletter from:bob has:att after:2026-11 in:inbox "john smith"
  空白 = AND，逗號 = OR，開頭的 - = 排除，"雙引號" 內可含空白與逗號。
  欄位：addr: from: to: cc: bcc: rcpt: subject: body: att: in:
        has:att  is:failed  is:sent  is:received  after:日期  before:日期
  沒有欄位的詞彙會比對地址、標頭、主旨、附件檔名、內文與附件內的信件。
  查詢列下方顯示每個詞彙單獨命中的封數；0 通常代表打錯字。

移動
  Tab / Shift+Tab   在查詢列、清單、預覽之間切換
  Enter 或 ↓        從查詢列進入清單
  /                 回到查詢列
  ↑↓ j k            移動          PgUp PgDn   翻頁
  g G               第一筆 / 最後一筆

清單
  空白              選取 / 取消選取對話
  a                 全選結果 / 清除選取
  r                 一併選取相關對話（同主旨、參與者重疊，但沒有回覆標頭串接）
  t                 匯出模式：整串 / 僅命中的訊息
  e                 匯出選取的對話（未選取時匯出全部結果）
  o                 用系統的郵件檢視器開啟目前訊息
  Ctrl+S            儲存查詢      Ctrl+R   載入已存查詢
  !                 匯出資料夾的健康檢查報告
  ?                 這份說明      q、Ctrl+C   離開

預覽
  ↑↓ j k            選擇訊息（以 ▶ 標示），o 會開啟它
  PgUp PgDn g G     捲動

來源匯出資料夾絕不會被修改。匯出內容是逐位元組複本，每個對話附有
index.md 與 SHA256SUMS。`,
}
