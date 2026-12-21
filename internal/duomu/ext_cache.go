package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

const (
	privateRevalidate = "private, no-cache"
	privateImmutable  = "private, max-age=31536000, immutable"
)

func cacheExtResponse(h http.Header, policy string) {
	h.Set("Cache-Control", policy)
	h.Add("Vary", "Cookie")
	h.Add("Vary", "Authorization")
}

func extAssetTag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func serveExtAsset(w http.ResponseWriter, r *http.Request, typ, version string, body []byte) {
	serveTaggedExtAsset(w, r, typ, version, body, extAssetTag(body))
}

func serveTaggedExtAsset(w http.ResponseWriter, r *http.Request, typ, version string, body []byte, tag string) {
	h := w.Header()
	policy := privateRevalidate
	if version != "" && r.URL.Query().Get("v") == version {
		policy = privateImmutable
	}
	cacheExtResponse(h, policy)
	if compressible(typ, false, false) {
		h.Add("Vary", "Accept-Encoding")
		tag = "W/" + tag
	}
	h.Set("Content-Type", typ)
	h.Set("ETag", tag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

func writeExtView(w http.ResponseWriter, r *http.Request, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		log.Printf("encode extension view: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取扩展视图失败"})
		return
	}
	serveExtAsset(w, r, "application/json", "", b)
}
