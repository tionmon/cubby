package imgbed

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
)

type testEnv struct {
	ctx      context.Context
	dir      string
	roDir    string
	rwDir    string
	guard    *access.Guard
	shareSvc *share.Service
	svc      *Service
	admin    access.Principal
	db       *store.DB
}

func setupTestEnv(t *testing.T, includeROFirst bool) *testEnv {
	t.Helper()
	dir := t.TempDir()
	roDir := filepath.Join(dir, "readonly")
	rwDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(roDir, 0o755)
	_ = os.MkdirAll(rwDir, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	if includeROFirst {
		cfg.QuickMounts = []config.MountSpec{
			{
				ID: "ro", Name: "ReadOnly", Driver: "local", ReadOnly: true, Source: "cli",
				Config: map[string]string{"path": roDir},
			},
			{
				ID: "home", Name: "Home", Driver: "local", Source: "cli",
				Config: map[string]string{"path": rwDir},
			},
		}
	} else {
		cfg.QuickMounts = []config.MountSpec{
			{
				ID: "home", Name: "Home", Driver: "local", Source: "cli",
				Config: map[string]string{"path": rwDir},
			},
		}
	}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	authSvc, err := auth.NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	u, err := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })

	shareSvc := share.New(db, g, authSvc, cfg)
	svc := New(g, shareSvc)
	svc.nowFn = func() time.Time {
		return time.Date(2026, 4, 15, 9, 30, 45, 0, time.UTC)
	}

	return &testEnv{
		ctx:      ctx,
		dir:      dir,
		roDir:    roDir,
		rwDir:    rwDir,
		guard:    g,
		shareSvc: shareSvc,
		svc:      svc,
		admin:    access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role},
		db:       db,
	}
}

// buildJPEGWithExif encodes an image to JPEG and injects an APP1 EXIF segment
// containing TIFF Orientation (tag 0x0112) and a dummy GPS/Make string so tests
// can verify both orientation correction and EXIF metadata stripping.
func buildJPEGWithExif(t *testing.T, img image.Image, orient uint16) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	b := raw.Bytes()
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		t.Fatal("invalid jpeg SOI")
	}

	// Build minimal little-endian TIFF IFD0 with 2 entries:
	//   0x010F (Make ASCII "GPS_SECRET_CAM\x00")
	//   0x0112 (Orientation SHORT = orient)
	makeVal := []byte("GPS_SECRET_CAM\x00")
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8)) // IFD0 offset
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2)) // 2 entries

	dataOffset := uint32(8 + 2 + 2*12 + 4)
	// Entry 1: Make (0x010F), ASCII (2), count=len(makeVal), offset=dataOffset
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x010F))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(len(makeVal)))
	_ = binary.Write(&tiff, binary.LittleEndian, dataOffset)

	// Entry 2: Orientation (0x0112), SHORT (3), count=1, value=orient
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, orient)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))

	// Next IFD offset = 0
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	tiff.Write(makeVal)

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(b[2:])
	return out.Bytes()
}

// buildPNGWithText encodes img to PNG and injects a tEXt metadata chunk before IEND.
func buildPNGWithText(t *testing.T, img image.Image, key, val string) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	b := raw.Bytes()
	// IEND chunk is the final 12 bytes (4 len + 4 "IEND" + 4 crc).
	if len(b) < 20 || string(b[len(b)-8:len(b)-4]) != "IEND" {
		t.Fatal("unexpected PNG structure")
	}
	textData := append([]byte(key), 0)
	textData = append(textData, []byte(val)...)

	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(textData)))
	chunk.WriteString("tEXt")
	chunk.Write(textData)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), textData...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	var out bytes.Buffer
	out.Write(b[:len(b)-12])
	out.Write(chunk.Bytes())
	out.Write(b[len(b)-12:])
	return out.Bytes()
}

