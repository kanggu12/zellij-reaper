package procfs

import "testing"

func TestTtyOf(t *testing.T) {
	// As Linux writes it for a terminal's master end, and for another file.
	if got := ttyOf("pos:\t0\nflags:\t02100002\nmnt_id:\t27\nino:\t89\ntty-index:\t12\n"); got != "/dev/pts/12" {
		t.Errorf("a master end: %q", got)
	}
	if got := ttyOf("pos:\t0\nflags:\t0100002\n"); got != "" {
		t.Errorf("another file: %q", got)
	}
}

func TestDevOfMount(t *testing.T) {
	// A disk, a btrfs subvolume (stat gives its files a device of their own,
	// 0:45 say), and a line cut short.
	const mounts = `29 1 8:32 / / rw,relatime - ext4 /dev/sdc rw
36 29 0:33 /@tmp /tmp rw,relatime shared:9 - btrfs /dev/sdb2 rw,subvol=/@tmp
40 29`
	for id, want := range map[uint64]uint32{29: 8<<20 | 32, 36: 33} {
		if dev, ok := devOfMount(mounts, id); !ok || dev != want {
			t.Errorf("mount %d: %d, %v, want %d", id, dev, ok, want)
		}
	}
	for _, id := range []uint64{3, 40} {
		if dev, ok := devOfMount(mounts, id); ok {
			t.Errorf("mount %d: %d, want none", id, dev)
		}
	}
}
