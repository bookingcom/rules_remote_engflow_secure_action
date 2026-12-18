package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
)

const writeUsage = `usage: remote_engflow_secure_action write [flags] PATH [PATH...]

Upload each local file to the CAS and print "HASH/SIZE  PATH" per file.

Required:
  --server=HOST[:PORT]

Dial flags are the same as the "run" subcommand.
`

func cmdWrite(ctx context.Context, args []string) error {
	fs := newFlagSet("write")
	fs.Usage = func() { fmt.Fprint(os.Stderr, writeUsage) }
	cf := &clientFlags{}
	cf.register(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &usageErr{msg: err.Error()}
	}
	if err := cf.validate(); err != nil {
		return err
	}
	if err := cf.resolveAuth(); err != nil {
		return err
	}
	paths := fs.Args()
	if len(paths) == 0 {
		return &usageErr{msg: "write requires at least one PATH"}
	}

	client, err := dial(ctx, cf)
	if err != nil {
		return err
	}
	defer client.Close()

	for _, p := range paths {
		d, err := client.uploadFile(ctx, p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		fmt.Printf("%s\t%s\n", d, p)
	}
	return nil
}
