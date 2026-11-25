package main

import (
	"fmt"
	"io"
	"time"
)

func startShellProgress(output io.Writer, interactive bool, label string) func() {
	if !interactive {
		return func() {}
	}
	started := time.Now()
	stop, done := make(chan struct{}), make(chan struct{})
	fmt.Fprintf(output, "  %s...", label)
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				fmt.Fprintf(output, "\r  %s... %.1fs", label, time.Since(started).Seconds())
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		fmt.Fprint(output, "\r\033[K")
	}
}
