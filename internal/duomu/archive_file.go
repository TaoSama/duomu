package duomu

import (
	"errors"
	"os"
	"path/filepath"
)

func replaceArchiveFile(path string, contents []byte, mode os.FileMode) error {
	return writeAtomicFile(path, contents, mode, os.Rename)
}

func stageArchiveFile(path string, contents []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".duomu-archive-*")
	if err != nil {
		return "", err
	}
	if err := f.Chmod(mode); err != nil {
		return "", errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	if _, err := f.Write(contents); err != nil {
		return "", errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}

func writeAtomicFile(path string, contents []byte, mode os.FileMode, publish func(string, string) error) error {
	staged, err := stageArchiveFile(path, contents, mode)
	if err != nil {
		return err
	}
	publishErr := publish(staged, path)
	cleanupErr := os.Remove(staged)
	if errors.Is(cleanupErr, os.ErrNotExist) {
		cleanupErr = nil
	}
	return errors.Join(publishErr, cleanupErr)
}
