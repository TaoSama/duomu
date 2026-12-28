//go:build !unix

package duomu

func diskFreeGB(string) int64 { return 0 }
