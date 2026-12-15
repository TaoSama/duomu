package collie

import (
	"bytes"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// isBinaryBytes matches files.go's NUL-byte heuristic for distinguishing binary
// payloads from UTF-8 text/code previews.
func isBinaryBytes(b []byte) bool {
	return bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0
}

// inlineDisposition returns a sanitized Content-Disposition: inline header for
// safe previewable responses.
func inlineDisposition(p string) string {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	if name == "" || name == "." || name == "/" {
		name = "preview"
	}
	var ascii strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 0x20 && c <= 0x7e && c != '"' && c != '\\' && c != ';' {
			ascii.WriteByte(c)
		} else {
			ascii.WriteByte('_')
		}
	}
	fallback := strings.TrimSpace(ascii.String())
	if fallback == "" {
		fallback = "preview"
	}
	return `inline; filename="` + fallback + `"; filename*=UTF-8''` + url.PathEscape(name)
}

// detectPreviewMIME verifies magic bytes before selecting a safe inline
// Content-Type and preview category ("video", "audio", "pdf", "image", "html",
// "text", or "binary"). HTML is always returned as text/plain; charset=utf-8 so
// the file reader renders it inside its sandboxed iframe rather than as a
// top-level same-origin document.
func detectPreviewMIME(data []byte, name, hint string) (mime string, category string) {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	hint = strings.ToLower(strings.TrimSpace(strings.Split(hint, ";")[0]))

	if bytes.HasPrefix(data, []byte("%PDF-")) {
		return "application/pdf", "pdf"
	}

	// Raster images verified by net/http magic sniffing.
	detected := strings.ToLower(strings.Split(http.DetectContentType(data), ";")[0])
	if _, ok := imageExt[detected]; ok {
		return detected, "image"
	}

	// ISO BMFF (MP4 / M4V / MOV / M4A): bytes 4..8 are "ftyp".
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		if ext == ".m4a" || ext == ".m4b" || strings.HasPrefix(hint, "audio/") || brand == "M4A " || brand == "M4B " {
			return "audio/mp4", "audio"
		}
		if ext == ".mov" && brand == "qt  " {
			return "video/quicktime", "video"
		}
		return "video/mp4", "video"
	}

	// EBML / WebM / Matroska.
	if len(data) >= 4 && data[0] == 0x1a && data[1] == 0x45 && data[2] == 0xdf && data[3] == 0xa3 {
		if ext == ".weba" || strings.HasPrefix(hint, "audio/") {
			return "audio/webm", "audio"
		}
		if ext == ".mkv" {
			return "video/x-matroska", "video"
		}
		return "video/webm", "video"
	}

	// Ogg container (Opus/Vorbis voice notes, Ogg video).
	if bytes.HasPrefix(data, []byte("OggS")) {
		if ext == ".ogv" || strings.HasPrefix(hint, "video/") {
			return "video/ogg", "video"
		}
		return "audio/ogg", "audio"
	}

	// RIFF containers (WAV / AVI).
	if len(data) >= 12 && string(data[0:4]) == "RIFF" {
		switch string(data[8:12]) {
		case "WAVE":
			return "audio/wav", "audio"
		case "AVI ":
			return "video/x-msvideo", "video"
		}
	}

	// FLAC, MP3 (ID3 or MPEG audio frame sync), ADTS AAC, AMR.
	if bytes.HasPrefix(data, []byte("fLaC")) {
		return "audio/flac", "audio"
	}
	if bytes.HasPrefix(data, []byte("ID3")) ||
		(len(data) >= 2 && data[0] == 0xff && (data[1]&0xe0) == 0xe0 && (ext == ".mp3" || hint == "audio/mpeg")) {
		return "audio/mpeg", "audio"
	}
	if len(data) >= 2 && data[0] == 0xff && (data[1]&0xf6) == 0xf0 && (ext == ".aac" || hint == "audio/aac") {
		return "audio/aac", "audio"
	}
	if bytes.HasPrefix(data, []byte("#!AMR")) {
		return "audio/amr", "audio"
	}

	// SVG images only when explicitly .svg and text-based; served with CSP: sandbox.
	if ext == ".svg" && !isBinaryBytes(data) {
		head := strings.ToLower(string(bytes.TrimSpace(data[:min(len(data), 512)])))
		if strings.HasPrefix(head, "<svg") || (strings.HasPrefix(head, "<?xml") && strings.Contains(head, "<svg")) {
			return "image/svg+xml", "image"
		}
	}

	if !isBinaryBytes(data) {
		if ext == ".html" || ext == ".htm" {
			return "text/plain; charset=utf-8", "html"
		}
		return "text/plain; charset=utf-8", "text"
	}

	return "application/octet-stream", "binary"
}

func mediaCSP(mime string) string {
	if mime == "application/pdf" {
		return "default-src 'none'; object-src 'self'"
	}
	return "sandbox"
}
