# `tided-driver-playwright` (`drivers/playwright`)

Isolated Playwright `fetch-worker` driver for TIDED supporting `render_wait` timers, CSS selector waiting, real HTTP status detection, and viewport or full-page PNG snapshots.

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