// buildMinimalVP8X constructs a valid minimal extended WebP (VP8X) payload with dimensions w x h.
func buildMinimalVP8X(w, h int) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(22)) // file size - 8
	buf.WriteString("WEBP")
	buf.WriteString("VP8X")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(10)) // VP8X chunk size
	buf.Write([]byte{0x02, 0x00, 0x00, 0x00})               // animation flag
	wm1 := w - 1
	hm1 := h - 1
	buf.Write([]byte{byte(wm1), byte(wm1 >> 8), byte(wm1 >> 16)})
	buf.Write([]byte{byte(hm1), byte(hm1 >> 8), byte(hm1 >> 16)})
	return buf.Bytes()
}

func TestUploadJPEGStripEXIFOrientAndResize(t *testing.T) {
	env := setupTestEnv(t, true)

	// 40x20 image: top-left quadrant red, rest blue.
	// With EXIF orientation=6 (Rotate 90 CW), output becomes 20x40 and top-left red moves to top-right!
	src := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			if x < 10 && y < 10 {
				src.SetRGBA(x, y, color.RGBA{R: 240, G: 10, B: 10, A: 255})
			} else {
				src.SetRGBA(x, y, color.RGBA{R: 10, G: 20, B: 240, A: 255})
			}
		}
	}
	jpegBytes := buildJPEGWithExif(t, src, 6)
	if !bytes.Contains(jpegBytes, []byte("GPS_SECRET_CAM")) {
		t.Fatal("test fixture missing EXIF marker")
	}

	// MountID="" should skip read-only mount "ro" and select "home".
	res, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		Filename:  "../../vacation (1) [photo].jpeg",
		Reader:    bytes.NewReader(jpegBytes),
		StripEXIF: true,
		Quality:   90,
	})
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}

	if res.MountID != "home" {
		t.Fatalf("expected auto-picked mount 'home', got %q", res.MountID)
	}
	if !strings.HasPrefix(res.Path, "images/2026/04/20260415_093045_") || !strings.HasSuffix(res.Filename, "_vacation-1-photo.jpg") {
		t.Fatalf("unexpected path/filename: path=%q filename=%q", res.Path, res.Filename)
	}
	if res.Width != 20 || res.Height != 40 {
		t.Fatalf("expected rotated 20x40, got %dx%d", res.Width, res.Height)
	}
	if !strings.HasPrefix(res.URL, "/r/"+res.Token+"/") {
		t.Fatalf("unexpected URL %q for token %q", res.URL, res.Token)
	}
	if res.Markdown != "!["+res.Filename+"]("+res.URL+")" {
		t.Fatalf("unexpected markdown %q", res.Markdown)
	}
	if res.ShareID == "" || res.Token == "" {
		t.Fatalf("missing share_id/token: %+v", res)
	}

	// Verify saved file exists, EXIF/GPS metadata is gone, and rotation was applied.
	diskPath := filepath.Join(env.rwDir, filepath.FromSlash(res.Path))
	saved, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if int64(len(saved)) != res.Size {
		t.Fatalf("size mismatch: disk=%d result=%d", len(saved), res.Size)
	}
	if bytes.Contains(saved, []byte("GPS_SECRET_CAM")) || bytes.Contains(saved, []byte("Exif\x00\x00")) {
		t.Fatal("expected EXIF/GPS metadata to be completely stripped")
	}
	decoded, err := jpeg.Decode(bytes.NewReader(saved))
	if err != nil {
		t.Fatalf("decode saved jpeg: %v", err)
	}
	if decoded.Bounds().Dx() != 20 || decoded.Bounds().Dy() != 40 {
		t.Fatalf("decoded dimensions mismatch: %v", decoded.Bounds())
	}
	// Top-left red pixel rotated 90 CW should now be near top-right (16, 4).
	r, _, b, _ := decoded.At(16, 4).RGBA()
	if r <= b {
		t.Fatalf("expected rotated pixel at (16,4) to be reddish, got r=%d b=%d", r, b)
	}

	// Verify JSON tags match exact API contract.
	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(rawJSON, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"url", "markdown", "filename", "mount_id", "path", "size", "width", "height", "share_id", "token"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing JSON key %q in %s", key, string(rawJSON))
		}
	}

	// Verify proportional MaxWidth resize on 100x50 JPEG.
	wide := image.NewRGBA(image.Rect(0, 0, 100, 50))
	var wideBuf bytes.Buffer
	_ = jpeg.Encode(&wideBuf, wide, &jpeg.Options{Quality: 85})
	res2, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID:   "home",
		Dir:       "custom/sub",
		Filename:  "wide.jpg",
		Reader:    bytes.NewReader(wideBuf.Bytes()),
		StripEXIF: true,
		MaxWidth:  20,
	})
	if err != nil {
		t.Fatalf("resize upload failed: %v", err)
	}
	if res2.Width != 20 || res2.Height != 10 {
		t.Fatalf("expected resized 20x10, got %dx%d", res2.Width, res2.Height)
	}
	if !strings.HasPrefix(res2.Path, "custom/sub/") {
		t.Fatalf("expected custom/sub prefix, got %q", res2.Path)
	}
}

