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
	frames := [...]string{"⠾⠇", "⠷⠇", "⠿⠆", "⠿⠅", "⠿⠃", "⠟⠇", "⠻⠇", "⠽⠇"}
	fmt.Fprintf(output, "%s %s...", frames[0], label)
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		frame := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				frame = (frame + 1) % len(frames)
				fmt.Fprintf(output, "\r%s %s... %.1fs", frames[frame], label, time.Since(started).Seconds())
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		fmt.Fprint(output, "\r\033[K")
	}
}
