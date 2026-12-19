# pmf — Proton Mail Finder 設計文件

在終端機裡搜尋 Proton Mail Export Tool 匯出的信件，並把找到的對話以原始 `.eml`（含附件）匯出成整理好的資料夾。

模組路徑 `github.com/Blackmesa-Canteen/proton-mail-export-search`，Go 1.26，執行檔 `pmf`。對來源匯出資料夾**全程唯讀**。

## 1. 來源格式（依 proton-mail-export 原始碼）

```
<root>/<account email>/mail_YYYYMMDD_HHMMSS/
├── labels.json
├── <msgID>.eml
├── <msgID>.metadata.json
├── <msgID>/                    只有組信失敗的信才有
│   ├── body.txt | body.pgp
│   └── <attID>_<name>[.pgp]
└── temp/                       匯出中斷時可能殘留，忽略
```

快照資料夾名稱符合 `^mail_\d{8}_\d{6}$`。訊息 ID 是 base64url 字串（含 `-`、`_`、`=`）。

### `<msgID>.metadata.json`

```json
{
  "Version": 1,
  "Payload": {
    "ID": "abc...==", "AddressID": "...", "LabelIDs": ["0", "5", "customID"],
    "ExternalID": "CAF...@mail.gmail.com",
    "Subject": "Hello",
    "Sender":  {"Name": "Alice", "Address": "alice@example.com"},
    "ToList":  [{"Name": "", "Address": "me@example.com"}],
    "CCList": [], "BCCList": [], "ReplyTos": [{"Name": "", "Address": "..."}],
    "Flags": 8193, "Time": 1796787692, "Size": 12345,
    "Unread": 0, "IsReplied": 0, "IsRepliedAll": 0, "IsForwarded": 0,
    "NumAttachments": 1,
    "Attachments": [{"ID": "...", "Name": "a.pdf", "Size": 1000,
                     "MIMEType": "application/pdf", "Disposition": "attachment",
                     "Headers": {...}, "KeyPackets": "...", "Signature": "..."}],
    "MIMEType": "text/html",
    "Headers": "Received: ...\r\nFrom: ...\r\nMessage-Id: <...>\r\n...",
    "WriterType": 0
  }
}
```

- 布林欄位是 `0`/`1` 數字，不是 `true`/`false`。解析時兩種都要接受。
- `Sender` 與各清單可能是 `null`。
- `Attachments[].Headers` 形狀不固定，用 `json.RawMessage` 略過。
- `WriterType`：0=已組成 `.eml`；1=組信失敗（parts 目錄）；2=無金鑰（parts 目錄，全是 `.pgp`）。
- `Flags` bit0=Received、bit1=Sent。
- `Version` 不是 1 時記為 issue 並盡力解析。

### `labels.json`

```json
{"Version": 1, "Payload": [
  {"Path": "Work/Clients", "ID": "xyz==", "ParentID": "abc==", "Name": "Clients", "Color": "#fff", "Type": 3}
]}
```

`Type`：1=標籤、3=資料夾。只含自訂項目，系統資料夾用固定 ID：

| ID | 名稱 | 分類 |
|---|---|---|
| 0 | Inbox | 資料夾 |
| 3 | Trash | 資料夾 |
| 4 | Spam | 資料夾 |
| 6 | Archive | 資料夾 |
| 7 | Sent | 資料夾 |
| 8 | Drafts | 資料夾 |
| 9 | Outbox | 資料夾 |
| 12 | Scheduled | 資料夾 |
| 10 | Starred | 標籤 |
| 1, 2, 5 與其他未知的純數字 ID | All Drafts / All Sent / All Mail… | 忽略 |

非數字且不在 `labels.json` 的 ID 忽略。

### `.eml` 的特性（Proton Bridge 組信邏輯）

- 附件是 base64 MIME part；文字 part 是 quoted-printable，通常 UTF-8。
- 加了 `X-Pm-Internal-Id: <msgID>`、`X-Pm-Date`、`X-Pm-External-Id`。
- `References` 尾端被加上 `<msgID@protonmail.internalid>`；沒有 `Message-Id` 的信會被補上 `<ExternalID>` 或 `<msgID@protonmail.internalid>`。
- **匯出資料沒有 ConversationID**，對話要自己重建。

