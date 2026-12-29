//go:build darwin || freebsd || netbsd || openbsd

package duomu

import "syscall"

func statCtimeNano(st *syscall.Stat_t) int64 {
	return st.Ctimespec.Nano()
}
