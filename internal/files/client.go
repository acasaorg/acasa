package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxErrorBodyBytes      = 8 << 10
	maxHealthBodyBytes     = 4 << 10
	maxListBodyBytes       = 64 << 20
	maxThumbBodyBytes      = 8 << 20
	maxThumbWidth          = 10_000
	maxDrainBytes          = 4 << 10
	maxRangeErrBodyBytes   = 4 << 10
	defaultDialTimeout     = 5 * time.Second
	defaultHeaderWait      = 30 * time.Second
	defaultMetadataTimeout = 30 * time.Second
	defaultThumbTimeout    = 60 * time.Second
	sandboxCSP             = "default-src 'none'; sandbox"
	pdfInlineCSP           = "default-src 'none'; object-src 'self'; frame-ancestors 'none'"
)

// ErrWorkerUnavailable is returned when acasa-filed's Unix socket cannot be
// reached or the worker exited before answering. Unlike refusal *Error values,
// ErrWorkerUnavailable does NOT guarantee that nothing changed on disk.
var ErrWorkerUnavailable = errors.New("files: worker unavailable")

// ClientOption configures optional Client settings such as SO_PEERCRED UID verification.
type ClientOption func(*clientConfig)

type clientConfig struct {
	expectedPeerUIDs []uint32
}

// WithExpectedPeerUIDs requires the Unix socket listener to run as one of the
// given Linux UIDs (verified via SO_PEERCRED on every dial, e.g. the user's UID
// plus 0 for systemd socket activation).
func WithExpectedPeerUIDs(uids ...uint32) ClientOption {
	return func(cfg *clientConfig) {
		cfg.expectedPeerUIDs = append([]uint32(nil), uids...)
	}
}

// Client talks to one person's acasa-filed over its Unix socket.
type Client struct {
	transport *http.Transport
	http      *http.Client
}

// NewClient constructs a Client bound exclusively to a filesystem Unix socket at socketPath.
func NewClient(socketPath string, opts ...ClientOption) (*Client, error) {
	if err := validateSocketPath(socketPath); err != nil {
		return nil, err
	}
	var cfg clientConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	allowedUIDs := cfg.expectedPeerUIDs

	dialer := &net.Dialer{Timeout: defaultDialTimeout}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, "unix", socketPath)
			if err != nil {
				return nil, err
			}
			if len(allowedUIDs) > 0 {
				if err := verifyPeerUID(conn, allowedUIDs); err != nil {
					_ = conn.Close()
					return nil, err
				}
			}
			return conn, nil
		},
		DisableCompression:    true, // preserve Range, Content-Length, and ETag verbatim
		ResponseHeaderTimeout: defaultHeaderWait,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Client{
		transport: tr,
		http: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Close closes idle connections to the worker.
func (c *Client) Close() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// Health checks GET /health on the worker and returns its reported version.
func (c *Client) Health(ctx context.Context) (string, error) {
	ctx, cancel := withDefaultTimeout(ctx, defaultMetadataTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://acasa-filed/health", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", classifyTransportErr(ctx, err)
	}
	defer func() { drainBody(resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", decodeWorkerError(ctx, resp)
	}
	var out struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHealthBodyBytes)).Decode(&out); err != nil {
		return "", fmt.Errorf("files: decode worker health: %w", err)
	}
	if out.Status != "ok" {
		return "", ErrWorkerUnavailable
	}
	return out.Version, nil
}

