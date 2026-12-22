package repo

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

// awayMounts are the mount points of what is not on this machine's own disks.
// The kernel's list, read without waiting for the mounts themselves
// (MNT_NOWAIT), tells them. Empty when it cannot be read.
func awayMounts() map[string]bool {
	out := map[string]bool{}
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || n <= 0 {
		return out
	}
	// A little more, for a mount made in between.
	stats := make([]unix.Statfs_t, n+8)
	n, err = unix.Getfsstat(stats, unix.MNT_NOWAIT)
	if err != nil {
		return out
	}
	for _, s := range stats[:min(n, len(stats))] {
		out[filepath.Clean(unix.ByteSliceToString(s.Mntonname[:]))] = s.Flags&unix.MNT_LOCAL == 0
	}
	return out
}
