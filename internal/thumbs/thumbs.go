// Package thumbs implements acasa-filed's on-demand and background thumbnail
// cache with kernel-enforced O_NOFOLLOW traversal (no symlinks anywhere),
// weighted concurrency (2 normal jobs concurrently, or 1 exclusive job for
// >12 MP photos / high-memory images / FFmpeg videos), pixel and decoded-RAM
// caps, quantized width buckets, bounded disk cache eviction, singleflight
// deduplication with leader-cancel & panic safety, box downscaling with alpha
// compositing, and JPEG EXIF orientation correction.
// See docs/architecture/files.md.
package thumbs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // register stdlib GIF decoder
	"image/jpeg"
	_ "image/png" // register stdlib PNG decoder
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// LargePhotoPixels is the 12-megapixel threshold above which a photo runs
	// exclusively (1 job at a time instead of 2) to bound peak RAM.
	LargePhotoPixels int64 = 12_000_000

	// LargeDecodedBytes triggers exclusive (weight-2) scheduling for high
	// bytes-per-pixel images even below 12 MP (e.g. 16-bit RGBA PNG / CMYK).
	LargeDecodedBytes int64 = 96 << 20

	// DefaultMaxPixels is the hard pixel cap (50 megapixels) above which an
	// image is not decoded and receives an icon fallback instead.
	DefaultMaxPixels int64 = 50_000_000

	// DefaultMaxDecodedBytes caps estimated decoded pixel buffer memory (256 MiB)
	// to defeat 16-bit PNG / CMYK decompression bombs.
	DefaultMaxDecodedBytes int64 = 256 << 20

	// DefaultMaxSourceBytes bounds the file size read for image decoding (128 MiB).
	DefaultMaxSourceBytes int64 = 128 << 20

	// DefaultMaxCacheBytes bounds total on-disk thumbnail cache size (256 MiB).
	DefaultMaxCacheBytes int64 = 256 << 20

	// DefaultWidth is the standard thumbnail longest-edge pixel target.
	DefaultWidth = 400

	// MinWidth is the smallest allowed quantized thumbnail edge in pixels.
	MinWidth = 128
	// MaxWidth is the largest allowed quantized thumbnail edge in pixels.
	MaxWidth = 1024

	// DefaultJPEGQuality is the default JPEG encoding quality for thumbnails.
	DefaultJPEGQuality = 82

	maxCacheReadBytes     = 8 << 20
	maxHeaderReadBytes    = 4 << 20
	schedulerCapacity     = 2 // 2 normal jobs (weight 1 each) or 1 heavy job (weight 2)
	maxHeaderConcurrency  = 4
	backgroundQueueCap    = 256
	backgroundWorkerCount = 2
	maxTooSlow            = 1000
)

// renderTime is how long one picture may take. An ordinary photo of 50
// megapixels takes a few seconds, also on a small computer. Shorter in a test.
var renderTime = 30 * time.Second

var (
	// ErrIconFallback indicates the file cannot or should not be thumbnailed
	// (e.g. exceeds pixel/RAM cap, unsupported format, corrupt image, or video
	// without FFmpeg) and the UI should render a file-type icon instead.
	ErrIconFallback = errors.New("thumbnail unavailable; show file icon")
	// ErrInvalidPath indicates a path escapes the root or contains invalid segments.
	ErrInvalidPath = errors.New("invalid relative file path")
	// ErrNotRegularFile indicates the target is a directory, symlink, FIFO, or device.
	ErrNotRegularFile = errors.New("thumbnail source is not a regular file")
	// ErrInsecureDir indicates the cache directory is symlinked, wrong owner, or group/world accessible.
	ErrInsecureDir = errors.New("thumbnail cache directory has insecure permissions or is a symlink")

	errTooSlow = errors.New("it takes too long")

	// Fixed thumbnail edge buckets to eliminate arbitrary-width cache-busting DoS.
	widthBuckets = []int{128, 256, 400, 512, 1024}
)

// Result holds the rendered or cached thumbnail bytes and dimensions.
type Result struct {
	Data        []byte
	ContentType string
	CacheKey    string
	FromCache   bool
	Width       int
	Height      int
}

// Config configures a Generator.
type Config struct {
	SourceDir       string // User's root directory (opened with O_DIRECTORY|O_NOFOLLOW).
	CacheDir        string // Thumbnail cache directory (verified 0700, owned by current EUID, outside SourceDir).
	MaxPixels       int64  // Defaults to DefaultMaxPixels (50 MP).
	MaxDecodedBytes int64  // Defaults to DefaultMaxDecodedBytes (256 MiB).
	MaxSourceBytes  int64  // Defaults to DefaultMaxSourceBytes (128 MiB).
	MaxCacheBytes   int64  // Defaults to DefaultMaxCacheBytes (256 MiB).
	JPEGQuality     int    // Defaults to DefaultJPEGQuality (82).
	Logger          *slog.Logger

	// VideoRenderer is an optional callback (e.g. backed by OS-installed FFmpeg)
	// that extracts a single frame JPEG from an opened video file descriptor.
	// Runs exclusively (weight 2). When nil, video files return ErrIconFallback.
	VideoRenderer func(ctx context.Context, f *os.File, relPath string, maxEdge int) ([]byte, error)

	// ExtraDecoder is an optional decoder for formats not in the Go stdlib
	// (such as HEIC via gen2brain/h265 or WebP via gen2brain/vpx).
	ExtraDecoder func(ext string, r io.ReadSeeker) (image.Image, error)

	// ExtraConfigDecoder returns image dimensions without full decode for
	// formats handled by ExtraDecoder.
	ExtraConfigDecoder func(ext string, r io.ReadSeeker) (image.Config, error)
}

type inflightCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	res     Result
	err     error
}

type bgJob struct {
	relPath string
	maxEdge int
}

// Generator renders and caches thumbnails with kernel-enforced O_NOFOLLOW
// traversal, weighted concurrency, singleflight deduplication, and bounded
// background workers.
type Generator struct {
	srcFD           int
	cacheFD         int
	cacheDir        string
	maxPixels       int64
	maxDecodedBytes int64
	maxSourceBytes  int64
	maxCacheBytes   int64
	jpegQuality     int
	logger          *slog.Logger

	videoRenderer  func(ctx context.Context, f *os.File, relPath string, maxEdge int) ([]byte, error)
	extraDecoder   func(ext string, r io.ReadSeeker) (image.Image, error)
	extraConfigDec func(ext string, r io.ReadSeeker) (image.Config, error)

	sched     *weightedScheduler
	headerSem chan struct{}

	flightMu sync.Mutex
	inflight map[string]*inflightCall
	tooSlow  map[string]struct{} // pictures that took too long, so that they do it only once

	cacheMu   sync.Mutex
	cacheSize int64 // what the cache holds, or less than zero before the first look

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgQueue  chan bgJob
	bgSeenMu sync.Mutex
	bgSeen   map[bgJob]struct{}
	bgWG     sync.WaitGroup
	closeMu  sync.RWMutex
	flightWG sync.WaitGroup

	closed atomic.Bool
}

// isInsideDir reports whether child is equal to parent or strictly inside it.
func isInsideDir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveExistingPrefix resolves symlinks on the longest existing ancestor of p
// and appends the remaining non-existent path components.
func resolveExistingPrefix(p string) (string, error) {
	cur := p
	var suffix []string
	for {
		realPath, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				realPath = filepath.Join(realPath, suffix[i])
			}
			return realPath, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

// NewGenerator validates SourceDir and CacheDir (refusing symlinked/permissive
// cache dirs and refusing CacheDir inside SourceDir), opens directory FDs with
// O_DIRECTORY|O_NOFOLLOW, and starts the bounded background worker pool.
func NewGenerator(cfg Config) (*Generator, error) {
	if strings.TrimSpace(cfg.SourceDir) == "" || strings.TrimSpace(cfg.CacheDir) == "" {
		return nil, errors.New("source and cache directories are required")
	}

	absSrc, err := filepath.Abs(cfg.SourceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve source dir: %w", err)
	}
	absCache, err := filepath.Abs(cfg.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolve cache dir: %w", err)
	}
	if isInsideDir(absSrc, absCache) {
		return nil, fmt.Errorf("%w: cache dir must not be inside source dir", ErrInsecureDir)
	}

	// Open SourceDir first without following symlinks on its leaf, then check
	// canonical paths BEFORE os.MkdirAll so symlinked parents cannot place
	// CacheDir inside SourceDir.
	srcFD, err := syscall.Open(absSrc, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open source dir: %w", err)
	}
	realSrc, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", srcFD))
	if err != nil {
		_ = syscall.Close(srcFD)
		return nil, fmt.Errorf("resolve source dir fd: %w", err)
	}
	resolvedCache, err := resolveExistingPrefix(absCache)
	if err != nil {
		_ = syscall.Close(srcFD)
		return nil, fmt.Errorf("%w: %w", ErrInsecureDir, err)
	}
	if isInsideDir(realSrc, resolvedCache) {
		_ = syscall.Close(srcFD)
		return nil, fmt.Errorf("%w: cache dir resolves inside source dir", ErrInsecureDir)
	}

	// Create CacheDir if absent, then open without following symlinks and verify ownership + mode 0700.
	if err := os.MkdirAll(absCache, 0o700); err != nil {
		_ = syscall.Close(srcFD)
		return nil, fmt.Errorf("create cache dir: %w", err)
	}
	cacheFD, err := openVerifiedPrivateDir(absCache)
	if err != nil {
		_ = syscall.Close(srcFD)
		return nil, err
	}
	realCache, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", cacheFD))
	if err != nil || isInsideDir(realSrc, realCache) {
		_ = syscall.Close(cacheFD)
		_ = syscall.Close(srcFD)
		return nil, fmt.Errorf("%w: cache dir resolves inside source dir", ErrInsecureDir)
	}

	maxPixels := cfg.MaxPixels
	if maxPixels <= 0 {
		maxPixels = DefaultMaxPixels
	}
	maxDecoded := cfg.MaxDecodedBytes
	if maxDecoded <= 0 {
		maxDecoded = DefaultMaxDecodedBytes
	}
	maxSourceBytes := cfg.MaxSourceBytes
	if maxSourceBytes <= 0 {
		maxSourceBytes = DefaultMaxSourceBytes
	}
	maxCacheBytes := cfg.MaxCacheBytes
	if maxCacheBytes <= 0 {
		maxCacheBytes = DefaultMaxCacheBytes
	}
	quality := cfg.JPEGQuality
	if quality < 1 || quality > 100 {
		quality = DefaultJPEGQuality
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	g := &Generator{
		srcFD:           srcFD,
		cacheFD:         cacheFD,
		cacheDir:        absCache,
		maxPixels:       maxPixels,
		maxDecodedBytes: maxDecoded,
		maxSourceBytes:  maxSourceBytes,
		maxCacheBytes:   maxCacheBytes,
		jpegQuality:     quality,
		logger:          logger,
		videoRenderer:   cfg.VideoRenderer,
		extraDecoder:    cfg.ExtraDecoder,
		extraConfigDec:  cfg.ExtraConfigDecoder,
		sched:           newWeightedScheduler(schedulerCapacity),
		headerSem:       make(chan struct{}, maxHeaderConcurrency),
		inflight:        make(map[string]*inflightCall),
		tooSlow:         make(map[string]struct{}),
		cacheSize:       -1,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		bgQueue:         make(chan bgJob, backgroundQueueCap),
		bgSeen:          make(map[bgJob]struct{}),
	}

	for range backgroundWorkerCount {
		g.bgWG.Add(1)
		go g.bgWorker()
	}
	return g, nil
}

// Close cancels background and singleflight work, waits for all active workers
// and goroutines using srcFD/cacheFD to exit cleanly, and only then closes the
// underlying directory file descriptors.
func (g *Generator) Close() error {
	g.closeMu.Lock()
	if g.closed.Swap(true) {
		g.closeMu.Unlock()
		return nil
	}
	g.bgCancel()
	g.closeMu.Unlock()

	g.bgWG.Wait()
	g.flightWG.Wait()
	return errors.Join(syscall.Close(g.srcFD), syscall.Close(g.cacheFD))
}

// QuantizeWidth snaps a requested longest-edge width into one of the fixed
// buckets [128, 256, 400, 512, 1024] to prevent cache-busting DoS.
func QuantizeWidth(w int) int {
	if w <= 0 {
		return DefaultWidth
	}
	for _, b := range widthBuckets {
		if w <= b {
			return b
		}
	}
	return MaxWidth
}

// CacheKey computes the deterministic cache key from the path, the version of
// the file, maxEdge and quality. Size and date alone don't make a version: a
// program can set the date back. Nobody can do that with the kernel's own time.
func CacheKey(relPath string, st fs.FileInfo, maxEdge, jpegQuality int) string {
	h := sha256.New()
	_, _ = h.Write([]byte("acasa-thumb-v3\x00"))
	_, _ = h.Write([]byte(relPath))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strconv.FormatInt(st.ModTime().UnixNano(), 10)))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strconv.FormatInt(changed(st), 10)))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strconv.FormatInt(st.Size(), 10)))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strconv.Itoa(maxEdge)))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strconv.Itoa(jpegQuality)))
	return hex.EncodeToString(h.Sum(nil))
}

