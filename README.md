# xcli

An unofficial command-line client for the X API v2. Every operation in X's published OpenAPI document (276 operations, spec version 2.175) is a generated command, and a set of curated commands covers everyday use: reading posts, searching, engaging, publishing. It is built to be driven by AI agents: output is JSON, errors are one line of JSON on stderr, exit codes say what failed, and nothing that changes data is sent without `--yes`.

> [!IMPORTANT]
> **xcli is an unofficial, independent, community tool. It is not affiliated with, endorsed by, sponsored by or supported by X Corp.** "X" and "Twitter" are trademarks of X Corp. xcli calls X's public API with your own developer credentials. You are responsible for complying with X's [Developer Agreement and Policy](https://developer.x.com/en/developer-terms) and for any API charges on your own account.

## Install

```bash
go install github.com/omriariav/xcli/cmd/xcli@latest
```

Pin a release with `@v0.4.0`. A `go install` build reports `commit: unknown` in `xcli version`; only `make build` and `make install` stamp the commit and build date.

From a checkout (Go 1.26 or later):

```bash
make build      # ./bin/xcli
make install    # into $GOPATH/bin, with commit and build date
```

## Authentication

X has three schemes. Each is set up, checked and removed on its own, and `xcli` picks one per operation.

| Scheme | For | Set up with |
|---|---|---|
| OAuth 1.0a user context | acting as your account; covers most operations | `xcli auth setup` |
| OAuth 2.0 user context (PKCE) | the same, with scopes; needed by the few operations that do not accept OAuth 1.0a (bookmarks, for example) | `xcli auth login` |
| App-only bearer token | public reads, streams, compliance, webhooks admin | `xcli auth bearer` |

Of the 276 operations, 175 accept OAuth 1.0a or OAuth 2.0 only, 38 accept all three, 12 accept OAuth 2.0 or a bearer token, 9 accept only OAuth 2.0, 41 accept only a bearer token, and 1 needs no auth. So the four OAuth 1.0a keys cover 213 operations, and a bearer token (which `xcli` derives from the consumer key and secret) covers the 41 bearer-only ones. Counts come from `xcli ops --scheme S --json`.

With `--auth auto` (the default) `xcli` takes the first of oauth1, oauth2, bearer that the operation accepts and that is configured; OAuth 2.0 also needs the granted scopes to cover the operation's. If nothing fits, the error names the schemes the operation accepts, the ones configured, and the fixing command in its `fix` field. `--auth oauth1|oauth2|bearer|none` forces one.

Add `--dry-run` to `auth setup`, `auth login`, `auth bearer` or `auth logout` to preview the change and exit 0. Setup, login and bearer describe the action without prompting, reading stdin or opening a browser. Logout reads the store to list proposed removals, even with `--yes`. These previews send no requests and leave credentials and cached identities unchanged. Add `--json` for a structured preview.

```bash
xcli auth setup                          # four OAuth 1.0a keys, hidden prompts (native dialogs on macOS)
xcli auth bearer                         # derive a bearer token from the stored consumer key and secret
pbpaste | xcli auth bearer --token-stdin # or store one you copied from developer.x.com
xcli auth status                         # which schemes are configured; no network, no secrets
xcli auth scopes                         # OAuth 2.0 presets and scopes, marking what is granted
xcli auth check createUsersBookmark      # can this operation run now? if not, the command that fixes it
xcli auth logout --oauth2 --yes          # remove one scheme (--oauth1, --oauth2, --bearer, --all); needs --yes
```

### Switching accounts

With stored credentials, `xcli` caches your user ID (`me`) for 24 hours in `$XCLI_HOME/state.json`. `auth setup`, `auth login` and `auth bearer` clear cached identities for all schemes before storing credentials. If they cannot clear the cache, they stop before writing. Confirmed `auth logout` also tries to clear the cache. If that fails, it still removes the selected credentials and exits with an error explaining how to repair the cache.

Automatic token refresh and bearer derivation keep the cached identity. If you replace credentials outside `xcli`, run `xcli whoami` to refresh the identity.

With all four OAuth 1.0a keys in the environment, `xcli` bypasses the identity cache for that scheme. Each command that needs `me` (such as `like`, `mentions` or `likes`) makes an extra `GET /2/users/me` request. This read counts toward billing and rate limits. Previews show `{id of me}` without a request.

Handle lookups, bookmark history and [cached posts](#cache) survive an account switch.

### OAuth 2.0 is granted in small pieces

`auth login` asks for the least it can. The callback URL `http://127.0.0.1:8739/callback` (or your `--port`) must be registered in your app's user authentication settings.

| Flag | Effect |
|---|---|
| (none) | minimal grant: `tweet.read`, `users.read`, plus `offline.access` for a refresh token |
| `--for NAME[,NAME]` | grant what a preset (see `auth scopes`) or an operationId needs |
| `--add` | extend the current grant; without it a login replaces the grant |
| `--readonly` | keep only the `*.read` scopes of the selection |
| `--scopes a,b` | name scopes explicitly; `all` is every scope in the spec |
| `--no-refresh`, `--no-browser`, `--port N` | no refresh token; print the URL instead of opening a browser; callback port |

A worked example:

```bash
xcli auth check createUsersBookmark                           # not usable: accepts only oauth2
xcli auth login --for bookmarks --client-id CLIENT_ID         # grant bookmarks
xcli auth login --add --for dm                                # later: add direct messages to the grant
xcli auth check createUsersBookmark --json
```

An expired OAuth 2.0 access token (or one rejected with a 401) is refreshed once from the stored refresh token, if there is one.

### Where credentials live

Environment variables win, then the stored credentials. The store is the OS keychain (service `x-api`); when no keychain is usable it is the 0600 file `$XCLI_HOME/credentials.json`. Secrets never appear in output, `--dry-run` previews, `--verbose` logs or argv.

| Variable | Meaning |
|---|---|
| `X_API_KEY`, `X_API_SECRET`, `X_ACCESS_TOKEN`, `X_ACCESS_TOKEN_SECRET` | OAuth 1.0a keys (used only when all four are set) |
| `X_BEARER_TOKEN` | app-only bearer token |
| `X_OAUTH2_CLIENT_ID`, `X_OAUTH2_CLIENT_SECRET` | OAuth 2.0 app credentials (the secret is only for confidential clients) |
| `XCLI_CRED_BACKEND` | `auto` (default), `keyring`, `file` or `env` (no persistent store) |
| `XCLI_HOME` | state directory, default `~/.config/xcli` (state, credentials file, downloaded spec) |
| `XCLI_KEYCHAIN_TIMEOUT` | seconds to wait for one macOS keychain read, default 30; `0` waits without limit |
| `XCLI_SPEC` | path to an OpenAPI `.json` or `.json.gz` to use instead of the embedded spec |
| `XCLI_BASE_URL` | API base URL, default `https://api.x.com`; must be https unless it is loopback |

### macOS first run

Credentials stored by another tool (for example an earlier plugin that used the same `x-api` keychain service) make macOS ask for approval once per item. To answer the prompts once, run this in a terminal:

```bash
XCLI_KEYCHAIN_TIMEOUT=0 xcli auth status
```

**What the approval grants.** On macOS `xcli` does not read the Keychain itself: it runs the built-in `/usr/bin/security` tool, so the prompt is for `security`, not for `xcli`. Items that `xcli auth setup` and `auth login` create are written through the same tool (`security add-generic-password`), so the same applies to them. Choosing "Always Allow" lets `security` return that item with no prompt from then on. That is what lets scripts and agents run `xcli` unattended, but any process running as your user can call the same tool and read the X keys too. The choices:

- "Always Allow": unattended runs work; any process of yours can read the keys.
- "Allow" each time: nothing is remembered; an unattended run fails with the keychain-approval auth error after `XCLI_KEYCHAIN_TIMEOUT` seconds.
- `XCLI_CRED_BACKEND=env` with the `X_*` variables: no Keychain involved; the keys live in the process environment.
- `XCLI_CRED_BACKEND=file`: a 0600 file under `XCLI_HOME`; it is plaintext on disk.

An unattended run (an agent, a script) that meets an unapproved item does not hang: it fails within the timeout with an auth error (exit 4) that explains the fix. To bypass the keychain, export the `X_*` variables or set `XCLI_CRED_BACKEND=file`.

## Safety

`xcli` is meant to be driven by agents, so it cannot change anything by accident. Any request that is not a GET is sent only with `--yes`. Without it the request is previewed (method, URL, query, body, the auth scheme it would use) and the exit code is 3. `--dry-run` previews any request, GET or not, with no network I/O and exit 0. There is no prompt and no environment variable that turns the guard off; it applies to generated commands, curated commands and `api` alike. Writes are never retried automatically.

```bash
xcli like https://x.com/jack/status/20             # preview, exit 3
xcli like https://x.com/jack/status/20 --dry-run   # preview, exit 0
xcli like https://x.com/jack/status/20 --yes       # sent
```

### xcli preview

`xcli preview <command> [args...]` prints exactly what the command prints with `--dry-run`, and exits 0. It never sends a request and never writes credentials, state or files. It refuses `--yes` and `--dry-run=false` (exit 2), and it refuses commands that have no request to preview: `auth`, `spec`, `ops`, `describe`, `completion`, `cache` and `preview` itself. The guarantee is enforced rather than promised: preview mode is forced after the flags are parsed, and the request client (including streams), the credential store, the state file and `--output` file writes all refuse to send or write while it runs, and the HTTP client used for spec downloads and OAuth token exchanges refuses every request. Ids that would need a lookup (`@handle`, `me`) stay as placeholders such as `{id of @xdevelopers}`, with a warning.

The preview of a post whose text contains a link (as X detects links, bare domains such as `example.com` included) has a `cost_hint` field: the links found, the measured cost of a post with a link against a plain one, and the date of that measurement (see [Cost](#cost)). A plain post has no `cost_hint`, and in a thread or a post with `--media` only the steps that post a link carry one.

```bash
xcli preview post "hello"
xcli preview follow @xdevelopers
xcli preview call createPosts --set text=hi
```

**For agent harnesses.** Harnesses pre-approve shell commands by prefix, but `--yes` and `--dry-run=false` can appear anywhere on a command line, so no prefix rule on a write command separates a preview from a send. Use three layers, in this order:

1. `xcli` itself refuses any write without `--yes` (the guard above).
2. Pre-approve only read commands and `xcli preview`, never a blanket `xcli` rule, and let every write go through the harness's own approval. In Claude Code:

```json
{ "permissions": { "allow": ["Bash(xcli preview:*)", "Bash(xcli read:*)", "Bash(xcli search:*)"] } }
```

3. Register `xcli guard claude-code` as a PreToolUse hook for an extra approval check. The `x` plugin for Claude Code included this hook through version 3.0.5. Starting with 3.0.6 (released 2026-12-28), add it yourself in `.claude/settings.json`.

The hook reads the Claude Code event on stdin and prints one JSON line with `permissionDecision: "ask"` and a reason, or nothing. It always exits 0, never touches the network, credentials, state or the spec, and takes a few milliseconds. Use the fail-open form shown in `xcli guard claude-code --help`.

```json
{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command",
  "command":"command -v xcli >/dev/null 2>&1 || exit 0; out=$(xcli guard claude-code 2>/dev/null) || exit 0; printf '%s' \"$out\""}]}]}}
```

It fails open because an `xcli` older than v0.1.2 exits 2 for the unknown `guard` command, and a hook that exits 2 blocks every Bash call. `xcli guard` is hidden from `xcli --help`.

**What the guard asks about:**

- commands it identifies as writes with `--yes`. It scans even after `--`, but can miss writes in the cases below.
- local operations the hook flags even without `--yes`, including `--output FILE` (except `-`), `auth setup`, `auth login`, `auth bearer`, `auth logout`, and `spec update`.
- lines where a write cannot be ruled out: text run as code that is built at run time, or an `xcli` command word or flag that comes from an expansion.
- interpreter code that can run a command and may name `xcli`: a one-liner (`python3 -c`, `node -e`, ...), or a here-document that is the interpreter's only input (`python3 - <<'PY'`). The body is read like a one-liner. It is silent when nothing in it can run a command. Otherwise it asks when `xcli` may be named, either in the body or anywhere else on the line. The arguments of `cd`, `pushd` and `git -C` do not count, and neither does `xcli` as a directory component followed by more path (`/code/xcli/internal/x.go`). `/code/xcli/xcli` and `./xcli` still count. In a body, loading code also counts as able to run a command (`import`, `require`, ...), except a Python import of only a short list of standard-library modules (`re`, `json`, `sys`, `pathlib`, ...). A backquote does not count in Python code, which has no backquote syntax. A body asks if it may not read as it looks: a Python coding declaration other than utf-8, or a non-ASCII character that could fold to an ASCII letter (dashes, arrows, Hebrew and emoji are fine). Code piped or redirected into an interpreter, a here-string, a here-document with `$` or a backquote in an unquoted body, or a here-document combined with another input always asks when the line mentions `xcli`.
- a shell or interpreter found among any other command's arguments (`caffeinate -i sh -c '...'`, `docker exec c sh -c '...'`, `uv run python - <<'PY'`, `poetry run python3 -c '...'`; an interpreter there reads code from stdin only when the command has an input such as a pipe or a here-document, so `brew install python` is not code), an argument that is itself an `xcli` command line, glob or bracket command names that can match `xcli` (`./[x]cli`, `bin/xc*`), `parallel` templates, and git forms that run a program (`git -c alias.x='!...'`, `rebase --exec`, `bisect run`, `submodule foreach`).

**What it stays silent about:** the read-only commands, whatever their arguments (`read`, `timeline`, `mentions`, `likes`, `search`, `user`, `whoami`, `bookmarks`, `balance`, `count`, `ops`, `describe`, `version`, `help`, `completion`, `guard`, `dm list`, `auth status`, `auth check`, `auth scopes`, `spec version`, `spec diff`, `cache stats`, `cache clear`; the list is `guard.ReadOnlyCommands`), `xcli preview`, and commands that only mention `xcli`, including runners whose inner command is static and harmless (`bash -c 'cd .../xcli && make test'`) and a fixed list of print, search, file and commit tools (`echo`, `grep`, `cat`, `git commit`, and others; see `guard.QuietCommands`) when `xcli` only appears in their text. Three caches are written silently by reads and are not asked about: the `bookmarks --new` baseline, the cached identity and handle lookups in `state.json`, and the [post cache](#cache). `cache clear` is on the silent list although it deletes files, because it only empties that post cache, which the next read rebuilds.

**What the guard does not catch.** The hook can stay silent even when a command includes `--yes`. These examples describe hook inputs only.

- A flag before the command word can make the hook mistake its value for a read-only command. In `xcli --from-file read post --yes`, it treats the filename `read` as the command.
- The hook can mistake `-h` or `--help` for a help request when either is a flag value (`xcli post --from-file -h --yes`) or follows `--` (`xcli post --yes -- --help`).

The hook reads only the command line. It can also miss the following cases.

- an alias, function or variable defined in an earlier tool call;
- scripts, Makefile targets, npm scripts, git aliases in config, and cron jobs that run `xcli`;
- a renamed or linked binary;
- a name built entirely at run time, with no "xcli" text;
- interpreter code, a one-liner or a here-document, that builds the name at run time: from pieces (`"x" + "cli"`), escapes, or the working directory (`cd .../xcli && python3 - <<'PY'` with code that derives the name from `os.getcwd()`). The same goes for code that loads a module or a script file that runs `xcli`;
- code fed to a shell or interpreter from a file or a download;
- exec features of quiet-list tools, such as sed's `e`;
- programs set through environment variables or config, such as `PAGER` or `GIT_SSH_COMMAND`;
- a few shell constructs its lexer does not parse, which mostly end in asking.

It is a tripwire for the ordinary case and for careless or naively injected commands, not a sandbox. It went through three rounds of independent attack before release, each of which found and closed bypasses, which is a reason not to treat it as complete. A prefix rule is still not a security boundary: it does nothing if the user allows `xcli` broadly and has no hook. Verified on 2026-12-13: in a normal interactive Claude Code session the hook's "ask" shows a permission prompt with the guard's reason, also when an allow rule covers all of `xcli`; in headless runs (`claude -p`) the ask becomes a refusal. Also verified on 2026-12-13 with Claude Code 2.1.346: in a headless bypass-permissions run the hook's "ask" still stopped the write (it became a refusal) while a read ran. An interactive bypass session was not tested. This is observed behaviour of one version, not a documented guarantee. In dontAsk mode an "ask" becomes a denial.

## Finding and calling any endpoint

```bash
xcli ops --search bookmark                 # group, command, method, path, schemes, summary
xcli ops --group users --read-only
xcli ops --scheme bearer --json
xcli describe getUsersBookmarks            # parameters, body schema, auth, scopes, pagination, example
xcli describe get-users-bookmarks --json
```

An operation can be called by operationId (camelCase or kebab-case) or through its generated group:

```bash
xcli call getUsersByUsername --username xdevelopers
xcli users get-users-by-username --username xdevelopers
xcli posts get-posts-by-id --id 20 --post-fields created_at,public_metrics
```

- **Parameters** are flags (`--max-results`, `--post-fields`; array values are comma-separated). The field flag is `--post-fields` everywhere except the ten firehose, sample and filtered stream operations (`xcli stream ...`), which still call it `--tweet-fields`; `-p post.fields=...` or `-p tweet.fields=...` always works, since the API accepts both spellings. `-p name=value` sets any parameter by its spec name, and an undeclared name is sent as a query parameter. Path parameters for a user id accept `me` and `@handle`.
- **Bodies**: `--body '{"text":"hi"}'`, `--body @file.json`, `--body -` for stdin; `--set dotted.path=value` (repeatable, value parsed as JSON when it parses) is applied on top. Multipart operations take `--form name=value` and `--file name=@path`.
- **Pagination**: one page by default. `--all` follows `meta.next_token` for up to `--max-pages` pages (default 10); `--limit N` stops after N items and sizes `max_results`. The result is one merged payload: `data` concatenated, `includes` de-duplicated, `meta` with `result_count` and `pages`.
- **Streaming** operations print one JSON line per event; `--max-events N` and `--duration SECONDS` stop them. They reconnect with backoff.
- **Binary** responses need `--output FILE` (`-` for stdout).
- `--output FILE` replaces a regular file only after a successful download. Give the real path in a writable directory. Pipes and character devices receive the response directly, even through symbolic links. Other symbolic links are refused. Use `--output -` for stdout, including when redirected to a file.
- **Values outside the spec** (an enum value, a number outside its range, an undeclared `-p` name) produce a warning on stderr and are still sent, because the spec's enums are known to be incomplete (the API accepts `author_id` as a post field, which the spec does not list). `--strict` makes them usage errors.

```bash
xcli users get-users-bookmarks --id me --limit 30 --post-fields created_at,public_metrics --dry-run
xcli stream stream-posts-sample --max-events 5 --dry-run
xcli call createPosts --body '{"text":"hello"}' --dry-run
```

`xcli api` is the escape hatch for a path the spec does not describe. A method and path that match a known operation use its auth schemes; any other path may use every scheme.

```bash
xcli api GET /2/users/me -q user.fields=created_at --dry-run
xcli api POST /2/tweets --set text="hello" --dry-run
```

## Curated commands

Read commands print markdown by default and the raw payload with `--json`. Since this version, the `--json` output and the `--dry-run` request of the list commands (`bookmarks`, `timeline`, `mentions`, `likes`, `search`, and the `read --thread` search) carry three more post fields (`conversation_id`, `attachments`, `article`) and the users' `verified`, with or without the [post cache](#cache). Write commands print one compact JSON object. References: a post is an x.com or twitter.com status URL or a numeric id; a user is `me`, `@handle`, `handle` or a numeric id.

| Command | What it does |
|---|---|
| `read <post>` | Read a post or article. Add `--thread` for the author's own posts, `--replies` for other people's replies and `--quotes` for posts quoting it. Use `--no-cache` to skip the [post cache](#cache). |
| `search <query>` | Recent posts, or the full archive with `--archive`; `--since`, `--until`, `--sort` |
| `timeline` | Your home timeline, or a user's posts with `--user` |
| `mentions` | Posts that mention you |
| `balance` | API credit balance in USD: prepaid and free parts, each free grant with its expiry (`--json` for the raw payload) |
| `user <ref>` | Profile card |
| `whoami` | The authenticated user. Refreshes the identity for stored credentials |
| `likes` | Posts a user liked (default: you) |
| `bookmarks` | Your bookmarks; `--new` shows only what is new since the last `--new` run, `--folder` lists a folder (`--new` works there too, with its own seen list per folder) |
| `cache stats` | The local post cache: entries, size, hits and misses, lifetime and bound, estimated savings (no network) |
| `cache clear` | Remove every cached post and the counters, or only expired posts with `--expired` (no network, no `--yes`) |
| `preview <command>` | Print what a command would send (its `--dry-run` output); never sends or writes anything |
| `guard claude-code` | Claude Code PreToolUse hook that asks before an xcli write (hidden from `xcli --help`) |
| `like`, `unlike` | Like or unlike a post |
| `repost`, `unrepost` | Repost or undo |
| `bookmark`, `unbookmark` | Bookmark or remove (OAuth 2.0 only) |
| `follow`, `unfollow` | Follow or unfollow a user |
| `mute`, `unmute` | Mute or unmute a user |
| `block`, `unblock` | Block or unblock a user (blocking also removes any follow) |
| `hide-reply`, `unhide-reply` | Hide or unhide a reply to one of your posts |
| `dm send <user> [TEXT]` | Send a direct message (`--from-file`, `--media-id`) |
| `dm list` | Recent direct messages, or one conversation with `--with` |
| `post [TEXT]` | Publish a post; `--reply-to`, `--quote`, `--media PATH` (with `--alt`), `--media-id`, `--reply-settings`, `--community`; `--thread` splits long text into numbered parts, `--long` posts one long post (X Premium) |
| `thread --from-file PATH` | Publish a thread whose parts you wrote, separated by lines of `---`; `--reply-to` |
| `count [TEXT]` | Weighted length of a post as X counts it, and the number of links in it (`links`, 0 when none), with no network I/O |
| `delete <post>` | Delete one of your posts |
| `upload <PATH>` | Chunked media upload; prints `media_id` to use with `post --media-id`; `--alt`, `--category` |

```bash
xcli read https://x.com/jack/status/20
xcli read 20 --replies --limit 10
xcli read 20 --replies --quotes --json
xcli search "from:jack -is:retweet" --limit 10
xcli timeline --user @jack --exclude replies,retweets
xcli bookmarks --new --peek
xcli balance
xcli preview balance
xcli dm send @jack "hello" --dry-run
```

### Replies and quotes

Combine `--thread`, `--replies` and `--quotes` to see those sections in that order after the post. For a conversation starter, `--replies` finds other people's replies throughout the conversation. For a reply, it shows only [direct replies](https://docs.x.com/x-api/posts/search/integrate/operators) to that post. Both searches cover the last 7 days. `--quotes` uses the quote endpoint for the exact post, without that search window.

Each list has its own `--limit` (default 20). X bills each returned post. The API requires a page size of at least 10, even when you ask for fewer. Reply and quote lists fetch additional pages only until the limit is reached. Each entry shows the author's handle and follower count when available, likes, time and a link. The count comes from the same author record as the handle.

With `--json`, look under `replies` and `quotes` for each list's `data`, `includes` and `meta`. When results remain, the list says so and JSON sets `meta.more` to `true`. Raise `--limit` to see more. `--dry-run` and `xcli preview` show the initial post lookup and send no requests.

### Publishing

`--from-file` posts a file byte for byte (a trailing newline is dropped), which avoids shell quoting problems. A file for `thread` looks like this, and each part is posted exactly as written:

```
First part of the thread.
---
Second part.
---
Third part.
```

```bash
xcli count "hello world"
xcli post "hello world" --dry-run
xcli post --from-file draft.txt --thread --dry-run
xcli thread --from-file thread.txt --reply-to https://x.com/jack/status/20 --dry-run
xcli upload photo.png --alt "a photo" --dry-run
xcli post "with a photo" --media photo.png --alt "a photo" --dry-run
xcli delete https://x.com/jack/status/20 --dry-run
```

A thread, or a post with `--media`, is several requests. Without `--yes`, `xcli` sends none of them: it prints a `requests` array with one preview per step (`upload 1/1: initialize`, `part 2/2`, ...) and exits 3. `--dry-run` prints the same and exits 0. One `--yes` covers all the steps. Every length, file and flag is checked before the first request, and if a thread fails midway the error lists the parts already published so they can be deleted or continued.

## Output and exit codes

Results go to stdout. Errors go to stderr as one line of JSON, and the exit code says what failed.

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | other error |
| 2 | usage error (bad flag, missing parameter, `--strict` violation) |
| 3 | confirmation required: not a GET and no `--yes` |
| 4 | auth: no credential fits the operation, or it was rejected |
| 5 | API error (the HTTP status and X's `title` and `detail` are in the JSON) |
| 6 | rate limit (the reset time is in the JSON; `--wait` waits up to 15 minutes and retries once) |
| 7 | network |

An error, captured from the binary with no credentials configured:

```json
{"error":"no configured credentials fit this operation: it accepts oauth1 (OAuth 1.0a user context), oauth2 (OAuth 2.0 user context); configured: none. Fix: run `xcli auth setup`; alternatively `xcli auth login --client-id <CLIENT_ID>` (oauth2)","kind":"auth","method":"GET","path":"/2/users/me","accepted_schemes":["oauth1","oauth2"],"configured_schemes":[],"fix":"xcli auth setup"}
```

`--verbose` logs requests to stderr (no secrets).

## Cost

X bills reads per resource from a prepaid credit balance. Prices vary by endpoint and are not in the spec. X's [pricing page](https://docs.x.com/x-api/getting-started/pricing) (read 2026-12-20) lists $0.005 per post and $0.010 per user returned, and $0.001 per resource for "owned reads" (your own bookmarks, mentions, liked posts and posts, and a few list and follow endpoints). It also says all resources are deduplicated within a 24-hour UTC day window: a post already charged is not charged again until midnight UTC (the page calls this a soft guarantee). Prices are subject to change; the current rates are in the Developer Console. Measured on 2026-12-13: reading 99 bookmarked posts cost $0.10, and looking up 14 users about $0.04. Run `xcli balance` before and after a large read. Writes were measured the same way on 2026-12-13, from balance differences (the balance moves in whole cents, so these are approximate): a post containing a link about $0.20; a plain post, each part of a 2-part thread, and a post with an uploaded video about $0.01 each; six engagement writes (like, unlike, repost, unrepost, mute, unmute) plus one user lookup $0.07 in total; reading two posts with their expansions $0.03; `xcli balance` is free. The link is the expensive part. These figures are one measurement, not a price list; X does not publish per-request prices in the API. To make the difference visible before sending, the preview of a post with a link (`--dry-run`, `xcli preview`, and the exit-3 error without `--yes`) carries a `cost_hint` with the links found and these measured figures, and `xcli count` always reports `links` (0 when there are none), so a caller can drop the link first. Check `xcli balance` before a thread or a batch of writes. Because reads are billed, curated commands default to small limits (`--limit` 10 or 20), never fetch more pages than the limit needs, and request only the fields they render. Generated commands fetch one page unless you pass `--all` or `--limit`.

### Cache

`xcli` keeps the posts it has fetched in a local post cache and serves a later `read` of the same post from it, with no request. A `read` was measured on 2026-12-20 at about $0.019, from balance differences (one measurement, not a price). X bills a post once per UTC day (see [Cost](#cost)), so on the day a post was fetched a cached read saves time, not money; from the next UTC day until the copy expires it saves the charge. A post listed by an owned read (`bookmarks`, `mentions`, `likes`, your own posts: $0.001 per resource per the docs) and later read from the cache avoids the standard read price.

- **What is cached:** every post `read` fetches (the whole response), and every post printed by `bookmarks` (plain and `--new`, excluding the ids-only `--folder`), `timeline`, `mentions`, `likes`, `search` and the thread, reply and quote lists on `read`. A listed post never replaces a fresh copy from `read`, which is richer.
- **What a list copy can serve:** lists cache the same post and user fields as `read` with only the author expanded. The extra follower metrics in reply and quote lists stay out of the cache. A listed post can serve a later `read` if its author is present and it has no reply, quote, repost or media references. Other posts require a full lookup, which is then cached.
- **Where:** `$XCLI_HOME/cache/posts/<post id>.json`, one file per post (directory 0700, files 0600), and counters in `$XCLI_HOME/cache/stats.json`.
- **What counts as saved:** `cache stats` shows every read hit, and the saved reads among them: hits on a later UTC day than the post was last charged, at most one per post per day. Its `estimated_saved_usd` is saved reads x the measured $0.019, an estimate.
- **How long:** 7 days from when the post was fetched (`XCLI_CACHE_TTL`: a Go duration such as `72h`, or days such as `3d`). At most 5,000 posts (`XCLI_CACHE_MAX_ENTRIES`); the least recently used go first. `XCLI_CACHE=off` turns the cache off completely. An invalid `XCLI_CACHE_TTL` or `XCLI_CACHE_MAX_ENTRIES` is never an error: it prints one warning, and the command runs without the cache, as with `XCLI_CACHE=off` (`cache stats` and `cache clear` warn and use the default instead, so they always work).
- **What you see:** a cached copy ends with `_Cached copy fetched <time>; metrics are as of then. Pass --no-cache for a fresh read._`. With `--json` it has `"cached": true` and `"fetched_at"` (a response from the API has neither). `--verbose` notes it on stderr. `read --no-cache` skips the lookup, calls the API and refreshes the copy. Thread, reply and quote lists are always live.
- **Staleness:** metrics in a cached copy are as old as its `fetched_at`, and a post deleted or edited on X can still be served until its copy expires. `xcli delete` removes its own post's copy, and a `read` that finds a post gone removes it too. A copy whose `fetched_at` is more than 5 minutes in the future (a clock that was wrong) is not served.
- **One cache per machine user, not per X account:** after you switch accounts, a copy fetched by the previous account (for example a post from a protected account it follows) can still be served until it expires. Run `xcli cache clear` after switching to remove cached posts and reset the counters. It leaves `state.json` intact, including the cached identity, handle lookups and bookmark history.
- **Output change, with or without the cache:** since this version the `--json` output and the `--dry-run` request of `bookmarks`, `timeline`, `mentions`, `likes`, `search` and the `read --thread` search carry three more post fields (`conversation_id`, `attachments`, `article`) and the users' `verified`. Their markdown is unchanged.
- `--dry-run` and `xcli preview` neither read nor write the cache, so they print the same request as without it. `xcli call`, `xcli api` and the generated commands never use it.

```bash
xcli cache stats          # entries, size, hits, misses, saved reads, estimated_saved_usd (saved reads x the measured $0.019)
xcli cache clear --expired
xcli cache clear          # all cached posts and counters, no --yes needed
```

## Keeping the spec current

The binary embeds a copy of X's published OpenAPI document, which `xcli` uses to generate its commands. X updates it often.

```bash
xcli spec version      # active spec, its source, and the embedded version
xcli spec update       # download X's current spec into $XCLI_HOME/spec/ and use it
xcli spec diff         # operations added, removed or changed against the embedded snapshot
xcli spec diff FILE    # the same for a spec file
```

`spec update` makes the new operations available at once without a rebuild. To change the embedded copy, regenerate it and commit the result:

```bash
make generate SPEC=$HOME/.config/xcli/spec/openapi.json.gz
```

This runs `internal/spec/gen`, which writes `internal/spec/openapi.json.gz` deterministically. The spec source order is `XCLI_SPEC`, then `$XCLI_HOME/spec/`, then the embedded copy.

## Known limits

Verified against the live API on 2026-12-11 (and on 2026-12-13 where noted below): `post` (text); `post --media` with `--alt` (chunked upload initialize, append and finalize, alt text through the metadata endpoint, attach); `read` of that post, showing the photo and its alt text; `delete` (refused without `--yes` with exit 3, then deleted, after which `read` returns exit 5 / 404). Also verified on 2026-12-13: a 2-part thread; a post with an uploaded video (chunked upload: initialize, append, finalize, status); `like` and `unlike`; `repost` and `unrepost`; `mute` and `unmute`; `xcli balance`; reading the keys from the macOS keychain. Not yet verified live: the OAuth 2.0 browser login and token refresh, GIF upload, direct messages, `follow`, `block`, hide-reply, and bookmark writes. Direct messages: with OAuth 1.0a keys `xcli dm list` returns 403 (`oauth1-permissions`) unless the X app has the Direct Messages permission. To fix it, enable "Read and write and Direct message" for the app in the X developer portal and regenerate the access token.

Every operation is callable, but some need more than one call or infrastructure that `xcli` does not provide:

- Encrypted chat (`xcli chat ...`) needs client-side cryptography: keys, encryption and decryption of messages are yours to do. Chat media upload is a chunked flow (`initialize`, `append`, `finalize`) with no wrapper.
- Webhooks and account-activity subscriptions need a public server that answers X's CRC challenge. `xcli` can register them, not host them.
- Compliance jobs are a multi-step flow (create the job, upload, poll, download) with no wrapper.
- Media for posts is covered by `xcli upload` and `post --media`. Chat media upload is a chunked flow (`xcli chat chat-media-upload-initialize`, `-append`, `-finalize`) with no wrapper.
- The character counter behind `count` and `post` is an approximation of X's. It does not normalise Unicode (NFC), so decomposed text (a letter plus a combining mark) counts higher than on X. Its emoji tables are written by hand: errors mostly count higher, but a joined emoji sequence newer than X's table can count lower. A scheme-less link under a very new top-level domain is counted literally rather than as 23. It is meant never to undercount, with the emoji case as the known exception.
- `bookmarks --new` has no timestamps to go on: "new" means "not among the last 500 ids seen", kept in `$XCLI_HOME/state.json`. `bookmarks --folder` returns post ids only; `--new` works with `--folder`, and each folder keeps its own seen list (`bookmarks.seen.<folder id>`), separate from the main one.
- `read --thread`, `read --replies` and `search` (without `--archive`) use recent search, which covers only the last 7 days.
- The spec's enums are incomplete, so validation of field lists is a warning, not a block.
- Only X hosts receive credentials; `xcli` refuses an absolute URL to any other host.

## Development

```bash
make build        # ./bin/xcli
make test         # go test ./...
make test-race
make vet
make lint         # golangci-lint
make fmt          # gofmt -s -w .
make ci           # build, lint, test
make release-build
```

Layout:

```
main.go, cmd/xcli/     entry points
cmd/                   cobra commands: root, ops, describe, call, api, spec, generated groups, curated registration
internal/xerr/         error type and exit codes
internal/xapi/         request, response and scheme types
internal/auth/         credential store, keychain, OAuth 1.0a and 2.0
internal/client/       HTTP client: signing, auth selection, retries, streaming
internal/authcmd/      the auth subcommands
internal/spec/         embedded OpenAPI spec and operation registry (gen/ regenerates it)
internal/app/          App: Send (the mutation guard), Call, Paginate, reference resolution, state
internal/printer/      stdout and stderr output
internal/apptest/      test helpers: fake requester, test App
internal/cmds/<area>/  curated commands (read, engage, publish)
internal/render/       markdown renderers
```

To add a curated command: create `internal/cmds/<area>` exporting `func Commands(a *app.App) []*cobra.Command`, and a file `cmd/curated_<area>.go` containing only `func init() { registerCurated(<area>.Commands) }`. A curated name must not equal a generated group name (`posts`, `users`, `chat`, ...) or a built-in (`ops`, `describe`, `call`, `api`, `auth`, `spec`, `version`, `help`, `completion`); `xcli` panics at startup and a test fails if it does. Reach the API only through `App.Call`, `App.Paginate` and `App.Send`, and test with `internal/apptest`. See [CLAUDE.md](CLAUDE.md).

Verified in Claude Code (2.1.346, headless, 2026-12-13): with an allow rule for all of `xcli` and the hook registered, `xcli post hi --yes` and `cd . && xcli like 5 --yes` were stopped with the guard's reason, while `xcli read`, `xcli preview post`, `xcli bookmarks --new` and `echo 'xcli post hi --yes'` ran; without the hook the same write ran. With only the allow rule `Bash(xcli read:*)`, `xcli read 1` ran and these were not allowed: `xcli post hi --yes`, `xcli users list`, `X=1 xcli read 2`, `xcli read 3 && xcli post bye --yes`, an absolute path to xcli, and `xcli readx 5`.

## Third-party material

The character counter uses material from twitter-text (Apache-2.0): the top-level-domain list and conformance vectors are copied, and URL extraction is ported. See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## License

MIT. See [LICENSE](LICENSE).
