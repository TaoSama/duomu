package duomu

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

const (
	promptGifWidth  = 640
	promptGifHeight = 360
	promptGifDelay  = 180 // 1.8s per scene (in 100ths of a second)
)

//go:embed assets/cjk14.bin.gz
var embeddedCJK14GZ []byte

var gifSceneHeadingRe = regexp.MustCompile(`(?m)^(?:\s*(?:[-*+]\s+)?(?:#{1,4}\s*)?(?:第\s*[1-4一二三四]\s*幕|[1-4][.、:：)\]]|Scene\s*[1-4]))`)
var gifInlineSplitRe = regexp.MustCompile(`\s*(?:→|->|；|;|、)\s*`)

// parsePromptGifScenes extracts up to 4 concise scene labels from storyboard text.
func parsePromptGifScenes(title, text string) [4]string {
	defaults := [4]string{
		"第 1 幕：背景",
		"第 2 幕：方案",
		"第 3 幕：成效",
		"第 4 幕：下一步",
	}
	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var picked []string
	addPicked := func(s string) {
		clean := strings.TrimSpace(strings.TrimLeft(s, "#-*+• \t"))
		if clean == "" {
			return
		}
		for _, p := range picked {
			if p == clean {
				return
			}
		}
		if len(picked) < 4 {
			picked = append(picked, clean)
		}
	}

	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if gifSceneHeadingRe.MatchString(trimmed) {
			addPicked(trimmed)
		}
		if len(picked) == 4 {
			break
		}
	}
	if len(picked) < 4 {
		for _, line := range rawLines {
			trimmed := strings.TrimSpace(strings.TrimLeft(line, "#-*+• \t"))
			if len([]rune(trimmed)) < 2 {
				continue
			}
			// Support inline 4-step lists such as "整理订单、同步审批、上线接入、培训同事".
			if len(picked) == 0 {
				parts := gifInlineSplitRe.Split(trimmed, -1)
				if len(parts) >= 2 && len(parts) <= 6 {
					nonEmpty := 0
					for _, p := range parts {
						if strings.TrimSpace(p) != "" {
							nonEmpty++
						}
					}
					if nonEmpty >= 2 {
						for _, p := range parts {
							addPicked(p)
						}
						if len(picked) == 4 {
							break
						}
						continue
					}
				}
			}
			addPicked(trimmed)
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

type gifPaletteColors struct {
	paper   color.RGBA
	card    color.RGBA
	border  color.RGBA
	ink     color.RGBA
	muted   color.RGBA
	dotOff  color.RGBA
	accents [4]color.RGBA
	tints   [4]color.RGBA
}

var morandiGifColors = gifPaletteColors{
	paper:  color.RGBA{0xF7, 0xF7, 0xF5, 0xFF},
	card:   color.RGBA{0xFF, 0xFF, 0xFF, 0xFF},
	border: color.RGBA{0xE6, 0xE6, 0xE2, 0xFF},
	ink:    color.RGBA{0x1F, 0x23, 0x28, 0xFF},
	muted:  color.RGBA{0x66, 0x6D, 0x77, 0xFF},
	dotOff: color.RGBA{0xD0, 0xD5, 0xDD, 0xFF},
	accents: [4]color.RGBA{
		{0x4F, 0x67, 0x99, 0xFF}, // Morandi mist-indigo
		{0x3F, 0x7A, 0x67, 0xFF}, // Morandi sage-green
		{0x9A, 0x6B, 0x3B, 0xFF}, // Morandi amber-brown
		{0xB0, 0x4E, 0x52, 0xFF}, // Morandi coral-red
	},
	tints: [4]color.RGBA{
		{0xEC, 0xF0, 0xF7, 0xFF},
		{0xEB, 0xF4, 0xF0, 0xFF},
		{0xF7, 0xF1, 0xE8, 0xFF},
		{0xF8, 0xEC, 0xED, 0xFF},
	},
}

func buildFramePalette(sceneIdx int) color.Palette {
	c := morandiGifColors
	accent := c.accents[sceneIdx%4]
	tint := c.tints[sceneIdx%4]

	p := color.Palette{
		c.paper, c.card, c.border, c.ink, c.muted, c.dotOff, accent, tint,
	}
	addRamp := func(bg, fg color.RGBA, steps int) {
		for s := 1; s < steps; s++ {
			t := float64(s) / float64(steps)
			p = append(p, color.RGBA{
				R: uint8(float64(bg.R)*(1-t) + float64(fg.R)*t + 0.5),
				G: uint8(float64(bg.G)*(1-t) + float64(fg.G)*t + 0.5),
				B: uint8(float64(bg.B)*(1-t) + float64(fg.B)*t + 0.5),
				A: 0xFF,
			})
		}
	}
	// Anti-aliasing blend ramps for crisp CJK strokes on card & tint surfaces.
	addRamp(c.card, c.muted, 8)
	addRamp(c.card, c.ink, 8)
	addRamp(tint, accent, 8)
	addRamp(tint, c.ink, 10)
	return p
}

// buildFourSceneIntroGIF renders a real 4-frame Morandi-styled GIF89a animation
// with full Chinese + Latin typography using OpenType system CJK fonts when
// available and an embedded SIL OFL 1.1 CJK bitmap font fallback otherwise.
func buildFourSceneIntroGIF(title string, scenes [4]string) ([]byte, error) {
	c := morandiGifColors
	headerTitle := strings.TrimSpace(oneLine(title))
	if headerTitle == "" {
		headerTitle = "四幕介绍"
	}

	renderer := acquireGifTextRenderer()
	defer renderer.close()

	anim := &gif.GIF{
		LoopCount: 0,
		Config: image.Config{
			ColorModel: buildFramePalette(0),
			Width:      promptGifWidth,
			Height:     promptGifHeight,
		},
	}

	for i := 0; i < 4; i++ {
		rgba := image.NewRGBA(image.Rect(0, 0, promptGifWidth, promptGifHeight))
		accent := c.accents[i]
		tint := c.tints[i]

		// Paper backdrop
		fillRGBA(rgba, 0, 0, promptGifWidth, promptGifHeight, c.paper)

		// Card container
		fillRGBA(rgba, 28, 24, promptGifWidth-28, promptGifHeight-24, c.card)
		strokeRGBA(rgba, 28, 24, promptGifWidth-28, promptGifHeight-24, c.border, 2)

		// Top Morandi accent strip
		fillRGBA(rgba, 28, 24, promptGifWidth-28, 34, accent)

		// Header row: scene pill + title (single line with ellipsis clipping)
		fillRGBA(rgba, 52, 54, 174, 88, tint)
		strokeRGBA(rgba, 52, 54, 174, 88, accent, 1)
		renderer.drawSingleLine(rgba, 64, 77, 102, fmt.Sprintf("第 %d / 4 幕", i+1), accent, 15)
		renderer.drawSingleLine(rgba, 190, 77, promptGifWidth-242, headerTitle, c.muted, 17)

		// Main scene focal card
		fillRGBA(rgba, 52, 106, promptGifWidth-52, 260, tint)
		strokeRGBA(rgba, 52, 106, promptGifWidth-52, 260, accent, 1)

		sceneText := strings.TrimSpace(scenes[i])
		if sceneText == "" {
			sceneText = fmt.Sprintf("第 %d 幕", i+1)
		}
		textSize := 24.0
		if len([]rune(sceneText)) > 26 {
			textSize = 20.0
		}
		renderer.drawWrapped(rgba, 74, 148, promptGifWidth-148, 3, sceneText, c.ink, textSize)

		// Animated progress bar
		barLeft, barRight := 52, promptGifWidth-52
		fillRGBA(rgba, barLeft, 278, barRight, 288, c.border)
		progW := (barRight - barLeft) * (i + 1) / 4
		fillRGBA(rgba, barLeft, 278, barLeft+progW, 288, accent)

		// Bottom step indicator dots (4 scenes)
		dotStartX := promptGifWidth/2 - 54
		for d := 0; d < 4; d++ {
			col := c.dotOff
			w := 16
			if d == i {
				col = accent
				w = 32
			}
			fillRGBA(rgba, dotStartX, 304, dotStartX+w, 312, col)
			dotStartX += w + 10
		}

		pal := buildFramePalette(i)
		paletted := image.NewPaletted(rgba.Bounds(), pal)
		draw.Draw(paletted, paletted.Bounds(), rgba, image.Point{}, draw.Src)

		anim.Image = append(anim.Image, paletted)
		anim.Delay = append(anim.Delay, promptGifDelay)
		anim.Disposal = append(anim.Disposal, gif.DisposalNone)
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, anim); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func fillRGBA(img *image.RGBA, x0, y0, x1, y1 int, col color.RGBA) {
	r := image.Rect(x0, y0, x1, y1).Intersect(img.Bounds())
	draw.Draw(img, r, &image.Uniform{C: col}, image.Point{}, draw.Src)
}

func strokeRGBA(img *image.RGBA, x0, y0, x1, y1 int, col color.RGBA, t int) {
	fillRGBA(img, x0, y0, x1, y0+t, col)
	fillRGBA(img, x0, y1-t, x1, y1, col)
	fillRGBA(img, x0, y0, x0+t, y1, col)
	fillRGBA(img, x1-t, y0, x1, y1, col)
}

// --- OpenType CJK system font discovery + embedded CJK14 bitmap fallback ---

var (
	gifSystemFontOnce sync.Once
	gifSystemFont     *opentype.Font

	cjk14Once   sync.Once
	cjk14Glyphs map[rune]cjk14Glyph
)

type cjk14Glyph struct {
	width uint8
	bits  [25]byte
}

func loadSystemCJKFont() *opentype.Font {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("DUOMU_GIF_FONT")), "embedded") {
		return nil
	}
	if custom := strings.TrimSpace(os.Getenv("DUOMU_GIF_FONT")); custom != "" {
		if f := parseCJKFontFile(custom); f != nil {
			return f
		}
	}
	gifSystemFontOnce.Do(func() {
		candidates := []string{
			// Linux (Debian/Ubuntu/Fedora/Alpine)
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc",
			"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/google-noto-cjk/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
			"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
			"/usr/share/fonts/opentype/noto/NotoSerifCJK-Regular.ttc",
			"/usr/share/fonts/truetype/droid/DroidSansFallbackFull.ttf",
			// macOS
			"/System/Library/Fonts/PingFang.ttc",
			"/System/Library/Fonts/Hiragino Sans GB.ttc",
			"/System/Library/Fonts/STHeiti Medium.ttc",
			"/System/Library/Fonts/STHeiti Light.ttc",
			"/Library/Fonts/Arial Unicode.ttf",
			// Windows
			`C:\Windows\Fonts\msyh.ttc`,
			`C:\Windows\Fonts\simhei.ttf`,
			`C:\Windows\Fonts\simsun.ttc`,
		}
		for _, p := range candidates {
			if f := parseCJKFontFile(p); f != nil {
				gifSystemFont = f
				return
			}
		}
	})
	return gifSystemFont
}

func parseCJKFontFile(path string) *opentype.Font {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	if col, err := opentype.ParseCollection(raw); err == nil {
		var fallback *opentype.Font
		var buf sfnt.Buffer
		for i := 0; i < col.NumFonts(); i++ {
			f, ferr := col.Font(i)
			if ferr != nil {
				continue
			}
			idx, gerr := f.GlyphIndex(&buf, '中')
			if gerr != nil || idx == 0 {
				continue
			}
			name, _ := f.Name(&buf, sfnt.NameIDFull)
			if strings.Contains(name, "SC") || strings.Contains(name, "PingFang SC") || strings.Contains(name, "GB") {
				return f
			}
			if fallback == nil {
				fallback = f
			}
		}
		return fallback
	}
	if f, err := opentype.Parse(raw); err == nil {
		var buf sfnt.Buffer
		if idx, gerr := f.GlyphIndex(&buf, '中'); gerr == nil && idx != 0 {
			return f
		}
	}
	return nil
}

func loadEmbeddedCJK14() map[rune]cjk14Glyph {
	cjk14Once.Do(func() {
		m := make(map[rune]cjk14Glyph, 7100)
		gz, err := gzip.NewReader(bytes.NewReader(embeddedCJK14GZ))
		if err != nil {
			cjk14Glyphs = m
			return
		}
		defer gz.Close()
		var hdr [8]byte
		if _, err := gz.Read(hdr[:]); err != nil || string(hdr[:4]) != "CK14" {
			cjk14Glyphs = m
			return
		}
		count := binary.BigEndian.Uint32(hdr[4:8])
		var rec [30]byte
		for i := uint32(0); i < count; i++ {
			n := 0
			for n < len(rec) {
				k, rerr := gz.Read(rec[n:])
				n += k
				if rerr != nil {
					break
				}
			}
			if n < len(rec) {
				break
			}
			r := rune(binary.BigEndian.Uint32(rec[0:4]))
			var g cjk14Glyph
			g.width = rec[4]
			copy(g.bits[:], rec[5:30])
			m[r] = g
		}
		cjk14Glyphs = m
	})
	return cjk14Glyphs
}

type gifTextRenderer struct {
	otFont *opentype.Font
	faces  map[int]font.Face
	cjk14  map[rune]cjk14Glyph
}

func acquireGifTextRenderer() *gifTextRenderer {
	r := &gifTextRenderer{
		otFont: loadSystemCJKFont(),
		faces:  make(map[int]font.Face),
	}
	if r.otFont == nil {
		r.cjk14 = loadEmbeddedCJK14()
	}
	return r
}

func (r *gifTextRenderer) close() {
	for _, f := range r.faces {
		_ = f.Close()
	}
}

func (r *gifTextRenderer) faceFor(size float64) font.Face {
	if r.otFont == nil {
		return nil
	}
	key := int(size * 10)
	if f, ok := r.faces[key]; ok {
		return f
	}
	f, err := opentype.NewFace(r.otFont, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil
	}
	r.faces[key] = f
	return f
}

func (r *gifTextRenderer) measure(text string, size float64) int {
	if f := r.faceFor(size); f != nil {
		return font.MeasureString(f, text).Ceil()
	}
	scale := 1
	if size >= 22 {
		scale = 2
	}
	if r.cjk14 == nil {
		r.cjk14 = loadEmbeddedCJK14()
	}
	total := 0
	for _, ch := range text {
		if g, ok := r.cjk14[ch]; ok {
			total += int(g.width)*scale + scale
		} else if ch < 128 {
			total += 7 * scale
		} else {
			total += 14 * scale
		}
	}
	return total
}

func (r *gifTextRenderer) clipToWidth(text string, maxW int, size float64) string {
	if r.measure(text, size) <= maxW {
		return text
	}
	runes := []rune(text)
	for len(runes) > 1 {
		runes = runes[:len(runes)-1]
		cand := strings.TrimSpace(string(runes)) + "…"
		if r.measure(cand, size) <= maxW {
			return cand
		}
	}
	return "…"
}

func (r *gifTextRenderer) drawString(dst *image.RGBA, x, baselineY int, text string, col color.RGBA, size float64) {
	if f := r.faceFor(size); f != nil {
		d := &font.Drawer{
			Dst:  dst,
			Src:  &image.Uniform{C: col},
			Face: f,
			Dot:  fixed.P(x, baselineY),
		}
		d.DrawString(text)
		return
	}
	// Embedded 14x14 CJK bitmap fallback (works with zero system fonts).
	if r.cjk14 == nil {
		r.cjk14 = loadEmbeddedCJK14()
	}
	scale := 1
	if size >= 22 {
		scale = 2
	}
	topY := baselineY - 12*scale
	cx := x
	for _, ch := range text {
		g, ok := r.cjk14[ch]
		if !ok {
			// Deterministic distinct fallback glyph for out-of-GB2312 runes so
			// two different rare runes never collapse to identical pixels.
			h := uint32(ch) * 2654435761
			strokeRGBA(dst, cx+scale, topY+scale, cx+12*scale, topY+12*scale, col, scale)
			for bit := 0; bit < 9; bit++ {
				if (h>>(bit+16))&1 == 1 {
					bx := cx + (3+(bit%3)*3)*scale
					by := topY + (3+(bit/3)*3)*scale
					fillRGBA(dst, bx, by, bx+2*scale, by+2*scale, col)
				}
			}
			cx += 14 * scale
			continue
		}
		for row := 0; row < 14; row++ {
			for c := 0; c < 14; c++ {
				idx := row*14 + c
				if (g.bits[idx/8]>>uint(7-idx%8))&1 == 1 {
					fillRGBA(dst, cx+c*scale, topY+row*scale, cx+(c+1)*scale, topY+(row+1)*scale, col)
				}
			}
		}
		cx += int(g.width)*scale + scale
	}
}

func (r *gifTextRenderer) drawSingleLine(dst *image.RGBA, x, baselineY, maxW int, text string, col color.RGBA, size float64) {
	clipped := r.clipToWidth(text, maxW, size)
	r.drawString(dst, x, baselineY, clipped, col, size)
}

func (r *gifTextRenderer) wrapLines(text string, maxW, maxLines int, size float64) []string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) == 0 {
		return nil
	}
	var lines []string
	start := 0
	for start < len(runes) && len(lines) < maxLines {
		// Skip leading spaces on wrapped lines
		for start < len(runes) && unicode.IsSpace(runes[start]) {
			start++
		}
		if start >= len(runes) {
			break
		}
		end := start
		lastBreak := -1
		for end < len(runes) {
			cand := string(runes[start : end+1])
			if r.measure(cand, size) > maxW {
				break
			}
			if unicode.IsSpace(runes[end]) || strings.ContainsRune("，。、；：！？,.;:/- ", runes[end]) {
				lastBreak = end + 1
			}
			end++
		}
		if end == start {
			end = start + 1
		}
		if end < len(runes) {
			// On the last allowed line, clip with ellipsis.
			if len(lines) == maxLines-1 {
				lines = append(lines, r.clipToWidth(string(runes[start:]), maxW, size))
				return lines
			}
			// Prefer clean word/punctuation break for ASCII words.
			if lastBreak > start && runes[end-1] < 128 && runes[end] < 128 {
				end = lastBreak
			}
		}
		lines = append(lines, strings.TrimSpace(string(runes[start:end])))
		start = end
	}
	return lines
}

func (r *gifTextRenderer) drawWrapped(dst *image.RGBA, x, firstBaselineY, maxW, maxLines int, text string, col color.RGBA, size float64) {
	lines := r.wrapLines(text, maxW, maxLines, size)
	lineHeight := int(size * 1.48)
	if lineHeight < 22 {
		lineHeight = 22
	}
	// Vertically center 1-line and 2-line captions inside the focal card
	startY := firstBaselineY
	if len(lines) == 1 {
		startY += lineHeight / 2
	} else if len(lines) == 2 {
		startY += lineHeight / 4
	}
	for i, line := range lines {
		r.drawString(dst, x, startY+i*lineHeight, line, col, size)
	}
}

// superPromptButtonsGIF generates a real 4-scene animated GIF artifact from
// storyboard preview text, saves it into hub uploads for direct attachment via
// POST /api/inbox/reply, and returns metadata + inline preview data URL.
func (s *Server) superPromptButtonsGIF(w http.ResponseWriter, r *http.Request) {
	if s.currentExt() != nil && !s.currentExt().featureOn(featurePromptButtons) {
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