// List calls GET /files/list?path=... on the worker, streaming the JSON entries
// array directly into []Entry while capping both bytes and entry count against
// JSON amplification DoS.
func (c *Client) List(ctx context.Context, folder string) ([]Entry, bool, error) {
	ctx, cancel := withDefaultTimeout(ctx, defaultMetadataTimeout)
	defer cancel()

	q := url.Values{"path": {folder}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://acasa-filed/files/list?"+q.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, classifyTransportErr(ctx, err)
	}
	defer func() { drainBody(resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false, decodeWorkerError(ctx, resp)
	}
	return decodeListingBounded(io.LimitReader(resp.Body, maxListBodyBytes))
}

// MakeFolder calls POST /files/folders on the worker.
func (c *Client) MakeFolder(ctx context.Context, folder string) error {
	return c.postNoContent(ctx, "/files/folders", map[string]string{"path": folder})
}

// Move calls POST /files/move on the worker.
func (c *Client) Move(ctx context.Context, from, to string) error {
	return c.postNoContent(ctx, "/files/move", map[string]string{"from": from, "to": to})
}

func (c *Client) postNoContent(ctx context.Context, endpoint string, payload any) error {
	ctx, cancel := withDefaultTimeout(ctx, defaultMetadataTimeout)
	defer cancel()

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://acasa-filed"+endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return classifyTransportErr(ctx, err)
	}
	defer func() { drainBody(resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return decodeWorkerError(ctx, resp)
}

var allowedContentReqHeaders = []string{
	"Range",
	"If-Range",
	"If-None-Match",
	"If-Match",
}

var safeInlineMediaTypes = func() map[string]bool {
	m := make(map[string]bool, len(shown)+1)
	for _, ct := range shown {
		if mt, _, err := mime.ParseMediaType(ct); err == nil {
			m[mt] = true
		}
	}
	m["application/octet-stream"] = true
	return m
}()

// StreamContent streams GET/HEAD /files/content from the worker directly to w,
// forwarding only an explicit allow-list of Range/ETag headers to the worker
// and enforcing content-safety headers (nosniff, CORP, Content-Type allow-list,
// attachment enforcement, and sandbox CSP) at the client boundary so even a
// compromised worker cannot serve active HTML/SVG on acasa's origin.
//
// started reports whether HTTP response headers have already been written to w.
// When started is true and err != nil, callers must log/abort rather than
// writing an error response onto the committed stream.
func (c *Client) StreamContent(ctx context.Context, w http.ResponseWriter, r *http.Request, filePath string, download bool) (started bool, err error) {
	method := http.MethodGet
	if r != nil && r.Method != "" {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			method = r.Method
		default:
			return false, fmt.Errorf("files: unsupported content method %q", r.Method)
		}
	}
	q := url.Values{"path": {filePath}}
	if download {
		q.Set("download", "1")
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://acasa-filed/files/content?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	if r != nil {
		for _, h := range allowedContentReqHeaders {
			for _, v := range r.Header.Values(h) {
				if v != "" {
					req.Header.Add(h, v)
				}
			}
		}
	}

	resp, err := c.http.Do(req) //nolint:gosec // transport DialContext exclusively dials the validated Unix socket
	if err != nil {
		return false, classifyTransportErr(ctx, err)
	}
	defer func() {
		if !started {
			drainBody(resp.Body)
		}
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK,
		http.StatusPartialContent,
		http.StatusNotModified,
		http.StatusPreconditionFailed,
		http.StatusRequestedRangeNotSatisfiable:
	default:
		return false, decodeWorkerError(ctx, resp)
	}

	applySafeContentHeaders(w.Header(), resp.Header, resp.StatusCode, download)
	started = true
	w.WriteHeader(resp.StatusCode)

	switch resp.StatusCode {
	case http.StatusNotModified, http.StatusPreconditionFailed:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		return true, nil
	case http.StatusRequestedRangeNotSatisfiable:
		_, copyErr := io.Copy(w, io.LimitReader(resp.Body, maxRangeErrBodyBytes))
		if copyErr != nil {
			return true, classifyTransportErr(ctx, copyErr)
		}
		return true, nil
	}
	if method == http.MethodHead {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		return true, nil
	}
	if _, copyErr := io.Copy(w, resp.Body); copyErr != nil {
		return true, classifyTransportErr(ctx, copyErr)
	}
	return true, nil
}

var safeThumbMediaTypes = map[string]bool{
	"image/jpeg": true,
	"image/webp": true,
}

// StreamThumb streams GET/HEAD /files/thumb from the worker directly to w,
// forwarding only If-None-Match and enforcing strict thumbnail media types
// (image/jpeg or image/webp), response size cap, and sandboxed headers so even
// a compromised worker cannot inject active content.
func (c *Client) StreamThumb(ctx context.Context, w http.ResponseWriter, r *http.Request, filePath string, width int) (started bool, err error) {
	ctx, cancel := withDefaultTimeout(ctx, defaultThumbTimeout)
	defer cancel()

	method := http.MethodGet
	if r != nil && r.Method != "" {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			method = r.Method
		default:
			return false, fmt.Errorf("files: unsupported thumb method %q", r.Method)
		}
	}
	if width < 0 || width > maxThumbWidth {
		return false, ErrBadName
	}
	q := url.Values{"path": {filePath}}
	if width > 0 {
		q.Set("w", strconv.Itoa(width))
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://acasa-filed/files/thumb?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	if r != nil {
		for _, v := range r.Header.Values("If-None-Match") {
			if v != "" {
				req.Header.Add("If-None-Match", v)
			}
		}
	}

	resp, err := c.http.Do(req) //nolint:gosec // transport DialContext exclusively dials the validated Unix socket
	if err != nil {
		return false, classifyTransportErr(ctx, err)
	}
	defer func() {
		if !started {
			drainBody(resp.Body)
		}
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusNotModified:
	default:
		return false, decodeWorkerError(ctx, resp)
	}

	if resp.StatusCode == http.StatusNotModified {
		dst := w.Header()
		dst.Set("X-Content-Type-Options", "nosniff")
		dst.Set("Cross-Origin-Resource-Policy", "same-origin")
		dst.Set("Content-Security-Policy", sandboxCSP)
		dst.Set("Cache-Control", "private, no-cache")
		if etag := sanitizeETag(resp.Header.Get("ETag")); etag != "" {
			dst.Set("ETag", etag)
		}
		started = true
		w.WriteHeader(http.StatusNotModified)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		return true, nil
	}

	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !safeThumbMediaTypes[mt] {
		return false, errors.New("files: worker returned unsafe thumbnail content type")
	}
	if resp.ContentLength > maxThumbBodyBytes {
		return false, errors.New("files: worker thumbnail exceeds maximum size")
	}

	var body []byte
	if method != http.MethodHead {
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxThumbBodyBytes+1))
		if err != nil {
			return false, classifyTransportErr(ctx, err)
		}
		if int64(len(body)) > maxThumbBodyBytes {
			return false, errors.New("files: worker thumbnail exceeds maximum size")
		}
	}

	dst := w.Header()
	dst.Set("Content-Type", mt)
	dst.Set("X-Content-Type-Options", "nosniff")
	dst.Set("Cross-Origin-Resource-Policy", "same-origin")
	dst.Set("Content-Security-Policy", sandboxCSP)
	dst.Set("Cache-Control", "private, no-cache")
	if etag := sanitizeETag(resp.Header.Get("ETag")); etag != "" {
		dst.Set("ETag", etag)
	}
	if method != http.MethodHead {
		dst.Set("Content-Length", strconv.Itoa(len(body)))
	} else if resp.ContentLength >= 0 {
		dst.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}

	started = true
	w.WriteHeader(http.StatusOK)
	if method == http.MethodHead {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		return true, nil
	}
	if _, writeErr := w.Write(body); writeErr != nil {
		return true, classifyTransportErr(ctx, writeErr)
	}
	return true, nil
}

