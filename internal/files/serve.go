package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// maxRequest is far above two of the longest paths that Linux knows.
const maxRequest = 64 << 10

// listing is the answer about a folder. Only acasad reads it.
type listing struct {
	Entries []entry `json:"entries"`
	More    bool    `json:"more"`
}

type entry struct {
	Name    string `json:"name"`
	Damaged bool   `json:"damaged,omitempty"`
	Kind    Kind   `json:"kind"`
	Link    bool   `json:"link,omitempty"`
	Size    int64  `json:"size"`
	// A number, because a damaged date can be beyond the year 9999, which JSON times can't hold.
	Changed int64 `json:"changed_unix_ms"`
}

type searchResultJSON struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Damaged bool   `json:"damaged,omitempty"`
	Kind    Kind   `json:"kind"`
	Link    bool   `json:"link,omitempty"`
	Size    int64  `json:"size"`
	Changed int64  `json:"changed_unix_ms"`
}

type searchListing struct {
	Results []searchResultJSON `json:"results"`
	More    bool               `json:"more"`
}

type trashItemJSON struct {
	ID           string `json:"id"`
	Subvolume    string `json:"subvolume"`
	OriginalPath string `json:"original_path"`
	Name         string `json:"name"`
	Kind         Kind   `json:"kind"`
	Size         int64  `json:"size"`
	TrashedMs    int64  `json:"trashed_unix_ms"`
	ExpiresMs    int64  `json:"expires_unix_ms"`
	Deleting     bool   `json:"deleting,omitempty"`
}

func toTrashJSON(it TrashItem) trashItemJSON {
	return trashItemJSON{
		ID:           it.ID,
		Subvolume:    it.Subvolume,
		OriginalPath: it.OriginalPath,
		Name:         it.Name,
		Kind:         it.Kind,
		Size:         it.Size,
		TrashedMs:    it.TrashedAt.UnixMilli(),
		ExpiresMs:    it.ExpiresAt.UnixMilli(),
		Deleting:     it.Deleting,
	}
}

// Routes answers acasad. Who asks is already settled: the socket belongs to one person.
func Routes(t *Tree) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /files/list", func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r)
		if !ok {
			return
		}
		entries, more, err := t.List(r.Context(), q.Get("path"))
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable) // nobody waits for it anymore
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		out := listing{Entries: make([]entry, len(entries)), More: more}
		for i, e := range entries {
			out.Entries[i] = entry{e.Name, e.Damaged, e.Kind, e.Link, e.Size, 0}
			if !e.Changed.IsZero() {
				out.Entries[i].Changed = e.Changed.UnixMilli()
			}
		}
		answer(w, http.StatusOK, out)
	})
	mux.HandleFunc("GET /files/search", func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r)
		if !ok {
			return
		}
		if !q.Has("q") {
			answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
			return
		}
		limit := 0
		if q.Has("limit") {
			n, err := strconv.Atoi(q.Get("limit"))
			if err != nil || n <= 0 {
				answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
				return
			}
			limit = n
		}
		results, more, err := t.Search(r.Context(), q.Get("path"), q.Get("q"), limit)
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		out := searchListing{Results: make([]searchResultJSON, len(results)), More: more}
		for i, res := range results {
			out.Results[i] = searchResultJSON{res.Path, res.Name, res.Damaged, res.Kind, res.Link, res.Size, 0}
			if !res.Changed.IsZero() {
				out.Results[i].Changed = res.Changed.UnixMilli()
			}
		}
		answer(w, http.StatusOK, out)
	})
	mux.HandleFunc("GET /files/content", func(w http.ResponseWriter, r *http.Request) { content(t, w, r) })
	mux.HandleFunc("GET /files/thumb", func(w http.ResponseWriter, r *http.Request) { thumb(t, w, r) })
	mux.HandleFunc("POST /files/folders", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Path string `json:"path"`
		}
		if read(w, r, &in) {
			done(w, t.MakeFolder(in.Path))
		}
	})
	mux.HandleFunc("POST /files/move", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if read(w, r, &in) {
			done(w, t.Move(in.From, in.To))
		}
	})
	mux.HandleFunc("POST /files/transfer", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			From         string `json:"from"`
			To           string `json:"to"`
			DeleteSource bool   `json:"delete_source"`
		}
		if !read(w, r, &in) {
			return
		}
		var err error
		if in.DeleteSource {
			err = t.CrossMove(r.Context(), in.From, in.To, nil)
		} else {
			err = t.Copy(r.Context(), in.From, in.To, nil)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, fs.ErrClosed) { // the client left, or the worker stops
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		done(w, err)
	})
	mux.HandleFunc("POST /files/trash", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Path string `json:"path"`
		}
		if !read(w, r, &in) {
			return
		}
		it, err := t.Trash(r.Context(), in.Path)
		if err != nil && r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, http.StatusOK, toTrashJSON(it))
	})
	mux.HandleFunc("GET /files/trash", func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r)
		if !ok {
			return
		}
		items, more, err := t.ListTrash(r.Context(), q.Get("path"))
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		out := struct {
			Items []trashItemJSON `json:"items"`
			More  bool            `json:"more"`
		}{Items: make([]trashItemJSON, len(items)), More: more}
		for i, it := range items {
			out.Items[i] = toTrashJSON(it)
		}
		answer(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /files/trash/restore", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Subvolume string `json:"subvolume"`
			ID        string `json:"id"`
			To        string `json:"to"`
			Rest      bool   `json:"rest"`
		}
		if !read(w, r, &in) {
			return
		}
		err := t.Restore(r.Context(), in.Subvolume, in.ID, in.To, in.Rest)
		if err != nil && r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		done(w, err)
	})
	mux.HandleFunc("POST /files/trash/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Subvolume string `json:"subvolume"`
			ID        string `json:"id"`
		}
		if !read(w, r, &in) {
			return
		}
		err := t.DeleteTrash(r.Context(), in.Subvolume, in.ID)
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		done(w, err)
	})
	mux.HandleFunc("POST /files/trash/purge", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Subvolume string `json:"subvolume"`
		}
		if !read(w, r, &in) {
			return
		}
		n, err := t.PurgeExpiredTrash(r.Context(), in.Subvolume, time.Time{})
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, http.StatusOK, map[string]int{"removed": n})
	})
	registerUploadRoutes(mux, t)
	return mux
}

