package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
)

const errCodexArchiveReferenced = archiveUserError("还有 Codex 会话引用这个归档，请先处理引用会话")

func checkCodexArchiveReferences(ctx context.Context, root *os.Root, id string, targets []codexArchiveRollout) error {
	if len(targets) == 0 {
		return nil
	}
	for _, dir := range []string{"archived_sessions", "sessions"} {
		if err := codexDeleteDirectory(root, dir); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := fs.WalkDir(root.FS(), dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.Type().IsRegular() || !archivedRolloutName.MatchString(entry.Name()) {
				return nil
			}
			target := slices.ContainsFunc(targets, func(rollout codexArchiveRollout) bool { return rollout.path == path })
			return checkCodexRolloutReference(root, path, id, target)
		}); err != nil {
			return err
		}
	}
	return nil
}

func checkCodexRolloutReference(root *os.Root, path, id string, target bool) error {
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer closeCodexFile(file)
	var source io.Reader = file
	if strings.HasSuffix(path, codexZstSuffix) {
		decoder, err := openCodexDecoder(file)
		if err != nil {
			return err
		}
		defer decoder.Close()
		source = decoder
	}
	// A session_meta header is the first frame of a normal rollout.
	head, err := bufio.NewReaderSize(source, 256<<10).ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var session struct {
		Type    string
		Payload struct {
			ID             string
			ForkedFromID   string `json:"forked_from_id"`
			AttachedThread bool   `json:"attached_thread"`
			HistoryBase    struct {
				ID string `json:"thread_id"`
			} `json:"history_base"`
		}
	}
	if json.Unmarshal(head, &session) != nil || session.Type != "session_meta" {
		return nil // legacy records can predate session_meta
	}
	if target {
		if session.Payload.ID != "" && session.Payload.ID != id {
			return errArchiveIdentity
		}
		return nil
	}
	if session.Payload.HistoryBase.ID == id || session.Payload.AttachedThread && session.Payload.ForkedFromID == id {
		return errCodexArchiveReferenced
	}
	return nil
}
