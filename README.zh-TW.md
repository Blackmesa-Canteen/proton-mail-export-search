# proton-mail-export-search

[![CI](https://github.com/Blackmesa-Canteen/proton-mail-export-search/actions/workflows/ci.yml/badge.svg)](https://github.com/Blackmesa-Canteen/proton-mail-export-search/actions/workflows/ci.yml)

在終端機裡搜尋 [Proton Mail Export Tool](https://proton.me/support/proton-mail-export-tool) 匯出的資料夾，並把找到的對話複製成整理好的資料夾，內含原始 `.eml` 檔與附件。

指令是 `pmf`。它完全在本機執行，不連網路，對匯出資料夾只讀不寫。

> 本專案為獨立開發，與 Proton AG 無關。

## 為什麼需要它

匯出工具給你的是每封信一個 `.eml` 加一個 `.metadata.json`，檔名是看不懂的 ID，也沒有對話分組。要找「跟某人有關的所有信」很容易漏：

- 地址可能只出現在 **Cc** 或 **Bcc**。
- **轉寄**的信，原寄件人只在內文引用或附件內的信件裡。
- 經**別名**收到的信，寄件人被改寫，真正的地址只在顯示名稱或 `X-Original-To` 這類標頭。
- 匯出工具組信失敗的信**沒有 `.eml`**，只有一個零件資料夾。

`pmf` 會搜尋以上所有位置，並標示每筆結果是在哪裡命中的。

## 安裝

需要 Go 1.26 以上。

```sh
go install github.com/Blackmesa-Canteen/proton-mail-export-search/cmd/pmf@latest
```

## 使用

```sh
pmf ~/proton-export                      # 終端機介面
pmf fixture /tmp/demo && pmf /tmp/demo   # 先用產生的假信件試用
```

路徑可以是匯出根目錄、帳號資料夾，或單一 `mail_YYYYMMDD_HHMMSS` 快照。多個快照會合併並去除重複。

在介面中輸入查詢即時篩選。`Enter` 進入清單、空白鍵選取、`e` 匯出、`?` 顯示所有按鍵。

不開介面：

```sh
pmf search -d ~/proton-export -q 'vege,acme.com has:att'
pmf export -d ~/proton-export -q 'from:alice after:2026-11' -o ./out
pmf export -d ~/proton-export -f addresses.txt -o ./out   # 每行一個地址
pmf check  -d ~/proton-export                             # 健康檢查
```

### 查詢語法

```
vege,acme.com  -newsletter  from:alice  has:att  after:2026-11  in:inbox  "john smith"
```

- 空白分隔條件，**全部**都要符合。
- 逗號分隔選項，符合**任一個**即可：`vege,acme.com`。
- 開頭加 `-` 表示排除。雙引號可包住空白與逗號。
- 不分大小寫的子字串比對：`vege` 會找到 `vegetable@…` 和 `xxvege@…`。

| 欄位 | 搜尋範圍 |
|---|---|
| （不加） | 寄件人、收件人、回覆地址、原始標頭、主旨、附件檔名、內文、附件內的信件 |
| `addr:` | 寄件人、To、Cc、Bcc、Reply-To 與原始標頭 |
| `from:` `to:` `cc:` `bcc:` | 該欄位的名稱與地址 |
| `rcpt:` | To、Cc、Bcc |
| `subject:` `body:` `att:` | 主旨、內文、附件檔名 |
| `in:` | 資料夾或標籤名稱 |
| `has:att` `is:sent` `is:received` `is:failed` | `is:failed` 找出沒有可用 `.eml` 的信 |
| `after:` `before:` | `YYYY`、`YYYY-MM`、`YYYY-MM-DD`，本地時間 |

### 匯出結果

每個對話一個資料夾，絕不覆寫既有檔案。

```
out/2026-11-03_Project_Lighthouse_kickoff_3msg_8fa68947ef/
├── 01_2026-11-03_2000_alice@example.org_Project_Lighthouse_kickoff.eml
├── 02_2026-11-03_2226_me@example.com_Re_Project_Lighthouse_kickoff.eml
├── metadata/        對應的 .metadata.json，原樣複製
├── index.md         寄收件人、時間、附件、命中原因、SHA-256
└── SHA256SUMS       用 sha256sum -c SHA256SUMS 驗證
```

每個 `.eml` 都是匯出檔的逐位元組複本，複製後會以雜湊值驗證。附件就在 `.eml` 裡面。預設匯出整個對話；`--matched-only`（介面中按 `t`）只匯出命中的信。

## 需要知道的事

- **對話是重建的。** 匯出資料沒有對話 ID，所以依 `Message-ID` / `In-Reply-To` / `References` 標頭分組。回信若沒帶這些標頭會變成獨立的對話；`pmf` 會把它列為「相關對話」（主旨相同、有共同通信對象），按 `r` 可一併選取。
- **匯出是某個時間點的快照。** 之後收到的信不在裡面。
- **`.eml` 是 Proton 重組的**，不是傳輸時的原始位元組。內文與附件完整，但 MIME 分隔線與編碼是重新產生的，DKIM 簽章通常驗不過。
- **以連結分享的檔案不是附件**，不在匯出資料裡。
- **輸出是明文信件。** 匯出的資料夾只有你自己可讀（`0700`/`0600`），請妥善保管。
- **內文搜尋需要索引。** 第一次執行會解析每封信，並把擷取的文字快取在 `~/.cache/pmf`（絕不寫進匯出資料夾）。快取含有信件文字；用完若有顧慮可以刪除，或加 `--no-cache`。
- **記憶體。** 內文文字會放在記憶體中以便即時搜尋：4 萬封短信約 0.5 GB。

介面語言依系統語系（英文或繁體中文），可用 `PMF_LANG=en` 或 `PMF_LANG=zh` 指定。

## 授權

[MIT](LICENSE)
