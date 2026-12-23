// Throwaway: spike 4. Makes a 512-pixel WebP and JPEG thumbnail. usage: thumb <in> <out without ending> [preview]
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"os"
	"time"

	"github.com/gen2brain/h265/heic"
	"github.com/gen2brain/vpx/webp"
	"golang.org/x/image/draw"
)

func main() {
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	start := time.Now()
	var img image.Image
	if len(os.Args) > 3 {
		img, err = heic.DecodeThumbnail(bytes.NewReader(raw))
	} else {
		img, _, err = image.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		log.Fatal(err)
	}
	b := img.Bounds()
	fmt.Printf("%dx%d decode %d ms", b.Dx(), b.Dy(), time.Since(start).Milliseconds())
	start = time.Now()
	w, h := 512, 512*b.Dy()/b.Dx()
	if b.Dy() > b.Dx() {
		w, h = 512*b.Dx()/b.Dy(), 512
	}
	small := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(small, small.Bounds(), img, b, draw.Src, nil)
	fmt.Printf(", scale %d ms", time.Since(start).Milliseconds())
	start = time.Now()
	var out bytes.Buffer
	if err := webp.Encode(&out, small, webp.EncodeOptions{Quality: 80, Method: -1}); err != nil {
		log.Fatal(err)
	}
	fmt.Printf(", webp %d ms %d KB", time.Since(start).Milliseconds(), out.Len()/1024)
	_ = os.WriteFile(os.Args[2]+".webp", out.Bytes(), 0o600)
	start = time.Now()
	out.Reset()
	if err := jpeg.Encode(&out, small, &jpeg.Options{Quality: 80}); err != nil {
		log.Fatal(err)
	}
	fmt.Printf(", jpeg %d ms %d KB\n", time.Since(start).Milliseconds(), out.Len()/1024)
	_ = os.WriteFile(os.Args[2]+".jpg", out.Bytes(), 0o600)
}
