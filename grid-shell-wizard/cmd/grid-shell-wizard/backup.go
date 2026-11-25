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
	"time"
)

type backupEntry struct {
	Source   string `json:"source"`
	Archived string `json:"archived"`
	SHA256   string `json:"sha256"`
	Mode     uint32 `json:"mode"`
}
type backupRecord struct {
	SchemaVersion int           `json:"schemaVersion"`
	Created       string        `json:"created"`
	Entries       []backupEntry `json:"entries"`
	Limitations   []string      `json:"limitations"`
}

func backupInstallation(ctx context.Context, state, beam, rpc, home string, api *localAPI, extraFiles ...string) (string, error) {
	root := state + "-backups"
	if err := privateDir(root); err != nil {
		return "", err
	}
	out, err := os.CreateTemp(root, "installation-*.tar.gz")
	if err != nil {
		return "", err
	}
	path := out.Name()
	complete := false
	defer func() {
		out.Close()
		if !complete {
			os.Remove(path)
		}
	}()
	compressed := gzip.NewWriter(out)
	archive := tar.NewWriter(compressed)
	record := backupRecord{SchemaVersion: 1, Created: time.Now().UTC().Format(time.RFC3339), Limitations: []string{"File snapshot only; no live Beam database snapshot, backend credential rollback, or Node firmware/settings rollback"}}
	files := map[string]string{}
	addFile := func(source, name string) error {
		if source == "" {
			return nil
		}
		info, err := os.Lstat(source)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(source)
			if err != nil {
				return err
			}
			source = resolved
			info, err = os.Stat(source)
			if err != nil {
				return err
			}
		}
		if !info.Mode().IsRegular() {
			return errors.New("backup source must be a regular file")
		}
		if old, ok := files[name]; ok && old != source {
			return errors.New("duplicate backup destination")
		}
		files[name] = source
		return nil
	}
	addTree := func(root, prefix string) error {
		if _, err := os.Lstat(root); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if relative == "setup.lock" {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("backup tree contains a symlink: %s", path)
			}
			return addFile(path, prefix+"/"+filepath.ToSlash(relative))
		})
	}
	if err := addTree(state, "state"); err != nil {
		return "", err
	}
	for name, source := range map[string]string{"beam-launcher": beam, "rpc": rpc} {
		if err := addFile(source, "commands/"+name); err != nil {
			return "", err
		}
	}
	if resolved, err := filepath.EvalSymlinks(beam); err == nil {
		directory := filepath.Dir(resolved)
		for _, name := range []string{"beam.jar", "somewear-beam.jar", "beam-java-path"} {
			if err := addFile(filepath.Join(directory, name), "beam/"+name); err != nil {
				return "", err
			}
		}
		for _, candidate := range []string{directory, filepath.Dir(directory)} {
			if info, err := os.Lstat(filepath.Join(candidate, "package.json")); err == nil && info.Mode().IsRegular() {
				if err := addTree(candidate, "beam-package"); err != nil {
					return "", err
				}
				break
			}
		}
	}
	for index, name := range []string{filepath.Join(home, ".somewear", "beam", "beam.properties"), filepath.Join(home, ".config", "somewear", "beam.properties"), filepath.Join(home, ".config", "systemd", "user", serviceName)} {
		if err := addFile(name, fmt.Sprintf("host/%d-%s", index, filepath.Base(name))); err != nil {
			return "", err
		}
	}
	if api != nil {
		var properties struct {
			UserFile   string `json:"userFile"`
			SystemFile string `json:"systemFile"`
		}
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := api.request(probe, "GET", "/api/properties", nil, &properties)
		cancel()
		if err == nil {
			for name, source := range map[string]string{"user-beam.properties": properties.UserFile, "system-beam.properties": properties.SystemFile} {
				if err := addFile(source, "config/"+name); err != nil {
					return "", err
				}
			}
		} else {
			record.Limitations = append(record.Limitations, "Running Beam configuration paths were unavailable; only discovered local configuration was copied")
		}
	}
	for index, source := range extraFiles {
		if err := addFile(source, fmt.Sprintf("supervisor/%d-%s", index, filepath.Base(source))); err != nil {
			return "", err
		}
	}
	var total int64
	for name, source := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		file, err := os.Open(source)
		if err != nil {
			return "", err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return "", err
		}
		if !info.Mode().IsRegular() || info.Size() > 2<<30 {
			file.Close()
			return "", errors.New("backup file is invalid or exceeds 2 GiB")
		}
		total += info.Size()
		if total > 4<<30 {
			file.Close()
			return "", errors.New("backup exceeds 4 GiB")
		}
		mode := int64(0600)
		if info.Mode().Perm()&0111 != 0 {
			mode = 0700
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
			file.Close()
			return "", err
		}
		hash := sha256.New()
		_, err = io.CopyN(io.MultiWriter(archive, hash), file, info.Size())
		file.Close()
		if err != nil {
			return "", err
		}
		record.Entries = append(record.Entries, backupEntry{source, name, hex.EncodeToString(hash.Sum(nil)), uint32(info.Mode().Perm())})
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return "", err
	}
	if err := archive.WriteHeader(&tar.Header{Name: "backup.json", Mode: 0600, Size: int64(len(data))}); err != nil {
		return "", err
	}
	if _, err := archive.Write(data); err != nil {
		return "", err
	}
	restore := []byte("This archive contains private credentials. Extract into a private directory.\nRead backup.json for original paths and checksums. Stop the corresponding Beam/RPC services before restoring files.\nIt does not restore backend membership, revoke credentials, or undo Node provisioning.\n")
	if err := archive.WriteHeader(&tar.Header{Name: "RESTORE.txt", Mode: 0600, Size: int64(len(restore))}); err != nil {
		return "", err
	}
	if _, err := archive.Write(restore); err != nil {
		return "", err
	}
	if err := archive.Close(); err != nil {
		return "", err
	}
	if err := compressed.Close(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	complete = true
	return path, nil
}
func (w *wizard) offerBackup(ctx context.Context) error {
	backup := w.o.Backup
	if !backup && !w.o.SkipBackup && !w.c.nonInteractive {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		existing, err := w.hasBackupSources(home)
		if err != nil {
			return err
		}
		if !existing {
			return nil
		}
		backup, err = w.c.yesNo("Back up existing installation and configuration?", true)
		if err != nil {
			return err
		}
	}
	if !backup {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	var extra []string
	if w.handoff != nil {
		extra = append(extra, w.handoff.FragmentPath, w.handoff.ExecutablePath)
	}
	if w.rpcHandoff != nil {
		extra = append(extra, w.rpcHandoff.FragmentPath, w.rpcHandoff.ExecutablePath)
	}
	var path string
	err = w.task("Backing up existing installation…", "Installation backed up", func() error {
		var backupErr error
		path, backupErr = backupInstallation(ctx, w.o.State, w.o.Beam, w.o.RPC, home, w.api, extra...)
		return backupErr
	})
	if err != nil {
		return fmt.Errorf("backup failed; setup stopped before changes: %w", err)
	}
	printStatus(w.c.out, path)
	return nil
}

func (w *wizard) hasBackupSources(home string) (bool, error) {
	entries, err := os.ReadDir(w.o.State)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() != "setup.lock" && entry.Name() != "logs" {
			return true, nil
		}
	}
	paths := []string{
		w.o.Beam, w.o.RPC,
		filepath.Join(home, ".somewear", "beam", "beam.properties"),
		filepath.Join(home, ".config", "somewear", "beam.properties"),
		filepath.Join(home, ".config", "systemd", "user", serviceName),
	}
	for _, owner := range []*serviceOwner{w.handoff, w.rpcHandoff} {
		if owner != nil {
			paths = append(paths, owner.FragmentPath, owner.ExecutablePath)
		}
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}
