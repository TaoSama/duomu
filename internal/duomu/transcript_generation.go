package duomu

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// Include the start of the source so rewriting the file in place changes its
// generation. For a live log, stop at the first newline to keep it stable on append.
func transcriptGeneration(path string, f *os.File, fi os.FileInfo) (string, error) {
	var prefix [256]byte
	n, err := f.ReadAt(prefix[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	head := prefix[:n]
	if !compressedCodex(path, "codex") {
		if end := bytes.IndexByte(head, '\n'); end >= 0 {
			head = head[:end+1]
		} else if n < len(prefix) {
			return "", nil // the first record is still being written
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256(append(transcriptFileKey(path, fi), head...))), nil
}

func transcriptFileKey(path string, fi os.FileInfo) []byte {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Appendf(nil, "%s:%d:%d\x00", path, st.Dev, st.Ino)
}

func sourceGeneration(path, format string) (string, error) {
	return fileGeneration(resolveTranscriptPath(path, format))
}

func fileGeneration(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer closeCodexFile(f)
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	return transcriptGeneration(path, f, fi)
}
