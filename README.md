# proton-mail-export-search

[![CI](https://github.com/Blackmesa-Canteen/proton-mail-export-search/actions/workflows/ci.yml/badge.svg)](https://github.com/Blackmesa-Canteen/proton-mail-export-search/actions/workflows/ci.yml)

Search a folder written by the [Proton Mail Export Tool](https://proton.me/support/proton-mail-export-tool) from the terminal, and copy the conversations you find into tidy folders of original `.eml` files, attachments included.

The command is `pmf`. It runs entirely on your machine, makes no network connections, and only ever reads the export folder.

[繁體中文說明](README.zh-TW.md)

> This is an independent project. It is not affiliated with or endorsed by Proton AG.

## Why

The export tool gives you one `.eml` and one `.metadata.json` per message, named by an opaque ID, with no conversation grouping. Finding "everything involving this person" by hand is slow, and easy to get wrong:

- An address may appear only in **Cc** or **Bcc**.
- A **forwarded** message carries the original sender only in the body text, or inside an attached message.
- Mail received through an **alias** shows a rewritten sender; the real address is only in the display name or in headers such as `X-Original-To`.
- Messages the export tool could not assemble have **no `.eml` at all**, only a directory of parts.

`pmf` searches all of those places and tells you where each match was found.

## Install

Requires Go 1.26 or newer.

```sh
go install github.com/Blackmesa-Canteen/proton-mail-export-search/cmd/pmf@latest
```

Or build from a checkout: `go build -o pmf ./cmd/pmf`.

## Use

```sh
pmf ~/proton-export                 # terminal UI
pmf fixture /tmp/demo && pmf /tmp/demo   # try it on generated fake mail first
```

Point it at the export root, an account folder, or a single `mail_YYYYMMDD_HHMMSS` snapshot. Several snapshots are merged and de-duplicated.

In the UI, type a query and the list filters as you type. `Enter` moves to the list, `Space` selects, `e` exports, `?` shows every key.

Without the UI:

```sh
pmf search -d ~/proton-export -q 'vege,acme.com has:att'
pmf export -d ~/proton-export -q 'from:alice after:2026-11' -o ./out
pmf export -d ~/proton-export -f addresses.txt -o ./out   # one address per line
pmf check  -d ~/proton-export                             # health report
```

### Query syntax

```
vege,acme.com  -newsletter  from:alice  has:att  after:2026-11  in:inbox  "john smith"
```

- Spaces separate clauses, and **all** clauses must match.
- Commas separate alternatives, and **any** one may match: `vege,acme.com`.
- A leading `-` excludes. Double quotes keep spaces and commas together.
- Matching is a case-insensitive substring test: `vege` matches `vegetable@…` and `xxvege@…`.

| Field | Searches |
|---|---|
| *(none)* | sender, recipients, reply-to, raw headers, subject, attachment names, body text, attached messages |
| `addr:` | sender, To, Cc, Bcc, Reply-To and raw headers |
| `from:` `to:` `cc:` `bcc:` | that field, name and address |
| `rcpt:` | To, Cc and Bcc |
| `subject:` `body:` `att:` | subject, body text, attachment file names |
| `in:` | folder or label name |
| `has:att` `is:sent` `is:received` `is:failed` | flags; `is:failed` finds messages without a usable `.eml` |
| `after:` `before:` | `YYYY`, `YYYY-MM` or `YYYY-MM-DD`, local time |

### What an export looks like

One folder per conversation; nothing is ever overwritten.

```
out/2026-11-03_Project_Lighthouse_kickoff_3msg_8fa68947ef/
├── 01_2026-11-03_2000_alice@example.org_Project_Lighthouse_kickoff.eml
├── 02_2026-11-03_2226_me@example.com_Re_Project_Lighthouse_kickoff.eml
├── 03_2026-11-05_0102_alice@example.org_RE_Project_Lighthouse_kickoff.eml
├── metadata/        the matching .metadata.json files, unchanged
├── index.md         who, when, attachments, why each message matched, SHA-256
└── SHA256SUMS       verify with: sha256sum -c SHA256SUMS
```

Each `.eml` is a byte-for-byte copy of the exported file, verified by hash after copying. Attachments are inside the `.eml`, as the export tool wrote them. By default the whole conversation is exported; `--matched-only` (or `t` in the UI) keeps only the matching messages.

## Things worth knowing

- **Conversations are reconstructed.** The export has no conversation ID, so messages are grouped by their `Message-ID` / `In-Reply-To` / `References` headers. A reply sent by a client that drops those headers becomes its own conversation; `pmf` lists it as *related* (same subject, shared correspondent) so you can add it with `r`.
- **An export is a snapshot.** Mail that arrived after you ran the export tool is not in it. The UI shows the snapshot dates.
- **The `.eml` is Proton's reconstruction**, not the bytes that travelled over the wire. Content and attachments are intact, but MIME boundaries and encodings are regenerated, so DKIM signatures generally will not verify.
- **Files shared as links are not attachments.** Only real attachments are in the export.
- **Output is plaintext mail.** Exported folders are created readable by you only (`0700`/`0600`); keep them somewhere appropriate.
- **Body search needs an index.** The first run parses every message and caches the extracted text under `~/.cache/pmf` (never inside the export). That cache contains message text; delete it when you are done if that matters to you, or use `--no-cache`.
- **Memory.** Extracted body text is held in memory for instant search: roughly 0.5 GB for 40,000 short messages.

Interface language follows your locale (English or Traditional Chinese); override with `PMF_LANG=en` or `PMF_LANG=zh`.

## Development

```sh
go test -race ./...
```

Tests generate their own fake export; no mail files live in this repository, and CI rejects any that are added. Design notes are in [docs/DESIGN.md](docs/DESIGN.md) (Traditional Chinese). Security reports: see [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
