// Throwaway: spike 4. File work for one person, started by systemd as that person's Linux user.
// Every file operation goes through os.Root.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"

	"github.com/tus/tusd/v2/pkg/handler"
	"golang.org/x/sys/unix"
)

// Each person has their own staging folder, also inside a shared folder. Otherwise the first person
// to upload there would own it, and nobody else could use it.
var staging = ".acasa-uploads-" + strconv.Itoa(os.Getuid())

var errTaken = handler.NewError("ERR_NAME_TAKEN", "a file with this name exists", http.StatusConflict)

type store struct {
	root *os.Root
	home string // where the list of this person's uploads lives
}

// staged is what the store remembers about an upload, next to its data.
type staged struct {
	Info  handler.FileInfo
	Stage string // folder of the staged file
}

func device(root *os.Root, name string) (uint64, error) {
	fi, err := root.Stat(name)
	if err != nil {
		return 0, err
	}
	return uint64(fi.Sys().(*syscall.Stat_t).Dev), nil
}

// stageFor finds the top of the subvolume that holds dir. Btrfs gives each one its own device number.
func stageFor(root *os.Root, dir string) (string, error) {
	want, err := device(root, dir)
	if err != nil {
		return "", err
	}
	for dir != "." {
		if d, err := device(root, path.Dir(dir)); err != nil || d != want {
			break
		}
		dir = path.Dir(dir)
	}
	stage := path.Join(dir, staging)
	if err := root.Mkdir(stage, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return stage, nil
}

func target(info handler.FileInfo) (dir, name string, err error) {
	dir, name = path.Clean(info.MetaData["folder"]), info.MetaData["filename"]
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".acasa-") || strings.ContainsAny(name, "/\x00") {
		return "", "", handler.NewError("ERR_NAME", "this name can't be used", http.StatusBadRequest)
	}
	return dir, name, nil
}

func (s store) NewUpload(_ context.Context, info handler.FileInfo) (handler.Upload, error) {
	dir, _, err := target(info)
	if err != nil {
		return nil, err
	}
	stage, err := stageFor(s.root, dir)
	if err != nil {
		return nil, refused(err)
	}
	info.ID = rand.Text() // ours, never the client's
	u := &upload{s, staged{info, stage}}
	f, err := s.root.OpenFile(u.data(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, refused(err)
	}
	_ = f.Close()
	raw, err := json.Marshal(u.staged)
	if err != nil {
		return nil, err
	}
	// The list of uploads lives in the person's own folder, wherever the data is staged.
	if err := s.root.Mkdir(path.Join(s.home, staging), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return u, s.root.WriteFile(path.Join(s.home, staging, info.ID+".json"), raw, 0o600)
}

func (s store) GetUpload(_ context.Context, id string) (handler.Upload, error) {
	if id == "" || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return nil, handler.ErrNotFound
	}
	raw, err := s.root.ReadFile(path.Join(s.home, staging, id+".json"))
	if err != nil {
		return nil, handler.ErrNotFound
	}
	u := &upload{store: s}
	if err := json.Unmarshal(raw, &u.staged); err != nil {
		return nil, err
	}
	fi, err := s.root.Stat(u.data())
	if err != nil {
		return nil, handler.ErrNotFound
	}
	u.Info.Offset = fi.Size()
	return u, nil
}

type upload struct {
	store
	staged
}

func (u *upload) data() string { return path.Join(u.Stage, u.Info.ID+".part") }

func (u *upload) GetInfo(context.Context) (handler.FileInfo, error) { return u.Info, nil }

func (u *upload) GetReader(context.Context) (io.ReadCloser, error) { return u.root.Open(u.data()) }

func (u *upload) WriteChunk(_ context.Context, _ int64, src io.Reader) (int64, error) {
	f, err := u.root.OpenFile(u.data(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, src)
	return n, errors.Join(err, f.Close())
}

// FinishUpload flushes the file, moves it into place without ever replacing one, and flushes the folder.
func (u *upload) FinishUpload(context.Context) error {
	dir, name, err := target(u.Info)
	if err != nil {
		return err
	}
	return u.finishAs(dir, name)
}

func (u *upload) finishAs(dir, name string) error {
	f, err := u.root.Open(u.data())
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	from, err := u.root.Open(u.Stage)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := u.root.Open(dir)
	if err != nil {
		return refused(err)
	}
	defer to.Close()
	// Both folders were opened through os.Root, and both names are single names, so nothing leads outside.
	err = unix.Renameat2(int(from.Fd()), u.Info.ID+".part", int(to.Fd()), name, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return errTaken
	}
	if err != nil {
		return err
	}
	return errors.Join(to.Sync(), u.root.Remove(path.Join(u.home, staging, u.Info.ID+".json")))
}

func refused(err error) error {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return handler.NewError("ERR_FORBIDDEN", "not allowed", http.StatusForbidden)
	case errors.Is(err, fs.ErrNotExist):
		return handler.NewError("ERR_NO_FOLDER", "no such folder", http.StatusNotFound)
	}
	return handler.NewError("ERR_FOLDER", "this folder can't be used", http.StatusBadRequest)
}

func main() {
	if os.Getuid() == 0 {
		log.Fatal("never as root")
	}
	root, err := os.OpenRoot(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	s := store{root, os.Args[2]}
	composer := handler.NewStoreComposer()
	composer.UseCore(s)
	tus, err := handler.NewHandler(handler.Config{BasePath: "/upload/", StoreComposer: composer, DisableDownload: true})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/upload/", http.StripPrefix("/upload/", tus))
	// The person chose "keep both": finish the same upload under another name.
	mux.HandleFunc("POST /finish/{id}", func(w http.ResponseWriter, r *http.Request) {
		up, err := s.GetUpload(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(w, "", http.StatusNotFound)
			return
		}
		u := up.(*upload)
		u.Info.MetaData["filename"] = r.URL.Query().Get("name")
		if err := u.FinishUpload(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
		}
	})
	mux.HandleFunc("GET /files/{path...}", func(w http.ResponseWriter, r *http.Request) {
		f, err := root.Open(path.Clean(r.PathValue("path")))
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, fs.ErrPermission) {
				code = http.StatusForbidden
			} else if errors.Is(err, fs.ErrNotExist) {
				code = http.StatusNotFound
			}
			http.Error(w, err.Error(), code)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			http.Error(w, "not a file", http.StatusBadRequest)
			return
		}
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
	})
	ln, err := net.FileListener(os.NewFile(3, "socket")) // from systemd
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(ln, mux))
}
