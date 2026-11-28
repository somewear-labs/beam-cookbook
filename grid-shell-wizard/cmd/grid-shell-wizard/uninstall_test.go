package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUninstallRetainsOfflineReinstallBundle(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, data := filepath.Join(home, "cache"), filepath.Join(home, "data")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("XDG_DATA_HOME", data)
	hash := strings.Repeat("a", 64)
	name := runtime.GOOS + "-" + runtime.GOARCH + "-" + hash
	release := filepath.Join(data, "grid-shell-wizard", "releases", name)
	archive := filepath.Join(cache, "grid-shell-wizard", name+".tar.gz")
	bin := filepath.Join(home, ".local", "bin")
	launcher := filepath.Join(bin, "grid-shell-wizard")
	reinstall := filepath.Join(bin, "grid-shell-reinstall")
	existing := filepath.Join(bin, "grid-shell")
	bundle := filepath.Join(release, "bundle")
	target := filepath.Join(release, "grid-shell-wizard")
	for _, dir := range []string{bundle, filepath.Dir(archive), bin} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(release, ".grid-shell-wizard-install"): hash + "\n",
		target:                                "#!/bin/sh\nprintf '%s\\n' \"$@\"\n",
		filepath.Join(bundle, "install.json"): "{}",
		filepath.Join(bundle, "beam.tar.gz"):  "beam",
		filepath.Join(bundle, "rpc.tar.gz"):   "rpc",
		archive:                               "download",
		existing:                              "custom launcher",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, launcher); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, flags := range [][]string{{"--dry-run"}, {"--yes"}, {"--yes"}} {
		if err := executeUninstall(context.Background(), flags, home, filepath.Join(home, "state"), &console{out: &out}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{launcher, archive} {
			_, err := os.Lstat(path)
			if flags[0] == "--dry-run" && err != nil || flags[0] == "--yes" && !os.IsNotExist(err) {
				t.Fatalf("%s %s: %v", flags[0], path, err)
			}
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("%s retained bundle: %v", flags[0], err)
		}
		_, err := os.Stat(reinstall)
		if flags[0] == "--dry-run" && !os.IsNotExist(err) || flags[0] == "--yes" && err != nil {
			t.Fatalf("%s reinstall shortcut: %v", flags[0], err)
		}
	}
	content, err := os.ReadFile(existing)
	if err != nil || string(content) != "custom launcher" {
		t.Fatalf("unmanaged command was changed: %q, %v", content, err)
	}
	if strings.Contains(out.String(), "curl ") || !strings.Contains(out.String(), "Reinstall Beam and Grid Shell from the local bundle") {
		t.Fatalf("missing offline reinstall instructions: %s", out.String())
	}
	runReinstall := func() ([]byte, error) {
		cmd := exec.Command(reinstall, "--skip-node")
		cmd.Env = append(os.Environ(), "HOME="+home)
		return cmd.CombinedOutput()
	}
	if output, err := runReinstall(); err == nil || !strings.Contains(string(output), "Existing command preserved") {
		t.Fatalf("reinstall failed to preserve unmanaged command: %s (%v)", output, err)
	}
	if _, err := os.Lstat(launcher); !os.IsNotExist(err) {
		t.Fatalf("reinstall changed launchers before checking conflicts: %v", err)
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	output, err := runReinstall()
	if want := "setup\n--bundle\n" + bundle + "\n--skip-node\n"; err != nil || string(output) != want {
		t.Fatalf("reinstall handoff: %s (%v)", output, err)
	}
	for _, name := range []string{"grid-shell-wizard", "grid-shell", "grid-rpc"} {
		if link, err := os.Readlink(filepath.Join(bin, name)); err != nil || link != target {
			t.Fatalf("reinstall did not restore %s: %q (%v)", name, link, err)
		}
	}
	if err := executeUninstall(context.Background(), []string{"--purge", "--yes"}, home, filepath.Join(home, "state"), &console{out: &out}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(reinstall); !os.IsNotExist(err) {
		t.Fatalf("purge left the reinstall shortcut: %v", err)
	}
	if _, err := os.Stat(release); !os.IsNotExist(err) {
		t.Fatalf("purge left the offline bundle: %v", err)
	}
}
