package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

//go:embed VERSION
var semanticVersionText string

func programVersion() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return programVersionForExecutable(executable)
}

func programVersionForExecutable(executable string) (string, error) {
	return versionForExecutable(executable, 12)
}

func versionForExecutable(executable string, hashLength int) (string, error) {
	digest, err := executableHash(executable)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(semanticVersionText) + "+sha256." + digest[:hashLength], nil
}

func executableHash(executable string) (string, error) {
	file, err := os.Open(executable)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

var beamVersionHash = regexp.MustCompile(` \(([[:xdigit:]]{12})[[:xdigit:]]+\)$`)

func displayProgramVersion(version string) string {
	semantic, hash, ok := strings.Cut(version, "+sha256.")
	if !ok {
		return version
	}
	return fmt.Sprintf("%s (%s)", semantic, hash)
}

func installedBeamVersion(ctx context.Context, home, state string) string {
	beam := defaultBeam(home)
	if saved, err := loadSetup(state); err == nil {
		beam = saved.Beam
	}
	return beamVersionHash.ReplaceAllString(executableVersion(ctx, beam), " (${1})")
}

func executableVersion(ctx context.Context, command string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, command, "version").Output()
	if err != nil || strings.TrimSpace(string(data)) == "" {
		return "unavailable"
	}
	return strings.TrimSpace(string(data))
}
