//go:build unix

package duomu

import (
	"fmt"
	"os"
	"syscall"
)

// fileSysIdentity returns kernel-maintained inode metadata (device, inode,
// nanosecond ctime) so file version tags detect in-place modifications and
// utimensat/Chtimes mtime tampering.
func fileSysIdentity(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return ""
	}
	return fmt.Sprintf("%x:%x:%x", uint64(st.Dev), uint64(st.Ino), statCtimeNano(st))
}
