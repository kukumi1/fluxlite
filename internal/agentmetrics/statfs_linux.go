package agentmetrics

import "syscall"

// statfsRoot reports the size and use of the filesystem at path the way
// df -P does: used is everything not free, including root's reserve.
func statfsRoot(path string) (total, used int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := int64(st.Bsize)
	return int64(st.Blocks) * bsize, int64(st.Blocks-st.Bfree) * bsize, nil
}
