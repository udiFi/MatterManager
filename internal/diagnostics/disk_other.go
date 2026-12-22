//go:build !linux

package diagnostics

// diskUsage is only implemented on Linux; other platforms omit disk data.
func diskUsage(path string) (DiskInfo, bool) {
	return DiskInfo{}, false
}
