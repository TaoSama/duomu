package duomu

import "golang.org/x/sys/unix"

func swapRouterFiles(from int, slot string, to int, name string) error {
	return unix.RenameatxNp(from, slot, to, name, unix.RENAME_SWAP)
}

func createRouterFile(from int, slot string, to int, name string) error {
	return unix.RenameatxNp(from, slot, to, name, unix.RENAME_EXCL)
}
