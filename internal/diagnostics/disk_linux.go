//go:build linux

package diagnostics

import "syscall"

func diskUsage(path string) (DiskInfo, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskInfo{}, false
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bavail * bsize
	out := DiskInfo{Path: path, TotalBytes: total, FreeBytes: free}
	if total > 0 {
		out.UsedPercent = float64(total-free) / float64(total) * 100
	}
	return out, true
}
