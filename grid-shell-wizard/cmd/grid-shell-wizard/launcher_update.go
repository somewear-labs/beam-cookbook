package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
)

var launcherNames = []string{"grid-shell", "grid-rpc", "grid-shell-wizard"}
var releaseWizardVersion = regexp.MustCompile(`^([0-9][0-9A-Za-z.+-]{0,127})\+sha256\.([0-9a-f]{12}|[0-9a-f]{64})$`)

type launcherUpdate struct {
	downloadedUpgrade
	bin, cache, releases string
	current, next        string
	hash                 string
	from, to             string
	previous             map[string]string
}

func planLauncherUpdate(home, executable string, release downloadedUpgrade) (*launcherUpdate, error) {
	bin := filepath.Join(home, ".local", "bin")
	launcher := filepath.Join(bin, "grid-shell-wizard")
	current, err := os.Readlink(launcher)
	if err != nil {
		return nil, nil
	}
	running, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, err
	}
	if running != current {
		return nil, nil
	}
	releases := filepath.Join(envOr("XDG_DATA_HOME", filepath.Join(home, ".local", "share")), "grid-shell-wizard", "releases")
	prefix := runtime.GOOS + "-" + runtime.GOARCH + "-"
	dir := filepath.Dir(current)
	digest, ok := strings.CutPrefix(filepath.Base(dir), prefix)
	if !ok || !shaPattern.MatchString(digest) || dir != filepath.Join(releases, prefix+digest) ||
		current != filepath.Join(dir, "grid-shell-wizard") {
		return nil, nil
	}
	if err := verifyLauncherRelease(dir, digest); err != nil {
		return nil, err
	}
	incoming := filepath.Dir(release.bundle)
	incomingHash, err := executableHash(filepath.Join(incoming, "grid-shell-wizard"))
	if err != nil {
		return nil, err
	}
	currentHash, err := executableHash(current)
	if err != nil || currentHash == incomingHash {
		return nil, err
	}
	var metadata struct {
		Version string `json:"wizardVersion"`
	}
	dest := "build (" + incomingHash[:12] + ")"
	if err := readJSON(filepath.Join(incoming, "grid-shell-wizard.json"), &metadata); err == nil && metadata.Version != "" {
		match := releaseWizardVersion.FindStringSubmatch(metadata.Version)
		if len(match) != 3 || !strings.HasPrefix(incomingHash, match[2]) {
			return nil, errors.New("incoming wizard version does not match its binary")
		}
		dest = match[1] + " (" + incomingHash[:12] + ")"
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return &launcherUpdate{
		downloadedUpgrade: release,
		bin:               bin, releases: releases,
		cache:   filepath.Join(envOr("XDG_CACHE_HOME", filepath.Join(home, ".cache")), "grid-shell-wizard"),
		current: current, next: filepath.Join(releases, prefix+release.checksum, "grid-shell-wizard"),
		hash: incomingHash,
		from: strings.TrimSpace(semanticVersionText) + " (" + currentHash[:12] + ")", to: dest,
	}, nil
}

func verifyLauncherRelease(dir, checksum string) error {
	if err := safeUninstallPath(dir); err != nil {
		return err
	}
	marker, err := regularBundleFile(dir, ".grid-shell-wizard-install")
	if err != nil {
		return err
	}
	info, err := os.Stat(marker)
	if err != nil {
		return err
	}
	if info.Size() > 65 {
		return errors.New("invalid wizard release marker")
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(data)) != checksum {
		return errors.New("wizard release marker does not match the archive checksum")
	}
	return nil
}

func (u *launcherUpdate) stage(ctx context.Context) (func(), error) {
	for _, dir := range []string{u.bin, u.cache, u.releases, filepath.Dir(u.next)} {
		if err := safeUninstallPath(dir); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(u.cache, 0700); err != nil {
		return nil, err
	}
	lock := filepath.Join(u.cache, "bootstrap.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return nil, fmt.Errorf("acquire installer lock: %w", err)
	}
	unlock := func() { os.Remove(lock) }
	if err := u.prepare(ctx); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (u *launcherUpdate) prepare(ctx context.Context) error {
	u.previous = make(map[string]string, len(launcherNames))
	for _, name := range launcherNames {
		path := filepath.Join(u.bin, name)
		target, err := os.Readlink(path)
		if os.IsNotExist(err) && name != "grid-shell-wizard" {
			continue
		}
		if err != nil || target != u.current {
			return fmt.Errorf("existing command preserved: %s", path)
		}
		u.previous[name] = target
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(u.next)
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		downloaded := filepath.Dir(u.bundle)
		if err := os.WriteFile(filepath.Join(downloaded, ".grid-shell-wizard-install"), []byte(u.checksum+"\n"), 0600); err != nil {
			return err
		}
		if err := os.Rename(downloaded, dir); !errors.Is(err, syscall.EXDEV) {
			return err
		}
		stage, err := os.MkdirTemp(u.releases, ".wizard-update-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		outer := nativeBundle{root: filepath.Dir(u.archive)}
		if err := outer.extract(nativePackage{Source: filepath.Base(u.archive), SHA256: u.checksum, Command: "grid-shell-wizard"}, stage); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, ".grid-shell-wizard-install"), []byte(u.checksum+"\n"), 0600); err != nil {
			return err
		}
		return os.Rename(stage, dir)
	} else if err != nil {
		return err
	}
	if err := verifyLauncherRelease(dir, u.checksum); err != nil {
		return err
	}
	path, err := regularBundleFile(dir, "grid-shell-wizard")
	if err != nil {
		return err
	}
	if digest, err := executableHash(path); err != nil || digest != u.hash {
		return errors.New("cached wizard release differs from the verified download")
	}
	_, err = readNativeBundle(filepath.Join(dir, "bundle"))
	return err
}

func (u *launcherUpdate) activate() error {
	for _, name := range launcherNames {
		path := filepath.Join(u.bin, name)
		target, err := os.Readlink(path)
		if os.IsNotExist(err) && u.previous[name] == "" {
			continue
		}
		if err != nil || target != u.previous[name] {
			return fmt.Errorf("command changed during upgrade: %s", path)
		}
	}
	stage, err := os.MkdirTemp(u.bin, ".wizard-links-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, name := range launcherNames {
		if err := os.Symlink(u.next, filepath.Join(stage, name)); err != nil {
			return err
		}
		if old := u.previous[name]; old != "" {
			if err := os.Symlink(old, filepath.Join(stage, name+".previous")); err != nil {
				return err
			}
		}
	}
	for i, name := range launcherNames {
		if err := os.Rename(filepath.Join(stage, name), filepath.Join(u.bin, name)); err != nil {
			for _, installed := range launcherNames[:i] {
				path := filepath.Join(u.bin, installed)
				var rollbackErr error
				if u.previous[installed] == "" {
					rollbackErr = os.Remove(path)
				} else {
					rollbackErr = os.Rename(filepath.Join(stage, installed+".previous"), path)
				}
				err = errors.Join(err, rollbackErr)
			}
			return err
		}
	}
	return nil
}
