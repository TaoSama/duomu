//go:build !darwin

package duomu

import "context"

func platformNodeDialPaused(context.Context) bool {
	return false
}
