//go:build !unix

package duomu

import "os"

func fileSysIdentity(fi os.FileInfo) string {
	return ""
}
