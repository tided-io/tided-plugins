# `tided-driver-cdp` (`drivers/cdp`)

Zero-dependency pure-Go external `fetch-worker` driver for TIDED using the Chrome DevTools Protocol (CDP) over a stdlib RFC 6455 WebSocket client.

## Why use `tided-driver-cdp` over built-in `--dump-dom`

- **Real HTTP status detection:** Reads `Network.responseReceived` on the main document so HTTP `4xx`/`5xx` pages fail closed instead of silently returning rendered error HTML as HTTP 200.
- **Bounded render timers & CSS selector wait:** Honors `render_wait` (`render_wait_ms`, capped at `60s`) plus optional `TIDED_WAIT_SELECTOR` polling for SPA hydration.
- **PNG snapshots (viewport or full-page):** Captures PNG via CDP `Page.captureScreenshot` for `capture = "screenshot"`, `tools = ["screenshot"]`, or `capture = "package"` with `TIDED_FULL_PAGE=1` and `TIDED_VIEWPORT=1440,900`.
- **Single static binary:** Zero Node.js or Python dependencies; builds with `CGO_ENABLED=0` for macOS, Linux, and Windows.

## What the keeper checks and what this driver reports

Before it starts this driver, the keeper checks the source against `robots.txt`, paces the origin,
and hands over the URL it checked: normalised, with an ASCII host. The driver loads that one
document.

The answer carries `status`, the HTTP status of the document the browser loaded, on a success and
on a refusal alike (`{"error": "...: HTTP 403", "status": 403}`). The keeper reads a status of 400
or above as that failure. After a plain fetch failed, `tided fetch -auto` and a module's
`fallback_drivers` adopt a browser result only with a `2xx` status of its own, which is why they
start this driver for a `403` and leave the built-in `--dump-dom` browser out.

## Build & Use

```sh
(cd drivers/cdp && CGO_ENABLED=0 go build -o ../../tided-driver-cdp .)

# Attach via $TIDED_DRIVER_CDP or place tided-driver-cdp on $PATH
TIDED_DRIVER_CDP="$PWD/tided-driver-cdp" tided fetch https://example.com \
  -driver cdp -render-wait 2500ms -capture screenshot -screenshot-out page.png

# Full-page scrolling PNG snapshot
TIDED_DRIVER_CDP="$PWD/tided-driver-cdp" TIDED_FULL_PAGE=1 tided fetch https://example.com \
  -driver cdp -render-wait 2500ms -screenshot-out full.png
```

## Optional environment variables

- `TIDED_BROWSER`: Explicit path to Chrome, Chromium, or Brave (`none` fails closed with `errored: no browser`).
- `TIDED_CDP_URL`: Connect to an existing local CDP endpoint (`ws://127.0.0.1:...` or `http://127.0.0.1:<port>`) instead of launching Chrome.
- `TIDED_VIEWPORT`: Viewport dimensions (`1440,900` default; range `320..4096`).
- `TIDED_FULL_PAGE`: Set to `1` to capture beyond the viewport (`captureBeyondViewport: true`).
- `TIDED_WAIT_SELECTOR`: CSS selector to poll until present (bounded by `render_wait_ms`).
- `TIDED_ALLOW_LOOPBACK`: Set to `1` for local `127.0.0.1`/`localhost` testing (metadata/private IPs remain blocked).
