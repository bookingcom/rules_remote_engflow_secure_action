package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
)

const readUsage = `usage: remote_engflow_secure_action read [flags] HASH/SIZE

Download a single CAS blob by digest. Writes to stdout unless --output is given.

Required:
  --server=HOST[:PORT]

Flags:
  --output=PATH   Write the blob to PATH instead of stdout

Dial flags are the same as the "run" subcommand.
`

func cmdRead(ctx context.Context, args []string) error {
	fs := newFlagSet("read")
	fs.Usage = func() { fmt.Fprint(os.Stderr, readUsage) }
	cf := &clientFlags{}
	cf.register(fs)
	outPath := fs.String("output", "", "Write the blob to this path instead of stdout")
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
	pos := fs.Args()
	if len(pos) != 1 {
		return &usageErr{msg: "read requires exactly one HASH/SIZE argument"}
	}
	hash, size, err := parseDigest(pos[0])
	if err != nil {
		return &usageErr{msg: err.Error()}
	}

	client, err := dial(ctx, cf)
	if err != nil {
		return err
	}
	defer client.Close()

	var w *os.File
	if *outPath == "" {
		w = os.Stdout
	} else {
		w, err = os.OpenFile(*outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer w.Close()
	}
	return client.byteStreamRead(ctx, Digest{Hash: hash, Size: size}, w)
}
