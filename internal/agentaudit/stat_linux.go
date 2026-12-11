package agentaudit

import (
	"os"
	"strconv"
	"syscall"
)

// stat returns a file's inode and size, which together tell an appended log
// from a rotated or truncated one.
func stat(name string) (inode string, size int64, err error) {
	fi, err := os.Stat(name)
	if err != nil {
		return "", 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fi.Size(), nil
	}
	return strconv.FormatUint(st.Ino, 10), fi.Size(), nil
}
