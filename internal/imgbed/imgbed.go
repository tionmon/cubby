package imgbed

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	// MaxUploadBytes is the maximum raw image size accepted (32 MiB).
	MaxUploadBytes = 32 << 20
	// DefaultQuality is the default JPEG re-encoding quality.
	DefaultQuality = 85
	// MaxPixels guards against decompression bombs before full image decode.
	MaxPixels = 50_000_000
	// MaxFilenameLen caps generated filenames at 120 bytes/characters.
	MaxFilenameLen = 120
)

var (
	ErrTooLarge          = errors.New("imgbed: image exceeds maximum allowed size")
	ErrUnsupportedFormat = errors.New("imgbed: unsupported or unsafe image format")
	ErrEmptyImage        = errors.New("imgbed: empty image payload")
	ErrNoWritableMount   = errors.New("imgbed: no writable mount available")
	ErrPixelBomb         = errors.New("imgbed: image dimensions exceed safety limit")
)

// disallowedExts explicitly rejects active/markup/script extensions even if
// uploaded with spoofed or polyglot image magic bytes.
var disallowedExts = map[string]bool{
	".svg":   true,
	".svgz":  true,
	".html":  true,
	".htm":   true,
	".xhtml": true,
	".xml":   true,
	".js":    true,
	".mjs":   true,
	".cjs":   true,
	".css":   true,
	".php":   true,
	".phtml": true,
	".jsp":   true,
	".asp":   true,
	".aspx":  true,
	".swf":   true,
	".pdf":   true,
}

// UploadReq describes an image bed upload (PicGo / ShareX / Typora / web).
type UploadReq struct {
	MountID   string
	Dir       string
	Filename  string
	Reader    io.Reader
	StripEXIF bool // strip EXIF/GPS metadata on JPEG/PNG (handlers should default to true)
	MaxWidth  int  // optional proportional max width; 0 keeps original dimensions
	Quality   int  // JPEG encoding quality (1..100); <= 0 defaults to 85
}

