package thumb

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"

	"github.com/fipot/cubby/internal/access"
)

var (
	ErrUnsupported = errors.New("thumb: unsupported image or mount")
	ErrPixelBomb   = errors.New("thumb: image dimensions exceed safety limit")
)

type Service struct {
	dir       string
	maxPixels int64
	sem       chan struct{}
	enableS3  bool
	sf        singleflight.Group
}

func New(thumbsDir string, maxPixels int64, concurrency int, enableS3 bool) *Service {
	if maxPixels <= 0 {
		maxPixels = 50_000_000
	}
	if concurrency <= 0 {
		concurrency = 2
	}
	_ = os.MkdirAll(thumbsDir, 0o755)
	return &Service{
		dir:       thumbsDir,
		maxPixels: maxPixels,
		sem:       make(chan struct{}, concurrency),
		enableS3:  enableS3,
	}
}

func isThumbExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

// GetOrBuild returns the path to a cached JPEG thumbnail on disk, deduplicating
// concurrent cold-cache builds via singleflight under bounded semaphore control.
func (s *Service) GetOrBuild(ctx context.Context, h *access.Handle, mountID, relPath string, size int) (string, error) {
	if size <= 256 {
		size = 256
	} else {
		size = 512
	}
	if !h.Caps().Thumbnails && !s.enableS3 {
		return "", ErrUnsupported
	}
	if !isThumbExt(relPath) {
		return "", ErrUnsupported
	}
	st, err := h.Stat(ctx, relPath)
	if err != nil {
		return "", err
	}
	if st.IsDir {
		return "", ErrUnsupported
	}

	key := cacheKey(mountID, relPath, st.ModTime.UnixNano(), size)
	cachePath := filepath.Join(s.dir, key+".jpg")
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	ch := s.sf.DoChan(key, func() (any, error) {
		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return s.buildThumb(buildCtx, h, relPath, size, key, cachePath)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Service) buildThumb(ctx context.Context, h *access.Handle, relPath string, size int, key, cachePath string) (string, error) {
	// Acquire bounded concurrency semaphore
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	// Re-check cache after waiting on semaphore
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}

	rc, err := h.Open(ctx, relPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	// Step 1: DecodeConfig to guard against pixel bombs before full allocation
	cfg, format, err := image.DecodeConfig(rc)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if int64(cfg.Width)*int64(cfg.Height) > s.maxPixels {
		return "", ErrPixelBomb
	}

	orient := 1
	if format == "jpeg" {
		if _, err := rc.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		orient = readJPEGExifOrientation(rc)
	}
	if _, err := rc.Seek(0, io.SeekStart); err != nil {
		return "", err
	}

	src, _, err := image.Decode(rc)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsupported, err)
	}

	bounds := src.Bounds()
	w, hgt := bounds.Dx(), bounds.Dy()
	dstW, dstH := fitBox(w, hgt, size)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

	// Apply JPEG EXIF orientation (1..8). Because fitBox is symmetric in (w, h),
	// rotating/flipping the scaled RGBA image yields the exact same dimensions and
	// visual orientation as transforming before scaling while avoiding full-res copies.
	if orient >= 2 && orient <= 8 {
		dst = applyOrientation(dst, orient)
	}

	f, err := os.CreateTemp(s.dir, key+"-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := f.Name()
	_ = f.Chmod(0o644)
	if err := jpeg.Encode(f, dst, &jpeg.Options{Quality: 82}); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return cachePath, nil
}

// Prune evicts cached thumbnails older than maxAge and oldest thumbnails exceeding maxBytes.
// Also cleans up stale temporary files older than 1 hour. Returns total number of files removed.
func (s *Service) Prune(maxBytes int64, maxAge time.Duration) int {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	now := time.Now()
	removed := 0
	var kept []cacheFile
	var totalBytes int64

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		full := filepath.Join(s.dir, name)
		info, err := e.Info()
		if err != nil {
			continue
		}
		if strings.HasSuffix(name, ".tmp") {
			if now.Sub(info.ModTime()) > time.Hour {
				if os.Remove(full) == nil {
					removed++
				}
			}
			continue
		}
		if !strings.HasSuffix(name, ".jpg") {
			continue
		}
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			if os.Remove(full) == nil {
				removed++
			}
			continue
		}
		kept = append(kept, cacheFile{
			path:    full,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		totalBytes += info.Size()
	}

	if maxBytes > 0 && totalBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].modTime.Before(kept[j].modTime)
		})
		for _, cf := range kept {
			if totalBytes <= maxBytes {
				break
			}
			if os.Remove(cf.path) == nil {
				totalBytes -= cf.size
				removed++
			}
		}
	}
	return removed
}

