//go:build !linux

package agentmetrics

import "errors"

// The agent only runs on Linux; this keeps the package buildable, and its
// tests runnable, elsewhere.
func statfsRoot(string) (int64, int64, error) {
	return 0, 0, errors.New("statfs is only implemented on Linux")
}