// EnqueueBackground schedules thumbnail generation on the bounded, deduplicated
// background worker pool without blocking the caller. Returns false if the
// generator is closed, the extension is not a supported image/video type, the
// job is already queued, or the queue is full.
func (g *Generator) EnqueueBackground(relPath string, maxEdge int) bool {
	if g.closed.Load() {
		return false
	}
	cleanRel, err := validateRelPath(relPath)
	if err != nil || !IsSupportedExt(cleanRel) {
		return false
	}
	job := bgJob{relPath: cleanRel, maxEdge: QuantizeWidth(maxEdge)}

	g.bgSeenMu.Lock()
	if _, exists := g.bgSeen[job]; exists {
		g.bgSeenMu.Unlock()
		return false
	}
	g.bgSeen[job] = struct{}{}
	g.bgSeenMu.Unlock()

	select {
	case g.bgQueue <- job:
		return true
	default:
		g.bgSeenMu.Lock()
		delete(g.bgSeen, job)
		g.bgSeenMu.Unlock()
		return false
	}
}

func (g *Generator) bgWorker() {
	defer g.bgWG.Done()
	for {
		select {
		case <-g.bgCtx.Done():
			return
		case job := <-g.bgQueue:
			_, _ = g.Get(g.bgCtx, job.relPath, job.maxEdge)
			g.bgSeenMu.Lock()
			delete(g.bgSeen, job)
			g.bgSeenMu.Unlock()
		}
	}
}

