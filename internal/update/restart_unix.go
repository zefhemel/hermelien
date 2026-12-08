//go:build unix

package update

import (
	"os"
	"syscall"
)

// Restart replaces the current process with exe, keeping the PID, arguments
// and environment. Close everything first: open files without close-on-exec
// would leak into the new process (Go sets close-on-exec on what it opens).
// It returns only on failure.
func Restart(exe string) error {
	return syscall.Exec(exe, os.Args, os.Environ())
}