func TestUploadPNGStripsMetadataAndPreservesAlpha(t *testing.T) {
	env := setupTestEnv(t, false)

	img := image.NewNRGBA(image.Rect(0, 0, 30, 20))
	img.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 200, B: 30, A: 0})   // transparent
	img.SetNRGBA(15, 10, color.NRGBA{R: 255, G: 0, B: 0, A: 128}) // semi-transparent

	pngBytes := buildPNGWithText(t, img, "GPS", "SECRET_LAT_LON")
	if !bytes.Contains(pngBytes, []byte("SECRET_LAT_LON")) {
		t.Fatal("fixture missing tEXt chunk")
	}

	res, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID:   "home",
		Filename:  "icon.png",
		Reader:    bytes.NewReader(pngBytes),
		StripEXIF: true,
	})
	if err != nil {
		t.Fatalf("PNG upload failed: %v", err)
	}
	saved, err := os.ReadFile(filepath.Join(env.rwDir, filepath.FromSlash(res.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(saved, []byte("SECRET_LAT_LON")) {
		t.Fatal("expected PNG tEXt metadata to be stripped")
	}
	dec, err := png.Decode(bytes.NewReader(saved))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, a0 := dec.At(0, 0).RGBA()
	if a0 != 0 {
		t.Fatalf("expected transparent pixel alpha=0, got %d", a0)
	}
}

func TestUploadGIFAndWebPPreserveOriginalBytes(t *testing.T) {
	env := setupTestEnv(t, false)

	// 2-frame animated GIF
	pal := color.Palette{color.Black, color.White}
	f1 := image.NewPaletted(image.Rect(0, 0, 12, 8), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 12, 8), pal)
	var gifBuf bytes.Buffer
	if err := gif.EncodeAll(&gifBuf, &gif.GIF{
		Image: []*image.Paletted{f1, f2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	gifOrig := gifBuf.Bytes()

	resGif, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID:   "home",
		Filename:  "anim.gif",
		Reader:    bytes.NewReader(gifOrig),
		StripEXIF: true,
		MaxWidth:  4, // GIF must NOT be re-encoded so animation stays intact
	})
	if err != nil {
		t.Fatalf("GIF upload failed: %v", err)
	}
	if resGif.Width != 12 || resGif.Height != 8 {
		t.Fatalf("expected GIF 12x8, got %dx%d", resGif.Width, resGif.Height)
	}
	savedGif, err := os.ReadFile(filepath.Join(env.rwDir, filepath.FromSlash(resGif.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(savedGif, gifOrig) {
		t.Fatal("expected GIF bytes to be preserved untouched")
	}

	// Extended WebP (VP8X)
	webpOrig := buildMinimalVP8X(320, 240)
	resWebp, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID:   "home",
		Filename:  "sticker.webp",
		Reader:    bytes.NewReader(webpOrig),
		StripEXIF: true,
	})
	if err != nil {
		t.Fatalf("WebP upload failed: %v", err)
	}
	if resWebp.Width != 320 || resWebp.Height != 240 {
		t.Fatalf("expected WebP 320x240, got %dx%d", resWebp.Width, resWebp.Height)
	}
	savedWebp, err := os.ReadFile(filepath.Join(env.rwDir, filepath.FromSlash(resWebp.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(savedWebp, webpOrig) {
		t.Fatal("expected WebP bytes to be preserved untouched")
	}
}

func TestSecurityRejectionsAndLimits(t *testing.T) {
	env := setupTestEnv(t, false)

	var validPNG bytes.Buffer
	_ = png.Encode(&validPNG, image.NewRGBA(image.Rect(0, 0, 4, 4)))

	// 1. Anonymous rejected
	if _, err := env.svc.Upload(env.ctx, access.Principal{IsAnonymous: true}, UploadReq{
		Filename: "a.png", Reader: bytes.NewReader(validPNG.Bytes()),
	}); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("anonymous expected ErrUnauthenticated, got %v", err)
	}

	// 2. Missing scopes rejected
	writeOnly := env.admin
	writeOnly.Scopes = []string{"files:write"}
	if _, err := env.svc.Upload(env.ctx, writeOnly, UploadReq{
		MountID: "home", Filename: "a.png", Reader: bytes.NewReader(validPNG.Bytes()),
	}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("write-only scope expected ErrForbidden, got %v", err)
	}
	shareOnly := env.admin
	shareOnly.Scopes = []string{"shares"}
	if _, err := env.svc.Upload(env.ctx, shareOnly, UploadReq{
		MountID: "home", Filename: "a.png", Reader: bytes.NewReader(validPNG.Bytes()),
	}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("share-only scope expected ErrForbidden, got %v", err)
	}

	// 3. XSS / non-image payloads rejected
	cases := []struct {
		name     string
		filename string
		body     []byte
	}{
		{"svg", "xss.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"svg_renamed_png", "xss.png", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"html", "evil.html", []byte(`<!doctype html><script>alert(1)</script>`)},
		{"html_renamed_jpg", "evil.jpg", []byte(`<html><body><script>alert(1)</script></body></html>`)},
		{"polyglot_png_as_svg", "polyglot.svg", validPNG.Bytes()},
		{"polyglot_png_as_html", "polyglot.html", validPNG.Bytes()},
		{"plain_text", "notes.txt", []byte("hello world")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
				MountID:  "home",
				Filename: tc.filename,
				Reader:   bytes.NewReader(tc.body),
			})
			if !errors.Is(err, ErrUnsupportedFormat) {
				t.Fatalf("case %s: expected ErrUnsupportedFormat, got %v", tc.name, err)
			}
		})
	}

	// 4. Empty payload rejected
	if _, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID: "home", Filename: "empty.png", Reader: bytes.NewReader(nil),
	}); !errors.Is(err, ErrEmptyImage) {
		t.Fatalf("empty expected ErrEmptyImage, got %v", err)
	}

	// 5. > 32 MiB rejected
	oversize := io.LimitReader(zeroReader{}, MaxUploadBytes+1)
	if _, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID: "home", Filename: "huge.png", Reader: oversize,
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize expected ErrTooLarge, got %v", err)
	}

	// 6. Very long filename capped at <= 120 chars
	longName := strings.Repeat("a", 250) + ".png"
	res, err := env.svc.Upload(env.ctx, env.admin, UploadReq{
		MountID:   "home",
		Filename:  longName,
		Reader:    bytes.NewReader(validPNG.Bytes()),
		StripEXIF: true,
	})
	if err != nil {
		t.Fatalf("long filename upload failed: %v", err)
	}
	if len(res.Filename) > MaxFilenameLen {
		t.Fatalf("filename exceeded 120 chars: len=%d (%q)", len(res.Filename), res.Filename)
	}
}

func TestNoWritableMountError(t *testing.T) {
	dir := t.TempDir()
	roDir := filepath.Join(dir, "ro")
	_ = os.MkdirAll(roDir, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "ro", Name: "RO", Driver: "local", ReadOnly: true, Source: "cli",
		Config: map[string]string{"path": roDir},
	}}
	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	u, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()
	svc := New(g, share.New(db, g, authSvc, cfg))

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	_, err := svc.Upload(ctx, access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role}, UploadReq{
		Filename: "x.png", Reader: bytes.NewReader(pngBuf.Bytes()),
	})
	if !errors.Is(err, ErrNoWritableMount) {
		t.Fatalf("expected ErrNoWritableMount, got %v", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
