package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/pflag"

	"github.com/636f6e6e6f72/appledl/downloadlib"
)

const loginUsage = `Usage: appledl login [flags]

Signs in to Apple Music through the default browser and saves the session, so
later downloads need no sign-in. The browser asks for your Apple ID, password
and two-factor code; nothing is typed in the terminal.

Flags:`

// runLogin implements `appledl login`.
func runLogin(ctx context.Context, args []string, out, diag io.Writer) int {
	f := pflag.NewFlagSet("appledl login", pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() {
		fmt.Fprintln(diag, loginUsage)
		f.PrintDefaults()
	}
	sessionPath := f.String("session", downloadlib.DefaultSessionPath(), "file to save the Apple Music session in")
	help := f.BoolP("help", "h", false, "show help")
	if f.Parse(args) != nil {
		return 2
	}
	if *help {
		f.Usage()
		return 0
	}
	if f.NArg() > 0 {
		fmt.Fprintf(diag, "appledl login: unexpected argument %q\n", f.Arg(0))
		return 2
	}

	sess, err := downloadlib.BrowserLogin(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return 130
		}
		fmt.Fprintln(diag, "appledl login:", err)
		return 1
	}
	if err := downloadlib.SaveSession(*sessionPath, sess); err != nil {
		fmt.Fprintln(diag, "appledl login:", err)
		return 1
	}
	fmt.Fprintf(out, "Logged in to Apple Music (storefront %s).\nSession saved to %s\n", strings.ToUpper(sess.Storefront), *sessionPath)
	return 0
}
