package collie

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const kbSnapshotTrailer = "COLLIE-KB-SNAPSHOT-1\n"
const kbSnapshotScratchDir = ".kb-snapshot"

// exportKBRuntimeSnapshot saves a consistent SQLite image and streams it with
// the private archive tree. The caller must hold the runtime frozen for the
// whole operation. SQLite opens the frozen source read-write to recover an
// interrupted WAL. VACUUM INTO reads committed pages and excludes unused ones.
func exportKBRuntimeSnapshot(ctx context.Context, dst io.Writer, runtimeRoot, dbPath, archiveDir string) (err error) {
	scratch := filepath.Join(runtimeRoot, kbSnapshotScratchDir)
	if err := os.RemoveAll(scratch); err != nil {
		return err
	}
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()

	snapshotDB := filepath.Join(scratch, kbRuntimeDBFile)
	if err := vacuumKBInto(ctx, dbPath, snapshotDB); err != nil {
		return fmt.Errorf("snapshot knowledge-base database: %w", err)
	}
	tw, digest := tar.NewWriter(dst), sha256.New()
	if err := addKBSnapshotEntry(ctx, tw, digest, snapshotDB, kbRuntimeDBFile); err != nil {
		return err
	}
	if err := walkKBArchive(archiveDir, func(local, rel string) error {
		name := kbRuntimeArchiveDir
		if rel != "." {
			name += "/" + filepath.ToSlash(rel)
		}
		return addKBSnapshotEntry(ctx, tw, digest, local, name)
	}); err != nil {
		return err
	}

	if err := tw.Close(); err != nil {
		return err
	}
	_, err = io.WriteString(dst, kbSnapshotTrailer+hex.EncodeToString(digest.Sum(nil)))
	return err
}

// walkKBArchive skips local credentials and files abandoned during atomic
// materialization. Both legacy copy and node transfer use the same boundary.
func walkKBArchive(dir string, visit func(local, rel string) error) error {
	return filepath.WalkDir(dir, func(local string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, local)
		if err != nil {
			return err
		}
		if rel == ".handles-key" || isKBArchiveTemporary(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("knowledge-base archive contains an unsupported file %q", rel)
		}
		return visit(local, rel)
	})
}

// copyLegacyKBArchive stages the previously hub-local archive tree. Both
// roots are controlled by the coordinator, and the source runtime is stopped.
func copyLegacyKBArchive(ctx context.Context, from, to string) (err error) {
	if err := os.Mkdir(to, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(to))
		}
	}()
	source, err := os.Lstat(from)
	if errors.Is(err, os.ErrNotExist) {
		return syncKBArchiveDirs(to)
	}
	if err != nil {
		return err
	}
	if !source.IsDir() {
		return fmt.Errorf("legacy knowledge-base archive root is not a directory")
	}
	root, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	err = walkKBArchive(from, func(local, rel string) (err error) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := kbRuntimeArchiveDir + "/" + filepath.ToSlash(rel)
		header, err := kbSnapshotHeader(local, name)
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeDir {
			return root.Mkdir(rel, 0o700)
		}
		file, err := os.Open(local)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, file.Close()) }()
		return writeKBArchiveFile(root, rel, kbSnapshotReader{ctx, file}, header.Size)
	})
	if err != nil {
		return err
	}
	return syncKBArchiveDirs(to)
}

func vacuumKBInto(ctx context.Context, src, dst string) (err error) {
	if err := checkKBDatabaseFile(src); err != nil {
		return err
	}
	dsn, err := kbSQLiteDSN(src, "rw")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", dst)
	return err
}

func addKBSnapshotEntry(ctx context.Context, tw *tar.Writer, digest hash.Hash, local, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	header, err := kbSnapshotHeader(local, name)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	if header.Typeflag == tar.TypeDir {
		return addKBSnapshotDigest(digest, header, nil)
	}
	file, err := os.Open(local)
	if err != nil {
		return err
	}
	data := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tw, data), kbSnapshotReader{ctx, file})
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if n != header.Size {
		return fmt.Errorf("knowledge-base snapshot file %q changed size", name)
	}
	return addKBSnapshotDigest(digest, header, data.Sum(nil))
}

func kbSnapshotHeader(local, name string) (*tar.Header, error) {
	info, err := os.Lstat(local)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return nil, fmt.Errorf("knowledge-base snapshot contains an unsupported file %q", name)
	}
	header := &tar.Header{Name: name, Mode: 0o600, Size: info.Size(), Typeflag: tar.TypeReg}
	if info.IsDir() {
		header.Mode, header.Size, header.Typeflag = 0o700, 0, tar.TypeDir
	}
	if !validKBSnapshotEntry(header) {
		return nil, fmt.Errorf("knowledge-base snapshot contains an invalid path %q", name)
	}
	return header, nil
}

