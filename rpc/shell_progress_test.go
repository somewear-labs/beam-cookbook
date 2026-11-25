package main

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBatchProgressDoesNotWriteControlCharacters(t *testing.T) {
	var output bytes.Buffer
	stop := startShellProgress(&output, false, "waiting")
	stop()
	fmt.Fprintln(&output, "response received")
	if got := output.String(); got != "response received\n" {
		t.Fatalf("batch output = %q", got)
	}
}

func TestInteractiveProgressStartsWithSpinner(t *testing.T) {
	var output bytes.Buffer
	stop := startShellProgress(&output, true, "waiting")
	stop()
	if !strings.HasPrefix(output.String(), "⠾⠇ waiting...") {
		t.Fatalf("missing spinner: %q", output.String())
	}
}

type blockedProgressWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockedProgressWriter) Write(data []byte) (int, error) {
	if strings.Contains(string(data), "\r⠷⠇ waiting") {
		w.once.Do(func() { close(w.entered) })
		<-w.release
	}
	return len(data), nil
}

func TestStopProgressWaitsForPendingWrite(t *testing.T) {
	writer := &blockedProgressWriter{entered: make(chan struct{}), release: make(chan struct{})}
	stop := startShellProgress(writer, true, "waiting")
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("progress never wrote")
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("stop returned while progress was writing")
	case <-time.After(20 * time.Millisecond):
	}
	close(writer.release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stop did not return after write finished")
	}
}
