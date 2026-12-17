# Third-party notices

xcli is MIT-licensed. It includes material from the following project.

## twitter-text

- Project: https://github.com/twitter/twitter-text
- Licence: Apache License 2.0 (https://www.apache.org/licenses/LICENSE-2.0)
- Used in `internal/twittertext` (finding URLs as X does; used by the post length counter and by the `cost_hint` of a post preview):
  - `tlds.go`: the country and generic TLD lists, copied from `conformance/tld_lib.yml`.
  - `urls.go`: a hand-written port of the URL extraction rules (`extractUrlsWithIndices` and its regexes); no source file copied.
- Used in `internal/cmds/publish` (weighted post length, as X counts it):
  - `weight_test.go`: test texts and expected weighted lengths from `conformance/validate.yml`.
  - `weight.go`: the parameter values of `config/v3.json` (weight ranges, URL length, emoji weight).
- The data files were fetched from `raw.githubusercontent.com/twitter/twitter-text/master/` on 2026-12-05.
