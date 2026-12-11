//go:build !linux

package agentaudit

import "os"

// stat has no inode off Linux; the agent only runs on Linux, and this keeps
// the package building for the panel's tests elsewhere.
func stat(name string) (inode string, size int64, err error) {
	fi, err := os.Stat(name)
	if err != nil {
		return "", 0, err
	}
	return "", fi.Size(), nil
}
