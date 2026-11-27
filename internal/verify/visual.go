package verify

// The visual check: headless Chrome renders a page from the old server and
// from CP4 (the domain pinned to the CP4 IP, like the HTML check), and the
// two screenshots are compared cell by cell. The HTML check cannot see a
// stylesheet that loads but renders differently, a font that is missing or
// content that JavaScript builds; a screenshot can.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// VisualOptions for Visual.
type VisualOptions struct {
	Chrome    string // Chrome/Chromium binary
	Domain    string
	TargetIP  string
	SourceIP  string  // when set, the source side is rendered from this server (the cPanel server) instead of where DNS points
	Threshold float64 // e.g. 0.90: the share of the screen that must look the same
	Dir       string  // screenshots and manifest.json go here (emptied first)
	Width     int     // viewport, default 1280
	Height    int     // screenshot height, default 2000
	Timeout   time.Duration
}

// VisualPage is one page rendered on both sides.
type VisualPage struct {
	Path    string  `json:"path"`
	Score   float64 `json:"score"` // 0..1, share of the screen that looks the same
	Passed  bool    `json:"passed"`
	Skipped bool    `json:"skipped"`
	Note    string  `json:"note,omitempty"`
	Source  string  `json:"source,omitempty"` // file names in Dir
	Target  string  `json:"target,omitempty"`
	Diff    string  `json:"diff,omitempty"`
}

// VisualResult is what Visual found; it is also manifest.json in Dir.
type VisualResult struct {
	CheckedAt time.Time    `json:"checkedAt"`
	Threshold float64      `json:"threshold"`
	Width     int          `json:"width"`
	Height    int          `json:"height"`
	Pages     []VisualPage `json:"pages"`
	Score     float64      `json:"score"` // lowest of the compared pages
	Passed    bool         `json:"passed"`
}

// Manifest is the name of the result file in Dir.
const Manifest = "manifest.json"

