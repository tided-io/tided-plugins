import crypto from "node:crypto";
import dns from "node:dns/promises";
import net from "node:net";

export const DEFAULT_USER_AGENT = "TIDED/0.1 (+https://tided.io/bot)";
export const DEFAULT_MAX_BYTES = 8 << 20;
export const MAX_RENDER_WAIT_MS = 60000;
export const CAPTURE_SCREENSHOT_SCHEMA = "tided.capture-screenshot/v1";
export const CAPTURE_PACKAGE_SCHEMA = "tided.capture-package/v1";

export function allowLoopback(env = process.env) {
  const v = String(env.TIDED_ALLOW_LOOPBACK || "").trim().toLowerCase();
  return v === "1" || v === "true" || v === "yes";
}

export function parseViewport(raw) {
  const s = String(raw || "").trim();
  if (!s) return { width: 1440, height: 900 };
  const sep = s.includes(",") ? "," : "x";
  const parts = s.split(sep).map((x) => Number.parseInt(x.trim(), 10));
  if (
    parts.length !== 2 ||
    !Number.isFinite(parts[0]) ||
    !Number.isFinite(parts[1]) ||
    parts[0] < 320 ||
    parts[1] < 240 ||
    parts[0] > 4096 ||
    parts[1] > 4096
  ) {
    return { width: 1440, height: 900 };
  }
  return { width: parts[0], height: parts[1] };
}

function isBlockedIPv4(ip, allowLB) {
  const parts = ip.split(".").map((n) => Number.parseInt(n, 10));
  if (parts.length !== 4 || parts.some((n) => !Number.isFinite(n) || n < 0 || n > 255)) {
    return "invalid IPv4 address";
  }
  const [a, b] = parts;
  if (a === 127) return allowLB ? null : "loopback address blocked";
  if (a === 0) return "unspecified IPv4 address blocked";
  if (a === 10) return "private IPv4 address blocked";
  if (a === 172 && b >= 16 && b <= 31) return "private IPv4 address blocked";
  if (a === 192 && b === 168) return "private IPv4 address blocked";
  if (a === 169 && b === 254) return "link-local / metadata IPv4 address blocked";
  if (a === 100 && b >= 64 && b <= 127) return "CGNAT IPv4 address blocked";
  if (a >= 224) return "multicast/reserved IPv4 address blocked";
  return null;
}

export function checkIPAddress(ip, allowLB) {
  const clean = String(ip || "").trim().toLowerCase();
  if (clean.startsWith("::ffff:")) {
    return isBlockedIPv4(clean.slice(7), allowLB);
  }
  const kind = net.isIP(clean);
  if (kind === 4) return isBlockedIPv4(clean, allowLB);
  if (kind === 6) {
    if (clean === "::1") return allowLB ? null : "loopback IPv6 address blocked";
    if (clean === "::" || clean.startsWith("fe80:") || clean.startsWith("fc") || clean.startsWith("fd") || clean.startsWith("ff")) {
      return "non-public IPv6 address blocked";
    }
    return null;
  }
  return "unrecognized IP literal";
}

export async function validateTargetURL(raw, env = process.env, lookupFn = dns.lookup) {
  let u;
  try {
    u = new URL(String(raw || "").trim());
  } catch (err) {
    throw new Error(`invalid url: ${err.message}`);
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") {
    throw new Error(`unsupported scheme ${u.protocol} (want http: or https:)`);
  }
  const host = u.hostname.toLowerCase().replace(/^\[|\]$/g, "");
  if (!host) throw new Error("url missing host");

  const allowLB = allowLoopback(env);
  if (host === "metadata.google.internal" || host === "metadata.goog" || host.endsWith(".internal")) {
    throw new Error(`blocked metadata/internal host ${host}`);
  }
  if (host === "localhost" || host.endsWith(".localhost")) {
    if (!allowLB) {
      throw new Error(`blocked loopback host ${host} (set TIDED_ALLOW_LOOPBACK=1 for local testing)`);
    }
    return u;
  }
  if (net.isIP(host)) {
    const reason = checkIPAddress(host, allowLB);
    if (reason) throw new Error(`${host}: ${reason}`);
    return u;
  }
  const addrs = await lookupFn(host, { all: true });
  if (!addrs || addrs.length === 0) throw new Error(`resolve ${host}: no IP addresses`);
  for (const a of addrs) {
    const reason = checkIPAddress(a.address, allowLB);
    if (reason) throw new Error(`${host} resolved to ${a.address}: ${reason}`);
  }
  return u;
}

