package thumb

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
	"sync"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestThumbGenerationAndPixelBombGuard(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "img")
	_ = os.MkdirAll(srcDir, 0o755)

	// Create 600x400 PNG
	img := image.NewRGBA(image.Rect(0, 0, 600, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 600; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 140, B: 180, A: 255})
		}
	}
	f, _ := os.Create(filepath.Join(srcDir, "sample.png"))
	_ = png.Encode(f, img)
	_ = f.Close()

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "img", Name: "img", Driver: "local", Source: "cli",
		Config: map[string]string{"path": srcDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	h, _, err := g.ForUser(ctx, access.Principal{UserID: 1, Role: "admin"}, "img", "", access.PermRead)
	if err != nil {
		t.Fatal(err)
	}

	svc := New(cfg.ThumbsDir(), 50_000_000, 2, false)
	outPath, err := svc.GetOrBuild(ctx, h, "img", "sample.png", 256)
	if err != nil {
		t.Fatal(err)
	}
	tf, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	icfg, _, err := image.DecodeConfig(tf)
	if err != nil {
		t.Fatal(err)
	}
	if icfg.Width != 256 || icfg.Height > 256 {
		t.Fatalf("unexpected thumb dimensions %dx%d", icfg.Width, icfg.Height)
	}

	// Pixel bomb guard (limit to 100k pixels, 600x400 = 240k should be rejected)
	strict := New(filepath.Join(dir, "thumbs2"), 100_000, 2, false)
	_, err = strict.GetOrBuild(ctx, h, "img", "sample.png", 256)
	if !errors.Is(err, ErrPixelBomb) {
		t.Fatalf("expected ErrPixelBomb, got %v", err)
	}
}

func makeJPEGWithExifOrientation(t *testing.T, img image.Image, orient uint16, bigEndian bool) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	b := raw.Bytes()
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		t.Fatal("invalid encoded jpeg")
	}
	var bo binary.ByteOrder = binary.LittleEndian
	endianTag := []byte("II")
	if bigEndian {
		bo = binary.BigEndian
		endianTag = []byte("MM")
	}
	// Build minimal TIFF payload with 1 IFD0 entry: tag 0x0112 (Orientation), type SHORT (3), count 1, value orient
	tiff := make([]byte, 8+2+12+4)
	copy(tiff[0:2], endianTag)
	bo.PutUint16(tiff[2:4], 42)
	bo.PutUint32(tiff[4:8], 8) // IFD0 offset
	bo.PutUint16(tiff[8:10], 1)
	bo.PutUint16(tiff[10:12], 0x0112)
	bo.PutUint16(tiff[12:14], 3) // SHORT
	bo.PutUint32(tiff[14:18], 1) // count
	bo.PutUint16(tiff[18:20], orient)

	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := uint16(len(payload) + 2)
	var out bytes.Buffer
	out.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(payload)
	out.Write(b[2:])
	return out.Bytes()
}