## 2. 套件與契約

```
cmd/pmf/            main，CLI 子命令
internal/model/     共用型別（已完成，視為契約）
internal/scan/      找快照、讀 metadata、解析標籤、去重、健康檢查
internal/fixture/   產生假的匯出資料夾（測試與試用）
internal/thread/    對話重建
internal/deep/      解析 .eml 做深度搜尋索引，含磁碟快取
internal/query/     查詢語法解析與比對
internal/output/    匯出對話資料夾
internal/tui/       Bubble Tea 介面
internal/config/    最近路徑、已存查詢
```

相依方向：`model` ← 其餘所有；`tui`/`cmd` 使用全部；`scan`、`thread`、`deep`、`query`、`output` 彼此不互相 import（`fixture` 只被測試與 `cmd` 使用）。

### scan

```go
type Options struct {
    Workers  int                    // 0 = runtime.NumCPU()
    Progress func(done, total int)  // 可為 nil
}
type Snapshot struct {
    Path, Account, Name string
    Time     time.Time // 由資料夾名稱解析，本地時區
    Messages int
}
type IssueKind int // IssueBadMetadata, IssueVersion, IssueMissingBody, IssueOrphanEML,
                   // IssueUnassembled, IssueNoLabels, IssueIncompleteParts
type Issue struct { Kind IssueKind; Path, MessageID, Detail string }
type Result struct {
    Root       string
    Snapshots  []Snapshot       // 依時間遞增
    Messages   []*model.Message // 已去重、已 Prepare()，依 Time 遞減
    Issues     []Issue
    Duplicates int              // 被去重掉的筆數
}
func Discover(root string) ([]string, error) // 回傳快照目錄絕對路徑
func Load(ctx context.Context, root string, opt Options) (*Result, error)
```

- `Discover`：`root` 本身含 `*.metadata.json` 就是快照；否則往下找最多兩層符合快照名稱的目錄。`~` 開頭要展開。找不到回傳明確錯誤。
- 去重：同一 ID 出現在多個快照時保留 `State` 較好的（OK > Unassembled > Orphan > Missing），相同則取較新快照。
- Orphan `.eml`（無 metadata）：讀檔頭 headers 填 Subject/Sender/To/CC/Time，ID 用檔名，`State=StateOrphan`。
- Unassembled：檢查 parts 目錄內 body 與每個附件是否齊全，不齊記 `IssueIncompleteParts`。
- 每則訊息填好 `Folders`、`Labels` 並呼叫 `m.Prepare()`。

### fixture

```go
type Options struct { Seed int64 }
type Info struct { Root string; Snapshots []string; /* 各情境的訊息 ID，供測試斷言 */ }
func Generate(dir string, opt Options) (*Info, error)
```

產生的內容必須是真正可解析的 `.eml`（multipart、base64 附件、QP 內文），並涵蓋第 6 節所有情境。地址一律用 `example.com` / `example.org` 等保留網域。

### thread

```go
func Build(msgs []*model.Message) []*model.Thread // 同時寫入 m.ThreadID；依 Last() 遞減
func BaseSubject(s string) string                 // 去掉 Re:/Fwd:/回覆:/轉寄:/答复:/转发: 等前綴並 Fold
```

- 每則訊息的識別 ID 集合：`Message-Id` header、`<ExternalID>`、`<ID@protonmail.internalid>`。
- 參照 ID：`In-Reply-To` 與 `References` 內所有 `<...>`。
- union-find：訊息與其識別 ID、參照 ID 全部合併。
- **不用主旨合併**，只用來算 `Related`：`BaseSubject` 相同（非空、長度 ≥ 4）且參與者有交集的其他對話。
- `Thread.ID`：對話內最早訊息 ID 的 sha1 前 10 個 hex 字元。

### deep

```go
type Parsed struct {           // 保留原始大小寫，供預覽
    Text        string
    Nested      []NestedMessage
    Attachments []PartInfo     // 檔名、MIME type、大小
}
type NestedMessage struct { From, To, Cc, Subject, Date, Text string }
func ParseMessage(m *model.Message) (*Parsed, error) // OK/Orphan 讀 .eml；Unassembled 讀 body.txt
func (p *Parsed) Doc() *model.DeepDoc                 // Fold 後的搜尋用版本

type Index struct { /* ... */ }
func Open(cacheDir string) *Index                     // cacheDir 空字串 = 不用快取
func (ix *Index) Build(ctx context.Context, msgs []*model.Message, progress func(done, total int)) error
func (ix *Index) Get(id string) *model.DeepDoc        // 尚未索引回傳 nil；可與 Build 並行呼叫
```

