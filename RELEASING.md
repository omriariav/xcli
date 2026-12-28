# Releasing xcli

**Pushing the Git tag publishes the release.** Users install with
`go install github.com/omriariav/xcli/cmd/xcli@latest`. The signed tag
message carries the release notes. There is no separate GitHub release.

## Prepare

1. Review the changes on `main` since the last tag. Check for changes to
   output, exit codes and billed requests. Write the notes for people
   upgrading, including anyone who runs xcli from a script.
2. Set `VERSION` in `Makefile` to `X.Y.Z` and the install pin in `README.md`
   to `@vX.Y.Z`. Sign the commit with the subject `chore: release vX.Y.Z`.
3. On the clean release commit, run `make version-preflight`, `make ci`
   and `bin/xcli version`. Check the version and commit against the intended
   release. Confirm the tag is unused locally and on `origin`.

## Publish

Once the release commit is on `main` and publication is approved, confirm
`HEAD` is the exact commit you checked. Create a signed annotated tag.
Start the message with `xcli vX.Y.Z`, then a blank line and the notes.

```sh
git tag -s vX.Y.Z HEAD
git verify-tag vX.Y.Z
git show --no-patch vX.Y.Z
```

Check the signature, notes and target commit before pushing just that tag.

```sh
git push origin refs/tags/vX.Y.Z
git ls-remote origin 'refs/tags/vX.Y.Z*'
```

Verify that the remote `^{}` entry points to the checked commit. Once the
Go proxy has caught up, check that `go list -m github.com/omriariav/xcli@latest`
reports the new version.

## If a release is wrong

Never move or reuse a published tag. The [Go module proxy](https://proxy.golang.org/)
can keep serving the original even after the tag is deleted. Publish a higher
version with the fix or revert. If a version is harmful, include a
[`retract` directive](https://go.dev/ref/mod#go-mod-file-retract) in the new
version's `go.mod` with a comment explaining why. Go skips the retracted
version for `@latest`, but existing pins still work.
