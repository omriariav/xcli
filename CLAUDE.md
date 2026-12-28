# xcli - X API v2 CLI

## Project Overview

`xcli` is a Go (Cobra) command-line client for the X API v2, designed for AI agents and scripting. Every operation in X's OpenAPI spec is a generated command (`xcli <group> <command>` or `xcli call <operationId>`), with no per-endpoint code; a small set of curated commands covers everyday tasks that need more than one call or a readable rendering. Output is JSON (curated read commands print markdown, or JSON with `--json`); errors are one line of JSON on stderr with an exit code. See [README.md](README.md) for usage, and run `xcli ops` for the command list.

## Architecture

- **Entry points**: `main.go` and `cmd/xcli/main.go` call `cmd.Execute()`
- **Commands**: `cmd/` - root, `ops`, `describe`, `call`, `api`, `spec`, generated groups (`generic.go`), curated registration (`curated.go`, `curated_<area>.go`)
- **Errors**: `internal/xerr/` - `Error` type, kinds, exit codes 1 to 7
- **Wire types**: `internal/xapi/` - `Request`, `Response`, `Scheme`, `Requester`
- **Credentials**: `internal/auth/` - store (env, keychain service `x-api`, file), macOS keychain handling, OAuth 1.0a and 2.0
- **HTTP**: `internal/client/` - signing, auth selection, refresh, retries (GET/HEAD only), rate limits, streaming
- **Auth commands**: `internal/authcmd/` - `xcli auth ...`
- **Spec**: `internal/spec/` - embedded `openapi.json.gz`, operation registry, schema resolution; `gen/` regenerates the embed
- **App**: `internal/app/` - `App.Send` (mutation guard, `--dry-run`), `Call`, `Paginate`, post and user reference resolution, `$XCLI_HOME/state.json`
- **Preview**: `cmd/preview.go` (`xcli preview`, the `app.PreviewAnnotation` opt-in) and `internal/app/preview.go` (preview mode: refusing requester, read-only store and state)
- **Guard**: `cmd/guard.go` (`xcli guard claude-code`, hidden) and `internal/guard/` (shell-line classifier)
- **Output**: `internal/printer/` - stdout and stderr emitters
- **Test helpers**: `internal/apptest/` - `FakeRequester`, `NewApp`
- **Curated commands**: `internal/cmds/<area>/` (`read`, `engage`, `publish`: post, thread, count, delete, upload and the character counter; `cache`: `cache stats|clear`) and `internal/render/` (markdown)
- **Post cache**: `internal/postcache/` - `$XCLI_HOME/cache/posts/<id>.json`, written by `read` and the list commands, served to `read`; reached through `App.PostCache` (nil when off, in a dry run or a preview) and `App.PostCacheAdmin`
- **URL finder**: `internal/twittertext/` - URLs as X detects them (twitter-text port), shared by the character counter and the preview's `cost_hint` (`internal/app/costhint.go`)

## Invariants

These must not be broken. Tests enforce most of them.