- 用 `github.com/emersion/go-message`（含 `charset` 套件）走訪 MIME 樹。
- `text/plain` 直接取；`text/html` 用 `golang.org/x/net/html` 去標籤（略過 script/style）。
- `message/rfc822` part：取 From/To/Cc/Subject/Date 與其內文，遞迴。
- 每則訊息的文字上限 512 KiB，超過截斷。
- 解析失敗不中斷：盡量取得已讀到的內容，`DeepDoc.Err` 記原因。
- 快取：每個快照一個 gzip+gob 檔，放在 `cacheDir`（預設 `$XDG_CACHE_HOME/pmf/`），檔名為快照絕對路徑的 sha1。每筆以訊息 ID 為鍵，記 `.eml` 的大小與 mtime 以判斷失效。寫入用暫存檔 + rename。**不可寫入來源資料夾。**

### query

語法：

```
vege,acme.com  -newsletter  from:alice  has:att  after:2026-11  in:inbox  "john smith"
```

- 以空白分隔成子句（clause），子句之間是 **AND**。
- 子句內以逗號分隔成選項（alternative），選項之間是 **OR**。
- 前綴 `-` 表示排除（NOT）。
- 雙引號內可含空白與逗號。
- 一律不分大小寫的子字串比對（`model.Fold`）。

| 欄位 | 比對範圍 |
|---|---|
| （無前綴） | 以下全部位置，但不含資料夾名稱（資料夾只在 `in:` 時比對）|
| `addr:` | from、to、cc、bcc、reply-to、headers |
| `from:` | 寄件人（名稱與地址）|
| `to:` `cc:` `bcc:` | 各自欄位 |
| `rcpt:` | to + cc + bcc |
| `subject:` | 主旨 |
| `body:` | 內文與附件內信件（需深度索引）|
| `att:` | 附件檔名（metadata 與 MIME 內）|
| `in:` | 資料夾或標籤名稱 |
| `has:att` | 有附件 |
| `is:failed` | `State != StateOK` |
| `is:sent` / `is:received` | 依 Flags |
| `after:` `before:` | `YYYY`、`YYYY-MM`、`YYYY-MM-DD`，本地時區；`after` 含起點，`before` 不含 |

未知欄位（例如 `foo:bar`）當成一般字串 `foo:bar` 比對，不報錯。

```go
type Loc int // LocFrom, LocTo, LocCC, LocBCC, LocReplyTo, LocHeader, LocSubject,
             // LocBody, LocNested, LocAttName, LocFolder
func (l Loc) String() string // 短標籤，例如 "From"、"Cc"、"header"、"body"、"nested"
type Hit struct { Term string; Loc Loc; Detail string } // Detail：header 名稱等，可為空
type Term struct { Text string; Field string; Negated bool }
type Query struct { Raw string; /* clauses */ }
func Parse(s string) (*Query, error)
func (q *Query) Empty() bool
func (q *Query) Terms() []Term                       // 所有正向文字選項，依出現順序
func (q *Query) Match(m *model.Message, d *model.DeepDoc) (bool, []Hit)
func (q *Query) NeedsDeep() bool                     // 是否有子句會用到 DeepDoc

type TermCount struct { Term Term; Count int }
type Results struct {
    Hits       map[string][]Hit // 訊息 ID → 命中位置
    TermCounts []TermCount      // 每個正向文字選項「單獨」命中的訊息數
}
func Run(q *Query, msgs []*model.Message, lookup func(id string) *model.DeepDoc) *Results
```

- `d == nil` 時跳過 body/nested 比對（不算錯）。
- `Run` 以多個 goroutine 平行處理；5 萬則訊息的中等查詢應在 100 ms 級完成。
- 空查詢比對全部訊息，`Hits` 值為 nil slice。

### output

