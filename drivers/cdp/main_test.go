package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

var samplePNG = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1}

type mockCDPBehavior struct {
	mu              sync.Mutex
	httpStatus      int
	html            string
	finalURL        string
	png             []byte
	methods         []string
	fullPageSeen    bool
	viewportSeen    string
	selectorPolls   int
	selectorReadyAt int
}

func startMockCDPServer(t *testing.T, beh *mockCDPBehavior) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveMockWS(conn, beh)
		}
	}()
	return "ws://" + ln.Addr().String() + "/devtools/page/mock"
}

func serveMockWS(conn net.Conn, beh *mockCDPBehavior) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	key := req.Header.Get("Sec-WebSocket-Key")
	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n")

	sendText := func(v any) {
		b, _ := json.Marshal(v)
		hdr := []byte{0x81}
		switch {
		case len(b) < 126:
			hdr = append(hdr, byte(len(b)))
		case len(b) <= 0xffff:
			hdr = append(hdr, 126, byte(len(b)>>8), byte(len(b)))
		default:
			hdr = append(hdr, 127, 0, 0, 0, 0, 0, 0, 0, 0)
			binary.BigEndian.PutUint64(hdr[len(hdr)-8:], uint64(len(b)))
		}
		_, _ = conn.Write(hdr)
		_, _ = conn.Write(b)
	}

	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(br, hdr); err != nil {
			return
		}
		opcode := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		plen := uint64(hdr[1] & 0x7f)
		if plen == 126 {
			var b [2]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				return
			}
			plen = uint64(binary.BigEndian.Uint16(b[:]))
		} else if plen == 127 {
			var b [8]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				return
			}
			plen = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(br, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, int(plen))
		if _, err := io.ReadFull(br, payload); err != nil {
			return
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		if opcode == 0x8 {
			return
		}

		var msg struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(payload, &msg) != nil {
			continue
		}
		beh.mu.Lock()
		beh.methods = append(beh.methods, msg.Method)
		status := beh.httpStatus
		if status == 0 {
			status = 200
		}
		htmlBody := beh.html
		finalURL := beh.finalURL
		png := beh.png
		beh.mu.Unlock()

		switch msg.Method {
		case "Emulation.setDeviceMetricsOverride":
			beh.mu.Lock()
			w, _ := msg.Params["width"].(float64)
			h, _ := msg.Params["height"].(float64)
			beh.viewportSeen = strings.TrimSpace(json.Number(string(bytes.TrimSpace([]byte(
				strings.TrimRight(strings.TrimRight(
					func() string {
						b, _ := json.Marshal([]int{int(w), int(h)})
						return string(b)
					}(), "]"), "["),
			)))).String())
			beh.mu.Unlock()
			sendText(map[string]any{"id": msg.ID, "result": map[string]any{}})
		case "Page.navigate":
			sendText(map[string]any{"id": msg.ID, "result": map[string]any{"frameId": "F1"}})
			sendText(map[string]any{
				"method": "Network.responseReceived",
				"params": map[string]any{
					"frameId": "F1",
					"type":    "Document",
					"response": map[string]any{
						"url":      finalURL,
						"status":   status,
						"mimeType": "text/html",
					},
				},
			})
			sendText(map[string]any{"method": "Page.loadEventFired", "params": map[string]any{"timestamp": 1.0}})
		case "Runtime.evaluate":
			expr, _ := msg.Params["expression"].(string)
			switch {
			case strings.Contains(expr, "querySelector"):
				beh.mu.Lock()
				beh.selectorPolls++
				ready := beh.selectorPolls >= beh.selectorReadyAt
				beh.mu.Unlock()
				sendText(map[string]any{"id": msg.ID, "result": map[string]any{"result": map[string]any{"value": ready}}})
			case strings.Contains(expr, "location.href"):
				sendText(map[string]any{"id": msg.ID, "result": map[string]any{"result": map[string]any{"value": finalURL}}})
			default:
				sendText(map[string]any{"id": msg.ID, "result": map[string]any{"result": map[string]any{"value": htmlBody}}})
			}
		case "Page.captureScreenshot":
			beh.mu.Lock()
			if v, ok := msg.Params["captureBeyondViewport"].(bool); ok && v {
				beh.fullPageSeen = true
			}
			beh.mu.Unlock()
			sendText(map[string]any{"id": msg.ID, "result": map[string]any{"data": base64.StdEncoding.EncodeToString(png)}})
		default:
			sendText(map[string]any{"id": msg.ID, "result": map[string]any{}})
		}
	}
}

