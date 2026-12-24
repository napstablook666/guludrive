# Project instructions

- Run all compilation and build work through GitHub Actions. Do not compile or build locally.
- When validation requires compilation or a build, use the repository's GitHub Actions workflows and inspect their results instead of running those steps on this machine.

## CI and canonical checks

- Use the canonical `Makefile` checks instead of ad-hoc `go test` subsets: `make check` (`internal/build/release/main.go`) runs root `go vet`/`go test`, the `ui/` module `go vet`/`go test`, and `node --test worker/worker.test.mjs` in one place. `Makefile` explicitly delegates to this builder so local commands and CI do not drift.
- `internal/webui/dist` and `assets/fonts/*.ttf` are `go:embed`-ed and excluded from git. Any CI job running `go build`, `go vet`, or `go test` must run `bash scripts/fetch-fonts.sh` and `cd web && npm ci && npm run build` first. Never write stub files into `internal/webui/dist`: `internal/webui` and `app` tests assert the real built bundle is served.
- `npm --prefix web run check:source` (`web/scripts/check-source.mjs`) checks i18n key parity, `data-*` DOM hooks, and the CI `go:embed`/`make check` rules above. Run it after changing UI strings, `FilesView`/`EntryList` markup, or `ci.yml` (enforced in `.github/workflows/ci.yml`).

## WebDAV, Range, and carrier invariants

- Carrier downloads must stay byte-exact: keep protobuf field `1.5.3.5` for video carriers and never substitute `1.5.2.6` (image/edited URL variant). Do not re-add MP4 `Accept-Ranges: none` suppression; non-Range upstream video reads are accelerated by the disk block cache in `internal/store/cache.go`.
- `github.com/emersion/go-webdav` returns `201` on new PUT and `204` on overwrite PUT, and rejects the RFC 4918 `If` header with `501`. `app/dav.go` evaluates `If` (including common bare forms) via `checkDAVPreconditions` and strips `If` from the cloned request before `protocol.ServeHTTP`; keep `If-Match`/`If-None-Match` intact.

## Frontend DOM and i18n contracts

- DOM traversal in event handlers (`closest`, `querySelector`) and browser tests must use `data-*` hooks (`data-entry-item`), not layout classes like `.fm-row` or `.fm-card`. A stale `.entry-card` selector once caused background-click handling to clear row/card selection on every click.
- Every literal `t('key')` must exist in both `zh` and `en` tables in `web/src/lib/i18n.ts`.
