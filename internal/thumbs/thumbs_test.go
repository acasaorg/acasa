package thumbs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func writePNG(t *testing.T, p string, img image.Image) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func makeOpaquePNG(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255}) //nolint:gosec // modulo 256
		}
	}
	return img
}

func newPrivateDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	return d
}

func TestThumbnailCacheHitQuantizationSymlinksAndFIFORefusal(t *testing.T) {
	srcDir := newPrivateDir(t)
	cacheDir := newPrivateDir(t)
	photoPath := filepath.Join(srcDir, "albums", "holiday.png")
	writePNG(t, photoPath, makeOpaquePNG(800, 600))

	gen, err := NewGenerator(Config{SourceDir: srcDir, CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	defer func() { _ = gen.Close() }()

	ctx := context.Background()
	// Requesting width 200 snaps up to bucket 256 (anti cache-busting DoS).
	res1, err := gen.Get(ctx, "albums/holiday.png", 200)
	if err != nil {
		t.Fatalf("Get(first): %v", err)
	}
	if res1.FromCache || res1.Width != 256 || res1.Height != 192 {
		t.Fatalf("unexpected first result: cached=%v %dx%d", res1.FromCache, res1.Width, res1.Height)
	}
	if _, err := jpeg.Decode(bytes.NewReader(res1.Data)); err != nil {
		t.Fatalf("output is not valid JPEG: %v", err)
	}

	// Requesting 201 hits the exact same 256 bucket cache entry!
	res2, err := gen.Get(ctx, "albums/holiday.png", 201)
	if err != nil {
		t.Fatalf("Get(cached bucket): %v", err)
	}
	if !res2.FromCache || res2.CacheKey != res1.CacheKey || res2.Width != 256 || res2.Height != 192 {
		t.Fatalf("expected quantized cache hit with dimensions, got cached=%v %dx%d", res2.FromCache, res2.Width, res2.Height)
	}

	// Changing mtime invalidates cache key.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(photoPath, future, future); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	res3, err := gen.Get(ctx, "albums/holiday.png", 200)
	if err != nil {
		t.Fatalf("Get(after mtime change): %v", err)
	}
	if res3.FromCache || res3.CacheKey == res1.CacheKey {
		t.Fatalf("expected cache miss after mtime change")
	}

	// Traversal, embedded "..", and trailing "/" MUST be refused.
	for _, badPath := range []string{"../etc/passwd", "albums/../albums/holiday.png", "albums/holiday.png/", "/albums/holiday.png"} {
		if _, err := gen.Get(ctx, badPath, 200); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Get(%q) err = %v, want ErrInvalidPath", badPath, err)
		}
	}

	// BOTH out-of-root symlinks AND relative in-root file/dir symlinks MUST be refused!
	outside := filepath.Join(newPrivateDir(t), "secret.png")
	writePNG(t, outside, makeOpaquePNG(100, 100))
	if err := os.Symlink(outside, filepath.Join(srcDir, "escape.png")); err != nil {
		t.Fatalf("Symlink out: %v", err)
	}
	if err := os.Symlink("albums/holiday.png", filepath.Join(srcDir, "inroot-file.png")); err != nil {
		t.Fatalf("Symlink inroot file: %v", err)
	}
	if err := os.Symlink("albums", filepath.Join(srcDir, "inroot-dir")); err != nil {
		t.Fatalf("Symlink inroot dir: %v", err)
	}
	for _, sym := range []string{"escape.png", "inroot-file.png", "inroot-dir/holiday.png"} {
		if _, err := gen.Get(ctx, sym, 200); !errors.Is(err, ErrNotRegularFile) {
			t.Errorf("Get(symlink %q) err = %v, want ErrNotRegularFile", sym, err)
		}
	}

	// FIFO MUST be refused without blocking!
	fifoPath := filepath.Join(srcDir, "pipe.png")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if _, err := gen.Get(ctx, "pipe.png", 200); !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("Get(FIFO) err = %v, want ErrNotRegularFile", err)
	}
}

