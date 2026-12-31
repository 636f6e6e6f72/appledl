//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// readPassword prompts on stderr and reads a line from the terminal with echo
// turned off. Without a terminal (piped stdin) it reads a plain line.
func readPassword(prompt string) (string, error) {
	fd := uintptr(os.Stdin.Fd())
	var old syscall.Termios
	fmt.Fprint(os.Stderr, prompt)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCGETA), uintptr(unsafe.Pointer(&old))); errno == 0 {
		noEcho := old
		noEcho.Lflag &^= syscall.ECHO
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCSETA), uintptr(unsafe.Pointer(&noEcho)))
		defer func() {
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCSETA), uintptr(unsafe.Pointer(&old)))
			fmt.Fprintln(os.Stderr)
		}()
	}
	line, err := stdin.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
