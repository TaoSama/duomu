package duomu

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"net/http"
	"os"
	"regexp"
	"strings"
)

const (
	promptGifWidth  = 640
	promptGifHeight = 360
	promptGifDelay  = 180 // 1.8s per scene (in 100ths of a second)
)

var gifSceneHeadingRe = regexp.MustCompile(`(?m)^(?:\s*(?:[-*+]\s+)?(?:#{1,4}\s*)?(?:第\s*[1-4一二三四]\s*幕|[1-4][.、:：)\]]|Scene\s*[1-4]))`)

// parsePromptGifScenes extracts up to 4 concise scene labels from storyboard text.
func parsePromptGifScenes(title, text string) [4]string {
	defaults := [4]string{
		"Scene 1: Background",
		"Scene 2: Solution",
		"Scene 3: Impact",
		"Scene 4: Next Step",
	}
	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var picked []string
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if gifSceneHeadingRe.MatchString(trimmed) {
			clean := strings.TrimSpace(strings.TrimLeft(trimmed, "#-*+• \t"))
			if clean != "" {
				picked = append(picked, clean)
			}
		}
		if len(picked) == 4 {
			break
		}
	}
	if len(picked) < 4 {
		for _, line := range rawLines {
			trimmed := strings.TrimSpace(strings.TrimLeft(line, "#-*+• \t"))
			if len([]rune(trimmed)) < 4 {
				continue
			}
			dup := false
			for _, p := range picked {
				if p == trimmed {
					dup = true
					break
				}
			}
			if !dup {
				picked = append(picked, trimmed)
			}
			if len(picked) == 4 {
				break
			}
		}
	}
	var out [4]string
	for i := 0; i < 4; i++ {
		if i < len(picked) {
			out[i] = clip(oneLine(picked[i]), 64)
		} else if i == 0 && strings.TrimSpace(title) != "" {
			out[i] = clip(oneLine(title), 64)
		} else {
			out[i] = defaults[i]
		}
	}
	return out
}

// buildFourSceneIntroGIF renders a real 4-frame Morandi-styled GIF89a animation
// using only Go's standard library image/gif encoder.
func buildFourSceneIntroGIF(title string, scenes [4]string) ([]byte, error) {
	// Shared 16-color Morandi light palette (indices 0..15).
	palette := color.Palette{
		color.RGBA{0xF7, 0xF7, 0xF5, 0xFF}, // 0: paper bg
		color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}, // 1: card surface
		color.RGBA{0xE6, 0xE6, 0xE2, 0xFF}, // 2: hairline border
		color.RGBA{0x1F, 0x23, 0x28, 0xFF}, // 3: primary ink
		color.RGBA{0x6E, 0x76, 0x81, 0xFF}, // 4: muted ink
		color.RGBA{0x4F, 0x67, 0x99, 0xFF}, // 5: Morandi mist-indigo (Scene 1)
		color.RGBA{0x3F, 0x7A, 0x67, 0xFF}, // 6: Morandi sage-green (Scene 2)
		color.RGBA{0x9A, 0x6B, 0x3B, 0xFF}, // 7: Morandi amber-brown (Scene 3)
		color.RGBA{0xB0, 0x4E, 0x52, 0xFF}, // 8: Morandi coral-red (Scene 4)
		color.RGBA{0xEC, 0xF0, 0xF7, 0xFF}, // 9: indigo tint
		color.RGBA{0xEB, 0xF4, 0xF0, 0xFF}, // 10: sage tint
		color.RGBA{0xF7, 0xF1, 0xE8, 0xFF}, // 11: amber tint
		color.RGBA{0xF8, 0xEC, 0xED, 0xFF}, // 12: coral tint
		color.RGBA{0xD0, 0xD5, 0xDD, 0xFF}, // 13: inactive dot
	}

	anim := &gif.GIF{
		LoopCount: 0,
		Config: image.Config{
			ColorModel: palette,
			Width:      promptGifWidth,
			Height:     promptGifHeight,
		},
	}

	accentIdx := [4]uint8{5, 6, 7, 8}
	tintIdx := [4]uint8{9, 10, 11, 12}

	for i := 0; i < 4; i++ {
		img := image.NewPaletted(image.Rect(0, 0, promptGifWidth, promptGifHeight), palette)
		fillRect(img, 0, 0, promptGifWidth, promptGifHeight, 0)

		// Card container
		fillRect(img, 36, 32, promptGifWidth-36, promptGifHeight-32, 1)
		strokeRect(img, 36, 32, promptGifWidth-36, promptGifHeight-32, 2, 2)

		// Top Morandi accent strip
		fillRect(img, 36, 32, promptGifWidth-36, 44, accentIdx[i])

		// Scene badge pill (top-left inside card)
		fillRect(img, 64, 68, 224, 104, tintIdx[i])
		drawBitmapText(img, 78, 79, fmt.Sprintf("SCENE %d / 4", i+1), accentIdx[i], 2)

		// Title bar
		header := asciiSummary(title, "DUOMU BRIEF")
		drawBitmapText(img, 244, 79, header, 4, 2)

		// Main visual focal panel (distinct rhythmic bar composition per scene)
		fillRect(img, 64, 126, promptGifWidth-64, 246, tintIdx[i])
		strokeRect(img, 64, 126, promptGifWidth-64, 246, accentIdx[i], 1)
		sceneASCII := asciiSummary(scenes[i], fmt.Sprintf("STEP %d", i+1))
		drawBitmapText(img, 84, 152, sceneASCII, 3, 2)

		// Animated progress bar representing scene progression
		barLeft, barRight := 84, promptGifWidth-84
		fillRect(img, barLeft, 206, barRight, 220, 1)
		progW := (barRight - barLeft) * (i + 1) / 4
		fillRect(img, barLeft, 206, barLeft+progW, 220, accentIdx[i])

		// Bottom step indicator dots (4 scenes)
		dotStartX := promptGifWidth/2 - 54
		for d := 0; d < 4; d++ {
			c := uint8(13)
			w := 16
			if d == i {
				c = accentIdx[i]
				w = 32
			}
			fillRect(img, dotStartX, 278, dotStartX+w, 288, c)
			dotStartX += w + 10
		}

		anim.Image = append(anim.Image, img)
		anim.Delay = append(anim.Delay, promptGifDelay)
		anim.Disposal = append(anim.Disposal, gif.DisposalNone)
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, anim); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func fillRect(img *image.Paletted, x0, y0, x1, y1 int, ci uint8) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetColorIndex(x, y, ci)
		}
	}
}

