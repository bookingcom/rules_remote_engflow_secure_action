package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

const writeUsage = `usage: remote_engflow_secure_action write [flags] PATH [PATH...]

Upload each local file or directory to the CAS and print "HASH/SIZE\tPATH" per entry.
Directories are uploaded as a REAPI Directory Merkle tree and annotated with "# directory".
Executable files are annotated with "# executable".
When --kind=symlink is set, reads the symlink target without dereferencing and
prints "TARGET\tPATH\t# symlink".

Required:
  --server=HOST[:PORT]

Flags:
  --kind=auto|file|dir|symlink
      How to interpret PATH (default: auto, which calls os.Stat and follows symlinks).
      Use "file" or "dir" to explicitly dereference Bazel sandbox symlinks, and
      "symlink" to preserve true symlinks.

Dial flags are the same as the "run" subcommand.
`

func cmdWrite(ctx context.Context, args []string) error {
	fs := newFlagSet("write")
	fs.Usage = func() { fmt.Fprint(os.Stderr, writeUsage) }
	cf := &clientFlags{}
	cf.register(fs)
	kind := fs.String("kind", "auto", "Entry kind: auto, file, dir, or symlink")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &usageErr{msg: err.Error()}
	}
	if err := cf.validate(); err != nil {
		return err
	}
	switch *kind {
	case "auto", "file", "dir", "symlink":
	default:
		return &usageErr{msg: fmt.Sprintf("--kind: expected auto, file, dir, or symlink, got %q", *kind)}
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

	if *kind == "symlink" {
		for _, p := range paths {
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("%s: readlink: %w", p, err)
			}
			if strings.ContainsAny(target, "\t\n\r") {
				return fmt.Errorf("%s: symlink target contains unsupported control character", p)
			}
			fmt.Printf("%s\t%s\t# symlink\n", target, p)
		}
		return nil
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
		if *kind == "dir" || (*kind == "auto" && fi.IsDir()) {
			if !fi.IsDir() {
				return fmt.Errorf("%s: --kind=dir specified, but path is not a directory", p)
			}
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
