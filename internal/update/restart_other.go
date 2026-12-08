//go:build !unix

package update

import "errors"

// Restart is not supported on this platform.
func Restart(exe string) error {
	return errors.New("restarting in place is not supported on this platform; restart Hermelien by hand")
}
