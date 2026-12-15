package duomu

import (
	"errors"
	"os"
	"path/filepath"
)

func replaceArchiveFile(path string, contents []byte, mode os.FileMode) error {
	return writeAtomicFile(path, contents, mode, os.Rename)
}

func writeAtomicFile(path string, contents []byte, mode os.FileMode, publish func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".collie-archive-*")
	if err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	if _, err := f.Write(contents); err != nil {
		return errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	publishErr := publish(f.Name(), path)
	cleanupErr := os.Remove(f.Name())
	if errors.Is(cleanupErr, os.ErrNotExist) {
		cleanupErr = nil
	}
	return errors.Join(publishErr, cleanupErr)
}
