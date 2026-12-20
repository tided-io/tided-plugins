# TIDED Plugins (`tided-plugins`)

Open-source reference **drivers**, **file-agnostic readers (lenses)**, and **BYOK search adapters** that attach to [TIDED](https://github.com/tided-io/tided) strictly over its documented subprocess and wire contracts.

TIDED core stays a single static `CGO_ENABLED=0` Go binary with minimal dependencies. Heavy, format-specific, or browser-coupled extensions live here so they stay isolated in separate processes and never bloat or destabilize the keeper.

## Planned plugin areas

| Directory | Contract | Purpose |
| :--- | :--- | :--- |
| `readers/` | File-agnostic `Reader` / lens seam (DR-009, in design) | Out-of-process document extractors (starting with `tided-reader-pdf`) turning binary formats into clean bounded text and `source_as_of` metadata |
| `drivers/` | `tided fetch-worker` JSON stdin/stdout (`tided-driver-<slug>`) | Reference external browser and acquisition drivers (e.g. Playwright / Selenium) honoring `robots.txt`, `render_wait`, and stripped-env isolation |
| `search/` | `tided.search/v1` (`tided-search-<slug>`) | Community BYOK seed-URL search adapters returning candidate URLs only (zero SERP HTML scraping) |

## Contract and governance

- **Licence:** Apache-2.0 ([LICENSE](LICENSE)) with DCO (`Signed-off-by:`) on all commits.
- **Core boundary:** Every plugin talks to `tided` strictly over the open contracts specified in [`tided-io/tided`](https://github.com/tided-io/tided) and [`tided-io/tided-spec`](https://github.com/tided-io/tided-spec).
- **Contributing:** See [CONTRIBUTING.md](CONTRIBUTING.md). All contributors are invited to weigh in on [docs/DESIGN.md](docs/DESIGN.md) and open PRs.