func registerUploadRoutes(mux *http.ServeMux, t *Tree) {
	handleOptions := func(w http.ResponseWriter, _ *http.Request) {
		setTusHeaders(w)
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("OPTIONS /files/upload", handleOptions)
	mux.HandleFunc("OPTIONS /files/upload/{id}", handleOptions)
	mux.HandleFunc("GET /files/upload", func(w http.ResponseWriter, r *http.Request) {
		open, err := t.ListUploads(r.Context())
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			refuse(w, err)
			return
		}
		type upload struct {
			ID     string `json:"id"`
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			Offset int64  `json:"offset"`
		}
		out := make([]upload, len(open))
		for i, u := range open {
			out[i] = upload{u.ID, u.DestPath, u.Size, u.Offset}
		}
		answer(w, http.StatusOK, map[string][]upload{"uploads": out})
	})
	mux.HandleFunc("POST /files/upload", func(w http.ResponseWriter, r *http.Request) {
		if !requireTusResumable(w, r) {
			return
		}
		setTusHeaders(w)
		size, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Upload-Length")), 10, 64)
		if err != nil || size < 0 {
			answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
			return
		}
		meta, err := parseTusMetadata(r.Header.Values("Upload-Metadata"))
		if err != nil {
			refuse(w, err)
			return
		}
		destPath := meta["path"]
		withUpload := isTusPatchMediaType(r.Header.Get("Content-Type"))
		// I3: If size == 0 without tus patch Content-Type, reject non-empty bodies BEFORE CreateUpload!
		if size == 0 && !withUpload {
			var probe [1]byte
			if n, _ := r.Body.Read(probe[:]); n > 0 {
				refuse(w, ErrUploadTooLarge)
				return
			}
		}

		info, err := t.CreateUpload(r.Context(), destPath, size)
		if err != nil {
			refuse(w, err)
			return
		}
		loc := "/files/upload/" + info.ID
		if withUpload || size == 0 {
			var body io.Reader
			contentLen := int64(0)
			if withUpload {
				body = r.Body
				contentLen = r.ContentLength
			}
			abort := func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()) }
			info, err = t.writeUploadChunk(r.Context(), info.ID, 0, contentLen, body, abort)
			if err != nil {
				if r.Context().Err() != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if info.ID != "" {
					w.Header().Set("Location", loc)
					w.Header().Set("Upload-Offset", strconv.FormatInt(info.Offset, 10))
				}
				refuse(w, err)
				return
			}
		}
		w.Header().Set("Location", loc)
		w.Header().Set("Upload-Offset", strconv.FormatInt(info.Offset, 10))
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("HEAD /files/upload/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireTusResumable(w, r) {
			return
		}
		setTusHeaders(w)
		info, err := t.UploadStatus(r.PathValue("id"))
		if err != nil {
			// I6: HEAD responses must never write a body.
			var e *Error
			if errors.As(err, &e) {
				st, ok := statuses[e]
				if !ok {
					st = http.StatusUnprocessableEntity
				}
				w.WriteHeader(st)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(info.Offset, 10))
		w.Header().Set("Upload-Length", strconv.FormatInt(info.Size, 10))
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("PATCH /files/upload/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireTusResumable(w, r) {
			return
		}
		setTusHeaders(w)
		if !isTusPatchMediaType(r.Header.Get("Content-Type")) {
			answer(w, http.StatusUnsupportedMediaType, map[string]string{"code": "bad_request"})
			return
		}
		offset, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Upload-Offset")), 10, 64)
		if err != nil || offset < 0 {
			answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
			return
		}
		abort := func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()) }
		info, err := t.writeUploadChunk(r.Context(), r.PathValue("id"), offset, r.ContentLength, r.Body, abort)
		if err != nil {
			if r.Context().Err() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if info.ID != "" {
				w.Header().Set("Upload-Offset", strconv.FormatInt(info.Offset, 10))
			}
			refuse(w, err)
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(info.Offset, 10))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /files/upload/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			To      string `json:"to"`
			Replace bool   `json:"replace"`
		}
		if !read(w, r, &in) {
			return
		}
		_, err := t.FinishUpload(r.Context(), r.PathValue("id"), in.To, in.Replace)
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		done(w, err)
	})
	mux.HandleFunc("DELETE /files/upload/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireTusResumable(w, r) {
			return
		}
		setTusHeaders(w)
		err := t.CancelUpload(r.Context(), r.PathValue("id"))
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		done(w, err)
	})
}

