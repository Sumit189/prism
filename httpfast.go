package main

// Smaller and fewer responses: gzip for what compresses, and ETags so a GET whose answer hasn't changed is a 304.
//
//   - compress (around every route) gzips a response of a compressible type (JSON, text, JavaScript, CSS, SVG) once
//     it passes gzipMin bytes, when the client accepts gzip. A response that already has a Content-Encoding, an event
//     stream, a range request and a HEAD pass through untouched; a stream's Flush sends what is buffered as it is.
//   - writeAPI (the api wrapper's JSON answers) gives a GET's 200 a weak ETag, a hash of the body, with
//     Cache-Control: private, no-cache, so the browser keeps it and asks again every time; a request whose
//     If-None-Match names that ETag gets 304 and no body.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const gzipMin = 1024

var gzipPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression); return w }}

// acceptsGzip: the Accept-Encoding header lists gzip (or *) without q=0.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(part, ";")
		if name = strings.ToLower(strings.TrimSpace(name)); name != "gzip" && name != "*" {
			continue
		}
		if q, ok := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q="); ok {
			if f, err := strconv.ParseFloat(q, 64); err == nil && f == 0 {
				continue
			}
		}
		return true
	}
	return false
}

// compressible: a content type gzip shrinks. Event streams are left alone: they are flushed event by event.
func compressible(ct string) bool {
	ct = strings.ToLower(ct)
	if strings.HasPrefix(ct, "text/event-stream") {
		return false
	}
	return strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/") ||
		strings.HasPrefix(ct, "application/javascript") || strings.HasPrefix(ct, "image/svg+xml")
}

func compress(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if !acceptsGzip(r) || r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			h.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		h.ServeHTTP(gw, r)
	})
}

// gzipWriter holds the first gzipMin bytes, then decides: gzip when the type compresses, as it is otherwise.
type gzipWriter struct {
	http.ResponseWriter
	code    int
	buf     []byte
	decided bool
	gz      *gzip.Writer
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.code == 0 {
		g.code = code
	}
	if code < 200 || code == http.StatusNoContent || code == http.StatusNotModified {
		g.decide(false) // nothing to compress: through at once
	}
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if g.code == 0 {
		g.code = http.StatusOK
	}
	if g.decided {
		if g.gz != nil {
			return g.gz.Write(b)
		}
		return g.ResponseWriter.Write(b)
	}
	g.buf = append(g.buf, b...)
	if len(g.buf) >= gzipMin {
		g.decide(true)
	}
	return len(b), nil
}

// decide sends the header and what is buffered: gzipped when big says the body is large enough and its type and
// encoding allow it.
func (g *gzipWriter) decide(big bool) {
	if g.decided {
		return
	}
	g.decided = true
	hd := g.Header()
	if hd.Get("Content-Type") == "" && len(g.buf) > 0 {
		hd.Set("Content-Type", http.DetectContentType(g.buf))
	}
	if big && hd.Get("Content-Encoding") == "" && compressible(hd.Get("Content-Type")) {
		hd.Set("Content-Encoding", "gzip")
		hd.Del("Content-Length")
		hd.Del("Accept-Ranges")
		if et := hd.Get("ETag"); et != "" && !strings.HasPrefix(et, "W/") { // another representation of the same body
			hd.Set("ETag", "W/"+et)
		}
		g.gz = gzipPool.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
	if g.code == 0 {
		g.code = http.StatusOK
	}
	g.ResponseWriter.WriteHeader(g.code)
	if len(g.buf) > 0 {
		if g.gz != nil {
			g.gz.Write(g.buf)
		} else {
			g.ResponseWriter.Write(g.buf)
		}
	}
	g.buf = nil
}

// Flush sends what there is: a streaming handler (an event stream) is never held back.
func (g *gzipWriter) Flush() {
	g.decide(false)
	if g.gz != nil {
		g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) close() {
	if !g.decided {
		if g.code == 0 && len(g.buf) == 0 {
			return // the handler wrote nothing: net/http sends its 200
		}
		g.decide(false)
	}
	if g.gz != nil {
		g.gz.Close()
		gzipPool.Put(g.gz)
		g.gz = nil
	}
}

// writeAPI writes an api handler's JSON answer; a GET's 200 carries an ETag and may be answered 304.
func writeAPI(w http.ResponseWriter, r *http.Request, code int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		writeJSON(w, 500, map[string]string{"error": "encoding the answer: " + err.Error()})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if code == http.StatusOK && r.Method == http.MethodGet {
		sum := sha256.Sum256(buf.Bytes())
		etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
		h.Set("ETag", etag)
		h.Set("Cache-Control", "private, no-cache")
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

// etagMatches: If-None-Match names etag (weak comparison) or is *.
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}
