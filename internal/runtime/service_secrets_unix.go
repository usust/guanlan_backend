//go:build darwin || linux

package runtime

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// A raced symlink or FIFO must not redirect or block secret provisioning.
const secretReadFlags = unix.O_NOFOLLOW | unix.O_NONBLOCK

func singleSecretLink(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
