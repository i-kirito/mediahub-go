package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponseCompressionMiddlewareGzipJSONAndJavaScript(t *testing.T) {
	body := strings.Repeat(`{"status":"success","message":"公共网络首页加载优化"}`, 80)
	h := ResponseCompressionMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.9")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length should be cleared for gzip response, got %q", got)
	}
	if !strings.Contains(strings.ToLower(rec.Header().Get("Vary")), "accept-encoding") {
		t.Fatalf("Vary must include Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if string(decoded) != body {
		t.Fatalf("decoded body mismatch: got %d bytes, want %d", len(decoded), len(body))
	}

	jsBody := strings.Repeat("function fetchDashboard(){return fetch('/api/dashboard/init')}\n", 64)
	jsHandler := ResponseCompressionMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(jsBody))
	}))
	recJS := httptest.NewRecorder()
	jsHandler.ServeHTTP(recJS, req)
	if recJS.Header().Get("Content-Encoding") != "gzip" || recJS.Body.Len() >= len(jsBody) {
		t.Fatalf("expected compressed JS, encoding=%q encoded=%d raw=%d", recJS.Header().Get("Content-Encoding"), recJS.Body.Len(), len(jsBody))
	}
}

func TestResponseCompressionMiddlewareSkipsUnsafeResponses(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	h := ResponseCompressionMiddleware()(next)

	cases := []struct {
		name           string
		method         string
		acceptEncoding string
		rangeHeader    string
		upgrade        string
		wantEncoding   string
	}{
		{name: "no accept encoding", method: http.MethodGet},
		{name: "gzip q zero", method: http.MethodGet, acceptEncoding: "gzip;q=0"},
		{name: "HEAD", method: http.MethodHead, acceptEncoding: "gzip"},
		{name: "range", method: http.MethodGet, acceptEncoding: "gzip", rangeHeader: "bytes=0-10"},
		{name: "upgrade", method: http.MethodGet, acceptEncoding: "gzip", upgrade: "websocket"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/test", nil)
			if tc.acceptEncoding != "" {
				req.Header.Set("Accept-Encoding", tc.acceptEncoding)
			}
			if tc.rangeHeader != "" {
				req.Header.Set("Range", tc.rangeHeader)
			}
			if tc.upgrade != "" {
				req.Header.Set("Upgrade", tc.upgrade)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding"); got != tc.wantEncoding {
				t.Fatalf("Content-Encoding=%q, want %q", got, tc.wantEncoding)
			}
		})
	}
}

func TestResponseCompressionMiddlewareSkipsBinaryAndExistingEncoding(t *testing.T) {
	pngBody := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	h := ResponseCompressionMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBody)
	}))
	req := httptest.NewRequest(http.MethodGet, "/static/logo.png", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), pngBody) {
		t.Fatalf("binary response was modified: encoding=%q body=%v", rec.Header().Get("Content-Encoding"), rec.Body.Bytes())
	}

	preEncoded := []byte("already-compressed")
	h2 := ResponseCompressionMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(preEncoded)
	}))
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, req)
	if rec2.Header().Get("Content-Encoding") != "br" || !bytes.Equal(rec2.Body.Bytes(), preEncoded) {
		t.Fatalf("pre-encoded response was modified: encoding=%q body=%v", rec2.Header().Get("Content-Encoding"), rec2.Body.Bytes())
	}
}

func TestResponseCompressionMiddlewareFlushStreaming(t *testing.T) {
	h := ResponseCompressionMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: hello\n\n"))
		w.(http.Flusher).Flush()
	}))
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE response must not be compressed, got %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Body.String() != "data: hello\n\n" {
		t.Fatalf("SSE body changed: %q", rec.Body.String())
	}
}
