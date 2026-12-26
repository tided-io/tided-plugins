# `tided-plugins` Design and Scope

**Status:** initial scope (open for collaborator input alongside `tided-io/tided` DR-009).

## Purpose

Keep [`tided-io/tided`](https://github.com/tided-io/tided) lean (`CGO_ENABLED=0`, small stdlib-first dependency set) while giving contributors and operators a clean, first-class home for:

1. **External Readers / Lenses (`readers/`):** Isolated executables implementing TIDED's file-agnostic `Reader` contract (bytes + MIME type in -> bounded text, structured metadata, and optional `source_as_of` out). Shipped: `readers/pdf` (`tided-reader-pdf`), keeping hostile PDF parsing out of the keeper process.
2. **External Fetch Drivers (`drivers/`):** Reference `tided-driver-<slug>` binaries speaking the `fetch-worker` stdin/stdout JSON contract documented in `tided-io/tided/docs/design/pluggable-drivers.md`. Shipped: `drivers/cdp` (zero-dep pure-Go Chrome DevTools Protocol driver with real HTTP status detection, render timers, CSS selector wait, and viewport/full-page PNG snapshots) and `drivers/playwright` (Node.js Playwright adapter with the same contract).
3. **External Search Adapters (`search/`):** Reference `tided-search-<slug>` binaries speaking `tided.search/v1` for BYOK seed-URL discovery.

## Shared invariants

- **Process isolation:** Every plugin executes in a child process with a stripped environment, a fresh temporary working directory, and bounded stdout/stderr pipes.
- **No store access:** Plugins never read or mutate `$TIDED_HOME`.
- **Fail closed:** Missing runtime dependencies, unsupported inputs, or parse errors return explicit structured errors rather than silent empty success.
- **Status as data:** A fetch driver reports `status`, the HTTP status of the document it loaded, on a success and on a refusal. The keeper decides from that field; it does not read a status out of error text.
- **Open wire contracts:** Canonical JSON schemas live in [`tided-io/tided-spec`](https://github.com/tided-io/tided-spec).
