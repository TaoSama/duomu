package collie

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
	"time"
)

func TestCropLarkWhiteboardKeepsOnlyTheDrawnBoard(t *testing.T) {
	// A 400×400 white export with the board drawn at (40,20)–(240,160).
	img := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 400; x++ {
			img.Set(x, y, color.White)
		}
	}
	for y := 20; y < 160; y++ {
		for x := 40; x < 240; x++ {
			img.Set(x, y, color.RGBA{0x33, 0x70, 0xff, 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	out, ct := cropLarkWhiteboard(buf.Bytes(), "image/png")
	got, _, err := image.Decode(bytes.NewReader(out))
	if err != nil || ct != "image/png" {
		t.Fatalf("decode cropped: %v %s", err, ct)
	}
	// 1/50 of 400 = 8px of paper kept around the board.
	if b := got.Bounds(); b.Dx() != 216 || b.Dy() != 156 {
		t.Fatalf("cropped to %v, want 216×156", b)
	}

	// Blank paper, or something that is not an image, comes back unchanged.
	if out, _ := cropLarkWhiteboard([]byte("nope"), "image/png"); string(out) != "nope" {
		t.Fatal("undecodable input changed")
	}
}

// The real 2560² export from a sample document, when present locally.
func TestCropLarkWhiteboardRealExportIsQuick(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("COLLIE_TEST_WHITEBOARD"))
	if err != nil {
		t.Skip("set COLLIE_TEST_WHITEBOARD to a whiteboard export")
	}
	start := time.Now()
	out, ct := cropLarkWhiteboard(data, "image/jpeg")
	img, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %v in %v, %d → %d bytes", ct, img.Bounds(), time.Since(start), len(data), len(out))
}