// Get returns a cached or freshly rendered JPEG thumbnail for relPath inside
// SourceDir. Concurrent requests for the same (path, mtime, size, width)
// coalesce; a single caller cancelling its context never aborts remaining
// followers, and decoder panics are safely caught without deadlocking.
func (g *Generator) Get(ctx context.Context, relPath string, maxEdge int) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	cleanRel, err := validateRelPath(relPath)
	if err != nil {
		return Result{}, err
	}
	bucketWidth := QuantizeWidth(maxEdge)

	// Acquire closeMu.RLock across all direct FD probes and flightWG registration
	// so Close() can never close srcFD/cacheFD while any probe or singleflight
	// goroutine is still active.
	g.closeMu.RLock()
	if g.closed.Load() {
		g.closeMu.RUnlock()
		return Result{}, fs.ErrClosed
	}

	// Stat/open through kernel O_NOFOLLOW component traversal, then immediately
	// close the probe FD so waiting singleflight/scheduler callers hold ZERO FDs.
	st, err := g.statRegularNoFollow(cleanRel)
	if err != nil {
		g.closeMu.RUnlock()
		return Result{}, err
	}
	if st.Size() <= 0 {
		g.closeMu.RUnlock()
		return Result{}, fmt.Errorf("%w: empty file", ErrIconFallback)
	}

	key := CacheKey(cleanRel, st, bucketWidth, g.jpegQuality)

	// Fast path: check disk cache first without taking a scheduler slot.
	if cached, w, h, ok := g.readCache(key); ok {
		g.closeMu.RUnlock()
		return Result{
			Data:        cached,
			ContentType: "image/jpeg",
			CacheKey:    key,
			FromCache:   true,
			Width:       w,
			Height:      h,
		}, nil
	}

	// Singleflight with refcounted shared generation context so one caller
	// cancelling never poisons other waiting callers.
	g.flightMu.Lock()
	if _, slow := g.tooSlow[key]; slow {
		g.flightMu.Unlock()
		g.closeMu.RUnlock()
		return Result{}, fmt.Errorf("%w: %w", ErrIconFallback, errTooSlow)
	}
	call, exists := g.inflight[key]
	if !exists {
		genCtx, genCancel := context.WithCancel(g.bgCtx)
		call = &inflightCall{
			done:    make(chan struct{}),
			cancel:  genCancel,
			waiters: 1,
		}
		g.inflight[key] = call
		g.flightWG.Add(1)
		g.flightMu.Unlock()
		g.closeMu.RUnlock()

		go func() {
			defer g.flightWG.Done()
			defer func() {
				if r := recover(); r != nil {
					g.flightMu.Lock()
					call.err = fmt.Errorf("%w: decoder panic: %v", ErrIconFallback, r)
					g.flightMu.Unlock()
				}
				g.flightMu.Lock()
				call.cancel()
				if g.inflight[key] == call {
					delete(g.inflight, key)
				}
				close(call.done)
				g.flightMu.Unlock()
			}()

			res, genErr := g.generateAndStore(genCtx, cleanRel, st, bucketWidth, key)
			g.flightMu.Lock()
			call.res = res
			call.err = genErr
			if errors.Is(genErr, errTooSlow) {
				if len(g.tooSlow) >= maxTooSlow {
					clear(g.tooSlow)
				}
				g.tooSlow[key] = struct{}{}
			}
			g.flightMu.Unlock()
		}()
	} else {
		call.waiters++
		g.flightMu.Unlock()
		g.closeMu.RUnlock()
	}

	select {
	case <-call.done:
		res := call.res
		if res.Data != nil {
			res.Data = slices.Clone(res.Data) // prevent caller mutation data race
		}
		if errors.Is(call.err, context.Canceled) && g.closed.Load() {
			return Result{}, fs.ErrClosed
		}
		return res, call.err
	case <-ctx.Done():
		g.flightMu.Lock()
		call.waiters--
		if call.waiters == 0 {
			call.cancel()
			if g.inflight[key] == call {
				delete(g.inflight, key) // whoever asks next starts again, instead of getting this end
			}
		}
		g.flightMu.Unlock()
		return Result{}, ctx.Err()
	}
}

func (g *Generator) generateAndStore(ctx context.Context, cleanRel string, initialStat fs.FileInfo, maxEdge int, key string) (Result, error) {
	ext := strings.ToLower(path.Ext(cleanRel))
	if isVideoExt(ext) {
		if g.videoRenderer == nil {
			return Result{}, fmt.Errorf("%w: FFmpeg unavailable for video", ErrIconFallback)
		}
		// Video decoding (4K/8K HEVC) can easily exceed 290 MB; run exclusively (weight 2).
		if err := g.sched.acquire(ctx, schedulerCapacity); err != nil {
			return Result{}, err
		}
		defer g.sched.release(schedulerCapacity)

		f, curSt, err := g.openRegularNoFollow(cleanRel)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = f.Close() }()

		raw, err := g.videoRenderer(ctx, f, cleanRel, maxEdge)
		if err != nil {
			return Result{}, classifyDecodeErr(ctx, err)
		}
		if len(raw) == 0 || len(raw) > maxCacheReadBytes {
			return Result{}, fmt.Errorf("%w: invalid video frame size", ErrIconFallback)
		}
		jcfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil || jcfg.Width <= 0 || jcfg.Height <= 0 {
			return Result{}, fmt.Errorf("%w: video renderer did not produce valid JPEG", ErrIconFallback)
		}
		// Only cache if source file did not change mid-render and generator is still open.
		if ctx.Err() == nil && !g.closed.Load() && sameStat(initialStat, curSt) {
			if postSt, err := f.Stat(); err == nil && sameStat(initialStat, postSt) {
				if err := g.writeCache(key, raw); err != nil {
					g.logger.Warn("thumbnail cache write failed", "err", err)
				}
			}
		}
		return Result{
			Data:        raw,
			ContentType: "image/jpeg",
			CacheKey:    key,
			FromCache:   false,
			Width:       jcfg.Width,
			Height:      jcfg.Height,
		}, nil
	}

	if !isImageExt(ext) {
		return Result{}, fmt.Errorf("%w: unsupported extension %q", ErrIconFallback, ext)
	}
	if initialStat.Size() > g.maxSourceBytes {
		return Result{}, fmt.Errorf("%w: source file exceeds %d bytes", ErrIconFallback, g.maxSourceBytes)
	}

	// Bounded header probe (max 4 concurrent) to determine pixel count, RAM budget, and weight.
	weight, err := g.probeWeight(ctx, ext, cleanRel)
	if err != nil {
		return Result{}, err
	}
	if err := g.sched.acquire(ctx, weight); err != nil {
		return Result{}, err
	}
	defer g.sched.release(weight)

	thumb, unchanged, err := g.render(ctx, ext, cleanRel, initialStat, maxEdge, weight)
	if weight == schedulerCapacity {
		// Otherwise the next large picture comes on top of what is left of this one.
		debug.FreeOSMemory()
	}
	if err != nil {
		return Result{}, err
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: g.jpegQuality}); err != nil {
		return Result{}, err
	}
	outBytes := buf.Bytes()

	// Only persist under initial cache key if the file wasn't modified in-place mid-decode.
	if unchanged && ctx.Err() == nil && !g.closed.Load() {
		if err := g.writeCache(key, outBytes); err != nil {
			g.logger.Warn("thumbnail cache write failed", "err", err)
		}
	}

	return Result{
		Data:        outBytes,
		ContentType: "image/jpeg",
		CacheKey:    key,
		FromCache:   false,
		Width:       thumb.Bounds().Dx(),
		Height:      thumb.Bounds().Dy(),
	}, nil
}

