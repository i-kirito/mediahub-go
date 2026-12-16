package web

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipResponseWriterPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

// ResponseCompressionMiddleware enables gzip for compressible text and JSON
// responses when the client advertises support. Binary assets, range requests,
// streaming endpoints, HEAD requests, and already-encoded responses are left
// untouched.
func ResponseCompressionMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead || r.Header.Get("Range") != "" ||
				r.Header.Get("Upgrade") != "" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
				next.ServeHTTP(w, r)
				return
			}
			cw := &gzipResponseWriter{
				ResponseWriter: w,
				request:        r,
				status:         http.StatusOK,
			}
			defer cw.finish()
			next.ServeHTTP(cw, r)
		})
	}
}

func acceptsGzip(header string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	wildcard := false
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		q := 1.0
		for _, rawParam := range fields[1:] {
			param := strings.TrimSpace(rawParam)
			if len(param) < 2 || strings.ToLower(param[:2]) != "q=" {
				continue
			}
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil {
				q = parsed
			}
		}
		switch name {
		case "gzip":
			return q > 0
		case "*":
			wildcard = q > 0
		}
	}
	return wildcard
}

type gzipResponseWriter struct {
	http.ResponseWriter
	request   *http.Request
	status    int
	statusSet bool
	committed bool
	gzip      *gzip.Writer
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.statusSet || w.committed {
		return
	}
	w.status = code
	w.statusSet = true
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.committed {
		if !w.statusSet {
			w.status = http.StatusOK
			w.statusSet = true
		}
		if len(p) == 0 {
			w.commit(false, nil)
			return 0, nil
		}
		w.commit(w.shouldGzip(p), p)
	}
	if w.gzip != nil {
		return w.gzip.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if !w.committed {
		if !w.statusSet {
			w.status = http.StatusOK
			w.statusSet = true
		}
		w.commit(w.shouldGzip(nil), nil)
	}
	if w.gzip != nil {
		_ = w.gzip.Flush()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) shouldGzip(sample []byte) bool {
	if w.request.Header.Get("Range") != "" {
		return false
	}
	if w.status < 200 || w.status == http.StatusNoContent || w.status == http.StatusNotModified {
		return false
	}
	header := w.Header()
	if strings.TrimSpace(header.Get("Content-Encoding")) != "" {
		return false
	}
	contentType := header.Get("Content-Type")
	if contentType == "" && len(sample) > 0 {
		contentType = http.DetectContentType(sample)
		header.Set("Content-Type", contentType)
	}
	return isCompressibleContentType(contentType)
}

func (w *gzipResponseWriter) commit(compress bool, sample []byte) {
	if w.committed {
		return
	}
	header := w.Header()
	if compress && header.Get("Content-Type") == "" && len(sample) > 0 {
		header.Set("Content-Type", http.DetectContentType(sample))
	}
	if compress {
		header.Del("Content-Length")
		header.Set("Content-Encoding", "gzip")
		addVaryAcceptEncoding(header)
	}
	w.committed = true
	w.ResponseWriter.WriteHeader(w.status)
	if compress {
		gz := gzipResponseWriterPool.Get().(*gzip.Writer)
		gz.Reset(w.ResponseWriter)
		w.gzip = gz
	}
}

func (w *gzipResponseWriter) finish() {
	if !w.committed {
		w.commit(false, nil)
	}
	if w.gzip != nil {
		_ = w.gzip.Close()
		gzipResponseWriterPool.Put(w.gzip)
		w.gzip = nil
	}
}

func isCompressibleContentType(raw string) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(raw, ";")[0])
	}
	mediaType = strings.ToLower(mediaType)
	if mediaType == "" || mediaType == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json",
		"application/javascript",
		"application/x-javascript",
		"application/xml",
		"application/x-ndjson",
		"image/svg+xml":
		return true
	default:
		return false
	}
}

func addVaryAcceptEncoding(header http.Header) {
	for _, value := range header.Values("Vary") {
		for _, item := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(item), "Accept-Encoding") {
				return
			}
		}
	}
	header.Add("Vary", "Accept-Encoding")
}
