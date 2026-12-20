# Contributing to `tided-plugins`

`tided-plugins` is an open-source repository under [Apache-2.0](LICENSE) maintained by `@veronaimars` alongside `tided-io/tided`.

## Local gate (`hack/check.sh`)

Hosted GitHub Actions workflows are intentionally absent. Run the local gate before opening or updating any pull request:

```sh
sh hack/check.sh
```

Plugins written in Go should also pass `gofmt`, `go vet ./...`, and `go test -race ./...` inside their subdirectory.

## Commit and PR conventions

1. **Conventional Commits** (`feat`, `fix`, `docs`, `test`, `refactor`, `perf`, `build`, `ci`, `chore`), imperative lowercase subject (<= 72 chars), one change per commit.
2. **DCO sign-off required** (`git commit -s`). Never add attribution trailers.
3. **Isolation invariants:** Every external driver, reader, or search adapter runs under a stripped environment (`$TIDED_HOME` and `$HOME` absent), bounded stdout/stderr pipes, and fail-closed error reporting. Never read the TIDED store directly from a plugin.
4. **Clean-room rule:** Write from public specifications and your own tests. Do not include private URLs, credentials, or third-party proprietary code.
