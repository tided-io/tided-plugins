# `tided-driver-playwright` (`drivers/playwright`)

Isolated Playwright `fetch-worker` driver for TIDED supporting `render_wait` timers, CSS selector waiting, real HTTP status detection, and viewport or full-page PNG snapshots.

## What the keeper checks and what this driver reports

Before it starts this driver, the keeper checks the source against `robots.txt`, paces the origin,
and hands over the URL it checked: normalised, with an ASCII host. The driver loads that one
document.

The answer carries `status`, the HTTP status of the document the browser loaded, on a success and
on a refusal alike (`{"error": "...: HTTP 403", "status": 403}`). The keeper reads a status of 400
or above as that failure. After a plain fetch failed, `tided fetch -auto` and a module's
`fallback_drivers` adopt a browser result only with a `2xx` status of its own, which is why they
start this driver for a `403` and leave the built-in `--dump-dom` browser out. A document the browser saw no response for is reported with no `status`.

## Setup

```sh
cd drivers/playwright
npm install
npx playwright install chromium
```

## Use with TIDED

Attach via `$TIDED_DRIVER_PLAYWRIGHT` (or symlink `tided-driver-playwright` onto `$PATH`). If Playwright browsers live outside the stripped worker environment, pass `PLAYWRIGHT_BROWSERS_PATH` (TIDED forwards it cleanly while keeping `$HOME` and `$TIDED_HOME` isolated).

```sh
# Standalone PNG snapshot with 2.5s JS settle timer
TIDED_DRIVER_PLAYWRIGHT="$PWD/drivers/playwright/tided-driver-playwright" \
  tided fetch https://example.com -driver playwright -render-wait 2500ms -capture screenshot -screenshot-out page.png

# Full-page PNG snapshot + DOM package in tided.toml
# driver = "playwright"
# render_wait = "3s"
# capture = "package"
# tools = ["screenshot"]
```

## Optional environment variables

- `PLAYWRIGHT_BROWSERS_PATH`: Custom Playwright browser cache directory (forwarded through TIDED's stripped worker env).
- `TIDED_BROWSER`: Explicit Chromium executable path if reusing a system browser instead of Playwright's bundled Chromium.
- `TIDED_VIEWPORT`: Viewport size (`1440,900` default).
- `TIDED_FULL_PAGE`: Set to `1` for full-page scrolling PNG screenshots (`fullPage: true`).
- `TIDED_WAIT_SELECTOR`: Wait for a CSS selector before capturing DOM/PNG (bounded by `render_wait_ms`).
- `TIDED_ALLOW_LOOPBACK`: Set to `1` for local `127.0.0.1`/`localhost` testing.
