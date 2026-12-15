//go:build !darwin

package duomu

import (
	"os"
	"time"
)

func birthTime(fi os.FileInfo) time.Time { return time.Time{} }
