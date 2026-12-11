package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceWithChecksTheDigest(t *testing.T) {
	build := []byte("new agent build")
	sum := sha256.Sum256(build)
	digest := hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(build)
	}))
	defer srv.Close()

	exe := filepath.Join(t.TempDir(), "fluxlite-agent")
	if err := os.WriteFile(exe, []byte("old build"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	unchanged := func() {
		t.Helper()
		if b, _ := os.ReadFile(exe); string(b) != "old build" {
			t.Fatalf("executable changed to %q", b)
		}
		if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
			t.Fatal("partial download left behind")
		}
	}

	if err := replaceWith(ctx, exe, srv.URL, "tok", "00"+digest[2:]); err == nil {
		t.Fatal("accepted a build whose digest differs")
	}
	unchanged()
	if err := replaceWith(ctx, exe, srv.URL, "wrong", digest); err == nil {
		t.Fatal("accepted a refused download")
	}
	unchanged()

	if err := replaceWith(ctx, exe, srv.URL, "tok", digest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != string(build) {
		t.Fatalf("executable = %q", b)
	}
}
