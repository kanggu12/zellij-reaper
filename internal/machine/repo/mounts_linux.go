package repo

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// localTypes are the file systems on this machine's own disks and memory, as
// the kernel names them. Any other (nfs4, cifs, fuse.sshfs, autofs, a cluster
// file system) may need a server that does not answer, and an unknown one is
// taken for such.
var localTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true,
	"bcachefs": true, "jfs": true, "reiserfs": true, "overlay": true, "tmpfs": true, "ramfs": true,
	"vfat": true, "exfat": true, "ntfs3": true, "squashfs": true, "erofs": true, "iso9660": true,
}

// awayMounts are the mount points of what may not be on this machine. The
// kernel's list tells them without asking the mounts themselves, which is what
// would hang. Empty when it cannot be read.
func awayMounts() map[string]bool {
	raw, _ := os.ReadFile("/proc/self/mountinfo")
	return awayIn(string(raw))
}

// awayIn reads mountinfo (proc_pid_mountinfo(5)): the mount point is a line's
// fifth field, and the type comes after a "-" that ends the optional ones.
func awayIn(mountinfo string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(mountinfo, "\n") {
		mount, source, ok := strings.Cut(line, " - ")
		left, right := strings.Fields(mount), strings.Fields(source)
		if !ok || len(left) < 5 || len(right) == 0 {
			continue
		}
		// The last mount on a point is the one on top.
		out[filepath.Clean(unescapeMount(left[4]))] = !localTypes[right[0]]
	}
	return out
}

// unescapeMount undoes how mountinfo writes a blank, a tab, a line break and a
// backslash: "\040" and the like.
func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
