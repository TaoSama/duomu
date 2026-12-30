package duomu

import "golang.org/x/sys/unix"

func exchangeFiles(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
