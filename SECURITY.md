# Security

## Reporting a vulnerability

Please report security problems privately through GitHub: on this repository, open **Security → Report a vulnerability**. Do not open a public issue, and do not attach real mail to a report; `pmf fixture` generates fake data for reproductions.

Only the latest release is supported.

## What the tool is meant to guarantee

- **The export folder is read-only.** `pmf` never creates, changes or deletes anything under it, and refuses to write output or cache there.
- **No network access.** The program makes no connections.
- **Mail is untrusted input.** Message text is never executed or rendered as HTML. Control characters and terminal escape sequences are stripped before anything from a message is shown in the terminal or written to `index.md`. Parsing is bounded in text size, HTML size and nesting depth.
- **Output is private by default.** Exported folders, the body-text cache and the settings file are created with owner-only permissions.

A report showing that any of these does not hold is in scope.

## Where your data ends up

- Exported conversations: the output directory you choose. These are decrypted mail.
- Body-text cache: `$XDG_CACHE_HOME/pmf` (default `~/.cache/pmf`). Contains extracted message text. Safe to delete; `--no-cache` avoids it.
- Settings: `$XDG_CONFIG_HOME/pmf/state.json` (default `~/.config/pmf`). Contains recently used folder paths and saved queries.
