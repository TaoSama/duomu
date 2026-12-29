package duomu

import "golang.org/x/sys/unix"

func swapRouterFiles(from int, slot string, to int, name string) error {
	return unix.Renameat2(from, slot, to, name, unix.RENAME_EXCHANGE)
}

func createRouterFile(from int, slot string, to int, name string) error {
	return unix.Renameat2(from, slot, to, name, unix.RENAME_NOREPLACE)
}
