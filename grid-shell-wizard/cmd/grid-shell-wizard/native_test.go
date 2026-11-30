package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func nativeArchive(t *testing.T, entries map[string]string, extra *tar.Header) []byte {
	t.Helper()
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	writer := tar.NewWriter(gz)
	for name, text := range entries {
		if err := writer.WriteHeader(&tar.Header{Name: name, Size: int64(len(text)), Mode: 0700}); err != nil {
			t.Fatal(err)
		}
		writer.Write([]byte(text))
	}
	if extra != nil {
		if err := writer.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}
	writer.Close()
	gz.Close()
	return data.Bytes()
}
func nativeFixture(t *testing.T) (*nativeBundle, string) {
	t.Helper()
	root := t.TempDir()
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	beam := nativeArchive(t, map[string]string{"bin/beam": "native Beam", "package.json": "original Beam metadata"}, nil)
	rpc := nativeArchive(t, map[string]string{"rpc": "native RPC", "seismograph": "native simulator"}, nil)
	for name, data := range map[string][]byte{"beam.tar.gz": beam, "rpc.tar.gz": rpc} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	b := nativeBundle{SchemaVersion: 1, WizardVersion: "0.1.0+sha256.test", OS: runtime.GOOS, Arch: runtime.GOARCH, Beam: nativePackage{"beam.tar.gz", digest(beam), "bin/beam"}, GridShell: nativePackage{"rpc.tar.gz", digest(rpc), "rpc"}}
	data, _ := json.Marshal(b)
	os.WriteFile(filepath.Join(root, "install.json"), data, 0600)
	bundle, err := readNativeBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.WizardVersion != b.WizardVersion {
		t.Fatalf("wizard version = %q, want %q", bundle.WizardVersion, b.WizardVersion)
	}
	return bundle, state
}
func TestNativePackagesInstallAndPreserveBeamMetadata(t *testing.T) {
	b, state := nativeFixture(t)
	beam, rpc, err := b.install(context.Background(), state)
	if err != nil {
		t.Fatal(err)
	}
	if err := executable(beam); err != nil {
		t.Fatal(err)
	}
	if err := executable(rpc); err != nil {
		t.Fatal(err)
	}
	if err := executable(filepath.Join(filepath.Dir(rpc), "seismograph")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(beam)), "package.json"))
	if err != nil || string(data) != "original Beam metadata" {
		t.Fatal("overwrote Beam metadata")
	}
	if _, _, err := b.install(context.Background(), state); err != nil {
		t.Fatal(err)
	}
}
func TestAllNativePackagesVerifyBeforeInstallation(t *testing.T) {
	b, state := nativeFixture(t)
	os.WriteFile(filepath.Join(b.root, "rpc.tar.gz"), []byte("tampered"), 0600)
	if _, err := readNativeBundle(b.root); err == nil {
		t.Fatal("accepted tampered RPC")
	}
	if _, err := os.Stat(filepath.Join(state, "software")); !os.IsNotExist(err) {
		t.Fatal("installed Beam before verifying RPC")
	}
}
func TestNativeArchivesRejectEscapesAndLinks(t *testing.T) {
	for _, h := range []*tar.Header{{Name: "../escape", Typeflag: tar.TypeReg}, {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/tmp/outside"}} {
		b, _ := nativeFixture(t)
		data := nativeArchive(t, map[string]string{"bin/beam": "binary"}, h)
		b.Beam.SHA256 = digest(data)
		os.WriteFile(filepath.Join(b.root, b.Beam.Source), data, 0600)
		if err := b.extract(b.Beam, t.TempDir()); err == nil {
			t.Fatal("accepted unsafe native archive")
		}
	}
}

func TestInstalledWizardFindsBundleThroughPathSymlink(t *testing.T) {
	root := t.TempDir()
	release := filepath.Join(root, "release")
	bin := filepath.Join(root, "bin")
	os.MkdirAll(filepath.Join(release, "bundle"), 0700)
	os.Mkdir(bin, 0700)
	executable := filepath.Join(release, "grid-shell-wizard")
	os.WriteFile(executable, []byte("wizard"), 0700)
	os.WriteFile(filepath.Join(release, "bundle", "install.json"), []byte("{}"), 0600)
	launcher := filepath.Join(bin, "grid-shell-wizard")
	if err := os.Symlink(executable, launcher); err != nil {
		t.Fatal(err)
	}
	found, err := installedBundle(launcher)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := filepath.EvalSymlinks(filepath.Join(release, "bundle"))
	if err != nil {
		t.Fatal(err)
	}
	if found != expected {
		t.Fatalf("bundle %q, expected %q", found, expected)
	}
}