func (s *Service) ServeHTTP(ctx context.Context, w http.ResponseWriter, r *http.Request, h *access.Handle, mountID, relPath string, size int) error {
	p, err := s.GetOrBuild(ctx, h, mountID, relPath, size)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, p)
	return nil
}

func cacheKey(mountID, relPath string, mtimeNano int64, size int) string {
	h := sha1.New()
	h.Write([]byte(mountID))
	h.Write([]byte{0})
	h.Write([]byte(relPath))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(mtimeNano, 10)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(size)))
	return hex.EncodeToString(h.Sum(nil))
}

func fitBox(w, h, maxDim int) (int, int) {
	if w <= 0 || h <= 0 {
		return 1, 1
	}
	if w <= maxDim && h <= maxDim {
		return w, h
	}
	if w >= h {
		nh := h * maxDim / w
		if nh < 1 {
			nh = 1
		}
		return maxDim, nh
	}
	nw := w * maxDim / h
	if nw < 1 {
		nw = 1
	}
	return nw, maxDim
}

// readJPEGExifOrientation scans JPEG APP1 EXIF headers for TIFF tag 0x0112 (Orientation, 1..8).
// Returns 1 on any missing/malformed EXIF data.
func readJPEGExifOrientation(r io.Reader) int {
	lr := io.LimitReader(r, 256*1024)
	var hdr [2]byte
	if _, err := io.ReadFull(lr, hdr[:]); err != nil || hdr[0] != 0xFF || hdr[1] != 0xD8 {
		return 1
	}
	var b [1]byte
	for {
		// Find marker prefix 0xFF
		for {
			if _, err := io.ReadFull(lr, b[:]); err != nil {
				return 1
			}
			if b[0] == 0xFF {
				break
			}
		}
		// Skip fill 0xFF bytes
		var marker byte
		for {
			if _, err := io.ReadFull(lr, b[:]); err != nil {
				return 1
			}
			if b[0] != 0xFF {
				marker = b[0]
				break
			}
		}
		// EOI or SOS: stop scanning
		if marker == 0xD9 || marker == 0xDA || marker == 0x00 {
			return 1
		}
		// Standalone markers without length
		if (marker >= 0xD0 && marker <= 0xD8) || marker == 0x01 {
			continue
		}
		var lenBuf [2]byte
		if _, err := io.ReadFull(lr, lenBuf[:]); err != nil {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:]))
		if segLen < 2 {
			return 1
		}
		payloadLen := segLen - 2
		if marker == 0xE1 && payloadLen >= 14 {
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(lr, payload); err != nil {
				return 1
			}
			if orient := parseExifOrientation(payload); orient >= 1 && orient <= 8 {
				return orient
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, lr, int64(payloadLen)); err != nil {
			return 1
		}
	}
}

func parseExifOrientation(payload []byte) int {
	if len(payload) < 14 || string(payload[:6]) != "Exif\x00\x00" {
		return 0
	}
	tiff := payload[6:]
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	ifdOffU := bo.Uint32(tiff[4:8])
	if ifdOffU < 8 || uint64(ifdOffU)+2 > uint64(len(tiff)) {
		return 0
	}
	ifdOff := int(ifdOffU)
	numEntries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	if numEntries > 1024 {
		numEntries = 1024
	}
	for i := 0; i < numEntries; i++ {
		eOff := ifdOff + 2 + i*12
		if eOff+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[eOff : eOff+2])
		if tag != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[eOff+2 : eOff+4])
		cnt := bo.Uint32(tiff[eOff+4 : eOff+8])
		if typ == 3 && cnt == 1 {
			val := int(bo.Uint16(tiff[eOff+8 : eOff+10]))
			if val >= 1 && val <= 8 {
				return val
			}
		}
		return 0
	}
	return 0
}

func applyOrientation(src *image.RGBA, orient int) *image.RGBA {
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()
	var dst *image.RGBA
	switch orient {
	case 2, 3, 4:
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	case 5, 6, 7, 8:
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	default:
		return src
	}

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch orient {
			case 2: // Mirror horizontal
				dx, dy = w-1-x, y
			case 3: // Rotate 180
				dx, dy = w-1-x, h-1-y
			case 4: // Mirror vertical
				dx, dy = x, h-1-y
			case 5: // Transpose
				dx, dy = y, x
			case 6: // Rotate 90 CW
				dx, dy = h-1-y, x
			case 7: // Transverse
				dx, dy = h-1-y, w-1-x
			case 8: // Rotate 270 CW (90 CCW)
				dx, dy = y, w-1-x
			}
			si := y*src.Stride + x*4
			di := dy*dst.Stride + dx*4
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}