func TestThumbSingleflightExifOrientationAndPrune(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "img")
	_ = os.MkdirAll(srcDir, 0o755)

	// Landscape 200x100 image: top-left quadrant RED, rest BLUE
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			if x < 50 && y < 50 {
				img.Set(x, y, color.RGBA{R: 240, G: 20, B: 20, A: 255})
			} else {
				img.Set(x, y, color.RGBA{R: 20, G: 40, B: 220, A: 255})
			}
		}
	}

	// Orientation 6 (90 CW) little-endian -> should become 100x200 portrait with RED at top-right!
	jpg6 := makeJPEGWithExifOrientation(t, img, 6, false)
	_ = os.WriteFile(filepath.Join(srcDir, "portrait6.jpg"), jpg6, 0o644)
	// Orientation 8 (270 CW) big-endian -> should become 100x200 portrait with RED at bottom-left!
	jpg8 := makeJPEGWithExifOrientation(t, img, 8, true)
	_ = os.WriteFile(filepath.Join(srcDir, "portrait8.jpg"), jpg8, 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "img", Name: "img", Driver: "local", Source: "cli",
		Config: map[string]string{"path": srcDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()
	h, _, err := g.ForUser(ctx, access.Principal{UserID: 1, Role: "admin"}, "img", "", access.PermRead)
	if err != nil {
		t.Fatal(err)
	}

	svc := New(cfg.ThumbsDir(), 50_000_000, 4, false)

	// 1. Concurrent cold-cache GetOrBuild deduplicates cleanly via singleflight + unique tmp files
	const workers = 16
	paths := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			paths[idx], errs[idx] = svc.GetOrBuild(ctx, h, "img", "portrait6.jpg", 256)
		}(i)
	}
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if paths[i] != paths[0] {
			t.Fatalf("worker %d path mismatch: %q vs %q", i, paths[i], paths[0])
		}
	}

	// Verify Orientation=6 output is 100x200 (portrait) and top-right pixel is RED!
	f6, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	dec6, _, err := image.Decode(f6)
	_ = f6.Close()
	if err != nil {
		t.Fatal(err)
	}
	if dec6.Bounds().Dx() != 100 || dec6.Bounds().Dy() != 200 {
		t.Fatalf("expected 100x200 portrait for EXIF 6, got %dx%d", dec6.Bounds().Dx(), dec6.Bounds().Dy())
	}
	r, _, b, _ := dec6.At(90, 10).RGBA()
	if r <= b {
		t.Fatalf("expected top-right corner of EXIF 6 image to be reddish, got r=%d b=%d", r, b)
	}

	// Verify Orientation=8 big-endian output is 100x200 and bottom-left pixel is RED!
	p8, err := svc.GetOrBuild(ctx, h, "img", "portrait8.jpg", 256)
	if err != nil {
		t.Fatal(err)
	}
	f8, _ := os.Open(p8)
	dec8, _, err := image.Decode(f8)
	_ = f8.Close()
	if err != nil {
		t.Fatal(err)
	}
	if dec8.Bounds().Dx() != 100 || dec8.Bounds().Dy() != 200 {
		t.Fatalf("expected 100x200 portrait for EXIF 8, got %dx%d", dec8.Bounds().Dx(), dec8.Bounds().Dy())
	}
	r8, _, b8, _ := dec8.At(10, 190).RGBA()
	if r8 <= b8 {
		t.Fatalf("expected bottom-left corner of EXIF 8 image to be reddish, got r=%d b=%d", r8, b8)
	}

	// 2. Test Prune (by maxAge and by maxBytes)
	pruneDir := filepath.Join(dir, "prune_thumbs")
	pruneSvc := New(pruneDir, 50_000_000, 2, false)
	now := time.Now()
	oldFile := filepath.Join(pruneDir, "old.jpg")
	midFile := filepath.Join(pruneDir, "mid.jpg")
	newFile := filepath.Join(pruneDir, "new.jpg")
	_ = os.WriteFile(oldFile, bytes.Repeat([]byte("a"), 100), 0o644)
	_ = os.WriteFile(midFile, bytes.Repeat([]byte("b"), 100), 0o644)
	_ = os.WriteFile(newFile, bytes.Repeat([]byte("c"), 100), 0o644)
	_ = os.Chtimes(oldFile, now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	_ = os.Chtimes(midFile, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(newFile, now.Add(-5*time.Minute), now.Add(-5*time.Minute))

	// maxAge=24h removes old.jpg; maxBytes=150 then removes mid.jpg, keeping new.jpg
	evicted := pruneSvc.Prune(150, 24*time.Hour)
	if evicted != 2 {
		t.Fatalf("expected 2 evicted thumbnails, got %d", evicted)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("expected old.jpg evicted by age")
	}
	if _, err := os.Stat(midFile); !os.IsNotExist(err) {
		t.Fatal("expected mid.jpg evicted by maxBytes")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected new.jpg retained, got %v", err)
	}
}
