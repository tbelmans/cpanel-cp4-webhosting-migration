package verify

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"os"
	"strings"
	"testing"
	"time"
)

func solid(w, h int, c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

func TestCompareImages(t *testing.T) {
	white := color.RGBA{255, 255, 255, 255}
	a := solid(320, 320, white)

	if s, _ := CompareImages(a, solid(320, 320, white)); s != 1 {
		t.Errorf("identical: %v, want 1", s)
	}
	// Slight colour noise (JPEG, antialiasing) is not a difference.
	if s, _ := CompareImages(a, solid(320, 320, color.RGBA{240, 245, 250, 255})); s != 1 {
		t.Errorf("noise: %v, want 1", s)
	}
	// The top half changed.
	b := solid(320, 320, white)
	draw.Draw(b, image.Rect(0, 0, 320, 160), image.NewUniform(color.Black), image.Point{}, draw.Src)
	if s, _ := CompareImages(a, b); s < 0.49 || s > 0.51 {
		t.Errorf("half changed: %v, want 0.5", s)
	}
	// A page that renders shorter does not pass: the missing part counts.
	if s, _ := CompareImages(a, solid(320, 80, white)); s > 0.26 {
		t.Errorf("shorter target: %v, want ≤ 0.25", s)
	}
	// One small changed spot costs about its own area.
	c := solid(320, 320, white)
	draw.Draw(c, image.Rect(0, 0, 16, 16), image.NewUniform(color.Black), image.Point{}, draw.Src)
	if s, diff := CompareImages(a, c); s < 0.99 || diff.Bounds().Dx() != 320 {
		t.Errorf("one cell: %v", s)
	}
}

// TestLiveVisual renders a real site in headless Chrome twice, once with
// the domain pinned to VISUAL_LIVE_TARGET_IP (or its own address). Opt-in:
//
//	VISUAL_LIVE_DOMAIN=example.com [VISUAL_LIVE_TARGET_IP=1.2.3.4] [VISUAL_LIVE_PATHS=/,/contact] [VISUAL_LIVE_DIR=dir] go test ./internal/verify -run LiveVisual -v
func TestLiveVisual(t *testing.T) {
	domain := os.Getenv("VISUAL_LIVE_DOMAIN")
	if domain == "" {
		t.Skip("VISUAL_LIVE_DOMAIN not set")
	}
	chrome := FindChrome("")
	if chrome == "" {
		t.Skip("no Chrome")
	}
	ip := os.Getenv("VISUAL_LIVE_TARGET_IP")
	dir := os.Getenv("VISUAL_LIVE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	paths := []string{"/", "/does-not-exist-xyz"}
	if p := os.Getenv("VISUAL_LIVE_PATHS"); p != "" {
		paths = strings.Split(p, ",")
	}
	start := time.Now()
	r, err := Visual(context.Background(), VisualOptions{Chrome: chrome, Domain: domain, TargetIP: ip, Threshold: 0.9, Dir: dir}, paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.Pages {
		t.Logf("%s: score %.3f passed %v skipped %v %s", p.Path, p.Score, p.Passed, p.Skipped, p.Note)
	}
	t.Logf("%s in %s, files in %s", r.Summary(), time.Since(start).Round(time.Second), dir)
	if !r.Pages[0].Passed {
		t.Error("homepage does not look the same")
	}
}
