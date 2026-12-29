//go:build linux

package duomu

import "syscall"

func statCtimeNano(st *syscall.Stat_t) int64 {
	return st.Ctim.Nano()
}