func sanitizeETag(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 3 || len(s) > 256 || s[0] != '"' || s[len(s)-1] != '"' {
		return ""
	}
	for i := 1; i < len(s)-1; i++ {
		b := s[i]
		// RFC 9110 etagc: 0x21 or 0x23-0x7E (no quotes, control chars, or spaces), plus exclude commas.
		if b != 0x21 && (b < 0x23 || b > 0x7e) {
			return ""
		}
		if b == ',' {
			return ""
		}
	}
	return s
}

func applySafeContentHeaders(dst, src http.Header, status int, download bool) {
	// Always enforce baseline anti-sniffing and cross-origin isolation headers;
	// never trust the worker to set or weaken them.
	dst.Set("X-Content-Type-Options", "nosniff")
	dst.Set("Cross-Origin-Resource-Policy", "same-origin")
	if cc := src.Get("Cache-Control"); cc != "" {
		dst.Set("Cache-Control", cc)
	} else {
		dst.Set("Cache-Control", "private, no-cache")
	}

	if status == http.StatusRequestedRangeNotSatisfiable {
		dst.Del("Content-Disposition")
		dst.Set("Content-Security-Policy", sandboxCSP)
		if cr := src.Get("Content-Range"); cr != "" {
			dst.Set("Content-Range", cr)
		}
		if ct := src.Get("Content-Type"); ct != "" {
			if mt, _, err := mime.ParseMediaType(ct); err == nil && mt == "text/plain" {
				dst.Set("Content-Type", ct)
			}
		}
		return
	}

	for _, h := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "ETag"} {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}

	if status == http.StatusNotModified || status == http.StatusPreconditionFailed {
		dst.Set("Content-Security-Policy", sandboxCSP)
		return
	}

	rawCT := src.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(rawCT)
	safeCT := false
	if err == nil {
		if safeInlineMediaTypes[mediaType] || (status == http.StatusPartialContent && mediaType == "multipart/byteranges") {
			safeCT = true
		}
	}

	forceAttachment := download || !safeCT || mediaType == "application/octet-stream"
	if safeCT {
		dst.Set("Content-Type", rawCT)
	} else {
		mediaType = "application/octet-stream"
		dst.Set("Content-Type", mediaType)
	}

	rawCD := src.Get("Content-Disposition")
	if forceAttachment {
		dst.Set("Content-Disposition", enforceAttachment(rawCD))
	} else if disp, params, err := mime.ParseMediaType(rawCD); err == nil && (disp == "inline" || disp == "attachment") {
		dst.Set("Content-Disposition", mime.FormatMediaType(disp, params))
	} else {
		dst.Set("Content-Disposition", "attachment")
	}

	if mediaType == "application/pdf" && !forceAttachment {
		// Allow Chrome's embedded PDF viewer while still disallowing scripts,
		// external fetches, and framing (overriding Protect's object-src 'none').
		dst.Set("Content-Security-Policy", pdfInlineCSP)
	} else {
		dst.Set("Content-Security-Policy", sandboxCSP)
	}
}