func strokeRect(img *image.Paletted, x0, y0, x1, y1 int, ci uint8, t int) {
	fillRect(img, x0, y0, x1, y0+t, ci)
	fillRect(img, x0, y1-t, x1, y1, ci)
	fillRect(img, x0, y0, x0+t, y1, ci)
	fillRect(img, x1-t, y0, x1, y1, ci)
}

func asciiSummary(s, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(s)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune(" :-/._+#", r) {
			b.WriteRune(r)
			if b.Len() >= 28 {
				break
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fallback
	}
	return out
}

// Compact 5x7 uppercase ASCII glyph bitmaps for GIF scene overlays.
var miniGlyphs = map[rune][7]uint8{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x0E, 0x10, 0x1E, 0x11, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
	'/': {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x0C, 0x0C},
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
}

func drawBitmapText(img *image.Paletted, x, y int, text string, ci uint8, scale int) {
	if scale < 1 {
		scale = 1
	}
	cx := x
	for _, r := range text {
		g, ok := miniGlyphs[r]
		if !ok {
			g = miniGlyphs[' ']
		}
		for row := 0; row < 7; row++ {
			bits := g[row]
			for col := 0; col < 5; col++ {
				if (bits>>(4-col))&1 == 1 {
					fillRect(img, cx+col*scale, y+row*scale, cx+(col+1)*scale, y+(row+1)*scale, ci)
				}
			}
		}
		cx += 6 * scale
		if cx >= img.Bounds().Max.X-24 {
			break
		}
	}
}

// superPromptButtonsGIF generates a real 4-scene animated GIF artifact from
// storyboard preview text, saves it into hub uploads for direct attachment via
// POST /api/inbox/reply, and returns metadata + inline preview data URL.
func (s *Server) superPromptButtonsGIF(w http.ResponseWriter, r *http.Request) {
	if s.ext != nil && !s.ext.featureOn(featurePromptButtons) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "快捷按钮已关闭"})
		return
	}
	var req struct {
		Title string `json:"title"`
		Text  string `json:"text"`
		Name  string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "分镜内容不能为空"})
		return
	}
	scenes := parsePromptGifScenes(req.Title, req.Text)
	gifBytes, err := buildFourSceneIntroGIF(req.Title, scenes)
	if err != nil {
		fail(w, err)
		return
	}
	fileName := strings.TrimSpace(req.Name)
	if fileName == "" {
		fileName = "intro-4scene.gif"
	}
	if !strings.HasSuffix(strings.ToLower(fileName), ".gif") {
		fileName += ".gif"
	}
	fileName = uploadName(fileName)
	f, err := newUpload(fileName)
	if err != nil {
		fail(w, err)
		return
	}
	path := f.Name()
	_, werr := f.Write(gifBytes)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(path)
		if werr != nil {
			fail(w, werr)
		} else {
			fail(w, cerr)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"path":     path,
		"name":     fileName,
		"mime":     "image/gif",
		"size":     len(gifBytes),
		"frames":   4,
		"scenes":   scenes[:],
		"data_url": "data:image/gif;base64," + base64.StdEncoding.EncodeToString(gifBytes),
	})
}
