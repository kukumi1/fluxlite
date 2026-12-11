package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// errUpgraded ends the session after the binary was replaced, so the process
// exits and the service manager starts the new build.
var errUpgraded = errors.New("upgraded")

const (
	downloadTimeout = 2 * time.Minute
	// maxBinary caps the download; a build is a few megabytes.
	maxBinary = 64 << 20
)

// upgrade downloads the panel's build and swaps it in for the running file.
// The digest comes from the panel over the authenticated connection; a file
// that does not match it is never installed. The swap is a rename, so the
// executable on disk is always either the old build or the new one in full.
func (a *agent) upgrade(ctx context.Context, u agentproto.Upgrade) error {
	if u.SHA256 == "" {
		return errors.New("upgrade without a digest")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate own executable: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return fmt.Errorf("resolve own executable: %w", err)
	}
	return replaceWith(ctx, exe, a.cfg.PanelURL+agentproto.PathBinary+"?arch="+runtime.GOARCH, a.cfg.Token, u.SHA256)
}

func replaceWith(ctx context.Context, exe, url, token, digest string) error {
	dctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(dctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: panel answered %s", resp.Status)
	}

	tmp := exe + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer os.Remove(tmp)

	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, maxBinary+1))
	if err == nil && n > maxBinary {
		err = errors.New("download larger than any agent build")
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); !strings.EqualFold(got, digest) {
		return fmt.Errorf("downloaded build has digest %s, panel announced %s", got, digest)
	}
	if err := os.Rename(tmp, exe); err != nil {
		return fmt.Errorf("replace %s: %w", exe, err)
	}
	return nil
}
