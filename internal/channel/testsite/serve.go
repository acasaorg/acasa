package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// serve shows the website. While it has a file called "slow", an archive stops
// in the middle. The connection breaks when that file is gone.
func serve(address, folder string) error {
	slow := filepath.Join(folder, "slow")
	isSlow := func() bool { _, err := os.Stat(slow); return err == nil }
	files := http.FileServer(http.Dir(folder))
	srv := http.Server{Addr: address, ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") && isSlow() {
			if info, err := os.Stat(filepath.Join(folder, filepath.FromSlash(filepath.Clean(r.URL.Path)))); err == nil { //nolint:gosec // a tool for developers
				from, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"), 10, 64)
				w = &half{ResponseWriter: w, left: max(0, info.Size()/2-from), wait: func() {
					for isSlow() && r.Context().Err() == nil {
						time.Sleep(50 * time.Millisecond)
					}
				}}
			}
		}
		files.ServeHTTP(w, r)
	})}
	return srv.ListenAndServe()
}

// half sends some bytes, and then nothing.
type half struct {
	http.ResponseWriter
	left int64
	wait func()
}

func (h *half) Write(p []byte) (int, error) {
	n, err := h.ResponseWriter.Write(p[:min(int64(len(p)), h.left)])
	h.left -= int64(n)
	if err != nil || n == len(p) {
		return n, err
	}
	_ = http.NewResponseController(h.ResponseWriter).Flush()
	h.wait()
	panic(http.ErrAbortHandler)
}
