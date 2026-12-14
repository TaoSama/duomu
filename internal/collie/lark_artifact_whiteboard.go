package collie

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log"
)

// A whiteboard downloads as a square export with the board in one corner
// and blank paper around it. Feishu shows only the board, so the reader
// crops to what is drawn, keeping a thin border of paper.
const (
	larkPaperLevel   = 0xF4 // brighter than this in every channel is paper
	larkBoardMarginN = 50   // the border kept is 1/50 of the longer side
)

// cropLarkWhiteboard returns the drawn part of an exported whiteboard in its
// own format, or the original when it cannot tell (or nothing is drawn).
func cropLarkWhiteboard(data []byte, contentType string) ([]byte, string) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") || cfg.Width*cfg.Height > thumbMaxPixels {
		return data, contentType
	}
	thumbSlots <- struct{}{}
	defer func() { <-thumbSlots }()
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		log.Printf("lark whiteboard: decode: %v", err)
		return data, contentType
	}
	src := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	draw.Draw(src, src.Bounds(), img, img.Bounds().Min, draw.Src)
	box, ok := larkDrawnBox(src)
	if !ok {
		return data, contentType
	}
	b := src.Bounds()
	margin := max(b.Dx(), b.Dy()) / larkBoardMarginN
	box = image.Rect(box.Min.X-margin, box.Min.Y-margin, box.Max.X+margin, box.Max.Y+margin).Intersect(b)
	if box == b {
		return data, contentType
	}
	var out bytes.Buffer
	cropped := "image/png"
	if format == "jpeg" {
		cropped = "image/jpeg"
		err = jpeg.Encode(&out, src.SubImage(box), &jpeg.Options{Quality: 90})
	} else {
		err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&out, src.SubImage(box))
	}
	if err != nil {
		log.Printf("lark whiteboard: encode: %v", err)
		return data, contentType
	}
	return out.Bytes(), cropped
}

// larkDrawnBox finds the smallest rectangle holding every drawn (non-paper)
// pixel, scanning in from each edge so blank borders cost little.
func larkDrawnBox(img *image.RGBA) (image.Rectangle, bool) {
	b := img.Bounds()
	drawn := func(x, y int) bool {
		p := img.Pix[img.PixOffset(x, y):]
		return p[3] >= 0x10 && (p[0] <= larkPaperLevel || p[1] <= larkPaperLevel || p[2] <= larkPaperLevel)
	}
	rowDrawn := func(y, x0, x1 int) bool {
		for x := x0; x < x1; x++ {
			if drawn(x, y) {
				return true
			}
		}
		return false
	}
	colDrawn := func(x, y0, y1 int) bool {
		for y := y0; y < y1; y++ {
			if drawn(x, y) {
				return true
			}
		}
		return false
	}
	top := b.Min.Y
	for top < b.Max.Y && !rowDrawn(top, b.Min.X, b.Max.X) {
		top++
	}
	if top == b.Max.Y {
		return image.Rectangle{}, false
	}
	bottom := b.Max.Y
	for !rowDrawn(bottom-1, b.Min.X, b.Max.X) {
		bottom--
	}
	left := b.Min.X
	for !colDrawn(left, top, bottom) {
		left++
	}
	right := b.Max.X
	for !colDrawn(right-1, top, bottom) {
		right--
	}
	return image.Rect(left, top, right, bottom), true
}
