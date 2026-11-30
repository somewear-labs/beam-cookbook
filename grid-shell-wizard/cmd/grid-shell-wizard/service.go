package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const serviceName = "grid-shell-rpc.service"

func unitQuote(value string) (string, error) {
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("service paths cannot contain control characters")
	}
	value = strings.ReplaceAll(value, "%", "%%")
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	value = strings.ReplaceAll(value, "$", "$$")
	return "\"" + value + "\"", nil
}
func unitDirectory(value string) (string, error) {
	if !filepath.IsAbs(value) || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\r\n\x00\t") || strings.HasSuffix(value, "\\") {
		return "", errors.New("service working directory must be an absolute path without control characters, trailing whitespace, or a trailing backslash")
	}
	return strings.ReplaceAll(value, "%", "%%"), nil
}

func serviceUnit(o options) ([]byte, error) {
	rpc, err := unitQuote(o.RPC)
	if err != nil {
		return nil, err
	}
	state, err := unitDirectory(o.State)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf(`[Unit]
Description=Grid Remote Shell
After=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s server --listen-address 127.0.0.1 --port %d
Restart=on-failure
RestartSec=5
UMask=0077

[Install]
WantedBy=default.target
`, state, rpc, o.Port)), nil
}
func legacyServiceUnit(o options) ([]byte, error) {
	unit, err := serviceUnit(o)
	if err != nil {
		return nil, err
	}
	directory, err := unitDirectory(o.State)
	if err != nil {
		return nil, err
	}
	quoted, err := unitQuote(o.State)
	if err != nil {
		return nil, err
	}
	return []byte(strings.Replace(string(unit), "WorkingDirectory="+directory+"\n", "WorkingDirectory="+quoted+"\n", 1)), nil
}

var managedRPCCommand = regexp.MustCompile(`(?m)^ExecStart=("(?:\\.|[^"\\])*") server --listen-address 127\.0\.0\.1 --port ([0-9]+)$`)

func previousManagedUnit(current []byte, o options) bool {
	matches := managedRPCCommand.FindAllSubmatch(current, -1)
	if len(matches) != 1 {
		return false
	}
	command, err := strconv.Unquote(string(matches[0][1]))
	if err != nil {
		return false
	}
	command = strings.ReplaceAll(strings.ReplaceAll(command, "%%", "%"), "$$", "$")
	quoted, err := unitQuote(command)
	if err != nil || quoted != string(matches[0][1]) {
		return false
	}
	root := filepath.Join(o.State, "software")
	relative, err := filepath.Rel(root, command)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) != 2 || !shaPattern.MatchString(parts[0]) || parts[1] != "rpc" {
		return false
	}
	if _, err := regularBundleFile(root, filepath.ToSlash(relative)); err != nil {
		return false
	}
	port, err := strconv.Atoi(string(matches[0][2]))
	if err != nil || port < 1024 || port > 65535 || port == 9091 {
		return false
	}
	previous := o
	previous.RPC, previous.Port = command, port
	expected, err := serviceUnit(previous)
	if err != nil {
		return false
	}
	legacy, err := legacyServiceUnit(previous)
	return err == nil && (string(current) == string(expected) || string(current) == string(legacy))
}

func installService(ctx context.Context, o options, run commandRunner) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, serviceName)
	unit, err := serviceUnit(o)
	if err != nil {
		return err
	}
	var previous []byte
	existing := false
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("existing RPC service is not a regular file")
		}
		current, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		legacy, err := legacyServiceUnit(o)
		if err != nil {
			return err
		}
		if string(current) != string(unit) && string(current) != string(legacy) && !previousManagedUnit(current, o) {
			return fmt.Errorf("existing remote-shell unit is not owned by this setup; inspect %s before replacing it", path)
		}
		previous = current
		existing = true
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := atomicWrite(path, unit, 0600); err != nil {
		return err
	}
	if err := run(ctx, "systemd-analyze", "--user", "verify", path); err != nil {
		var restoreErr error
		if existing {
			restoreErr = atomicWrite(path, previous, 0600)
		} else {
			restoreErr = os.Remove(path)
		}
		if restoreErr != nil {
			return fmt.Errorf("RPC unit validation failed (%v); restoring its previous file also failed: %w", err, restoreErr)
		}
		return fmt.Errorf("RPC unit validation failed before service changes: %w", err)
	}
	if err := run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if existing {
		if err := run(ctx, "systemctl", "--user", "stop", serviceName); err != nil {
			return err
		}
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", o.Port))
	if err != nil {
		return fmt.Errorf("remote webhook port is occupied: %w", err)
	}
	listener.Close()
	if err := run(ctx, "systemctl", "--user", "enable", "--now", serviceName); err != nil {
		return err
	}
	return waitFor(ctx, 500*time.Millisecond, func() (bool, error) {
		connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Port)), time.Second)
		if err != nil {
			return false, nil
		}
		connection.Close()
		if err := run(ctx, "systemctl", "--user", "is-active", "--quiet", serviceName); err != nil {
			return false, err
		}
		return true, nil
	})
}