func TestTransparentPNGCompositesWhiteAndExifOrientationRotates(t *testing.T) {
	srcDir := newPrivateDir(t)
	cacheDir := newPrivateDir(t)

	// Fully transparent PNG MUST composite to white (not black) in JPEG output!
	trans := image.NewNRGBA(image.Rect(0, 0, 128, 128))
	writePNG(t, filepath.Join(srcDir, "logo.png"), trans)

	// JPEG with EXIF Orientation 6 (rotate 90 CW): 200x100 landscape pixels -> 100x200 portrait!
	var jbuf bytes.Buffer
	if err := jpeg.Encode(&jbuf, makeOpaquePNG(200, 100), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	rawJPEG := injectExifOrientation(jbuf.Bytes(), 6)
	if err := os.WriteFile(filepath.Join(srcDir, "portrait.jpg"), rawJPEG, 0o600); err != nil {
		t.Fatalf("WriteFile(portrait.jpg): %v", err)
	}

	gen, err := NewGenerator(Config{SourceDir: srcDir, CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	defer func() { _ = gen.Close() }()

	resTrans, err := gen.Get(context.Background(), "logo.png", 128)
	if err != nil {
		t.Fatalf("Get(logo.png): %v", err)
	}
	decTrans, err := jpeg.Decode(bytes.NewReader(resTrans.Data))
	if err != nil {
		t.Fatalf("decode logo thumb: %v", err)
	}
	r, g, b, _ := decTrans.At(64, 64).RGBA()
	if r < 0xf000 || g < 0xf000 || b < 0xf000 {
		t.Fatalf("transparent PNG pixel = (%d,%d,%d), want white (~65535)", r, g, b)
	}

	resPort, err := gen.Get(context.Background(), "portrait.jpg", 256)
	if err != nil {
		t.Fatalf("Get(portrait.jpg): %v", err)
	}
	if resPort.Width != 100 || resPort.Height != 200 {
		t.Fatalf("EXIF orientation 6 thumb = %dx%d, want 100x200", resPort.Width, resPort.Height)
	}
}

func injectExifOrientation(jpegBytes []byte, orient uint16) []byte {
	// Minimal little-endian TIFF APP1 segment with Orientation tag (0x0112).
	tiff := make([]byte, 26)
	copy(tiff[0:2], "II")
	binary.LittleEndian.PutUint16(tiff[2:4], 42)
	binary.LittleEndian.PutUint32(tiff[4:8], 8)
	binary.LittleEndian.PutUint16(tiff[8:10], 1)       // 1 IFD entry
	binary.LittleEndian.PutUint16(tiff[10:12], 0x0112) // Orientation tag
	binary.LittleEndian.PutUint16(tiff[12:14], 3)      // SHORT
	binary.LittleEndian.PutUint32(tiff[14:18], 1)      // count 1
	binary.LittleEndian.PutUint16(tiff[18:20], orient)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := make([]byte, 4+len(payload))
	seg[0] = 0xff
	seg[1] = 0xe1
	binary.BigEndian.PutUint16(seg[2:4], uint16(len(payload)+2)) //nolint:gosec // small fixed header
	copy(seg[4:], payload)

	out := make([]byte, 0, len(jpegBytes)+len(seg))
	out = append(out, jpegBytes[:2]...)
	out = append(out, seg...)
	out = append(out, jpegBytes[2:]...)
	return out
}

func TestSingleflightLeaderCancelSafetyAndPanicRecovery(t *testing.T) {
	srcDir := newPrivateDir(t)
	cacheDir := newPrivateDir(t)
	if err := os.WriteFile(filepath.Join(srcDir, "slow.heic"), []byte("slow"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "boom.heic"), []byte("boom"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var decodeCalls atomic.Int32
	gen, err := NewGenerator(Config{
		SourceDir: srcDir,
		CacheDir:  cacheDir,
		ExtraConfigDecoder: func(_ string, _ io.ReadSeeker) (image.Config, error) {
			return image.Config{Width: 400, Height: 400}, nil
		},
		ExtraDecoder: func(_ string, r io.ReadSeeker) (image.Image, error) {
			b, _ := io.ReadAll(r)
			if string(b) == "boom" {
				panic("corrupt bitstream")
			}
			decodeCalls.Add(1)
			time.Sleep(50 * time.Millisecond)
			return makeOpaquePNG(400, 400), nil
		},
	})
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	defer func() { _ = gen.Close() }()

	// Leader cancels after 5ms while healthy follower waits -> follower MUST succeed,
	// and decoder MUST run only once!
	shortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	var leaderErr, followerErr error
	go func() {
		defer wg.Done()
		_, leaderErr = gen.Get(shortCtx, "slow.heic", 256)
	}()
	time.Sleep(1 * time.Millisecond)
	go func() {
		defer wg.Done()
		_, followerErr = gen.Get(context.Background(), "slow.heic", 256)
	}()
	wg.Wait()

	if !errors.Is(leaderErr, context.DeadlineExceeded) {
		t.Fatalf("leader err = %v, want context.DeadlineExceeded", leaderErr)
	}
	if followerErr != nil {
		t.Fatalf("healthy follower failed when leader cancelled: %v", followerErr)
	}
	if decodeCalls.Load() != 1 {
		t.Fatalf("expected 1 singleflight decode, got %d", decodeCalls.Load())
	}

	// Decoder panic MUST convert cleanly to ErrIconFallback without deadlocking subsequent callers!
	if _, err := gen.Get(context.Background(), "boom.heic", 256); !errors.Is(err, ErrIconFallback) {
		t.Fatalf("panic decode err = %v, want ErrIconFallback", err)
	}
	if _, err := gen.Get(context.Background(), "boom.heic", 256); !errors.Is(err, ErrIconFallback) {
		t.Fatalf("second panic decode err = %v, want ErrIconFallback", err)
	}
}

func TestWeightedConcurrencyNormal2AndOver12MPExclusive(t *testing.T) {
	srcDir := newPrivateDir(t)
	cacheDir := newPrivateDir(t)

	for _, name := range []string{"a.heic", "b.heic", "big24mp.heic"} {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte(name), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	var (
		activeTotal  atomic.Int32
		activeLarge  atomic.Int32
		maxNormalCon atomic.Int32
		violation    atomic.Bool
	)
	smallImg := makeOpaquePNG(100, 100)

	var normalEntered atomic.Int32
	bothNormals := make(chan struct{})
	releaseNormals := make(chan struct{})
	gen, err := NewGenerator(Config{
		SourceDir: srcDir,
		CacheDir:  cacheDir,
		ExtraConfigDecoder: func(_ string, r io.ReadSeeker) (image.Config, error) {
			b, _ := io.ReadAll(r)
			if string(b) == "big24mp.heic" {
				return image.Config{Width: 6000, Height: 4000}, nil // 24 MP > 12 MP
			}
			return image.Config{Width: 2000, Height: 2000}, nil // 4 MP <= 12 MP
		},
		ExtraDecoder: func(_ string, r io.ReadSeeker) (image.Image, error) {
			b, _ := io.ReadAll(r)
			isLarge := string(b) == "big24mp.heic"
			cur := activeTotal.Add(1)
			if isLarge {
				activeLarge.Add(1)
				if cur != 1 {
					violation.Store(true)
				}
				time.Sleep(25 * time.Millisecond)
				activeLarge.Add(-1)
			} else {
				if activeLarge.Load() > 0 || cur > 2 {
					violation.Store(true)
				}
				for {
					prev := maxNormalCon.Load()
					if cur <= prev || maxNormalCon.CompareAndSwap(prev, cur) {
						break
					}
				}
				if normalEntered.Add(1) == 2 {
					close(bothNormals)
				}
				<-releaseNormals
			}
			activeTotal.Add(-1)
			return smallImg, nil
		},
	})
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	defer func() { _ = gen.Close() }()

	// Launch a + b together first so FIFO ordering never places big24mp between them;
	// once both are active concurrently, launch big24mp to verify exclusive waiting.
	var wg sync.WaitGroup
	for _, name := range []string{"a.heic", "b.heic"} {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			if _, err := gen.Get(context.Background(), n, 200); err != nil {
				t.Errorf("Get(%s): %v", n, err)
			}
		}(name)
	}
	select {
	case <-bothNormals:
	case <-time.After(5 * time.Second):
		close(releaseNormals)
		t.Fatal("timed out waiting for two normal thumbnails to run concurrently")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := gen.Get(context.Background(), "big24mp.heic", 200); err != nil {
			t.Errorf("Get(big24mp.heic): %v", err)
		}
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseNormals)
	wg.Wait()

	if violation.Load() {
		t.Fatalf("concurrency invariant violated")
	}
	if maxNormalCon.Load() != 2 {
		t.Fatalf("maxNormalCon = %d, want 2 (two normal thumbnails must run concurrently)", maxNormalCon.Load())
	}
}

func TestCachePermissionsRejectionAndBackgroundShutdown(t *testing.T) {
	srcDir := newPrivateDir(t)
	badCache := filepath.Join(srcDir, "nested-cache")
	if _, err := NewGenerator(Config{SourceDir: srcDir, CacheDir: badCache}); !errors.Is(err, ErrInsecureDir) {
		t.Fatalf("cache inside source dir err = %v, want ErrInsecureDir", err)
	}

	looseCache := t.TempDir()
	if err := os.Chmod(looseCache, 0o755); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if _, err := NewGenerator(Config{SourceDir: srcDir, CacheDir: looseCache}); !errors.Is(err, ErrInsecureDir) {
		t.Fatalf("0755 cache dir err = %v, want ErrInsecureDir", err)
	}

	// Verify bounded EnqueueBackground + clean Close().
	cacheDir := newPrivateDir(t)
	writePNG(t, filepath.Join(srcDir, "bg.png"), makeOpaquePNG(300, 300))
	gen, err := NewGenerator(Config{SourceDir: srcDir, CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	gen.EnqueueBackground("bg.png", 256)
	time.Sleep(40 * time.Millisecond)
	if err := gen.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