// FindChrome returns the configured binary, or the first Chrome/Chromium
// found in the usual places; "" when there is none or it is "off".
func FindChrome(configured string) string {
	if configured == "off" {
		return ""
	}
	if configured != "" {
		if p, err := exec.LookPath(configured); err == nil {
			return p
		}
		return ""
	}
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// Visual renders every path on both sides and compares the screenshots.
// Pages the old server cannot render are skipped.
func Visual(ctx context.Context, o VisualOptions, paths []string) (*VisualResult, error) {
	if o.Width <= 0 {
		o.Width = 1280
	}
	if o.Height <= 0 {
		o.Height = 2000
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	if err := os.RemoveAll(o.Dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, err
	}
	r := &VisualResult{CheckedAt: time.Now().UTC(), Threshold: o.Threshold, Width: o.Width, Height: o.Height, Score: -1}
	for i, pth := range paths {
		vp := VisualPage{Path: pth}
		src, err := o.shootRetry(ctx, pth, false)
		if err != nil {
			vp.Skipped, vp.Note = true, "old server: "+err.Error()
			r.Pages = append(r.Pages, vp)
			continue
		}
		vp.Source = fmt.Sprintf("%d-source.jpg", i)
		if err := saveJPEG(filepath.Join(o.Dir, vp.Source), src, 70); err != nil {
			return nil, err
		}
		tgt, err := o.shootRetry(ctx, pth, true)
		if err != nil {
			vp.Note = "CP4: " + err.Error()
			r.Pages = append(r.Pages, vp)
			r.Score = 0
			continue
		}
		vp.Target = fmt.Sprintf("%d-target.jpg", i)
		if err := saveJPEG(filepath.Join(o.Dir, vp.Target), tgt, 70); err != nil {
			return nil, err
		}
		score, diff := CompareImages(src, tgt)
		vp.Score, vp.Passed = score, score >= o.Threshold
		vp.Diff = fmt.Sprintf("%d-diff.jpg", i)
		if err := saveJPEG(filepath.Join(o.Dir, vp.Diff), diff, 70); err != nil {
			return nil, err
		}
		if !vp.Passed {
			vp.Note = fmt.Sprintf("looks %.1f%% the same, below %.0f%%", score*100, o.Threshold*100)
		}
		if r.Score < 0 || score < r.Score {
			r.Score = score
		}
		r.Pages = append(r.Pages, vp)
	}
	r.Passed = true
	for _, p := range r.Pages {
		if !p.Skipped && !p.Passed {
			r.Passed = false
		}
	}
	if r.Score < 0 {
		r.Score = 0
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return r, os.WriteFile(filepath.Join(o.Dir, Manifest), b, 0o644)
}

// Notes are the failed pages, for the job's verification notes.
func (r *VisualResult) Notes() []string {
	var n []string
	for _, p := range r.Pages {
		if !p.Skipped && !p.Passed {
			n = append(n, fmt.Sprintf("%s: %s", p.Path, p.Note))
		}
	}
	return n
}

// Summary is one line for the job log.
func (r *VisualResult) Summary() string {
	compared, passed, skipped := 0, 0, 0
	for _, p := range r.Pages {
		switch {
		case p.Skipped:
			skipped++
		case p.Passed:
			compared++
			passed++
		default:
			compared++
		}
	}
	s := fmt.Sprintf("screenshots: %d/%d page(s) look the same, lowest %.1f%%", passed, compared, r.Score*100)
	if skipped > 0 {
		s += fmt.Sprintf(", %d skipped", skipped)
	}
	return s
}

// shootRetry is shoot with a second attempt: a fresh Chrome profile now
// and then refuses its first load (ERR_BLOCKED_BY_CLIENT).
func (o VisualOptions) shootRetry(ctx context.Context, pth string, pin bool) (image.Image, error) {
	img, err := o.shoot(ctx, pth, pin)
	if err != nil && ctx.Err() == nil {
		img, err = o.shoot(ctx, pth, pin)
	}
	return img, err
}

var reLoadFailed = regexp.MustCompile(`Page load failed: (\S+)`)

// pinIP is the server a screenshot is taken from: the CP4 server for the
// target side, the cPanel server for the source side when SourceIP is set,
// and "" for the site as DNS gives it.
func (o VisualOptions) pinIP(target bool) string {
	if target {
		return o.TargetIP
	}
	return o.SourceIP
}

// shoot renders http://domain/path (the site's own redirects to https or
// www are followed) and returns the screenshot. With pin, the domain and
// www.domain resolve to the CP4 server.
func (o VisualOptions) shoot(ctx context.Context, pth string, pin bool) (image.Image, error) {
	tmp, err := os.MkdirTemp("", "cpmigrate-chrome-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	out := filepath.Join(tmp, "shot.png")
	args := []string{
		"--headless=new", "--disable-gpu", "--hide-scrollbars", "--mute-audio",
		"--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--disable-sync", "--disable-background-networking", "--force-device-scale-factor=1",
		"--ignore-certificate-errors", // CP4 has no certificate for the domain before DNS moves
		fmt.Sprintf("--window-size=%d,%d", o.Width, o.Height),
		"--virtual-time-budget=8000", // let lazy images, fonts and sliders settle, the same on both sides
		"--user-data-dir=" + filepath.Join(tmp, "profile"),
		"--screenshot=" + out,
	}
	if ip := o.pinIP(pin); ip != "" {
		d := strings.TrimPrefix(o.Domain, "www.")
		args = append(args, fmt.Sprintf("--host-resolver-rules=MAP %s %s,MAP www.%s %s", d, ip, d, ip))
	}
	args = append(args, "http://"+o.Domain+pth)
	cctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, o.Chrome, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	f, err := os.Open(out)
	if err != nil {
		// Chrome exits 0 when the page does not load; it just writes nothing.
		if m := reLoadFailed.FindStringSubmatch(stderr.String()); m != nil {
			return nil, fmt.Errorf("page does not load (%s)", m[1])
		}
		if cctx.Err() != nil {
			return nil, fmt.Errorf("Chrome timed out after %s", o.Timeout)
		}
		if runErr != nil {
			return nil, fmt.Errorf("Chrome: %v", runErr)
		}
		return nil, fmt.Errorf("Chrome wrote no screenshot")
	}
	defer f.Close()
	return png.Decode(f)
}

func saveJPEG(name string, img image.Image, quality int) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: quality}); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Cell size and tolerances of CompareImages.
const (
	cellSize     = 16
	pixelDelta   = 40   // a channel off by more than this is a changed pixel (antialiasing, JPEG-ish noise stay below)
	cellChanged  = 0.10 // a cell with more than this share of changed pixels counts as different
	diffDimAlpha = 0.35 // how much of the target shows through in the diff image
)

// CompareImages splits both screenshots into 16×16 cells and returns the
// share of cells that look the same, plus the target with the differing
// cells marked red and the rest dimmed. Outside the smaller image every
// pixel counts as changed, so a page that got shorter does not pass.
func CompareImages(a, b image.Image) (float64, image.Image) {
	ab, bb := a.Bounds(), b.Bounds()
	w, h := max(ab.Dx(), bb.Dx()), max(ab.Dy(), bb.Dy())
	diff := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(diff, diff.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)

	at := func(img image.Image, bounds image.Rectangle, x, y int) (r, g, bl int32, ok bool) {
		p := image.Pt(bounds.Min.X+x, bounds.Min.Y+y)
		if !p.In(bounds) {
			return 0, 0, 0, false
		}
		cr, cg, cb, _ := img.At(p.X, p.Y).RGBA()
		return int32(cr >> 8), int32(cg >> 8), int32(cb >> 8), true
	}
	abs := func(v int32) int32 {
		if v < 0 {
			return -v
		}
		return v
	}

	cells, same := 0, 0
	for cy := 0; cy < h; cy += cellSize {
		for cx := 0; cx < w; cx += cellSize {
			changed, total := 0, 0
			for y := cy; y < min(cy+cellSize, h); y++ {
				for x := cx; x < min(cx+cellSize, w); x++ {
					total++
					r1, g1, b1, ok1 := at(a, ab, x, y)
					r2, g2, b2, ok2 := at(b, bb, x, y)
					if !ok1 || !ok2 || abs(r1-r2) > pixelDelta || abs(g1-g2) > pixelDelta || abs(b1-b2) > pixelDelta {
						changed++
					}
				}
			}
			cells++
			differs := float64(changed) > cellChanged*float64(total)
			if !differs {
				same++
			}
			for y := cy; y < min(cy+cellSize, h); y++ {
				for x := cx; x < min(cx+cellSize, w); x++ {
					r2, g2, b2, ok := at(b, bb, x, y)
					if !ok {
						r2, g2, b2 = 255, 255, 255
					}
					// Grey, faded target; red where it differs.
					grey := float64(r2*30+g2*59+b2*11) / 100
					v := uint8(255 - diffDimAlpha*(255-grey))
					c := color.RGBA{v, v, v, 255}
					if differs {
						c = color.RGBA{uint8(min(255, int(v)/2+128)), uint8(v / 3), uint8(v / 3), 255}
					}
					diff.SetRGBA(x, y, c)
				}
			}
		}
	}
	if cells == 0 {
		return 0, diff
	}
	return float64(same) / float64(cells), diff
}
