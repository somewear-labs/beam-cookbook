package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestShellDiagnosticsAreOptionalAndRespectNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	var output bytes.Buffer
	shellDiagnostic(&output, false, true, "request %d sent", 7)
	if output.Len() != 0 {
		t.Fatalf("disabled diagnostics wrote %q", output.String())
	}
	shellDiagnostic(&output, true, true, "request %d sent", 7)
	if got := output.String(); !strings.Contains(got, "\033[2m[shell] request 7 sent\033[0m") {
		t.Fatalf("interactive diagnostics = %q", got)
	}
	output.Reset()
	shellDiagnostic(&output, true, false, "request %d sent", 7)
	if got := output.String(); got != "[shell] request 7 sent\n" {
		t.Fatalf("redirected diagnostics = %q", got)
	}
	output.Reset()
	t.Setenv("NO_COLOR", "1")
	shellDiagnostic(&output, true, true, "request %d sent", 7)
	if got := output.String(); got != "[shell] request 7 sent\n" {
		t.Fatalf("plain diagnostics = %q", got)
	}
}
