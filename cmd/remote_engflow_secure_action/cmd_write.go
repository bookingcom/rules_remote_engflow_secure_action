package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
)

const writeUsage = `usage: remote_engflow_secure_action write [flags] PATH [PATH...]

Upload each local file or directory to the CAS and print "HASH/SIZE\tPATH" per entry.
Directories are uploaded as a REAPI Directory Merkle tree and annotated with "# directory".
Executable files are annotated with "# executable".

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
	if err := cf.applyAuthConfig(fs); err != nil {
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
		fi, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if fi.IsDir() {
			in := newInputs()
			if err := in.expandDir(p, ""); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			d, err := in.buildRoot(ctx, client)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			fmt.Printf("%s\t%s\t# directory\n", d, p)
			continue
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file or directory (mode %v)", p, fi.Mode())
		}
		d, err := client.uploadFile(ctx, p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if fi.Mode()&0o111 != 0 {
			fmt.Printf("%s\t%s\t# executable\n", d, p)
		} else {
			fmt.Printf("%s\t%s\n", d, p)
		}
	}
	return nil
}
