package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
)

type emojiFileVerEntry struct {
	modUnixNano int64
	size        int64
	ver         string
}

var emojiFileVerCache sync.Map // filepath -> emojiFileVerEntry

func emojiFileVersion(path string) string {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return ""
	}
	mod := st.ModTime().UnixNano()
	size := st.Size()
	if cached, ok := emojiFileVerCache.Load(path); ok {
		entry := cached.(emojiFileVerEntry)
		if entry.modUnixNano == mod && entry.size == size {
			return entry.ver
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	ver := hex.EncodeToString(sum[:6])
	emojiFileVerCache.Store(path, emojiFileVerEntry{modUnixNano: mod, size: size, ver: ver})
	return ver
}

func emojiAssetVersion(raw string) string {
	if raw == "" {
		return ""
	}
	return emojiFileVersion(filepath.Join(avatarDir(), avatarKey(raw)))
}
