package gateway

import (
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	modelRequestBodyBytes = 16 << 20
	maxGzipExpansionRatio = 100
	gzipRatioFloorBytes   = 64 << 10
	gzipReadStepBytes     = 32 << 10
)

type contentEncodingKind uint8

const (
	contentEncodingNone contentEncodingKind = iota
	contentEncodingIdentity
	contentEncodingGzip
	contentEncodingUnsupported
)

func parseContentEncoding(h http.Header) contentEncodingKind {
	values := h.Values("Content-Encoding")
	if len(values) == 0 {
		return contentEncodingNone
	}
	var tokens []string
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.ToLower(strings.TrimSpace(part))
			if tok == "" {
				return contentEncodingUnsupported
			}
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) != 1 {
		return contentEncodingUnsupported
	}
	switch tokens[0] {
	case "identity":
		return contentEncodingIdentity
	case "gzip", "x-gzip":
		return contentEncodingGzip
	default:
		return contentEncodingUnsupported
	}
}

type countingReader struct {
	r           io.Reader
	n           int64
	maxBytesErr error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
	}
	if err != nil && c.maxBytesErr == nil && isMaxBytesError(err) {
		c.maxBytesErr = err
	}
	return n, err
}

type gzipBodyReader struct {
	raw       io.ReadCloser
	cr        *countingReader
	gz        *gzip.Reader
	limit     int64
	decoded   int64
	stickyErr error
	closed    bool
}

func (b *gzipBodyReader) Read(p []byte) (int, error) {
	if b.stickyErr != nil {
		return 0, b.stickyErr
	}
	if b.closed {
		return 0, http.ErrBodyReadAfterClose
	}
	if b.gz == nil {
		zr, err := gzip.NewReader(b.cr)
		if err != nil {
			if b.cr.maxBytesErr != nil {
				b.stickyErr = b.cr.maxBytesErr
			} else if errors.Is(err, io.EOF) {
				b.stickyErr = gzip.ErrHeader
			} else {
				b.stickyErr = err
			}
			return 0, b.stickyErr
		}
		b.gz = zr
	}
	if len(p) > gzipReadStepBytes {
		p = p[:gzipReadStepBytes]
	}
	n, err := b.gz.Read(p)
	if b.cr.maxBytesErr != nil {
		b.stickyErr = b.cr.maxBytesErr
		return 0, b.stickyErr
	}
	if n > 0 {
		b.decoded += int64(n)
		// Allow byte limit+1 through so an outer http.MaxBytesReader enforces
		// the cap consistently while still bounding direct callers.
		if b.decoded > b.limit+1 || (b.decoded > gzipRatioFloorBytes && (b.decoded+maxGzipExpansionRatio-1)/maxGzipExpansionRatio > b.cr.n) {
			b.stickyErr = &http.MaxBytesError{Limit: b.limit}
			return 0, b.stickyErr
		}
	}
	if err != nil && err != io.EOF {
		b.stickyErr = err
		return 0, b.stickyErr
	}
	return n, err
}

func (b *gzipBodyReader) Close() error {
	if b.closed {
		return nil
	}
	b.closed = true
	var gzErr error
	if b.gz != nil {
		gzErr = b.gz.Close()
	}
	rawErr := b.raw.Close()
	if gzErr != nil {
		return gzErr
	}
	return rawErr
}

// withModelGzip accepts bounded Content-Encoding: gzip (or x-gzip) on POST
// model requests while keeping outer wire metering and MaxBytesReader intact.
func (g *Gateway) withModelGzip(limit int64, anthropic bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next(w, r)
			return
		}
		switch parseContentEncoding(r.Header) {
		case contentEncodingNone, contentEncodingIdentity:
			next(w, r)
			return
		case contentEncodingUnsupported:
			w.Header().Set("Accept-Encoding", "gzip")
			writeActionableError(w, http.StatusUnsupportedMediaType, "unsupported_content_encoding", "invalid_request_error", anthropic, nil)
			return
		case contentEncodingGzip:
			decodedLimit := limit
			if g != nil && g.PublicDemo != nil && decodedLimit > publicDemoBodyBytes {
				decodedLimit = publicDemoBodyBytes
			}
			rawBody := r.Body
			if rawBody == nil {
				rawBody = http.NoBody
			}
			gzBody := &gzipBodyReader{
				raw:   rawBody,
				cr:    &countingReader{r: rawBody},
				limit: decodedLimit,
			}
			req := *r
			req.Header = r.Header.Clone()
			req.Header.Del("Content-Encoding")
			req.ContentLength = -1
			req.Body = http.MaxBytesReader(w, gzBody, decodedLimit)
			defer func() { _ = req.Body.Close() }()
			next(w, &req)
		}
	}
}
