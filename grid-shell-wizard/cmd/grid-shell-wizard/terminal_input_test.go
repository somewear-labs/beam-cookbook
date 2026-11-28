package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTerminalKeyReaderRecognizesRedirectedTTY(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin terminal handoff")
	}
	if os.Getenv("GRID_SHELL_TTY_NAME_PROBE") == "1" {
		if name := (terminalKeyReader{os.Stdin}).Name(); name != "/dev/tty" {
			t.Fatalf("redirected input name = %q", name)
		}
		return
	}
	script, err := exec.LookPath("script")
	if err != nil {
		t.Skip("script utility unavailable")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, script, "-q", "/dev/null", "sh", "-c",
		`exec "$1" -test.run='^TestTerminalKeyReaderRecognizesRedirectedTTY$' </dev/tty`, "probe", program)
	command.Env = append(os.Environ(), "TERM=screen", "GRID_SHELL_TTY_NAME_PROBE=1")
	command.WaitDelay = time.Second
	if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), "PASS") {
		t.Fatalf("redirected terminal probe: %s (%v)", output, err)
	}
}

func TestTerminalKeyReaderJoinsSplitArrow(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if _, err := writer.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	result := make(chan string, 1)
	go func() {
		var buf [32]byte
		n, _ := (terminalKeyReader{reader}).Read(buf[:])
		result <- string(buf[:n])
	}()
	select {
	case key := <-result:
		t.Fatalf("returned incomplete key %q", key)
	case <-time.After(5 * time.Millisecond):
	}
	if _, err := writer.Write([]byte("[D")); err != nil {
		t.Fatal(err)
	}
	select {
	case key := <-result:
		if key != "\x1b[D" {
			t.Fatalf("arrow = %q", key)
		}
	case <-time.After(time.Second):
		t.Fatal("arrow read did not complete")
	}
}