func enforceAttachment(rawCD string) string {
	if _, params, err := mime.ParseMediaType(rawCD); err == nil {
		if fn := params["filename"]; fn != "" {
			return mime.FormatMediaType("attachment", map[string]string{"filename": fn})
		}
	}
	return "attachment"
}

func decodeListingBounded(r io.Reader) ([]Entry, bool, error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return nil, false, fmt.Errorf("files: decode worker listing: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false, errors.New("files: decode worker listing: expected JSON object")
	}

	var entries []Entry
	var more bool
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false, fmt.Errorf("files: decode worker listing: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false, errors.New("files: decode worker listing: expected string key")
		}
		switch key {
		case "entries":
			arrTok, err := dec.Token()
			if err != nil {
				return nil, false, fmt.Errorf("files: decode worker listing: %w", err)
			}
			if arrTok == nil {
				entries = nil
				continue
			}
			if delim, ok := arrTok.(json.Delim); !ok || delim != '[' {
				return nil, false, errors.New("files: decode worker listing: expected entries array")
			}
			entries = []Entry{}
			for dec.More() {
				if len(entries) >= maxEntries {
					return nil, false, fmt.Errorf("files: decode worker listing: exceeds maximum %d entries", maxEntries)
				}
				var e entry
				if err := dec.Decode(&e); err != nil {
					return nil, false, fmt.Errorf("files: decode worker listing entry: %w", err)
				}
				var changed time.Time
				if e.Changed != 0 {
					changed = time.UnixMilli(e.Changed).UTC()
				}
				entries = append(entries, Entry{
					Name:    e.Name,
					Damaged: e.Damaged,
					Kind:    e.Kind,
					Link:    e.Link,
					Size:    e.Size,
					Changed: changed,
				})
			}
			endArr, err := dec.Token()
			if err != nil {
				return nil, false, fmt.Errorf("files: decode worker listing: %w", err)
			}
			if delim, ok := endArr.(json.Delim); !ok || delim != ']' {
				return nil, false, errors.New("files: decode worker listing: expected end of entries array")
			}
		case "more":
			if err := dec.Decode(&more); err != nil {
				return nil, false, fmt.Errorf("files: decode worker listing more: %w", err)
			}
		default:
			var discard any
			if err := dec.Decode(&discard); err != nil {
				return nil, false, fmt.Errorf("files: decode worker listing field %q: %w", key, err)
			}
		}
	}
	endObj, err := dec.Token()
	if err != nil {
		return nil, false, fmt.Errorf("files: decode worker listing: %w", err)
	}
	if delim, ok := endObj.(json.Delim); !ok || delim != '}' {
		return nil, false, errors.New("files: decode worker listing: expected end of JSON object")
	}
	return entries, more, nil
}

