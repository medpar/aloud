package probe

import (
	"image"
	"image/color"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Real files made by ffmpeg, so the parser is checked against a real encoder.
func TestVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	make := func(name string, args ...string) string {
		p := filepath.Join(dir, name)
		a := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=s=320x180:d=2:r=10"}, append(args, p)...)
		if out, err := exec.Command("ffmpeg", a...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return p
	}
	for _, c := range []struct{ file, mime string }{
		{make("a.mp4", "-pix_fmt", "yuv420p"), "video/mp4"},
		{make("fast.mp4", "-pix_fmt", "yuv420p", "-movflags", "+faststart"), "video/mp4"},
		{make("b.mov", "-pix_fmt", "yuv420p"), "video/quicktime"},
	} {
		in, err := File(c.file)
		if err != nil || in.Mime != c.mime || in.Width != 320 || in.Height != 180 || math.Abs(in.Seconds-2) > 0.15 {
			t.Errorf("%s: %+v %v", c.file, in, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "a.mp4"))
	cut := filepath.Join(dir, "cut.mp4")
	os.WriteFile(cut, b[:len(b)/2], 0o600)
	if _, err := File(cut); err == nil {
		t.Error("a truncated video must be refused before it is scheduled")
	}
}

func TestTurn(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	src.Set(0, 0, color.White) // top left
	got := Turn(src, 6)        // rotate 90 degrees clockwise: top left goes to top right
	if got.Bounds().Dx() != 2 || got.Bounds().Dy() != 3 {
		t.Fatal(got.Bounds())
	}
	if r, _, _, _ := got.At(1, 0).RGBA(); r == 0 {
		t.Fatal("pixel is in the wrong corner")
	}
}
