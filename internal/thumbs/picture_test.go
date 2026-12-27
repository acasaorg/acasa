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
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// jpegWithScans makes a grey JPEG with full colours that a decoder goes over
// again and again: each scan is a few bytes, and visits every block.
func jpegWithScans(sof byte, w, h, scans int) []byte {
	blocks := ((w + 7) / 8) * ((h + 7) / 8)
	b := []byte{0xff, 0xd8, 0xff, 0xdb, 0, 67, 0}
	b = append(b, bytes.Repeat([]byte{1}, 64)...)
	b = append(b, 0xff, sof, 0, 17, 8)
	b = binary.BigEndian.AppendUint16(b, uint16(h))
	b = binary.BigEndian.AppendUint16(b, uint16(w))
	b = append(b, 3, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0)
	for _, table := range [][2]byte{{0x00, 0x00}, {0x10, 0xe0}} { // the only code is one zero bit
		b = append(b, 0xff, 0xc4, 0, 20, table[0], 1)
		b = append(b, make([]byte, 15)...)
		b = append(b, table[1])
	}
	if sof == 0xc2 {
		b = append(b, 0xff, 0xda, 0, 12, 3, 1, 0, 2, 0, 3, 0, 0, 0, 0)
		b = append(b, make([]byte, (3*blocks+7)/8)...)
	}
	for range scans {
		b = append(b, 0xff, 0xda, 0, 8, 1, 1, 0, 1, 63, 0)
		b = append(b, make([]byte, (15*(blocks/16384+1)+7)/8)...)
	}
	return append(b, 0xff, 0xd9)
}

func newGen(t *testing.T, cfg Config) (*Generator, string) {
	t.Helper()
	cfg.SourceDir, cfg.CacheDir = newPrivateDir(t), newPrivateDir(t)
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return g, cfg.SourceDir
}

func put(t *testing.T, dir, name string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// taken is how much memory one thumbnail asks for in all. It is never less than the most at one moment.
func taken(g *Generator, name string) (uint64, error) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := g.Get(context.Background(), name, 256)
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, err
}

func TestNoPictureTakesMoreMemoryThanTheLimit(t *testing.T) {
	g, dir := newGen(t, Config{})
	encode := func(img image.Image) []byte {
		var b bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	const limit = uint64(DefaultMaxDecodedBytes) + 32<<20 // for the header, the small picture and the like
	for name, c := range map[string]struct {
		raw   []byte
		shown bool
	}{
		"49 megapixels, progressive": {jpegWithScans(0xc2, 7000, 7000, 1), false},
		"9 megapixels, progressive":  {jpegWithScans(0xc2, 3000, 3000, 1), true},
		"9.1 megapixels, the same":   {jpegWithScans(0xc2, 3016, 3016, 1), false},
		"60 megapixels":              {encode(image.NewPaletted(image.Rect(0, 0, 10000, 6000), color.Palette{color.Black})), false},
		"40 megapixels, 16 bits":     {encode(image.NewNRGBA64(image.Rect(0, 0, 8000, 5000))), false},
		"30 megapixels, 16 bits":     {encode(image.NewNRGBA64(image.Rect(0, 0, 6000, 5000))), true},
	} {
		t.Run(name, func(t *testing.T) {
			put(t, dir, "a.jpg", c.raw)
			size, err := taken(g, "a.jpg")
			t.Logf("%d MB, %v", size>>20, err)
			if size > limit {
				t.Errorf("took %d MB", size>>20)
			}
			if c.shown != (err == nil) || err != nil && !errors.Is(err, ErrIconFallback) {
				t.Errorf("shown: want %t, got %v", c.shown, err)
			}
			if !c.shown && size > 32<<20 {
				t.Errorf("a refused picture took %d MB", size>>20)
			}
		})
	}
}

func TestAPictureWithEndlessWorkStops(t *testing.T) {
	g, dir := newGen(t, Config{})
	put(t, dir, "a.jpg", jpegWithScans(0xc2, 3000, 3000, 20_000))
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := g.Get(ctx, "a.jpg", 256); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the end of the wait", err)
	}
	start := time.Now()
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the worker needed %v to stop", took)
	}
}

func TestAPictureThatTakesTooLongIsTriedOnce(t *testing.T) {
	renderTime = 200 * time.Millisecond
	t.Cleanup(func() { renderTime = 30 * time.Second })
	g, dir := newGen(t, Config{})
	put(t, dir, "a.jpg", jpegWithScans(0xc2, 3000, 3000, 20_000))
	if _, err := g.Get(t.Context(), "a.jpg", 256); !errors.Is(err, ErrIconFallback) {
		t.Fatalf("got %v, want an icon", err)
	}
	start := time.Now()
	if _, err := g.Get(t.Context(), "a.jpg", 256); !errors.Is(err, ErrIconFallback) || time.Since(start) > 100*time.Millisecond {
		t.Errorf("the second time got %v after %v", err, time.Since(start))
	}
}

// What was checked is what is decoded, also when the file changes in between.
func TestAPictureThatChangesAfterTheCheck(t *testing.T) {
	small, large := jpegWithScans(0xc0, 16, 16, 1), jpegWithScans(0xc2, 7000, 7000, 1)
	name := filepath.Join(t.TempDir(), "a.jpg")
	put(t, filepath.Dir(name), "a.jpg", append(bytes.Clone(small), make([]byte, len(large))...))
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	g, _ := newGen(t, Config{})
	pic, err := openPicture(t.Context(), f, int64(len(small)+len(large)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.cost(".jpg", pic); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Dir(name), "a.jpg", large)
	cfg, _, err := image.DecodeConfig(pic)
	if err != nil || cfg.Width != 16 {
		t.Errorf("decodes %d pixels in a row, want the 16 that were checked (%v)", cfg.Width, err)
	}
}

func TestFindsProgressiveJPEGs(t *testing.T) {
	var ordinary bytes.Buffer
	if err := jpeg.Encode(&ordinary, makeOpaquePNG(64, 64), nil); err != nil {
		t.Fatal(err)
	}
	raw := jpegWithScans(0xc2, 64, 64, 1)
	with := func(between ...byte) []byte {
		return append(append([]byte{0xff, 0xd8}, between...), raw[2:]...)
	}
	for name, c := range map[string]struct {
		raw  []byte
		want bool
	}{
		"ordinary":           {ordinary.Bytes(), false},
		"extended":           {jpegWithScans(0xc1, 64, 64, 1), false},
		"progressive":        {raw, true},
		"after a comment":    {with(0xff, 0xfe, 0, 6, 0xff, 0xc0, 0, 0), true},
		"after fill bytes":   {with(0xff, 0xff, 0xff), true},
		"after other bytes":  {with(1, 2, 0xff, 0, 3), true},
		"after a restart":    {with(0xff, 0xd3), true},
		"cut off":            {raw[:20], true},
		"cut off in the end": {ordinary.Bytes()[:4], true},
	} {
		if got := progressive(c.raw); got != c.want {
			t.Errorf("%s: got %t", name, got)
		}
		if _, err := jpeg.DecodeConfig(bytes.NewReader(c.raw)); err != nil && len(c.raw) > 20 {
			t.Errorf("%s: Go can't read it: %v", name, err)
		}
	}
}
