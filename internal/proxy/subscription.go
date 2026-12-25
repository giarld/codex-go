package proxy

import (
	"bytes"
	"mime"
	"net/http"
	"strings"
)

// Observe a copy of the bytes the reverse proxy writes. Never rewrite the
// official response, wait for a whole event before forwarding, or impose an
// observation limit on the actual response. Unwrap preserves SSE flushing.
type subscriptionWriter struct {
	http.ResponseWriter
	m                      *measurement
	stream, skip, nonblank bool
	buf                    []byte
	imageString            int // Bytes since opening quote, including it. Zero outside strings.
	escaped                bool
}

func (w *subscriptionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *subscriptionWriter) WriteHeader(status int) {
	if status >= 200 {
		w.m.failed = status >= 300
		encoding := w.Header().Get("Content-Encoding")
		w.skip = w.m.failed || (encoding != "" && !strings.EqualFold(encoding, "identity"))
		kind, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
		w.stream = !w.skip && kind == "text/event-stream"
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *subscriptionWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if w.stream {
		w.feed(p[:n])
	} else if !w.skip {
		if len(w.buf)+n <= maxBody {
			w.buf = append(w.buf, p[:n]...)
		} else {
			w.buf, w.skip = nil, true
		}
	}
	return n, err
}

func (w *subscriptionWriter) complete() {
	if w.stream {
		w.event()
	} else {
		w.m.success = !w.m.failed
		if !w.skip {
			w.m.observe(w.buf, false)
		}
	}
}

// Image data can precede both type and usage and can dwarf the event limit.
// Shorten long JSON strings only in the observation buffer. Retain delimiters
// and track escapes across writes so the ordinary event parser still checks
// the whole envelope, including errors and partial images.
func (w *subscriptionWriter) imageChunk(p []byte) {
	const keep = 256
	for _, b := range p {
		switch {
		case b == '\n':
			// SSE line boundaries cannot occur inside a JSON string.
			w.imageString, w.escaped = 0, false
		case w.imageString == 0:
			if b == '"' {
				w.imageString = 1
			}
		case b == '"' && !w.escaped:
			w.imageString = 0
		default:
			w.escaped = b == '\\' && !w.escaped
			if w.imageString > keep {
				if w.imageString == keep+1 {
					w.buf = append(w.buf[:len(w.buf)-keep], "..."...)
					w.imageString++
				}
				continue
			}
			w.imageString++
		}
		if len(w.buf) == maxEvent {
			w.buf, w.skip = nil, true
			return
		}
		w.buf = append(w.buf, b)
	}
}

// A write can split a CRLF or contain multiple events. Drop only the
// oversized event from observation and resume at the next blank line.
func (w *subscriptionWriter) feed(p []byte) {
	for len(p) > 0 {
		line, rest, end := bytes.Cut(p, []byte{'\n'})
		if len(bytes.TrimRight(line, "\r")) > 0 {
			w.nonblank = true
		}
		if !w.skip {
			chunk := p[:len(p)-len(rest)]
			if w.m.image {
				w.imageChunk(chunk)
			} else if len(w.buf)+len(chunk) > maxEvent {
				w.buf, w.skip = nil, true
			} else {
				w.buf = append(w.buf, chunk...)
			}
		}
		if end {
			if !w.nonblank {
				w.event()
			}
			w.nonblank = false
		}
		p = rest
	}
}

func (w *subscriptionWriter) event() {
	if !w.skip && hasStats(w.buf) {
		data, _ := eventData(w.buf)
		w.m.observe(data, true)
	}
	w.buf, w.skip = w.buf[:0], false
	w.imageString, w.escaped = 0, false
}
