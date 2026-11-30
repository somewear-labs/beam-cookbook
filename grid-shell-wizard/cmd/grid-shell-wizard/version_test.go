package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProgramVersionIncludesExecutableHash(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "grid-shell-wizard")
	contents := []byte("wizard binary")
	if err := os.WriteFile(executable, contents, 0700); err != nil {
		t.Fatal(err)
	}
	version, err := programVersionForExecutable(executable)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(contents)
	want := fmt.Sprintf("%s+sha256.%x", strings.TrimSpace(semanticVersionText), digest[:6])
	if version != want {
		t.Fatalf("version = %s, want %s", version, want)
	}
}

func TestVersionCommand(t *testing.T) {
	var output bytes.Buffer
	if err := execute(context.Background(), []string{"-v"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "\nBeam ") {
		t.Fatalf("Beam version missing: %s", output.String())
	}
	if !strings.HasPrefix(output.String(), "grid-shell-wizard "+strings.TrimSpace(semanticVersionText)+" (") {
		t.Fatalf("version output: %s", output.String())
	}
}
