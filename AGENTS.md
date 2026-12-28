# AGENTS.md — md365

## Project
- **What:** AI- and human-friendly CLI for Microsoft 365 — calendars, contacts, mail, Teams, OneDrive, SharePoint, and Loop
- **Language:** Go
- **Repo:** github.com/lcorneliussen/md365
- **Binary:** `md365`

## Build & Test
```bash
go build ./...                          # compile check
go build -o ~/.local/bin/md365 .        # install locally
```

No test suite yet — test manually:
```bash
md365 auth refresh --account private
md365 sync --account private
md365 cal list --account private --from 2026-01-01 --to 2026-12-31
md365 mail list --account talendos --search bauer
```

## Config
- Config: `~/.config/md365/config.yaml`
- Tokens: System keyring (secret-tool, service=md365) — NOT file-based
- Data: `~/.local/share/md365/<account>/calendar|contacts/*.md`

### Accounts
Account names (not emails!) are used for all commands:
| Account | Email |
|---|---|
| `private` | lars@corneliussen.de |
| `dcg` | lars.corneliussen@dcg-waltrop.de |
| `talendos` | lc@talendos.com |
| `oms` | lars.corneliussen@itc-service.eu |

## Release Flow
GoReleaser handles everything. **Do NOT use `gh release create`.**

1. Commit with conventional commit messages (`fix:`, `feat:`, etc.)
2. Annotated tag with human-readable release notes:
   ```bash
   git tag -a v0.x.x -m "Short title

   - What changed, in user-facing language
   - Not just commit messages — explain what it means"
   ```
3. Push: `git push && git push origin v0.x.x`
4. GoReleaser (GitHub Actions) automatically:
   - Builds binaries (linux/darwin/windows × amd64/arm64)
   - Creates GitHub Release using the tag annotation as notes
   - Updates Homebrew tap (lcorneliussen/homebrew-md365)

The default `GITHUB_TOKEN` cannot write to the tap repo. Releases push the formula over SSH using a write deploy key on `lcorneliussen/homebrew-md365`. Store the private key as the Actions secret `HOMEBREW_TAP_SSH_PRIVATE_KEY` on `lcorneliussen/md365`.

GitHub does not allow creating user PATs via API. A tap-scoped deploy key is the machine credential that can be provisioned without a browser. To rotate: generate a new ed25519 key, add it as a write deploy key on the tap, update the secret, delete the old key.

## Architecture
```
main.go
cmd/           # Cobra commands (root, auth, cal, contacts, mail, sync)
internal/
  auth/        # OAuth2 device code flow, token refresh, keyring storage
  cal/         # Calendar list, create, delete
  config/      # Config loading, cross-tenant checks
  contacts/    # Contact sync
  graph/       # Microsoft Graph API client and types
  mail/        # Mail list, get, send
  loop/        # Microsoft Loop component discovery through Microsoft Search
  storage/     # OneDrive/SharePoint browsing, upload, library discovery, and tenant-wide file search
  sync/        # Sync engine, markdown file writer
  teams/       # Teams and channel browsing
```

## Key Decisions
- **Timezone:** Uses `cfg.Timezone` (from config.yaml, e.g. "Europe/Berlin") everywhere. Never hardcode UTC.
- **Graph API Event struct:** Optional fields use pointer types + `omitempty` to avoid sending empty structs (causes HTTP 400).
- **Frontmatter dates:** RFC3339 with local timezone offset (e.g. `+01:00` CET, `+02:00` CEST).
- **Read source model:** Calendar and contacts default to the local Markdown cache for fast search/filter. `--no-cache` means bypass local files and read directly from Microsoft Graph without updating the cache.
- **Structured responses:** JSON output uses a stable envelope with `ok`, `data`, optional `summary`, `meta`, and `breadcrumbs`. Breadcrumbs should point agents to natural next commands such as listing attachments after reading an email.
- **File discovery:** `files search` uses Microsoft Search across all visible OneDrive and SharePoint content. `sharepoint list` without `--drive-id` browses only the default library; enumerate non-default libraries with `sharepoint libraries`, then browse or upload with the returned drive ID.
- **File upload:** `onedrive upload` and `sharepoint upload` push a local file to a destination folder (`--path` or `--item-id`). SharePoint addressing matches list/browse (`--team-id` / `--site-id` / `--drive-id`). Uploads use a simple Graph PUT up to 4 MiB and a resumable upload session above that. Default `--conflict` is `fail`.
- **Loop discovery:** `loop search` constrains Microsoft Search to current `.loop` and legacy `.fluid` DriveItems. It can surface indexed OneDrive, SharePoint, and SharePoint Embedded content, but does not claim full Loop workspace/container enumeration.
