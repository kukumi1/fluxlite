// Package agentbin carries the agent builds inside the panel binary, so an
// agent is always the panel's own version and a node never has to reach
// GitHub to get one.
//
// The builds are produced before the panel is compiled:
//
//	GOOS=linux GOARCH=amd64 go build -o internal/agentbin/dist/fluxlite-agent-linux-amd64 ./cmd/fluxlite-agent
//	GOOS=linux GOARCH=arm64 go build -o internal/agentbin/dist/fluxlite-agent-linux-arm64 ./cmd/fluxlite-agent
//
// A panel built without them still runs; it just cannot install agents.
package agentbin

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
)

//go:embed dist
var dist embed.FS

// ErrNotBundled means this panel build carries no agent for the architecture.
var ErrNotBundled = errors.New("this panel build does not include the agent")

// Binary returns the agent build for a node architecture (amd64 or arm64).
func Binary(arch string) ([]byte, error) {
	if arch != "amd64" && arch != "arm64" {
		return nil, fmt.Errorf("no agent build for architecture %q", arch)
	}
	b, err := dist.ReadFile("dist/fluxlite-agent-linux-" + arch)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w (%s)", ErrNotBundled, arch)
	}
	if err != nil {
		return nil, fmt.Errorf("read bundled agent: %w", err)
	}
	return b, nil
}

// Digest returns the hex SHA-256 of a build, which an upgrading agent checks
// the downloaded file against.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
