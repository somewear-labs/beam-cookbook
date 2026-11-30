package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func bundleFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	files := map[string][]byte{"beam": []byte("launcher"), "install.sh": []byte("installer"), "somewear-beam.jar": []byte("jar"), "GETTING_STARTED.md": []byte("manual")}
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	entry, err := writer.Create("beam-cookbook/rpc/bin/rpc_" + runtime.GOOS + "_" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	entry.Write([]byte("rpc"))
	writer.Close()
	files["beam-cookbook-sanitized.zip"] = data.Bytes()
	var manifest strings.Builder
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&manifest, "%s  %s\n", digest(data), name)
	}
	content := []byte(manifest.String())
	os.WriteFile(filepath.Join(root, "SHA256SUMS"), content, 0600)
	return root, digest(content)
}
func TestBundleRequiresTrustedManifestAndRejectsTampering(t *testing.T) {
	root, pin := bundleFixture(t)
	if _, err := verifyBundle(root, ""); err == nil {
		t.Fatal("accepted missing manifest pin")
	}
	b, err := verifyBundle(root, pin)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := b.rpcBytes()
	if err != nil || string(binary) != "rpc" {
		t.Fatalf("RPC %q, %v", binary, err)
	}
	os.WriteFile(filepath.Join(root, "somewear-beam.jar"), []byte("changed"), 0600)
	if _, err := verifyBundle(root, pin); err == nil {
		t.Fatal("accepted tampered JAR")
	}
}
func TestBundleRejectsTraversalAndSymlinks(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "dir/../escape", "dir\\escape"} {
		if safeRelative(name) {
			t.Errorf("accepted %s", name)
		}
	}
	root, pin := bundleFixture(t)
	os.Remove(filepath.Join(root, "beam"))
	os.Symlink(filepath.Join(root, "install.sh"), filepath.Join(root, "beam"))
	if _, err := verifyBundle(root, pin); err == nil {
		t.Fatal("accepted symlink")
	}
}
func TestBundleMutationBeforeInstallNeverRunsInstaller(t *testing.T) {
	root, pin := bundleFixture(t)
	b, err := verifyBundle(root, pin)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "install.sh"), []byte("changed"), 0600)
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = b.install(context.Background(), state, func(context.Context, string, ...string) error { t.Fatal("executed modified installer"); return nil })
	if err == nil {
		t.Fatal("accepted modified installer")
	}
}
func TestServiceArgumentsQuotePaths(t *testing.T) {
	data, err := serviceUnit(options{RPC: `/home/operator/a b/100%/rpc`, State: "/home/operator/state", Port: 8081})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"/home/operator/a b/100%%/rpc" server --listen-address 127.0.0.1 --port 8081`) {
		t.Fatalf("bad unit: %s", data)
	}
	if _, err := serviceUnit(options{RPC: "/bad\nExecStart=evil"}); err == nil {
		t.Fatal("accepted injected unit directive")
	}
}
