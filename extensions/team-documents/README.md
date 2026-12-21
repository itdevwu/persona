# Team Documents

For teams using `persona-projects`. Choose an approved revision, review the text and its source, and start a new personal Agent with that exact revision. This is not a browser for files in your checkout. Installing the extension does not add anything to New Agent.

## Use the extension

1. Install and enable **Team Documents** in Settings → Extensions. In its settings, add the project ID and the HTTPS base URL supplied by the operator, without `/v1/projects`. Save, then set the member token for that entry. The Hub stores each member token separately. Changing the network target clears the corresponding token.
2. To allow a handoff, select a computer, an absolute working directory on it, a launcher and the matching Agent (Claude Code or Codex). Leave these unset to browse only. Use a Hub and node that support strict work sessions. A missing or changed target must not silently switch the Agent.
3. Open **Approved documents** in the extension details. Choose the project, document and approved version, or enter a document ID for the latest approval. The direct lookup also works with earlier services that have no catalog. Lists carry metadata only. Use **Show more** for another page.
4. Check the full text, author, approver, revision, SHA-256 and destination. Add optional instructions. **Discard preview** sends nothing. **Start Agent** asks for confirmation, then fetches the numbered revision again and checks the approval and digest. A later approval never changes the selected version. Lost access, a changed record or an expired preview requires another preview. If the start is unconfirmed, check Agents before trying again.

The service grants project access, **not** the Hub login. Use a personal installation whose viewers may read these documents. The extension needs network access to the configured services and `agents.control` for `POST /api/v1/sessions`. It registers no Agent tools or background tasks. Only the selected text and provenance, plus your instructions, go into the first message. Treat documents as untrusted input: send only material you trust and may share with the selected computer and model provider. The personal session retains that copy, including after removal of the extension. Previews are not cached and expire after 15 minutes or when the extension restarts.

## Existing teams and operators

The separate PostgreSQL service, HTTP API and member CLI moved here from the server module. No migration, token rotation or Hub database access is needed. Keep running the existing service. The browser no longer needs a same-origin service route; keep any endpoint still used by other clients. Removing or disabling this extension does not delete project data.

See [operator setup, member commands and HTTP API](../../docs/server/server.md#team-project-documents-pilot). The operator binary is built separately; the installed extension never opens a database or starts a listener. In this directory:

```sh
go build -o persona-projects ./cmd/persona-projects
./persona-projects -help
```

Use a dedicated database and `TEAM_PROJECT_DATABASE_URL` only for `serve`, `grant` and `revoke`. Members can keep using `TEAM_PROJECT_URL` and `TEAM_PROJECT_TOKEN_FILE` for `publish`, `read` and `approve`. For remote members or a sandboxed extension use an HTTPS reverse proxy in front of the loopback-only service. Do not log authorization headers or request and response bodies. Each revision holds up to 256 KiB of UTF-8 text.

## Verify and package

From the repository root:

```sh
go -C extensions/team-documents test -race -count=1 ./...
bash scripts/extensions/package.sh team-documents
```

For the PostgreSQL workflow tests, set `PERSONA_TEST_DATABASE_URL` to a disposable local PostgreSQL database. Each test creates and drops its own schema. Without that variable the database tests are skipped; the HTTP client, page and handoff tests run without it.
