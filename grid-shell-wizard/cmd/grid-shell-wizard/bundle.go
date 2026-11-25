package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

var shaPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type verifiedBundle struct {
	root, sha string
	files     map[string]string
}

func digest(data []byte) string { value := sha256.Sum256(data); return hex.EncodeToString(value[:]) }
func safeRelative(path string) bool {
	return path != "." && filepath.IsLocal(path) && !strings.ContainsAny(path, "\\\r\n") && filepath.ToSlash(filepath.Clean(path)) == path
}
func regularBundleFile(root, name string) (string, error) {
	if !safeRelative(name) {
		return "", errors.New("invalid bundle path")
	}
	path := filepath.Join(root, filepath.FromSlash(name))
	for current := path; current != root; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("bundle paths must not contain symlinks")
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<30 {
		return "", errors.New("bundle file is not regular or exceeds 1 GiB")
	}
	return path, nil
}
func verifyBundle(root, expected string) (*verifiedBundle, error) {
	if !shaPattern.MatchString(expected) {
		return nil, errors.New("--bundle requires --manifest-sha256 from the trusted release publisher")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	path, err := regularBundleFile(root, "SHA256SUMS")
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > 1<<20 {
		return nil, errors.New("checksum manifest exceeds 1 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if digest(data) != expected {
		return nil, errors.New("bundle checksum manifest does not match the trusted digest")
	}
	b := &verifiedBundle{root: root, sha: expected, files: map[string]string{}}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		if len(line) < 67 || line[64:66] != "  " || !shaPattern.MatchString(line[:64]) || !safeRelative(line[66:]) {
			return nil, errors.New("invalid SHA256SUMS entry")
		}
		name := line[66:]
		if _, exists := b.files[name]; exists || name == "SHA256SUMS" {
			return nil, errors.New("duplicate or self-referencing checksum entry")
		}
		b.files[name] = line[:64]
	}
	for _, name := range []string{"beam", "install.sh", "somewear-beam.jar", "GETTING_STARTED.md", "beam-cookbook-sanitized.zip"} {
		if b.files[name] == "" {
			return nil, fmt.Errorf("bundle is missing checksummed %s", name)
		}
	}
	var total int64
	for name, expected := range b.files {
		path, err := regularBundleFile(root, name)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		n, copyErr := io.Copy(h, f)
		f.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		total += n
		if total > 2<<30 {
			return nil, errors.New("bundle exceeds 2 GiB")
		}
		if hex.EncodeToString(h.Sum(nil)) != expected {
			return nil, fmt.Errorf("checksum mismatch: %s", name)
		}
	}
	return b, nil
}
func (b *verifiedBundle) rpcBytes() ([]byte, error) {
	path, err := regularBundleFile(b.root, "beam-cookbook-sanitized.zip")
	if err != nil {
		return nil, err
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if digest(archive) != b.files["beam-cookbook-sanitized.zip"] {
		return nil, errors.New("cookbook archive changed after verification")
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	name := "beam-cookbook/rpc/bin/rpc_" + runtime.GOOS + "_" + runtime.GOARCH
	var result []byte
	found := false
	for _, file := range reader.File {
		if file.Name == name {
			if found || !file.Mode().IsRegular() || file.UncompressedSize64 > 64<<20 {
				return nil, errors.New("invalid or duplicate RPC binary in bundle")
			}
			found = true
			r, err := file.Open()
			if err != nil {
				return nil, err
			}
			result, err = io.ReadAll(io.LimitReader(r, 64<<20+1))
			r.Close()
			if err != nil {
				return nil, err
			}
			if len(result) > 64<<20 {
				return nil, errors.New("RPC binary exceeds 64 MiB")
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("bundle lacks %s", name)
	}
	return result, nil
}
func (b *verifiedBundle) install(ctx context.Context, state string, run commandRunner) (string, string, error) {
	root := filepath.Join(state, "software")
	if err := privateDir(root); err != nil {
		return "", "", err
	}
	destination := filepath.Join(root, b.sha)
	beam := filepath.Join(destination, "bin", "beam")
	rpc := filepath.Join(destination, "rpc")
	if _, err := os.Lstat(destination); err == nil {
		if err := privateDir(destination); err != nil {
			return "", "", err
		}
		if err := executable(beam); err != nil {
			return "", "", err
		}
		if err := executable(rpc); err != nil {
			return "", "", err
		}
		launcher, err := os.ReadFile(beam)
		if err != nil || digest(launcher) != b.files["beam"] {
			return "", "", errors.New("installed Beam launcher changed")
		}
		installed, err := os.ReadFile(filepath.Join(destination, "bin", "beam.jar"))
		if err != nil || digest(installed) != b.files["somewear-beam.jar"] {
			return "", "", errors.New("installed Beam changed; inspect the version directory before retrying")
		}
		expected, err := b.rpcBytes()
		if err != nil {
			return "", "", err
		}
		actual, err := os.ReadFile(rpc)
		if err != nil || !bytes.Equal(expected, actual) {
			return "", "", errors.New("installed RPC changed")
		}
		return beam, rpc, nil
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	stage, err := os.MkdirTemp(root, ".bundle-*")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(stage)
	names := make([]string, 0, len(b.files))
	for name := range b.files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		source, err := regularBundleFile(b.root, name)
		if err != nil {
			return "", "", err
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return "", "", err
		}
		if digest(data) != b.files[name] {
			return "", "", errors.New("bundle changed during installation")
		}
		target := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(target, data, 0600); err != nil {
			return "", "", err
		}
	}
	manifest, err := os.ReadFile(filepath.Join(b.root, "SHA256SUMS"))
	if err != nil || digest(manifest) != b.sha {
		return "", "", errors.New("bundle manifest changed")
	}
	if err := os.WriteFile(filepath.Join(stage, "SHA256SUMS"), manifest, 0600); err != nil {
		return "", "", err
	}
	binary, err := b.rpcBytes()
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "rpc"), binary, 0700); err != nil {
		return "", "", err
	}
	if err := os.Rename(stage, destination); err != nil {
		return "", "", err
	}
	if err := run(ctx, "sh", filepath.Join(destination, "install.sh"), "--bin-dir", filepath.Join(destination, "bin")); err != nil {
		return "", "", fmt.Errorf("Beam installation failed; inspect %s before retrying: %w", destination, err)
	}
	return beam, rpc, nil
}
