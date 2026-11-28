package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLauncherUpgradeMovesVerifiedReleaseAndPreservesForeignCommands(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	bin := filepath.Join(home, ".local", "bin")
	prefix := runtime.GOOS + "-" + runtime.GOARCH + "-"
	currentHash := strings.Repeat("a", 64)
	currentDir := filepath.Join(home, "data", "grid-shell-wizard", "releases", prefix+currentHash)
	stage := filepath.Join(home, "download")
	for _, dir := range []string{bin, currentDir, stage} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(currentDir, "grid-shell-wizard")
	if err := os.WriteFile(current, []byte("old wizard"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(currentDir, ".grid-shell-wizard-install"), []byte(currentHash+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range launcherNames {
		if err := os.Symlink(current, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	next := "new wizard"
	version := strings.TrimSpace(semanticVersionText)
	data := nativeArchive(t, map[string]string{
		"grid-shell-wizard": next, "grid-shell-wizard.json": `{"wizardVersion":"` + version + "+sha256." + digest([]byte(next))[:12] + `"}`,
		"bundle/install.json": "{}",
	}, nil)
	archive := filepath.Join(stage, "release.tar.gz")
	if err := os.WriteFile(archive, data, 0600); err != nil {
		t.Fatal(err)
	}
	extracted := filepath.Join(stage, "verified")
	if err := os.Mkdir(extracted, 0700); err != nil {
		t.Fatal(err)
	}
	outer := nativeBundle{root: stage}
	if err := outer.extract(nativePackage{Source: filepath.Base(archive), SHA256: digest(data), Command: "grid-shell-wizard"}, extracted); err != nil {
		t.Fatal(err)
	}
	upgrade, err := planLauncherUpdate(home, current, downloadedUpgrade{bundle: filepath.Join(extracted, "bundle"), archive: archive, checksum: digest(data)})
	if err != nil || upgrade == nil ||
		upgrade.from != version+" ("+digest([]byte("old wizard"))[:12]+")" ||
		upgrade.to != version+" ("+digest([]byte(next))[:12]+")" {
		t.Fatalf("wizard preview: %+v (%v)", upgrade, err)
	}
	existing := filepath.Join(bin, "grid-rpc")
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("external command"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := upgrade.stage(ctx); err == nil {
		t.Fatal("accepted a foreign command")
	}
	if contents, err := os.ReadFile(existing); err != nil || string(contents) != "external command" {
		t.Fatalf("external command changed: %q (%v)", contents, err)
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	unlock, err := upgrade.stage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if link, err := os.Readlink(filepath.Join(bin, "grid-shell-wizard")); err != nil || link != current {
		t.Fatalf("staging changed the live wizard: %q (%v)", link, err)
	}
	if err := upgrade.activate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range launcherNames {
		link, err := os.Readlink(filepath.Join(bin, name))
		if err != nil || link != upgrade.next {
			t.Fatalf("%s = %q (%v)", name, link, err)
		}
	}
	if err := verifyLauncherRelease(filepath.Dir(upgrade.next), digest(data)); err != nil {
		t.Fatalf("updated release is not managed: %v", err)
	}
	if contents, err := os.ReadFile(current); err != nil || string(contents) != "old wizard" {
		t.Fatalf("old wizard was removed: %q (%v)", contents, err)
	}
}
