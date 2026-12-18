// Command remote_engflow_secure_action is a tiny REAPI client that mimics
// the subset of EngFlow's `ef` CLI needed for running single ad-hoc remote
// actions with per-action user secrets read from a JSON file on disk.
//
// Subcommands:
//
//	run     execute a remote action
//	write   upload a local file to the CAS and print its digest
//	read    download a blob from the CAS by digest
//
// Each release of this ruleset pins exactly one version of this binary; see
// //remote_engflow_secure_action/private:versions.bzl.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: remote_engflow_secure_action <subcommand> [flags] [args]

Subcommands:
  run     execute a remote action
  write   upload a file to the CAS and print its digest
  read    download a CAS blob by digest

Run "remote_engflow_secure_action <subcommand> -help" for per-subcommand flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	sub, args := os.Args[1], os.Args[2:]
	var err error
	switch sub {
	case "run":
		err = cmdRun(ctx, args)
	case "write":
		err = cmdWrite(ctx, args)
	case "read":
		err = cmdRead(ctx, args)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(os.Stdout, usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n%s", sub, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "remote_engflow_secure_action %s: %v\n", sub, err)
		var ue *usageErr
		if errors.As(err, &ue) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// usageErr distinguishes flag/usage errors from runtime failures; main() exits
// 2 for the former, 1 for the latter.
type usageErr struct{ msg string }

func (u *usageErr) Error() string { return u.msg }

// newFlagSet builds a FlagSet that writes errors to stderr but returns them
// instead of calling os.Exit, so main() can classify them.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