func TestCDPDriverScreenshotPackageSelectorAndErrors(t *testing.T) {
	t.Setenv("TIDED_ALLOW_LOOPBACK", "1")

	t.Run("standalone PNG screenshot with full page and viewport", func(t *testing.T) {
		beh := &mockCDPBehavior{
			httpStatus: 200,
			finalURL:   "http://127.0.0.1:9999/dashboard",
			png:        samplePNG,
		}
		wsURL := startMockCDPServer(t, beh)
		t.Setenv("TIDED_CDP_URL", wsURL)
		t.Setenv("TIDED_FULL_PAGE", "1")
		t.Setenv("TIDED_VIEWPORT", "1280,720")

		resp := handleRequest(context.Background(), WorkerRequest{
			Source:       "http://127.0.0.1:9999/dashboard",
			Shape:        "page",
			Driver:       "cdp",
			Capture:      "screenshot",
			RenderWaitMS: 20,
		})
		if resp.Error != "" {
			t.Fatalf("unexpected error: %s", resp.Error)
		}
		if len(resp.Files) != 2 || resp.Files[0].Path != "index" || resp.Files[1].Path != "screenshot.png" {
			t.Fatalf("unexpected files: %+v", resp.Files)
		}
		if !bytes.Equal(resp.Files[1].Content, samplePNG) {
			t.Fatalf("screenshot bytes mismatch")
		}
		var man screenshotManifest
		if err := json.Unmarshal(resp.Files[0].Content, &man); err != nil {
			t.Fatalf("unmarshal manifest: %v", err)
		}
		if man.Schema != captureScreenshotSchema || !man.FullPage || man.Viewport != "1280,720" || man.Driver != "cdp" {
			t.Fatalf("manifest mismatch: %+v", man)
		}
		beh.mu.Lock()
		defer beh.mu.Unlock()
		if !beh.fullPageSeen {
			t.Fatalf("expected captureBeyondViewport=true on CDP Page.captureScreenshot")
		}
	})

	t.Run("package with DOM + PNG screenshot + CSS selector wait", func(t *testing.T) {
		beh := &mockCDPBehavior{
			httpStatus:      200,
			finalURL:        "http://127.0.0.1:9999/app",
			html:            "<html><body><main id=\"ready\"><h1>Rendered Quote</h1><p>542.10</p></main></body></html>",
			png:             samplePNG,
			selectorReadyAt: 2,
		}
		wsURL := startMockCDPServer(t, beh)
		t.Setenv("TIDED_CDP_URL", wsURL)
		t.Setenv("TIDED_WAIT_SELECTOR", "#ready")
		t.Setenv("TIDED_FULL_PAGE", "")

		resp := handleRequest(context.Background(), WorkerRequest{
			Source:       "http://127.0.0.1:9999/app",
			Shape:        "page",
			Driver:       "cdp",
			Capture:      "package",
			Tools:        []string{"screenshot"},
			RenderWaitMS: 500,
		})
		if resp.Error != "" {
			t.Fatalf("unexpected error: %s", resp.Error)
		}
		paths := map[string]WorkerFile{}
		for _, f := range resp.Files {
			paths[f.Path] = f
		}
		for _, want := range []string{"index", "raw.html", "text.txt", "screenshot.png"} {
			if _, ok := paths[want]; !ok {
				t.Fatalf("missing package file %q (have %+v)", want, paths)
			}
		}
		if !strings.Contains(string(paths["text.txt"].Content), "Rendered Quote") {
			t.Fatalf("text.txt missing rendered content: %q", paths["text.txt"].Content)
		}
		var pm packageManifest
		if err := json.Unmarshal(paths["index"].Content, &pm); err != nil {
			t.Fatalf("unmarshal package manifest: %v", err)
		}
		if pm.HTTPStatus != 200 || !pm.Features.ScreenshotCaptured || pm.Schema != capturePackageSchema {
			t.Fatalf("package manifest mismatch: %+v", pm)
		}
		beh.mu.Lock()
		polls := beh.selectorPolls
		beh.mu.Unlock()
		if polls < 2 {
			t.Fatalf("expected at least 2 selector polls, got %d", polls)
		}
	})

	t.Run("HTTP 404 fails closed via Network.responseReceived", func(t *testing.T) {
		beh := &mockCDPBehavior{
			httpStatus: 404,
			finalURL:   "http://127.0.0.1:9999/missing",
			html:       "<html><body>Not Found</body></html>",
		}
		wsURL := startMockCDPServer(t, beh)
		t.Setenv("TIDED_CDP_URL", wsURL)

		resp := handleRequest(context.Background(), WorkerRequest{
			Source: "http://127.0.0.1:9999/missing",
			Shape:  "page",
			Driver: "cdp",
		})
		if !strings.Contains(resp.Error, "HTTP 404") {
			t.Fatalf("expected HTTP 404 fail-closed error, got %q", resp.Error)
		}
		if resp.Status != 404 || len(resp.Files) != 0 {
			t.Fatalf("a refused page has to report its status as data and no file: status %d, %d files", resp.Status, len(resp.Files))
		}
	})

	t.Run("a loaded page reports the status the browser saw", func(t *testing.T) {
		beh := &mockCDPBehavior{
			httpStatus: 200,
			finalURL:   "http://127.0.0.1:9999/page",
			html:       "<html><body><p>Served page text.</p></body></html>",
			png:        samplePNG,
		}
		wsURL := startMockCDPServer(t, beh)
		t.Setenv("TIDED_CDP_URL", wsURL)
		for _, capture := range []string{"snapshot", "package", "screenshot"} {
			resp := handleRequest(context.Background(), WorkerRequest{Source: "http://127.0.0.1:9999/page", Shape: "page", Driver: "cdp", Capture: capture})
			if resp.Error != "" || resp.Status != 200 {
				t.Fatalf("capture %s: status %d, error %q", capture, resp.Status, resp.Error)
			}
			wire, err := json.Marshal(resp)
			if err != nil || !strings.Contains(string(wire), `"status":200`) {
				t.Fatalf("capture %s: the status is not on the wire: %s", capture, wire)
			}
		}
	})

	t.Run("max_bytes ceiling enforced on PNG and DOM", func(t *testing.T) {
		beh := &mockCDPBehavior{
			httpStatus: 200,
			finalURL:   "http://127.0.0.1:9999/big",
			png:        samplePNG,
		}
		wsURL := startMockCDPServer(t, beh)
		t.Setenv("TIDED_CDP_URL", wsURL)

		resp := handleRequest(context.Background(), WorkerRequest{
			Source:   "http://127.0.0.1:9999/big",
			Shape:    "page",
			Capture:  "screenshot",
			MaxBytes: 10,
		})
		if !strings.Contains(resp.Error, "bytes_per_fetch") {
			t.Fatalf("expected bytes_per_fetch ceiling error, got %q", resp.Error)
		}
	})
}

func TestCDPDriverSSRFBlocking(t *testing.T) {
	t.Setenv("TIDED_ALLOW_LOOPBACK", "")
	for _, bad := range []string{
		"http://127.0.0.1:8080/",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"http://localhost/secret",
		"file:///etc/passwd",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		resp := handleRequest(ctx, WorkerRequest{Source: bad, Shape: "page"})
		cancel()
		if resp.Error == "" {
			t.Fatalf("expected SSRF block for %q, got success", bad)
		}
	}
}
