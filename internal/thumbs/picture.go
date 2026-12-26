package thumbs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"io/fs"
)

// MaxProgressivePixels is the largest progressive JPEG that is decoded: 9
// megapixels, so a 4K picture fits. Go keeps all numbers of such a picture in
// memory, up to 24 bytes for each pixel, and a file of some KB can make it go
// over the whole picture thousands of times.
const MaxProgressivePixels int64 = 9_000_000

// picture is an open file with its first part in memory. What was checked in
// the header is what gets decoded, also when somebody changes the file in the
// meantime. Reading ends with ctx, and with it the work of a decoder.
type picture struct {
	ctx  context.Context
	head []byte
	file io.ReaderAt
	size int64
	at   int64
}

// maxStep is how much a decoder gets at once. A few bytes can mean a lot of work.
const maxStep = 512

func openPicture(ctx context.Context, f io.ReaderAt, size int64) (*picture, error) {
	head := make([]byte, min(size, maxHeaderReadBytes))
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return &picture{ctx: ctx, head: head[:n], file: f, size: size}, nil
}

// Read implements io.Reader.
func (p *picture) Read(b []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	if p.at >= p.size {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), maxStep, p.size-p.at)]
	var n int
	var err error
	if p.at < int64(len(p.head)) {
		n = copy(b, p.head[p.at:])
	} else {
		n, err = p.file.ReadAt(b, p.at)
	}
	p.at += int64(n)
	return n, err
}

// Seek implements io.Seeker.
func (p *picture) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += p.at
	case io.SeekEnd:
		offset += p.size
	}
	if offset < 0 {
		return 0, fs.ErrInvalid
	}
	p.at = offset
	return offset, nil
}

// cost says how many pixels a picture has, and how many bytes decoding it can
// take. It refuses what is too large.
func (g *Generator) cost(ext string, p *picture) (pixels, size int64, err error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(p.head))
	if err != nil && g.extraConfigDec != nil {
		if _, err := p.Seek(0, io.SeekStart); err != nil {
			return 0, 0, err
		}
		cfg, err = g.extraConfigDec(ext, p)
	}
	if err != nil {
		return 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, fmt.Errorf("%w: invalid size", ErrIconFallback)
	}
	if int64(cfg.Width) > g.maxPixels/int64(cfg.Height) {
		return 0, 0, fmt.Errorf("%w: more than %d pixels", ErrIconFallback, g.maxPixels)
	}
	pixels = int64(cfg.Width) * int64(cfg.Height)

	each := int64(4)
	switch cfg.ColorModel {
	case color.RGBA64Model, color.NRGBA64Model:
		each = 8
	case color.Gray16Model:
		each = 2
	case color.GrayModel:
		each = 1
	case color.CMYKModel:
		each = 8 // once as four planes, and once together
	}
	switch {
	case format == "jpeg" && progressive(p.head):
		if pixels > MaxProgressivePixels {
			return 0, 0, fmt.Errorf("%w: progressive, with more than %d pixels", ErrIconFallback, MaxProgressivePixels)
		}
		each = 24
	case format == "jpeg" && cfg.ColorModel == color.RGBAModel:
		each = 8 // once as three planes, and once together
	case format == "png" && len(p.head) > 28 && p.head[28] != 0:
		each *= 2 // in seven passes, which are put together
	}
	if size = pixels * each; size > g.maxDecodedBytes {
		return 0, 0, fmt.Errorf("%w: decoding takes more than %d bytes", ErrIconFallback, g.maxDecodedBytes)
	}
	return pixels, size, nil
}

// progressive says whether a JPEG is stored in several rounds over the whole
// picture. Go's decoder doesn't tell. This finds the same header as Go does,
// and whatever isn't clearly an ordinary JPEG counts as progressive.
func progressive(head []byte) bool {
	for at := 2; at+1 < len(head); {
		if head[at] != 0xff || head[at+1] == 0 {
			at++ // Go skips what doesn't belong there
			continue
		}
		for at < len(head) && head[at] == 0xff { // more than one of them are allowed
			at++
		}
		if at+2 >= len(head) {
			return true
		}
		marker := head[at]
		if at++; marker >= 0xd0 && marker <= 0xd7 { // restart markers have no length
			continue
		}
		if marker == 0xc0 || marker == 0xc1 {
			return false
		}
		if marker == 0xc2 || marker == 0xd9 || marker == 0xda { // progressive, or no header at all
			return true
		}
		at += int(binary.BigEndian.Uint16(head[at:]))
	}
	return true
}
