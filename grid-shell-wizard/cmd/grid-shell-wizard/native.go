package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type nativePackage struct {
	Source  string `json:"source"`
	SHA256  string `json:"sha256"`
	Command string `json:"command"`
}
type nativeBundle struct {
	SchemaVersion    int           `json:"schemaVersion"`
	WizardVersion    string        `json:"wizardVersion,omitempty"`
	FirmwareManifest string        `json:"firmwareManifest,omitempty"`
	FirmwareCatalog  string        `json:"firmwareCatalog,omitempty"`
	OS               string        `json:"os"`
	Arch             string        `json:"arch"`
	Beam             nativePackage `json:"beam"`
	GridShell        nativePackage `json:"gridShell"`
	root             string
}

func readNativeBundle(root string) (*nativeBundle, error) {
	f, err := os.Open(filepath.Join(root, "install.json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var b nativeBundle
	decoder := json.NewDecoder(io.LimitReader(f, 65537))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		return nil, err
	}
	if b.SchemaVersion != 1 || b.OS != runtime.GOOS || b.Arch != runtime.GOARCH {
		return nil, errors.New("installation bundle does not match this host platform")
	}
	b.root = root
	if b.FirmwareManifest != "" {
		if _, err := regularBundleFile(root, b.FirmwareManifest); err != nil {
			return nil, err
		}
	}
	if b.FirmwareCatalog != "" {
		if _, err := regularBundleFile(root, b.FirmwareCatalog); err != nil {
			return nil, err
		}
	}
	for _, p := range []nativePackage{b.Beam, b.GridShell} {
		if !safeRelative(p.Source) || !safeRelative(p.Command) || !shaPattern.MatchString(p.SHA256) {
			return nil, errors.New("native package requires a safe source/command and SHA256")
		}
		if err := b.verify(p); err != nil {
			return nil, err
		}
	}
	return &b, nil
}
func (b *nativeBundle) verify(p nativePackage) error {
	path, err := regularBundleFile(b.root, p.Source)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != p.SHA256 {
		return fmt.Errorf("native package checksum mismatch: %s", p.Source)
	}
	return nil
}
func (b *nativeBundle) install(ctx context.Context, state string) (string, string, error) {
	root := filepath.Join(state, "software")
	if err := privateDir(root); err != nil {
		return "", "", err
	}
	commands := []string{}
	for _, p := range []nativePackage{b.Beam, b.GridShell} {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		destination := filepath.Join(root, p.SHA256)
		if _, err := os.Lstat(destination); os.IsNotExist(err) {
			stage, err := os.MkdirTemp(root, ".package-*")
			if err != nil {
				return "", "", err
			}
			err = b.extract(p, stage)
			if err == nil {
				err = writeJSON(filepath.Join(stage, ".grid-shell-package.json"), p)
			}
			if err == nil {
				err = os.Rename(stage, destination)
			}
			os.RemoveAll(stage)
			if err != nil {
				return "", "", err
			}
		} else if err != nil {
			return "", "", err
		} else {
			if err := privateDir(destination); err != nil {
				return "", "", err
			}
			var saved nativePackage
			if err := readJSON(filepath.Join(destination, ".grid-shell-package.json"), &saved); err != nil {
				return "", "", err
			}
			if saved != p {
				return "", "", errors.New("native package destination belongs to another installation")
			}
		}
		command := filepath.Join(destination, filepath.FromSlash(p.Command))
		if err := executable(command); err != nil {
			return "", "", err
		}
		commands = append(commands, command)
	}
	return commands[0], commands[1], nil
}
func (b *nativeBundle) extract(p nativePackage, stage string) error {
	if err := b.verify(p); err != nil {
		return err
	}
	path, err := regularBundleFile(b.root, p.Source)
	if err != nil {
		return err
	}
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	hash := sha256.New()
	compressed := io.TeeReader(input, hash)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	seen := map[string]bool{}
	var total int64
	count := 0
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "." || name == "" {
			continue
		}
		if !safeRelative(name) || seen[name] {
			return errors.New("native archive has an unsafe or duplicate path")
		}
		seen[name] = true
		count++
		total += h.Size
		if count > 20000 || h.Size < 0 || total > 2<<30 {
			return errors.New("native archive exceeds extraction limits")
		}
		target := filepath.Join(stage, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(h.Mode)&0700)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, reader)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return errors.New("native archive links and special files are not supported")
		}
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != p.SHA256 {
		return errors.New("native package changed during extraction")
	}
	return executable(filepath.Join(stage, filepath.FromSlash(p.Command)))
}