// render decodes a picture and makes it small. unchanged says that the file is
// still the one that was asked for.
func (g *Generator) render(ctx context.Context, ext, cleanRel string, initialStat fs.FileInfo, maxEdge, weight int) (thumb *image.RGBA, unchanged bool, err error) {
	// Re-open fresh FD after acquiring slot so waiting callers hold zero FDs.
	f, st, err := g.openRegularNoFollow(cleanRel)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	if st.Size() <= 0 || st.Size() > g.maxSourceBytes {
		return nil, false, fmt.Errorf("%w: source file size invalid", ErrIconFallback)
	}

	timed, cancel := context.WithTimeout(ctx, renderTime)
	defer cancel()
	failed := func(err error) (*image.RGBA, bool, error) {
		if ctx.Err() == nil && timed.Err() != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrIconFallback, errTooSlow)
		}
		return nil, false, classifyDecodeErr(ctx, err)
	}
	pic, err := openPicture(timed, f, st.Size())
	if err != nil {
		return failed(err)
	}
	// The file may be another one than before the wait, so look at it again.
	pixels, size, err := g.cost(ext, pic)
	if err != nil {
		return failed(err)
	}
	if weigh(pixels, size) > weight {
		return nil, false, fmt.Errorf("%w: it grew in the meantime", ErrIconFallback)
	}
	img, err := g.decode(ext, pic)
	if err != nil {
		return failed(err)
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || int64(bounds.Dx()) > g.maxPixels/int64(bounds.Dy()) {
		return nil, false, fmt.Errorf("%w: decoded dimensions exceed limit", ErrIconFallback)
	}
	if thumb, err = resizeBoxCompositeWhite(timed, img, maxEdge); err != nil {
		return failed(err)
	}
	if ext == ".jpg" || ext == ".jpeg" {
		if orientation := readJPEGExifOrientation(bytes.NewReader(pic.head)); orientation > 1 {
			thumb = applyExifOrientation(thumb, orientation)
		}
	}
	after, err := f.Stat()
	return thumb, err == nil && sameStat(initialStat, st) && sameStat(initialStat, after), nil
}

func (g *Generator) probeWeight(ctx context.Context, ext, cleanRel string) (int, error) {
	select {
	case g.headerSem <- struct{}{}:
		defer func() { <-g.headerSem }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}

	f, st, err := g.openRegularNoFollow(cleanRel)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	if st.Size() <= 0 || st.Size() > g.maxSourceBytes {
		return 0, fmt.Errorf("%w: invalid source file size", ErrIconFallback)
	}
	pic, err := openPicture(ctx, f, st.Size())
	if err != nil {
		return 0, classifyDecodeErr(ctx, err)
	}
	pixels, size, err := g.cost(ext, pic)
	if err != nil {
		return 0, classifyDecodeErr(ctx, err)
	}
	return weigh(pixels, size), nil
}

// weigh says how many of the places a picture needs. A large one runs alone.
func weigh(pixels, size int64) int {
	if pixels > LargePhotoPixels || size > LargeDecodedBytes {
		return schedulerCapacity
	}
	return 1
}

func (g *Generator) decode(ext string, p *picture) (image.Image, error) {
	if _, err := p.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(p)
	if err == nil {
		return img, nil
	}
	if g.extraDecoder != nil && p.ctx.Err() == nil {
		if _, seekErr := p.Seek(0, io.SeekStart); seekErr != nil {
			return nil, seekErr
		}
		return g.extraDecoder(ext, p)
	}
	return nil, err
}

func classifyDecodeErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, fs.ErrClosed) || errors.Is(err, syscall.EIO) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrIconFallback, err)
}

func sameStat(a, b fs.FileInfo) bool {
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && changed(a) == changed(b)
}

// changed is the last change that the kernel recorded.
func changed(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Nano()
	}
	return 0
}

// statRegularNoFollow opens relPath using strict O_NOFOLLOW per component and
// immediately closes it after fstat.
func (g *Generator) statRegularNoFollow(cleanRel string) (fs.FileInfo, error) {
	f, st, err := g.openRegularNoFollow(cleanRel)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	return st, nil
}

// openRegularNoFollow traverses cleanRel from g.srcFD using syscall.Openat
// with O_NOFOLLOW on EVERY directory component and the final file (defeating
// Go's os.Root.OpenFile behavior that follows relative in-root symlinks).
func (g *Generator) openRegularNoFollow(cleanRel string) (*os.File, fs.FileInfo, error) {
	return openRegularAtNoFollow(g.srcFD, cleanRel)
}

