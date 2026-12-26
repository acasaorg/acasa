package thumbs

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Somebody who asks right after the first viewer left must get the picture, not the other one's end.
func TestTheNextViewerGetsThePicture(t *testing.T) {
	started, goOn := make(chan struct{}, 2), make(chan struct{})
	g, dir := newGen(t, Config{
		ExtraConfigDecoder: func(string, io.ReadSeeker) (image.Config, error) { return image.Config{Width: 9, Height: 9}, nil },
		ExtraDecoder: func(string, io.ReadSeeker) (image.Image, error) {
			started <- struct{}{}
			<-goOn
			return makeOpaquePNG(9, 9), nil
		},
	})
	put(t, dir, "a.heic", []byte("a"))
	ctx, leave := context.WithCancel(t.Context())
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := g.Get(ctx, "a.heic", 256); first <- err }()
	<-started
	leave()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	go func() { _, err := g.Get(t.Context(), "a.heic", 256); second <- err }()
	select {
	case <-started:
	case err := <-second:
		t.Errorf("the second viewer got %v at once", err)
	case <-time.After(5 * time.Second):
		t.Error("the second viewer waits for work that nobody does any more")
	}
	close(goOn)
	if err := <-second; err != nil {
		t.Errorf("the second viewer got %v", err)
	}
}

func TestAnotherPictureWithTheSameSizeAndDate(t *testing.T) {
	g, dir := newGen(t, Config{})
	raw := jpegWithScans(0xc2, 16, 16, 1)
	put(t, dir, "a.jpg", raw)
	name := filepath.Join(dir, "a.jpg")
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	one, err := g.Get(t.Context(), "a.jpg", 256)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	put(t, dir, "a.jpg", raw)
	if err := os.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	two, err := g.Get(t.Context(), "a.jpg", 256)
	if err != nil || two.FromCache || two.CacheKey == one.CacheKey {
		t.Errorf("the old thumbnail came back (%v)", err)
	}
}

func TestAPictureThatChangesWhileItIsRead(t *testing.T) {
	var name string
	g, dir := newGen(t, Config{
		ExtraConfigDecoder: func(string, io.ReadSeeker) (image.Config, error) { return image.Config{Width: 9, Height: 9}, nil },
		ExtraDecoder: func(string, io.ReadSeeker) (image.Image, error) {
			time.Sleep(20 * time.Millisecond)
			return makeOpaquePNG(9, 9), os.WriteFile(name, []byte("b"), 0o600)
		},
	})
	put(t, dir, "a.heic", []byte("a"))
	name = filepath.Join(dir, "a.heic")
	if _, err := g.Get(t.Context(), "a.heic", 256); err != nil {
		t.Fatal(err)
	}
	if kept, _ := filepath.Glob(g.cacheDir + "/*/*.jpg"); len(kept) != 0 {
		t.Errorf("a thumbnail of two versions was kept: %q", kept)
	}
}

func TestTheCacheHasALimit(t *testing.T) {
	g, _ := newGen(t, Config{MaxCacheBytes: 1000})
	key := func(i int) string { return fmt.Sprintf("%02d%062d", i%3, i) }
	left := filepath.Join(g.cacheDir, "00")
	if err := os.Mkdir(left, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, left, ".cut-off.tmp", make([]byte, 500))
	for i := range 30 {
		if err := g.writeCache(key(i), make([]byte, 100)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond) // so that each has its own date
		kept, err := filepath.Glob(g.cacheDir + "/*/*")
		if err != nil || len(kept) > 10 {
			t.Fatalf("after %d: %d files (%v)", i+1, len(kept), err)
		}
	}
	if _, err := os.Stat(filepath.Join(left, ".cut-off.tmp")); err == nil {
		t.Error("what a killed worker left behind is still there")
	}
	if _, err := os.Stat(filepath.Join(g.cacheDir, key(29)[:2], key(29)+".jpg")); err != nil {
		t.Errorf("the newest one is gone: %v", err)
	}
}
