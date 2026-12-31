//go:build !darwin

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// readPassword prompts on stderr and reads a line from stdin. Echo stays on
// outside macOS.
func readPassword(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	line, err := stdin.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
