package repo

import "testing"

func TestAwayIn(t *testing.T) {
	// Lines as Linux writes them: a disk, a memory file system, an sshfs with
	// a blank in its path, NFS, a Windows drive under WSL, an automount point
	// with the disk mounted on it, and one cut short.
	got := awayIn(`29 1 8:32 / / rw,relatime - ext4 /dev/sdc rw,discard
35 29 0:31 / /tmp rw,nosuid shared:5 - tmpfs tmpfs rw
71 29 0:52 / /home/me/work/far\040away rw,nosuid,nodev,relatime shared:40 - fuse.sshfs me@host:/srv rw,user_id=1000
72 29 0:53 / /home/me/work/nas rw,relatime shared:41 master:2 - nfs4 nas:/export rw,vers=4.2
80 29 0:60 / /mnt/c rw,noatime - 9p C:\134 rw,dirsync
90 29 0:70 / /home/me/work/disk rw - autofs systemd-1 rw
91 90 8:48 / /home/me/work/disk rw - xfs /dev/sdd rw
99 29 0:80 /`)
	want := map[string]bool{"/": false, "/tmp": false, "/home/me/work/far away": true, "/home/me/work/nas": true,
		"/mnt/c": true, "/home/me/work/disk": false}
	if len(got) != len(want) {
		t.Errorf("mounts %v", got)
	}
	for p, away := range want {
		if a, ok := got[p]; !ok || a != away {
			t.Errorf("%s: away %v, listed %v, want away %v", p, a, ok, away)
		}
	}
}

func TestThisMachinesMountsAreRead(t *testing.T) {
	// A real /proc: the root is always in it.
	if _, ok := awayMounts()["/"]; !ok {
		t.Error("the root is not among the mounts")
	}
}
