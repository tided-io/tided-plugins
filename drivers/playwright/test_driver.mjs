import assert from "node:assert/strict";
import { buildWorkerResponse, handleRequest, parseViewport, validateTargetURL } from "./lib.mjs";

const samplePNG = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13]);

// 1. SSRF blocking
for (const bad of [
  "http://127.0.0.1:8080/",
  "http://169.254.169.254/latest/meta-data/",
  "http://10.0.0.5/internal",
  "http://localhost/admin",
  "file:///etc/passwd",
]) {
  await assert.rejects(() => validateTargetURL(bad, {}), `expected SSRF block for ${bad}`);
}
await validateTargetURL("http://127.0.0.1:8080/ok", { TIDED_ALLOW_LOOPBACK: "1" });
await assert.rejects(
  () => validateTargetURL("http://169.254.169.254/latest/meta-data/", { TIDED_ALLOW_LOOPBACK: "1" }),
  "metadata IP must remain blocked even with TIDED_ALLOW_LOOPBACK=1"
);

// 2. Standalone PNG screenshot manifest + full_page
const shotResp = buildWorkerResponse(
  { source: "https://example.invalid/chart", driver: "playwright", capture: "screenshot", render_wait_ms: 1500 },
  { finalURL: "https://example.invalid/chart", httpStatus: 200, png: samplePNG, viewport: parseViewport("1280,720"), fullPage: true }
);
assert.equal(shotResp.error, undefined);
assert.equal(shotResp.files.length, 2);
assert.equal(shotResp.files[0].path, "index");
assert.equal(shotResp.files[1].path, "screenshot.png");
assert.deepEqual(Buffer.from(shotResp.files[1].content, "base64"), samplePNG);
const shotMeta = JSON.parse(Buffer.from(shotResp.files[0].content, "base64").toString("utf8"));
assert.equal(shotMeta.schema, "tided.capture-screenshot/v1");
assert.equal(shotMeta.full_page, true);
assert.equal(shotMeta.viewport, "1280,720");
assert.equal(shotMeta.driver, "playwright");

// 3. Package capture with DOM + PNG screenshot
const pkgResp = buildWorkerResponse(
  { source: "https://example.invalid/app", driver: "playwright", capture: "package", tools: ["screenshot"], render_wait_ms: 800 },
  {
    finalURL: "https://example.invalid/app",
    httpStatus: 200,
    contentType: "text/html",
    html: "<html><body><h1>Ticker</h1><p>542.10</p></body></html>",
    png: samplePNG,
    viewport: parseViewport(""),
    fullPage: false,
  }
);
assert.equal(pkgResp.error, undefined);
const pkgPaths = pkgResp.files.map((f) => f.path);
assert.deepEqual(pkgPaths, ["index", "raw.html", "screenshot.png", "text.txt"]);
const pkgMeta = JSON.parse(Buffer.from(pkgResp.files[0].content, "base64").toString("utf8"));
assert.equal(pkgMeta.features.screenshot_captured, true);
assert.equal(pkgMeta.http_status, 200);

// 4. HTTP 404 & max_bytes fail-closed
const err404 = buildWorkerResponse(
  { source: "https://example.invalid/missing", shape: "page" },
  { finalURL: "https://example.invalid/missing", httpStatus: 404, html: "Not Found", viewport: parseViewport("") }
);
assert.match(err404.error, /HTTP 404/);
assert.equal(err404.status, 404, "a refused page reports its status as data");
assert.equal(err404.files, undefined);
assert.equal(shotResp.status, 200, "a loaded page reports the status the browser saw");
assert.equal(pkgResp.status, 200);

// 4b. A document the browser saw no response for reports no status, and the manifest keeps its default.
const noStatus = buildWorkerResponse(
  { source: "https://example.invalid/app", shape: "page" },
  { finalURL: "https://example.invalid/app", httpStatus: 0, html: "<html><body><p>text</p></body></html>", viewport: parseViewport("") }
);
assert.equal(noStatus.error, undefined);
assert.equal("status" in noStatus, false);

const errCap = buildWorkerResponse(
  { source: "https://example.invalid/big", capture: "screenshot", max_bytes: 5 },
  { finalURL: "https://example.invalid/big", httpStatus: 200, png: samplePNG, viewport: parseViewport("") }
);
assert.match(errCap.error, /bytes_per_fetch/);
assert.equal("status" in errCap, false, "a local limit is not the page's answer");

// 5. Missing playwright fails closed cleanly
const missingResp = await handleRequest(
  { source: "http://127.0.0.1:9999/test", shape: "page" },
  {
    env: { TIDED_ALLOW_LOOPBACK: "1" },
    loader: async () => {
      throw new Error("errored: playwright not installed");
    },
  }
);
assert.match(missingResp.error, /playwright not installed/);

console.log("tided-driver-playwright: all unit checks PASS");