func validateSocketPath(socketPath string) error {
	if socketPath == "" || socketPath != strings.TrimSpace(socketPath) {
		return errors.New("files: worker socket path is required")
	}
	if strings.HasPrefix(socketPath, "@") || strings.ContainsRune(socketPath, 0) {
		return errors.New("files: abstract unix sockets are not allowed")
	}
	if !filepath.IsAbs(socketPath) {
		return errors.New("files: worker socket path must be absolute")
	}
	return nil
}

func verifyPeerUID(conn net.Conn, allowed []uint32) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("files: expected unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if cred == nil || !slices.Contains(allowed, cred.Uid) {
		return fmt.Errorf("files: unexpected worker peer uid")
	}
	return nil
}

var knownErrorCodes = map[string]*Error{
	ErrNotFound.Code:         ErrNotFound,
	ErrParentNotFound.Code:   ErrParentNotFound,
	ErrNotAllowed.Code:       ErrNotAllowed,
	ErrNameTaken.Code:        ErrNameTaken,
	ErrBadName.Code:          ErrBadName,
	ErrOutside.Code:          ErrOutside,
	ErrNotAFolder.Code:       ErrNotAFolder,
	ErrNotAFile.Code:         ErrNotAFile,
	ErrIntoItself.Code:       ErrIntoItself,
	ErrOtherDisk.Code:        ErrOtherDisk,
	ErrBusy.Code:             ErrBusy,
	ErrNotSetUp.Code:         ErrNotSetUp,
	ErrPartlyDeleted.Code:    ErrPartlyDeleted,
	ErrOffsetMismatch.Code:   ErrOffsetMismatch,
	ErrIncompleteUpload.Code: ErrIncompleteUpload,
	ErrUploadPreempted.Code:  ErrUploadPreempted,
	ErrUploadTooLarge.Code:   ErrUploadTooLarge,
	ErrTooManyUploads.Code:   ErrTooManyUploads,
	ErrDiskFull.Code:         ErrDiskFull,
	ErrReadOnly.Code:         ErrReadOnly,
	ErrNotPossible.Code:      ErrNotPossible,
	ErrNoThumbnail.Code:      ErrNoThumbnail,
}

func decodeWorkerError(ctx context.Context, resp *http.Response) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return ErrWorkerUnavailable
	}
	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&body)
	code := body.Code
	if code == "" {
		code = strings.TrimSpace(resp.Header.Get("X-Acasa-Error"))
	}
	if code != "" {
		if known, ok := knownErrorCodes[code]; ok {
			return known
		}
		return fmt.Errorf("files: worker rejected request (%s)", code)
	}
	return fmt.Errorf("files: worker returned status %d", resp.StatusCode)
}

func classifyTransportErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %w", ErrWorkerUnavailable, err)
}

func withDefaultTimeout(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

func drainBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
}