func openRegularAtNoFollow(rootFD int, cleanRel string) (*os.File, fs.FileInfo, error) {
	parts := strings.Split(cleanRel, "/")
	curFD := rootFD
	ownedFD := false
	defer func() {
		if ownedFD {
			_ = syscall.Close(curFD)
		}
	}()

	for i := 0; i < len(parts)-1; i++ {
		nextFD, err := syscall.Openat(curFD, parts[i], syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				var dirSt unix.Stat_t
				if stErr := unix.Fstatat(curFD, parts[i], &dirSt, unix.AT_SYMLINK_NOFOLLOW); stErr == nil && dirSt.Mode&unix.S_IFMT == unix.S_IFLNK {
					return nil, nil, fmt.Errorf("%w: %w", ErrNotRegularFile, syscall.ELOOP)
				}
			}
			return nil, nil, mapOpenErr(err)
		}
		if ownedFD {
			_ = syscall.Close(curFD)
		}
		curFD = nextFD
		ownedFD = true
	}

	leaf := parts[len(parts)-1]
	// Pre-check with fstatat(AT_SYMLINK_NOFOLLOW) before openat so device nodes
	// and FIFOs are never opened at all.
	var preSt unix.Stat_t
	if err := unix.Fstatat(curFD, leaf, &preSt, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, mapOpenErr(err)
	}
	if preSt.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, ErrNotRegularFile
	}

	leafFD, err := syscall.Openat(curFD, leaf, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, mapOpenErr(err)
	}
	f := os.NewFile(uintptr(leafFD), cleanRel)
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegularFile
	}
	return f, st, nil
}

func mapOpenErr(err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%w: %w", ErrNotRegularFile, err)
	}
	return err
}

func openVerifiedPrivateDir(absDir string) (int, error) {
	fd, err := syscall.Open(absDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("%w: %w", ErrInsecureDir, err)
	}
	if err := verifyDirFDPrivate(fd); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

func verifyDirFDPrivate(fd int) error {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return fmt.Errorf("%w: not a directory", ErrInsecureDir)
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%w: wrong owner uid %d", ErrInsecureDir, st.Uid)
	}
	if st.Mode&0o077 != 0 {
		return fmt.Errorf("%w: mode %#o allows group/other access", ErrInsecureDir, st.Mode&0o777)
	}
	return nil
}

