package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreshSetupDoesNotBackUpEmptyState(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	state := filepath.Join(home, "grid-shell")
	if err := privateDir(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "setup.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privateDir(filepath.Join(state, "logs")); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	w := wizard{o: options{State: state, Beam: filepath.Join(home, "bin", "beam")}, c: &console{input: bufio.NewReader(strings.NewReader("\n")), out: &output}}
	if err := w.offerBackup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Back up") {
		t.Fatal("fresh setup prompted for backup")
	}
	if _, err := os.Stat(state + "-backups"); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup directory: %v", err)
	}
}

func TestBackupPreservesCommandsConfigAndStateWithoutChangingOriginals(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "state")
	if err := privateDir(state); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(state, "setup.json"), []byte("receipt"), 0600)
	os.WriteFile(filepath.Join(state, "setup.lock"), nil, 0600)
	beam := filepath.Join(home, "beam")
	rpc := filepath.Join(home, "rpc")
	secret := filepath.Join(home, "beam.properties")
	os.WriteFile(beam, []byte("Beam"), 0700)
	os.WriteFile(rpc, []byte("RPC"), 0700)
	os.WriteFile(secret, []byte("api-key=private-value"), 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("backup mutated API")
		}
		json.NewEncoder(w).Encode(map[string]string{"userFile": secret})
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	path, err := backupInstallation(context.Background(), state, beam, rpc, home, api)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("public backup")
	}
	file, _ := os.Open(path)
	defer file.Close()
	gz, _ := gzip.NewReader(file)
	defer gz.Close()
	archive := tar.NewReader(gz)
	entries := map[string]string{}
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		entries[h.Name] = string(data)
	}
	if entries["commands/beam-launcher"] != "Beam" || entries["commands/rpc"] != "RPC" || entries["config/user-beam.properties"] != "api-key=private-value" || entries["state/setup.json"] != "receipt" {
		t.Fatal("backup is incomplete")
	}
	if _, ok := entries["state/setup.lock"]; ok {
		t.Fatal("included live lock")
	}
	if entries["backup.json"] == "" || entries["RESTORE.txt"] == "" {
		t.Fatal("missing restore metadata")
	}
	original, _ := os.ReadFile(secret)
	if string(original) != "api-key=private-value" {
		t.Fatal("changed original config")
	}
}
func TestFailedBackupLeavesNoCompletedArchive(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	os.Mkdir(state, 0700)
	os.Symlink("/tmp/unrelated", filepath.Join(state, "link"))
	if _, err := backupInstallation(context.Background(), state, "", "", root, nil); err == nil {
		t.Fatal("followed symlink from managed state")
	}
	files, _ := filepath.Glob(state + "-backups/*.tar.gz")
	if len(files) != 0 {
		t.Fatal("retained an incomplete backup")
	}
}