func isKBArchiveTemporary(name string) bool {
	i := strings.LastIndex(name, ".tmp-")
	if i < 0 || len(name[i+5:]) != 12 {
		return false
	}
	_, err := hex.DecodeString(name[i+5:])
	return err == nil
}

// importKBRuntimeSnapshot restores a full snapshot to a previously nonexistent
// staging directory. The caller owns promotion after success.
func importKBRuntimeSnapshot(ctx context.Context, src io.Reader, stageDir string) (err error) {
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(stageDir))
		}
	}()
	if err := readKBSnapshot(ctx, src, stageDir); err != nil {
		return err
	}
	if err := checkKBSnapshotDB(ctx, filepath.Join(stageDir, kbRuntimeDBFile)); err != nil {
		return fmt.Errorf("verify knowledge-base database: %w", err)
	}
	return syncKBArchiveDirs(stageDir)
}

func syncKBArchiveDirs(root string) error {
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		dir, err := os.Open(name)
		if err != nil {
			return err
		}
		return errors.Join(dir.Sync(), dir.Close())
	})
}

func readKBSnapshot(ctx context.Context, src io.Reader, stageDir string) (err error) {
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	source := kbSnapshotReader{ctx, src}
	tr, digest := tar.NewReader(source), sha256.New()
	hasDB, hasArchive := false, false
	for {
		entry, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if !validKBSnapshotEntry(entry) {
			return fmt.Errorf("invalid knowledge-base snapshot path or file type %q", entry.Name)
		}
		switch entry.Name {
		case kbRuntimeDBFile:
			hasDB = true
		case kbRuntimeArchiveDir:
			hasArchive = true
		}
		if err := restoreKBSnapshotEntry(root, tr, digest, entry); err != nil {
			return err
		}
	}
	if !hasDB || !hasArchive {
		return fmt.Errorf("knowledge-base snapshot is missing its database or archive root")
	}
	expected := kbSnapshotTrailer + hex.EncodeToString(digest.Sum(nil))
	actual := make([]byte, len(expected))
	if _, err := io.ReadFull(source, actual); err != nil {
		return fmt.Errorf("incomplete knowledge-base snapshot trailer: %w", err)
	}
	if string(actual) != expected {
		return fmt.Errorf("knowledge-base snapshot checksum mismatch")
	}
	var trailing [1]byte
	if _, err := io.ReadFull(source, trailing[:]); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected data after the knowledge-base snapshot")
	}
	return nil
}

func restoreKBSnapshotEntry(root *os.Root, src io.Reader, digest hash.Hash, entry *tar.Header) error {
	name := filepath.FromSlash(entry.Name)
	if entry.Typeflag == tar.TypeDir {
		if err := root.Mkdir(name, 0o700); err != nil {
			return err
		}
		return addKBSnapshotDigest(digest, entry, nil)
	}
	data := sha256.New()
	if err := writeKBArchiveFile(root, name, io.TeeReader(src, data), entry.Size); err != nil {
		return err
	}
	return addKBSnapshotDigest(digest, entry, data.Sum(nil))
}

func writeKBArchiveFile(root *os.Root, name string, src io.Reader, size int64) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, src, size)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

func validKBSnapshotEntry(entry *tar.Header) bool {
	if entry.Size < 0 || !fs.ValidPath(entry.Name) || strings.ContainsAny(entry.Name, "\\:") {
		return false
	}
	switch entry.Name {
	case kbRuntimeDBFile:
		return entry.Typeflag == tar.TypeReg
	case kbRuntimeArchiveDir:
		return entry.Typeflag == tar.TypeDir && entry.Size == 0
	}
	rel, ok := strings.CutPrefix(entry.Name, kbRuntimeArchiveDir+"/")
	if !ok || rel == ".handles-key" || isKBArchiveTemporary(filepath.Base(rel)) {
		return false
	}
	return entry.Typeflag == tar.TypeReg || (entry.Typeflag == tar.TypeDir && entry.Size == 0)
}

func addKBSnapshotDigest(digest hash.Hash, entry *tar.Header, fileDigest []byte) error {
	if _, err := fmt.Fprintf(digest, "%c:%d:%s\x00", entry.Typeflag, entry.Size, entry.Name); err != nil {
		return err
	}
	_, err := digest.Write(fileDigest)
	return err
}

type kbSnapshotReader struct {
	ctx context.Context
	src io.Reader
}

func (r kbSnapshotReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

func checkKBSnapshotDB(ctx context.Context, path string) (err error) {
	dsn, err := kbSQLiteDSN(path, "ro")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("SQLite integrity check failed")
	}
	var version string
	if err := db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k=?", kbSchemaKey).Scan(&version); err != nil {
		return err
	}
	if version != fmt.Sprint(kbSchemaVersion) {
		return fmt.Errorf("incompatible knowledge-base snapshot schema %q", version)
	}
	return nil
}