```go
type Item struct {
    Thread   *model.Thread
    Messages []*model.Message   // 這個對話實際要匯出的訊息（全部或只有命中的）
}
type Options struct {
    OutDir     string
    Query      string                 // 記錄在 index.md
    SourceRoot string
    MatchNotes map[string]string      // 訊息 ID → 命中說明，例如 "Cc, body"
    Loc        *time.Location         // nil = time.Local
    Now        func() time.Time       // nil = time.Now
    Progress   func(done, total int)
}
type ThreadResult struct { Dir string; Files int; Bytes int64 }
type Result struct { Threads []ThreadResult; Files int; Bytes int64; Warnings []string }
func Export(ctx context.Context, items []Item, opt Options) (*Result, error)
func SanitizeName(s string, maxBytes int) string
```

輸出結構：

```
<OutDir>/2026-12-09_Quarterly_report_question_3msg_a1b2c3d4e5/
├── 01_2026-12-09_1126_alice@example.com_主旨.eml
├── 02_2026-12-09_1201_me@example.com_RE_主旨.eml
├── 03_2026-12-10_0900_bob@example.com_主旨_UNASSEMBLED/   原樣複製 parts 目錄
├── metadata/
│   └── 01_....metadata.json                               原樣複製
├── index.md
└── SHA256SUMS
```

- `.eml` 與 metadata **逐位元組複製**，複製後重新讀目的檔算 SHA-256 與來源比對，不符視為錯誤。
- 檔名：序號（兩位，超過 99 則三位）、本地時間、寄件人地址、主旨。保留 CJK；移除 `/ \ : * ? " < > |` 與控制字元；空白轉 `_`；連續 `_` 合併；依 UTF-8 位元組截斷且不切壞字元；整個檔名 ≤ 200 bytes。
- 對話資料夾名：最早訊息日期、主旨、`<N>msg`、`Thread.ID`。目的地已存在時加 `_2`、`_3`…，**絕不覆寫**。
- 檔案權限 0600、目錄 0700（輸出是明文信件）。檔案 mtime 設為訊息時間。
- `StateMissing` 的訊息無檔可複製，只列入 `index.md` 並加入 `Warnings`。
- `index.md`：查詢字串、來源路徑、匯出時間與時區、對話是否完整匯出（匯出數/對話總數）；每則訊息一列：序號、時間、From、To、Cc、主旨、資料夾、附件名稱與大小、狀態、命中說明、輸出檔名、來源檔名、SHA-256。另註明 `.eml` 為 Proton 匯出工具重組，非傳輸原始位元組。
- `SHA256SUMS`：`sha256sum -c` 可驗證的格式，涵蓋資料夾內除自身外所有檔案。

## 3. CLI

```
pmf [DIR]                               開啟 TUI（未給 DIR 時用最近路徑或提示輸入）
pmf search  -d DIR -q QUERY [--json]    列出命中的對話
pmf export  -d DIR -q QUERY -o OUT [--matched-only] [--no-deep]
pmf check   -d DIR                      健康檢查報告
pmf fixture DIR                         產生假資料供試用
共用：-f FILE   從檔案讀地址（每行一個），合成一個 OR 子句加到查詢
      --no-cache  不使用深度索引快取
```

`export` 預設匯出命中訊息所屬的**整個對話**；`--matched-only` 只匯出命中的訊息。

## 4. TUI

```
┌ pmf ── ~/mail/me@example.com ── 2 快照 · 12,345 封 · 最新 2026-12-08 ── 深度索引 63% ┐
│ 查詢> vege,acme.com has:att_                                                      │
│ vege 12 · acme.com 40 · has:att                              結果：31 對話 / 52 封 │
├───────────────────────────────────┬───────────────────────────────────────────────┤
│ [x] 2026-12-09 Alice, me    3 📎2  │ 主旨：Quarterly report question                 │
│     Quarterly report      Inbox   │ 2026-12-09 → 2026-12-11 · 3 封 · 2 附件        │
│ [ ] 2026-11-20 vege@…       1     │ ───────────────────────────────────────────── │
│     Weekly box            Archive │ 01 12-09 11:26 Alice <alice@example.com>      │
│                                   │    → me@example.com  cc bob@example.org         │
│                                   │    命中：Cc, body   📎 report.pdf (120 KB)     │
│                                   │    …內文片段，關鍵字反白…                      │
├───────────────────────────────────┴───────────────────────────────────────────────┤
│ / 查詢  ↑↓ 移動  空白 選取  a 全選  t 整串/僅命中  r 相關對話  e 匯出  o 開啟  ? 說明 │
└───────────────────────────────────────────────────────────────────────────────────┘
```