export function htmlToText(rawHtml) {
  const s = String(rawHtml || "")
    .replace(/<(script|style|noscript|svg)[^>]*>[\s\S]*?<\/\1>/gi, "\n")
    .replace(/<[^>]+>/g, "\n")
    .replace(/&nbsp;/gi, " ")
    .replace(/&amp;/gi, "&")
    .replace(/&lt;/gi, "<")
    .replace(/&gt;/gi, ">")
    .replace(/&quot;/gi, '"')
    .replace(/&#39;/gi, "'");
  const lines = s
    .split("\n")
    .map((l) => l.replace(/[ \t\r\f\v]+/g, " ").trim())
    .filter(Boolean);
  return lines.length > 0 ? lines.join("\n") + "\n" : "";
}

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function hasTool(tools, name) {
  return Array.isArray(tools) && tools.some((t) => String(t).trim().toLowerCase() === name);
}

// buildWorkerResponse answers with the files and, as data, the HTTP status of the document the
// browser loaded when it saw one. The keeper reads a status of 400 or above as that failure, and
// after a failed plain fetch it adopts a browser result only with a 2xx status of its own.
export function buildWorkerResponse(req, cap) {
  const resp = buildResponse(req, cap);
  if (resp.error === undefined && cap.httpStatus > 0) {
    resp.status = cap.httpStatus;
  }
  return resp;
}

function buildResponse(req, cap) {
  const maxBytes = req.max_bytes > 0 ? req.max_bytes : DEFAULT_MAX_BYTES;
  const captureMode = String(req.capture || "snapshot").trim() || "snapshot";
  const driverName = String(req.driver || "playwright").trim() || "playwright";
  const waitMS = Math.min(Math.max(Number(req.render_wait_ms) || 0, 0), MAX_RENDER_WAIT_MS);
  const htmlBuf = Buffer.from(cap.html || "", "utf8");
  const pngBuf = cap.png ? Buffer.from(cap.png) : null;
  const contentType = cap.contentType || "text/html";
  const finalURL = cap.finalURL || req.source;

  if (cap.httpStatus >= 400) {
    return { error: `${finalURL}: HTTP ${cap.httpStatus}`, status: cap.httpStatus };
  }
  if (captureMode !== "screenshot" && htmlBuf.length > maxBytes) {
    return { error: `${finalURL}: rendered body exceeds bytes_per_fetch limit (${maxBytes} bytes)` };
  }
  if (pngBuf && pngBuf.length > maxBytes) {
    return { error: `${finalURL}: screenshot exceeds bytes_per_fetch limit (${maxBytes} bytes)` };
  }

  if (captureMode === "screenshot") {
    if (!pngBuf || pngBuf.length === 0) {
      return { error: "screenshot capture returned empty PNG" };
    }
    const manifest = {
      schema: CAPTURE_SCREENSHOT_SCHEMA,
      capture: "screenshot",
      final_url: finalURL,
      viewport: `${cap.viewport.width},${cap.viewport.height}`,
      ...(cap.fullPage ? { full_page: true } : {}),
      ...(waitMS > 0 ? { render_wait_ms: waitMS } : {}),
      driver: driverName,
      screenshot: {
        path: "screenshot.png",
        mime_type: "image/png",
        bytes: pngBuf.length,
        sha256: sha256Hex(pngBuf),
      },
    };
    const idxBuf = Buffer.from(JSON.stringify(manifest, null, 2) + "\n", "utf8");
    return {
      files: [
        { path: "index", content: idxBuf.toString("base64"), mime_type: "application/json" },
        { path: "screenshot.png", content: pngBuf.toString("base64"), mime_type: "image/png" },
      ],
      final_url: finalURL,
      content_type: "application/json",
      raw_bytes: pngBuf.length,
    };
  }

  if (captureMode === "package") {
    const textBuf = Buffer.from(htmlToText(cap.html), "utf8");
    const siblings = [
      { path: "raw.html", buf: htmlBuf, mime_type: contentType },
      { path: "text.txt", buf: textBuf, mime_type: "text/plain" },
    ];
    if (pngBuf && pngBuf.length > 0) {
      siblings.push({ path: "screenshot.png", buf: pngBuf, mime_type: "image/png" });
    }
    siblings.sort((a, b) => a.path.localeCompare(b.path));
    const manifest = {
      schema: CAPTURE_PACKAGE_SCHEMA,
      capture: "package",
      final_url: finalURL,
      representation: "rendered_dom",
      content_type: contentType,
      http_status: cap.httpStatus || 200,
      ...(waitMS > 0 ? { render_wait_ms: waitMS } : {}),
      driver: driverName,
      tools: Array.isArray(req.tools) ? req.tools : [],
      artifacts: siblings.map((f) => ({
        path: f.path,
        mime_type: f.mime_type,
        bytes: f.buf.length,
        sha256: sha256Hex(f.buf),
      })),
      features: {
        http_status: cap.httpStatus || 200,
        raw_bytes: htmlBuf.length,
        coverage_status: "complete",
        screenshot_captured: Boolean(pngBuf && pngBuf.length > 0),
      },
    };
    const idxBuf = Buffer.from(JSON.stringify(manifest, null, 2) + "\n", "utf8");
    return {
      files: [
        { path: "index", content: idxBuf.toString("base64"), mime_type: "application/json" },
        ...siblings.map((f) => ({ path: f.path, content: f.buf.toString("base64"), mime_type: f.mime_type })),
      ],
      final_url: finalURL,
      content_type: "application/json",
      raw_bytes: htmlBuf.length,
    };
  }

  const shape = String(req.shape || "page").trim();
  let mainBuf;
  let mainMIME;
  if (shape === "raw") {
    mainBuf = htmlBuf;
    mainMIME = contentType;
  } else {
    mainBuf = Buffer.from(htmlToText(cap.html), "utf8");
    mainMIME = "text/plain";
  }
  const files = [{ path: "index", content: mainBuf.toString("base64"), mime_type: mainMIME }];
  if (pngBuf && pngBuf.length > 0) {
    files.push({ path: "screenshot.png", content: pngBuf.toString("base64"), mime_type: "image/png" });
  }
  return {
    files,
    final_url: finalURL,
    content_type: mainMIME,
    raw_bytes: htmlBuf.length,
  };
}

export async function loadPlaywright() {
  for (const pkg of ["playwright", "playwright-core"]) {
    try {
      const mod = await import(pkg);
      if (mod?.chromium) return mod;
      if (mod?.default?.chromium) return mod.default;
    } catch {
      // try next package
    }
  }
  throw new Error("errored: playwright not installed (run npm install in drivers/playwright)");
}

export async function handleRequest(req, { env = process.env, loader = loadPlaywright } = {}) {
  try {
    await validateTargetURL(req.source, env);
  } catch (err) {
    return { error: err.message };
  }
  const captureMode = String(req.capture || "snapshot").trim() || "snapshot";
  if (!["snapshot", "package", "screenshot"].includes(captureMode)) {
    return { error: `capture "${captureMode}": want snapshot, package, or screenshot` };
  }
  const waitMS = Math.min(Math.max(Number(req.render_wait_ms) || 0, 0), MAX_RENDER_WAIT_MS);
  const wantPNG = captureMode === "screenshot" || hasTool(req.tools, "screenshot");
  const wantDOM = captureMode !== "screenshot";
  const viewport = parseViewport(env.TIDED_VIEWPORT);
  const fullPage = ["1", "true"].includes(String(env.TIDED_FULL_PAGE || "").trim().toLowerCase());
  const waitSelector = String(env.TIDED_WAIT_SELECTOR || "").trim();

  let pw;
  try {
    pw = await loader();
  } catch (err) {
    return { error: err.message };
  }

  const launchOpts = { headless: true };
  const explicitBrowser = String(req.browser_path || env.TIDED_BROWSER || "").trim();
  if (explicitBrowser && !["none", "disabled", "off"].includes(explicitBrowser.toLowerCase())) {
    launchOpts.executablePath = explicitBrowser;
  }

  let browser;
  try {
    browser = await pw.chromium.launch(launchOpts);
    const ctx = await browser.newContext({ viewport, userAgent: DEFAULT_USER_AGENT });
    const page = await ctx.newPage();
    const response = await page.goto(req.source, {
      waitUntil: "domcontentloaded",
      timeout: Math.max(30000, waitMS + 15000),
    });

    if (waitSelector) {
      await page.waitForSelector(waitSelector, { timeout: waitMS > 0 ? waitMS : 5000 }).catch(() => {});
    } else if (waitMS > 0) {
      await page.waitForTimeout(waitMS);
    }

    const finalURL = page.url() || req.source;
    // No response object means the browser saw no document response; that is reported as no
    // status, never as a 200 the page did not give.
    const httpStatus = response ? response.status() : 0;
    const contentType = (response && response.headers()["content-type"]) || "text/html";
    const html = wantDOM ? await page.content() : "";
    const png = wantPNG ? await page.screenshot({ type: "png", fullPage }) : null;
    return buildWorkerResponse(req, { finalURL, httpStatus, contentType, html, png, viewport, fullPage });
  } catch (err) {
    return { error: `playwright capture failed: ${err.message}` };
  } finally {
    if (browser) await browser.close().catch(() => {});
  }
}
