//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package routines

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockJournal(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