func (g *Generator) readCache(key string) (data []byte, width, height int, ok bool) {
	rel := path.Join(key[:2], key+".jpg")
	f, st, err := openRegularAtNoFollow(g.cacheFD, rel)
	if err != nil {
		return nil, 0, 0, false
	}
	defer func() { _ = f.Close() }()
	if st.Size() <= 0 || st.Size() > maxCacheReadBytes {
		return nil, 0, 0, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxCacheReadBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxCacheReadBytes {
		return nil, 0, 0, false
	}
	jcfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || jcfg.Width <= 0 || jcfg.Height <= 0 {
		return nil, 0, 0, false
	}
	return raw, jcfg.Width, jcfg.Height, true
}

// writeCache creates/verifies the shard directory via O_DIRECTORY|O_NOFOLLOW
// (fsyncing cacheFD if newly created), writes atomically via temp file + fsync
// + syscall.Renameat + shard Fsync, and evicts oldest entries if over MaxCacheBytes.
func (g *Generator) writeCache(key string, data []byte) error {
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()

	shard := key[:2]
	createdShard := false
	if err := syscall.Mkdirat(g.cacheFD, shard, 0o700); err == nil {
		createdShard = true
	} else if !errors.Is(err, syscall.EEXIST) {
		return err
	}
	if createdShard {
		if err := syscall.Fsync(g.cacheFD); err != nil {
			return err
		}
	}

	shardFD, err := syscall.Openat(g.cacheFD, shard, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open shard %s: %w", ErrInsecureDir, shard, err)
	}
	defer func() { _ = syscall.Close(shardFD) }()
	if err := verifyDirFDPrivate(shardFD); err != nil {
		return err
	}

	tmpName := "." + key + "-" + rand.Text()[:12] + ".tmp"
	finalName := key + ".jpg"

	fd, err := syscall.Openat(shardFD, tmpName, syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmpName)
	cleanup := true
	defer func() {
		if cleanup {
			_ = syscall.Unlinkat(shardFD, tmpName)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := syscall.Renameat(shardFD, tmpName, shardFD, finalName); err != nil {
		return err
	}
	cleanup = false
	if err := syscall.Fsync(shardFD); err != nil {
		return err
	}

	// Looking through the whole folder each time would take longer than the picture.
	if g.cacheSize >= 0 {
		g.cacheSize += int64(len(data))
	}
	if g.cacheSize < 0 || g.cacheSize > g.maxCacheBytes {
		g.tidyCacheLocked()
	}
	return nil
}

// tidyCacheLocked counts what the cache holds, removes what a killed worker left
// behind, and deletes the oldest pictures when there are too many.
func (g *Generator) tidyCacheLocked() {
	type entry struct {
		shard string
		name  string
		size  int64
		mtime time.Time
	}
	var (
		total   int64
		entries []entry
	)
	shards, err := os.ReadDir(g.cacheDir)
	if err != nil {
		return
	}
	for _, sh := range shards {
		if !sh.IsDir() || len(sh.Name()) != 2 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(g.cacheDir, sh.Name()))
		if err != nil {
			continue
		}
		for _, fi := range files {
			if strings.HasSuffix(fi.Name(), ".tmp") { // nobody else writes at this moment
				_ = os.Remove(filepath.Join(g.cacheDir, sh.Name(), fi.Name()))
				continue
			}
			if fi.IsDir() || !strings.HasSuffix(fi.Name(), ".jpg") {
				continue
			}
			info, err := fi.Info()
			if err != nil {
				continue
			}
			total += info.Size()
			entries = append(entries, entry{
				shard: sh.Name(),
				name:  fi.Name(),
				size:  info.Size(),
				mtime: info.ModTime(),
			})
		}
	}
	defer func() { g.cacheSize = total }()
	if total <= g.maxCacheBytes {
		return
	}
	enough := g.maxCacheBytes / 10 * 9 // so that the next one doesn't look again
	slices.SortFunc(entries, func(a, b entry) int {
		if a.mtime.Before(b.mtime) {
			return -1
		}
		if a.mtime.After(b.mtime) {
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	for _, e := range entries {
		if total <= enough {
			break
		}
		if shardFD, err := syscall.Openat(g.cacheFD, e.shard, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0); err == nil {
			if err := syscall.Unlinkat(shardFD, e.name); err == nil {
				total -= e.size
			}
			_ = syscall.Close(shardFD)
		}
	}
}

// resizeBoxCompositeWhite downscales src using area-average (box) filtering
// with int64 coordinate arithmetic (no 32-bit overflow, no nearest-neighbor
// aliasing) and composites non-opaque pixels onto a solid white background so
// transparent PNG/GIF logos never render as black rectangles in JPEG.
func resizeBoxCompositeWhite(ctx context.Context, src image.Image, maxEdge int) (*image.RGBA, error) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1)), nil
	}
	dw, dh := sw, sh
	if sw > maxEdge || sh > maxEdge {
		if sw >= sh {
			dw = maxEdge
			dh = max(1, int((int64(sh)*int64(maxEdge))/int64(sw)))
		} else {
			dh = maxEdge
			dw = max(1, int((int64(sw)*int64(maxEdge))/int64(sh)))
		}
	}

	at := colorsOf(src)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if dw == sw && dh == sh {
		for y := range dh {
			for x := range dw {
				dst.SetRGBA(x, y, compositeWhite(at(b.Min.X+x, b.Min.Y+y)))
			}
		}
		return dst, nil
	}

	for y := range dh {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		y0 := b.Min.Y + int((int64(y)*int64(sh))/int64(dh))
		y1 := b.Min.Y + int((int64(y+1)*int64(sh))/int64(dh))
		if y1 <= y0 {
			y1 = y0 + 1
		}
		if y1 > b.Max.Y {
			y1 = b.Max.Y
		}
		for x := range dw {
			x0 := b.Min.X + int((int64(x)*int64(sw))/int64(dw))
			x1 := b.Min.X + int((int64(x+1)*int64(sw))/int64(dw))
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if x1 > b.Max.X {
				x1 = b.Max.X
			}
			var rSum, gSum, bSum, count uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := compositeWhite(at(sx, sy))
					rSum += uint64(c.R)
					gSum += uint64(c.G)
					bSum += uint64(c.B)
					count++
				}
			}
			if count == 0 {
				dst.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			} else {
				dst.SetRGBA(x, y, color.RGBA{
					R: uint8(rSum / count), //nolint:gosec // average of uint8 fits in uint8
					G: uint8(gSum / count), //nolint:gosec // average of uint8 fits in uint8
					B: uint8(bSum / count), //nolint:gosec // average of uint8 fits in uint8
					A: 255,
				})
			}
		}
	}
	return dst, nil
}

// compositeWhite alpha-blends a premultiplied color over opaque white (0xffff).
func compositeWhite(c color.RGBA64) color.RGBA {
	invA := 0xffff - uint32(c.A)
	return color.RGBA{
		R: uint8((uint32(c.R) + invA) >> 8), //nolint:gosec // <= 0xffff >> 8 fits in uint8
		G: uint8((uint32(c.G) + invA) >> 8), //nolint:gosec // <= 0xffff >> 8 fits in uint8
		B: uint8((uint32(c.B) + invA) >> 8), //nolint:gosec // <= 0xffff >> 8 fits in uint8
		A: 255,
	}
}

// colorsOf returns how to read one pixel. Each At of an image makes a value
// that has to be cleaned up, which for a large picture is as much as the picture.
func colorsOf(src image.Image) func(x, y int) color.RGBA64 {
	if fast, ok := src.(image.RGBA64Image); ok {
		return fast.RGBA64At
	}
	return func(x, y int) color.RGBA64 {
		return color.RGBA64Model.Convert(src.At(x, y)).(color.RGBA64)
	}
}