1. The mutation guard lives only in `App.Send`. A non-GET request is sent only with `--yes`; otherwise it is previewed and exits 3. `--dry-run` previews with no network I/O. Never add a second send path, a prompt, or an environment switch that bypasses it.
2. Curated commands reach the API only through `App.Call`, `App.Paginate` and `App.Send`, never through the client directly.
3. No secret appears in any output, log, error, preview or argv. Redact as `***`.
4. Tests never touch the network, the real keychain or `/usr/bin/security`. Use `httptest`, `keyring.MockInit()` or an injected runner, a temp `XCLI_HOME`, and `XCLI_CRED_BACKEND=env` or `file`.
5. Writes are never retried. Only GET and HEAD retry on 5xx and connection errors.
6. Values outside the spec's lists (enums, ranges, undeclared `-p` names) warn and are still sent; only `--strict` turns them into errors. The spec's enums are incomplete.
7. Credentials go only to X hosts (or the configured loopback base URL); never follow a redirect to another host with credentials.
8. Send the spec's parameter names (`post.fields`), and read payloads accepting both spellings (`note_post` and `note_tweet`, `referenced_posts` and `referenced_tweets`).
9. Read defaults stay small (X bills per resource): `--limit` of 20 or less, no more pages than the limit needs, only the fields rendered. Exception: lists also request the post and user fields `read` asks for, so a listed plain post can be served to `read` from the post cache; they still add no expansions (measured 2026-12-20: no extra cost). Changing any read or list field set means bumping `postcache.Version` (`TestCacheFieldSetsPinned` enforces it).
10. A curated top-level name must not equal a generated group or a built-in; startup panics and a test fails if it does.
11. Every auth error carries the exact fixing command in its `fix` field. A failed keychain read means the credential is unknown, never absent: do not report "not configured" or prompt for re-entry.
12. All destructive commands require `--yes`. With a scheme or `--all` selected, `auth logout` previews removals and exits 3 without `--yes`. With `--dry-run`, it previews removals and exits 0 even if `--yes` is present.
13. `xcli preview` must never send a request or write credentials, state or files. Commands built in `cmd/` (auth, spec, ops, describe, completion) are unmarked and refused under preview. Curated commands are marked previewable in bulk (`markCuratedPreviewable`, `markPreviewable`: `app.PreviewAnnotation` is set to "true" unless the command already set it), so a curated command is previewable by default. A curated command that writes local state or files outside `App`, `State` and the credential store must set `app.PreviewAnnotation` to "false" itself, because the backstops cover only those layers (request client, credential store, state file, `--output` writes, and the refusing HTTP transport for spec downloads and OAuth).
14. `xcli guard claude-code` always exits 0 and prints nothing or exactly one JSON line. It never builds the app, registry, store or client (no network, credentials, state or spec), and it errs towards asking. Every curated command must be in exactly one of `guard.ReadOnlyCommands` and `guard.WriteCommands` (a test enforces it). A new command that writes locally without `--yes`, a new flag that writes a file, any new flag that can enable sending, and any new never-sending command like `preview`, must be added to the guard's rules in `internal/guard`, with a test.
15. Dependencies are the standard library, cobra, `golang.org/x/oauth2` and `go-keyring`. Do not add a module without asking.

## Checks

```bash
make build      # ./bin/xcli
make test       # go test ./...
make vet
make lint       # golangci-lint
make fmt        # gofmt -s -w .
make ci         # build, lint, test (what CI runs, plus a gofmt check)
```

Before calling work done: `gofmt -s -l .` prints nothing, `go vet ./...` and `go test ./...` pass. Use `make test-race` for concurrency changes. Verify commands against the real binary with `XCLI_HOME=$(mktemp -d) XCLI_CRED_BACKEND=env bin/xcli <command> --dry-run`; do not make live calls to X unless the user asks.

## Adding a Command

Generated operations need nothing: refresh the spec with `make generate SPEC=/path/to/openapi.json[.gz]` (see README, "Keeping the spec current").

A curated command:

1. Create `internal/cmds/<area>/` exporting `func Commands(a *app.App) []*cobra.Command`.
2. Create `cmd/curated_<area>.go` containing only `func init() { registerCurated(<area>.Commands) }`.
3. Pick a name that is not a generated group or built-in (invariant 10). Refer to operations by operationId.
4. Accept posts through `app.ParsePostID` and users through `App.UserID` (`me`, `@handle`, `handle`, id).
5. Read commands print markdown, plus raw payload with `--json`. Write commands print one compact JSON object and go through `App.Send`.
6. Table-driven tests with `apptest.NewApp` and `FakeRequester`: assert the exact operation, path, query and body; the rendered output for a canned payload; and that a write sends nothing without `--yes`.
7. Add the command to the table in README.md.

## Workflow

Branch from `main`, keep PRs focused, and do not bump `VERSION` in the Makefile in feature PRs.