- 兩個焦點：**查詢列**（打字即篩選，150 ms debounce）與**清單**。查詢列按 Enter 或 ↓ 進清單；清單按 `/` 回查詢列。Tab 在查詢列、清單、預覽之間切換。
- 清單鍵：`↑↓ jk PgUp PgDn g G` 移動、`space` 選取、`a` 全選/取消、`t` 切換整串/僅命中、`r` 把相關對話加入選取、`e` 匯出、`o` 用 `xdg-open` 開啟目前訊息的 `.eml`、`Ctrl+S` 儲存查詢、`Ctrl+R` 載入已存查詢、`!` 健康檢查報告、`?` 說明、`q`/`Ctrl+C` 離開。
- 詞彙列顯示每個正向選項單獨命中的數量，0 的用警示色。
- 啟動流程：載入畫面顯示掃描進度 → 立即可搜尋 metadata → 深度索引在背景跑並顯示百分比，完成時自動重跑目前查詢。
- 匯出對話框：顯示將匯出的對話數與訊息數、模式、輸出目錄（可編輯，預設 `./export`），確認後顯示進度與結果路徑。
- 介面文字依語系顯示英文或繁體中文，集中在 `internal/i18n`。寬度計算要正確處理 CJK。終端機小於 80×20 時顯示提示。
- 所有 I/O 都在 `tea.Cmd` 內執行，不可阻塞 `Update`。

### config

`$XDG_CONFIG_HOME/pmf/state.json`：最近用過的路徑（最多 10）、已存查詢（名稱 → 字串）、上次輸出目錄。

## 5. 非功能需求

- 來源資料夾唯讀：任何程式碼都不可在來源路徑下建立、修改、刪除檔案。
- 單一壞檔不可中斷整體：記入 issue 或 warning 後繼續。
- 5 萬則訊息：掃描數秒內完成；查詢互動流暢。
- 錯誤一律回傳並包上情境（`fmt.Errorf("...: %w", err)`），不吞錯。
- 相依套件維持精簡：Bubble Tea 系列、go-message、golang.org/x/net 與 x/text。
- 來自信件的文字一律視為不可信：顯示到終端機或寫入 `index.md` 前移除控制字元與終端機控制序列。
- 介面與 `index.md` 支援英文與繁體中文，字串集中在 `internal/i18n`。

## 6. 假資料必須涵蓋的情境

1. 單封信、純文字。
2. 三封往來的對話（`In-Reply-To`/`References` 串接），其中一封含 PDF 附件與內嵌圖片。
3. 目標地址只在 **Cc**。
4. 目標地址只在 **Bcc**（自己寄出的信）。
5. **手動轉寄**：目標地址只出現在內文引用的「From: …」行。
6. **當附件轉寄**：目標地址只在 `message/rfc822` 附件的 headers。
7. **別名轉信**：From 是反向別名，原始地址只在顯示名稱與 `X-Original-To` 等 header。
8. 中文主旨與中文寄件人名稱（RFC 2047 編碼的 header）、`text/html` 內文。
9. 回信沒帶關聯 header（同主旨、參與者重疊）→ 應分成兩個對話並互為 Related。
10. `WriterType=1` 組信失敗：parts 目錄含 `body.txt` 與一個附件。
11. `WriterType=2` 無金鑰：parts 目錄全為 `.pgp`。
12. 只有 metadata、無 `.eml` 也無 parts 目錄。
13. Orphan `.eml`（無 metadata）。
14. 損壞的 metadata JSON。
15. 兩個快照，多數訊息重複，新快照多兩封。
16. 自訂資料夾（巢狀路徑）與自訂標籤；Spam、Trash、Drafts 各一封。
17. 主旨含檔名非法字元、超長主旨。
18. 含 `DKIM-Signature` 的信，其 base64 內容剛好包含某個測試關鍵字（不應命中）。
19. 殘留的 `temp/` 目錄。