// readJPEGExifOrientation extracts EXIF Orientation tag (1..8) from APP1/TIFF
// headers without external dependencies. Returns 1 if absent or malformed.
func readJPEGExifOrientation(r io.Reader) int {
	const maxScan = 64 << 10
	data, err := io.ReadAll(io.LimitReader(r, maxScan))
	if err != nil || len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xff {
			return 1
		}
		for pos < len(data) && data[pos] == 0xff {
			pos++
		}
		if pos >= len(data) {
			return 1
		}
		marker := data[pos]
		pos++
		if marker == 0xd9 || marker == 0xda { // EOI or SOS
			return 1
		}
		if pos+2 > len(data) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(data) {
			return 1
		}
		seg := data[pos+2 : pos+segLen]
		pos += segLen
		if marker == 0xe1 && len(seg) > 14 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return parseTIFFOrientation(seg[6:])
		}
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(tiff) {
		return 1
	}
	numEntries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	for i := range numEntries {
		off := ifdOff + 2 + i*12
		if off+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[off : off+2])
		typ := bo.Uint16(tiff[off+2 : off+4])
		cnt := bo.Uint32(tiff[off+4 : off+8])
		if tag == 0x0112 && typ == 3 && cnt == 1 {
			val := int(bo.Uint16(tiff[off+8 : off+10]))
			if val >= 1 && val <= 8 {
				return val
			}
		}
	}
	return 1
}

// applyExifOrientation transforms an already-downscaled thumbnail for EXIF
// orientations 2..8 (fast because thumbnail <= 1024x1024).
func applyExifOrientation(src *image.RGBA, orientation int) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	switch orientation {
	case 2: // flip horizontal
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				dst.SetRGBA(w-1-x, y, src.RGBAAt(x, y))
			}
		}
		return dst
	case 3: // rotate 180
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				dst.SetRGBA(w-1-x, h-1-y, src.RGBAAt(x, y))
			}
		}
		return dst
	case 4: // flip vertical
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				dst.SetRGBA(x, h-1-y, src.RGBAAt(x, y))
			}
		}
		return dst
	case 5: // transpose
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := range h {
			for x := range w {
				dst.SetRGBA(y, x, src.RGBAAt(x, y))
			}
		}
		return dst
	case 6: // rotate 90 CW
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := range h {
			for x := range w {
				dst.SetRGBA(h-1-y, x, src.RGBAAt(x, y))
			}
		}
		return dst
	case 7: // transverse
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := range h {
			for x := range w {
				dst.SetRGBA(h-1-y, w-1-x, src.RGBAAt(x, y))
			}
		}
		return dst
	case 8: // rotate 270 CW (90 CCW)
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := range h {
			for x := range w {
				dst.SetRGBA(y, w-1-x, src.RGBAAt(x, y))
			}
		}
		return dst
	default:
		return src
	}
}

// weightedScheduler enforces strict FIFO weighted concurrency (capacity 2:
// two weight-1 normal jobs concurrently, or one weight-2 heavy job alone)
// with immediate context cancellation checks and zero waiter leaks.
type weightedScheduler struct {
	mu       sync.Mutex
	capacity int
	used     int
	waiters  []*schedWaiter
}

type schedWaiter struct {
	weight int
	ready  chan struct{}
}

func newWeightedScheduler(capacity int) *weightedScheduler {
	return &weightedScheduler{capacity: capacity}
}

func (s *weightedScheduler) acquire(ctx context.Context, weight int) error {
	if weight <= 0 || weight > s.capacity {
		return errors.New("invalid scheduler weight")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	if len(s.waiters) == 0 && s.used+weight <= s.capacity {
		s.used += weight
		s.mu.Unlock()
		return nil
	}
	w := &schedWaiter{weight: weight, ready: make(chan struct{})}
	s.waiters = append(s.waiters, w)
	s.mu.Unlock()

	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			s.release(weight)
			return err
		}
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		select {
		case <-w.ready:
			s.used -= weight
			s.wakeLocked()
			s.mu.Unlock()
			return ctx.Err()
		default:
			for i, cand := range s.waiters {
				if cand == w {
					copy(s.waiters[i:], s.waiters[i+1:])
					s.waiters[len(s.waiters)-1] = nil
					s.waiters = s.waiters[:len(s.waiters)-1]
					break
				}
			}
			if len(s.waiters) == 0 {
				s.waiters = nil
			}
			s.wakeLocked()
			s.mu.Unlock()
			return ctx.Err()
		}
	}
}

func (s *weightedScheduler) release(weight int) {
	s.mu.Lock()
	if s.used < weight {
		s.mu.Unlock()
		panic(fmt.Sprintf("weightedScheduler underflow: used=%d release=%d", s.used, weight))
	}
	s.used -= weight
	s.wakeLocked()
	s.mu.Unlock()
}

func (s *weightedScheduler) wakeLocked() {
	for len(s.waiters) > 0 {
		next := s.waiters[0]
		if s.used+next.weight > s.capacity {
			return // FIFO head-of-line prevents >12 MP starvation.
		}
		s.waiters[0] = nil
		s.waiters = s.waiters[1:]
		s.used += next.weight
		close(next.ready)
	}
	if len(s.waiters) == 0 {
		s.waiters = nil
	}
}

func validateRelPath(p string) (string, error) {
	if p == "" || p == "." || strings.ContainsAny(p, "\\\x00") || !fs.ValidPath(p) {
		return "", ErrInvalidPath
	}
	return p, nil
}

// IsSupportedExt reports whether name has an image or video extension that
// Generator can thumbnail (or attempt via ExtraDecoder / VideoRenderer).
func IsSupportedExt(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return isImageExt(ext) || isVideoExt(ext)
}

func isImageExt(ext string) bool {
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".heic", ".heif", ".webp":
		return true
	default:
		return false
	}
}

func isVideoExt(ext string) bool {
	switch ext {
	case ".mp4", ".mov", ".mkv", ".webm", ".avi", ".m4v":
		return true
	default:
		return false
	}
}