// shown are the kinds of files that a browser may open by itself. Everything
// else is only downloaded: an HTML page or an SVG picture could run a script on
// acasa's own address, with the rights of whoever opens it.
var shown = map[string]string{
	".aac": "audio/aac", ".avif": "image/avif", ".flac": "audio/flac", ".gif": "image/gif",
	".heic": "image/heic", ".jpeg": "image/jpeg", ".jpg": "image/jpeg", ".m4a": "audio/mp4",
	".m4v": "video/mp4", ".mkv": "video/x-matroska", ".mov": "video/quicktime", ".mp3": "audio/mpeg",
	".mp4": "video/mp4", ".oga": "audio/ogg", ".ogg": "audio/ogg", ".ogv": "video/ogg",
	".opus": "audio/ogg", ".pdf": "application/pdf", ".png": "image/png",
	".txt": "text/plain; charset=utf-8", ".wav": "audio/wav", ".webm": "video/webm", ".webp": "image/webp",
}

// thumb renders or returns a cached thumbnail for a regular image/video file.
func thumb(t *Tree, w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !q.Has("path") {
		answerErr(w, r, http.StatusBadRequest, "bad_request")
		return
	}
	width := 0
	if q.Has("w") {
		n, err := strconv.Atoi(q.Get("w"))
		if err != nil || n < 1 || n > maxThumbWidth {
			answerErr(w, r, http.StatusBadRequest, "bad_request")
			return
		}
		width = n
	}
	res, err := t.Thumbnail(r.Context(), q.Get("path"), width)
	if r.Context().Err() != nil || errors.Is(err, fs.ErrClosed) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		refuseErr(w, r, err)
		return
	}
	mt, _, err := mime.ParseMediaType(res.ContentType)
	if err != nil || !safeThumbMediaTypes[mt] {
		slog.Error("unexpected thumbnail media type", "content_type", res.ContentType)
		answerErr(w, r, http.StatusInternalServerError, "internal_error")
		return
	}

	etagVal := `"` + res.CacheKey + `"`
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", sandboxCSP)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", etagVal)

	if etagMatches(r.Header.Values("If-None-Match"), etagVal) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", mt)
	h.Set("Content-Length", strconv.Itoa(len(res.Data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(res.Data)
	}
}

// answerErr sends an error code as JSON on non-HEAD requests and in the
// internal X-Acasa-Error header so HEAD callers keep typed *files.Error codes.
func answerErr(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("X-Acasa-Error", code)
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	answer(w, status, map[string]string{"code": code})
}

func refuseErr(w http.ResponseWriter, r *http.Request, err error) {
	var e *Error
	if !errors.As(err, &e) {
		slog.Error("file work failed", "error", err)
		answerErr(w, r, http.StatusInternalServerError, "internal_error")
		return
	}
	status, ok := statuses[e]
	if !ok {
		status = http.StatusUnprocessableEntity
	}
	answerErr(w, r, status, e.Code)
}

// etagMatches implements quote-aware RFC 9110 weak comparison for If-None-Match.
func etagMatches(headers []string, current string) bool {
	for _, h := range headers {
		s := strings.TrimSpace(h)
		for len(s) > 0 {
			if s[0] == ',' || s[0] == ' ' || s[0] == '\t' {
				s = s[1:]
				continue
			}
			if s[0] == '*' {
				rest := strings.TrimLeft(s[1:], " \t")
				if rest == "" || rest[0] == ',' {
					return true
				}
				return false
			}
			s = strings.TrimPrefix(s, "W/")
			if len(s) == 0 || s[0] != '"' {
				return false
			}
			end := strings.IndexByte(s[1:], '"')
			if end < 0 {
				return false
			}
			tag := s[:end+2]
			if tag == current {
				return true
			}
			s = strings.TrimLeft(s[end+2:], " \t")
			if len(s) > 0 {
				if s[0] != ',' {
					return false
				}
				s = s[1:]
			}
		}
	}
	return false
}

// content sends a file, or the part that a player asks for.
func content(t *Tree, w http.ResponseWriter, r *http.Request) {
	q, ok := query(w, r)
	if !ok {
		return
	}
	f, info, err := t.Read(q.Get("path"))
	if err != nil {
		refuse(w, err)
		return
	}
	defer func() { _ = f.Close() }()

	name := path.Base(path.Clean(q.Get("path")))
	kind, ok := shown[strings.ToLower(path.Ext(name))]
	how := "inline"
	if !ok {
		kind, how = "application/octet-stream", "attachment"
	}
	if q.Has("download") {
		how = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", mime.FormatMediaType(how, map[string]string{"filename": name}))
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-cache") // ask again each time, because the rights may have changed
	if kind != "application/pdf" {              // Chrome's viewer doesn't start in a sandbox
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	}
	// Without it, two halves of a download could come from two versions of the file. The
	// date is not sent as another way to compare: a program can set it, and it counts in seconds.
	if tag := etag(info); tag != "" {
		h.Set("ETag", tag)
	}
	http.ServeContent(w, r, name, time.Time{}, f)
}

// settled is far longer than one step of the clock that file systems use, which is up to 10 ms.
const settled = 100 * time.Millisecond

// etag names one version of a file. The kernel changes the last time with every
// change, and nobody can set it back. Two changes within one step of its clock
// have the same time, so a file that has just changed gets no name yet.
func etag(info fs.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || time.Since(time.Unix(st.Ctim.Unix())) < settled {
		return ""
	}
	return fmt.Sprintf(`"%x-%x-%x-%x"`, st.Ino, info.Size(), info.ModTime().UnixNano(), st.Ctim.Nano())
}

// query refuses what can't be read. Go would leave it out, and an answer about
// the top folder would follow instead of one about a folder called "100%".
func query(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !q.Has("path") {
		answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
	}
	return q, err == nil && q.Has("path")
}

func read(w http.ResponseWriter, r *http.Request, in any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	dec.DisallowUnknownFields()
	err := dec.Decode(in)
	if err == nil {
		if _, more := dec.Token(); !errors.Is(more, io.EOF) {
			err = errors.New("something follows the request")
		}
	}
	if err != nil {
		answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
		return false
	}
	return true
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		refuse(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var statuses = map[*Error]int{
	ErrNotFound:         http.StatusNotFound,
	ErrParentNotFound:   http.StatusConflict,
	ErrNotAllowed:       http.StatusForbidden,
	ErrOutside:          http.StatusForbidden,
	ErrReadOnly:         http.StatusForbidden,
	ErrNameTaken:        http.StatusConflict,
	ErrOtherDisk:        http.StatusConflict,
	ErrIntoItself:       http.StatusConflict,
	ErrBusy:             http.StatusConflict,
	ErrNotSetUp:         http.StatusConflict,
	ErrPartlyDeleted:    http.StatusConflict,
	ErrOffsetMismatch:   http.StatusConflict,
	ErrIncompleteUpload: http.StatusConflict,
	ErrUploadPreempted:  http.StatusConflict,
	ErrUploadTooLarge:   http.StatusRequestEntityTooLarge,
	ErrTooManyUploads:   http.StatusTooManyRequests,
	ErrDiskFull:         http.StatusInsufficientStorage,
	ErrNoThumbnail:      http.StatusUnsupportedMediaType,
}

func refuse(w http.ResponseWriter, err error) {
	var e *Error
	if !errors.As(err, &e) {
		slog.Error("file work failed", "error", err)
		answer(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
		return
	}
	status, ok := statuses[e]
	if !ok {
		status = http.StatusUnprocessableEntity
	}
	answer(w, status, map[string]string{"code": e.Code})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
