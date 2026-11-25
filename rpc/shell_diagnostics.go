package main

import (
	"fmt"
	"io"
	"os"
)

func shellDiagnostic(output io.Writer, enabled, interactive bool, format string, args ...any) {
	if !enabled {
		return
	}
	message := "[shell] " + fmt.Sprintf(format, args...)
	if interactive && os.Getenv("NO_COLOR") == "" {
		message = "\033[2m" + message + "\033[0m"
	}
	fmt.Fprintln(output, message)
}