// UploadResult is returned after an image is stored and linked via /r/{token}/{filename}.
type UploadResult struct {
	URL      string `json:"url"`
	Markdown string `json:"markdown"`
	Filename string `json:"filename"`
	MountID  string `json:"mount_id"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	ShareID  string `json:"share_id"`
	Token    string `json:"token"`
}

// Service manages image bed uploads backed by Cubby mounts and revocable direct links.
type Service struct {
	guard    *access.Guard
	shareSvc *share.Service
	maxBytes int64
	nowFn    func() time.Time
}

// New constructs an image bed Service.
func New(guard *access.Guard, shareSvc *share.Service) *Service {
	return &Service{
		guard:    guard,
		shareSvc: shareSvc,
		maxBytes: MaxUploadBytes,
		nowFn:    time.Now,
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Upload validates, optionally strips EXIF / resizes, stores an image, and creates a
// stable revocable direct raw link (/r/{token}/{filename}).
func (s *Service) Upload(ctx context.Context, p access.Principal, req UploadReq) (*UploadResult, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if (!p.HasScope("files:write") && !p.HasScope("mcp")) || (!p.HasScope("shares") && !p.HasScope("mcp")) {
		return nil, access.ErrForbidden
	}
	if req.Reader == nil {
		return nil, ErrEmptyImage
	}

	// Reject dangerous extensions early before reading payload.
	rawBase := extractBase(req.Filename)
	rawExt := strings.ToLower(filepath.Ext(rawBase))
	if disallowedExts[rawExt] {
		return nil, fmt.Errorf("%w: disallowed extension %q", ErrUnsupportedFormat, rawExt)
	}

	mountID := strings.TrimSpace(req.MountID)
	if mountID == "" {
		mounts, err := s.guard.ListMountsForUser(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, m := range mounts {
			if !m.ReadOnly && m.Perm.Has(access.PermWrite) {
				mountID = m.ID
				break
			}
		}
		if mountID == "" {
			return nil, ErrNoWritableMount
		}
	}

	dir := strings.TrimSpace(req.Dir)
	if dir == "" {
		dir = s.now().Format("images/2006/01")
	}
	cleanDir, err := vfs.CleanRel(dir)
	if err != nil {
		return nil, err
	}

	h, _, err := s.guard.ForUser(ctx, p, mountID, cleanDir, access.PermWrite)
	if err != nil {
		return nil, err
	}

	maxBytes := s.maxBytes
	if maxBytes <= 0 {
		maxBytes = MaxUploadBytes
	}
	raw, err := io.ReadAll(io.LimitReader(req.Reader, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, ErrEmptyImage
	}
	if int64(len(raw)) > maxBytes {
		return nil, ErrTooLarge
	}

	format, ext, err := detectImageFormat(raw, rawExt)
	if err != nil {
		return nil, err
	}

	outBytes, width, height, err := processImage(raw, format, req.StripEXIF, req.MaxWidth, req.Quality)
	if err != nil {
		return nil, err
	}

	// Ensure every parent directory segment exists (compatible with local, S3, and WebDAV).
	if cleanDir != "" {
		parts := strings.Split(cleanDir, "/")
		cur := ""
		for _, seg := range parts {
			if cur == "" {
				cur = seg
			} else {
				cur = cur + "/" + seg
			}
			if mkErr := h.Mkdir(ctx, cur); mkErr != nil && !errors.Is(mkErr, vfs.ErrExist) {
				return nil, mkErr
			}
		}
	}

	stem := sanitizeStem(rawBase, rawExt)
	now := s.now()
	var savedName, savedRelPath string
	for attempt := 0; attempt < 8; attempt++ {
		cand := buildFilename(now, stem, ext)
		rel := cand
		if cleanDir != "" {
			rel = cleanDir + "/" + cand
		}
		// Check for collision when handle has read permission; ignore ErrForbidden on write-only handles.
		if _, stErr := h.Stat(ctx, rel); stErr != nil {
			if errors.Is(stErr, vfs.ErrNotFound) || errors.Is(stErr, access.ErrForbidden) {
				savedName = cand
				savedRelPath = rel
				break
			}
			return nil, stErr
		}
	}
	if savedName == "" {
		savedName = buildFilename(now, stem, ext)
		savedRelPath = savedName
		if cleanDir != "" {
			savedRelPath = cleanDir + "/" + savedName
		}
	}

	wc, err := h.Create(ctx, savedRelPath, int64(len(outBytes)))
	if err != nil {
		return nil, err
	}
	if _, werr := wc.Write(outBytes); werr != nil {
		_ = wc.Close()
		_ = h.RollbackCreate(ctx, savedRelPath)
		return nil, werr
	}
	if cerr := wc.Close(); cerr != nil {
		_ = h.RollbackCreate(ctx, savedRelPath)
		return nil, cerr
	}

	sh, err := s.shareSvc.EnsureDirectLink(ctx, p, mountID, savedRelPath)
	if err != nil {
		_ = h.RollbackCreate(ctx, savedRelPath)
		return nil, err
	}

	token := sh.ID
	if sh.Slug != "" {
		token = sh.Slug
	}
	rawURL := "/r/" + url.PathEscape(token) + "/" + url.PathEscape(savedName)
	markdown := fmt.Sprintf("![%s](%s)", savedName, rawURL)

	return &UploadResult{
		URL:      rawURL,
		Markdown: markdown,
		Filename: savedName,
		MountID:  mountID,
		Path:     savedRelPath,
		Size:     int64(len(outBytes)),
		Width:    width,
		Height:   height,
		ShareID:  sh.ID,
		Token:    token,
	}, nil
}

// detectImageFormat sniffs the payload using http.DetectContentType plus magic bytes
// and rejects non-raster/XSS-capable formats (SVG, HTML, XML, etc.).
func detectImageFormat(raw []byte, rawExt string) (format string, canonicalExt string, err error) {
	if disallowedExts[rawExt] {
		return "", "", fmt.Errorf("%w: disallowed extension %q", ErrUnsupportedFormat, rawExt)
	}
	// Extra guard against SVG/HTML/XML content regardless of extension.
	sniff := http.DetectContentType(raw)
	switch sniff {
	case "image/jpeg":
		if len(raw) < 3 || raw[0] != 0xFF || raw[1] != 0xD8 || raw[2] != 0xFF {
			return "", "", ErrUnsupportedFormat
		}
		return "jpeg", ".jpg", nil
	case "image/png":
		if len(raw) < 8 || !bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return "", "", ErrUnsupportedFormat
		}
		return "png", ".png", nil
	case "image/gif":
		if len(raw) < 6 || (string(raw[:6]) != "GIF87a" && string(raw[:6]) != "GIF89a") {
			return "", "", ErrUnsupportedFormat
		}
		return "gif", ".gif", nil
	case "image/webp":
		if !isValidWebPMagic(raw) {
			return "", "", ErrUnsupportedFormat
		}
		return "webp", ".webp", nil
	default:
		// Also check WebP VP8X/VP8L/VP8 header directly in case of short/extended payloads
		// that still satisfy RIFF....WEBP.
		if isValidWebPMagic(raw) {
			return "webp", ".webp", nil
		}
		return "", "", fmt.Errorf("%w: detected %q", ErrUnsupportedFormat, sniff)
	}
}

func isValidWebPMagic(raw []byte) bool {
	if len(raw) < 16 {
		return false
	}
	if string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return false
	}
	chunk := string(raw[12:16])
	return chunk == "VP8 " || chunk == "VP8L" || chunk == "VP8X"
}

func processImage(raw []byte, format string, stripEXIF bool, maxWidth int, quality int) ([]byte, int, int, error) {
	switch format {
	case "gif":
		cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || fmtName != "gif" || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, 0, 0, fmt.Errorf("%w: invalid gif header", ErrUnsupportedFormat)
		}
		if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
			return nil, 0, 0, ErrPixelBomb
		}
		// Keep original bytes untouched to preserve animations.
		return raw, cfg.Width, cfg.Height, nil

	case "webp":
		w, h, err := decodeWebPDimensions(raw)
		if err != nil {
			return nil, 0, 0, err
		}
		if int64(w)*int64(h) > MaxPixels {
			return nil, 0, 0, ErrPixelBomb
		}
		// Keep original bytes untouched to preserve WebP/animated encoding.
		return raw, w, h, nil

	case "jpeg", "png":
		cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || fmtName != format || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, 0, 0, fmt.Errorf("%w: invalid %s header", ErrUnsupportedFormat, format)
		}
		if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
			return nil, 0, 0, ErrPixelBomb
		}
		if !stripEXIF && maxWidth <= 0 {
			return raw, cfg.Width, cfg.Height, nil
		}

		orient := 1
		if format == "jpeg" {
			orient = readJPEGExifOrientation(bytes.NewReader(raw))
		}

		src, _, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, 0, 0, fmt.Errorf("%w: decode %s: %v", ErrUnsupportedFormat, format, err)
		}

		var work image.Image = src
		if format == "jpeg" && orient >= 2 && orient <= 8 {
			work = applyOrientation(toNRGBA(src), orient)
		}

		b := work.Bounds()
		w, h := b.Dx(), b.Dy()
		if maxWidth > 0 && w > maxWidth {
			newW := maxWidth
			newH := int(math.Round(float64(h) * float64(newW) / float64(w)))
			if newH < 1 {
				newH = 1
			}
			dst := image.NewNRGBA(image.Rect(0, 0, newW, newH))
			draw.CatmullRom.Scale(dst, dst.Bounds(), work, b, draw.Src, nil)
			work = dst
			w, h = newW, newH
		}

		var buf bytes.Buffer
		if format == "jpeg" {
			q := quality
			if q <= 0 {
				q = DefaultQuality
			}
			if q > 100 {
				q = 100
			}
			if err := jpeg.Encode(&buf, work, &jpeg.Options{Quality: q}); err != nil {
				return nil, 0, 0, err
			}
		} else {
			if err := png.Encode(&buf, work); err != nil {
				return nil, 0, 0, err
			}
		}
		return buf.Bytes(), w, h, nil

	default:
		return nil, 0, 0, ErrUnsupportedFormat
	}
}

func decodeWebPDimensions(raw []byte) (int, int, error) {
	if !isValidWebPMagic(raw) {
		return 0, 0, ErrUnsupportedFormat
	}
	if cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil && fmtName == "webp" && cfg.Width > 0 && cfg.Height > 0 {
		return cfg.Width, cfg.Height, nil
	}
	// Extended/animated WebP (VP8X) is not decoded by golang.org/x/image/webp;
	// parse canvas dimensions directly from the VP8X chunk header (RFC 9649).
	if string(raw[12:16]) == "VP8X" && len(raw) >= 30 {
		chunkSize := binary.LittleEndian.Uint32(raw[16:20])
		if chunkSize >= 10 {
			w := 1 + (int(raw[24]) | int(raw[25])<<8 | int(raw[26])<<16)
			h := 1 + (int(raw[27]) | int(raw[28])<<8 | int(raw[29])<<16)
			if w > 0 && h > 0 {
				return w, h, nil
			}
		}
	}
	return 0, 0, fmt.Errorf("%w: invalid webp image", ErrUnsupportedFormat)
}

func extractBase(filename string) string {
	s := strings.TrimSpace(strings.ReplaceAll(filename, `\`, "/"))
	if s == "" {
		return ""
	}
	base := path.Base(s)
	if base == "." || base == "/" || base == ".." {
		return ""
	}
	return base
}

func sanitizeStem(base, ext string) string {
	stem := base
	if ext != "" && len(stem) >= len(ext) && strings.EqualFold(stem[len(stem)-len(ext):], ext) {
		stem = stem[:len(stem)-len(ext)]
	}
	var b strings.Builder
	prevDash := false
	for _, r := range stem {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '.' || unicode.IsSpace(r):
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if out == "" {
		return "image"
	}
	if _, err := vfs.CleanRel(out); err != nil {
		return "image"
	}
	return out
}

func buildFilename(now time.Time, stem, ext string) string {
	var rnd [2]byte
	_, _ = rand.Read(rnd[:])
	prefix := now.Format("20060102_150405") + "_" + hex.EncodeToString(rnd[:]) + "_"
	maxStemBytes := MaxFilenameLen - len(prefix) - len(ext)
	if maxStemBytes < 1 {
		maxStemBytes = 1
	}
	trimmed := truncateUTF8(stem, maxStemBytes)
	trimmed = strings.TrimRight(trimmed, "-_.")
	if trimmed == "" {
		trimmed = "image"
	}
	return prefix + trimmed + ext
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func toNRGBA(src image.Image) *image.NRGBA {
	if n, ok := src.(*image.NRGBA); ok && n.Bounds().Min == (image.Point{}) {
		return n
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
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
		for {
			if _, err := io.ReadFull(lr, b[:]); err != nil {
				return 1
			}
			if b[0] == 0xFF {
				break
			}
		}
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
		if marker == 0xD9 || marker == 0xDA || marker == 0x00 {
			return 1
		}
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

func applyOrientation(src *image.NRGBA, orient int) *image.NRGBA {
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()
	var dst *image.NRGBA
	switch orient {
	case 2, 3, 4:
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	case 5, 6, 7, 8:
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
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
