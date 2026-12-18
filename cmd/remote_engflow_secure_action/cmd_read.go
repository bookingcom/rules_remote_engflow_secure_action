package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"
)

const readUsage = `usage: remote_engflow_secure_action read [flags] HASH/SIZE

Download a single CAS blob by digest. Writes to stdout unless --output is given.
With --tree, interprets HASH/SIZE as a REAPI Tree digest and materializes the
directory hierarchy under --output.

Required:
  --server=HOST[:PORT]

Flags:
  --output=PATH   Write the blob (or directory when --tree is set) to PATH
  --tree          Treat HASH/SIZE as a REAPI Tree digest (directory output)

Dial flags are the same as the "run" subcommand.
`

func cmdRead(ctx context.Context, args []string) error {
	fs := newFlagSet("read")
	fs.Usage = func() { fmt.Fprint(os.Stderr, readUsage) }
	cf := &clientFlags{}
	cf.register(fs)
	outPath := fs.String("output", "", "Write the blob to this path instead of stdout")
	isTree := fs.Bool("tree", false, "Treat HASH/SIZE as a REAPI Tree digest and materialize it into --output")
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
	pos := fs.Args()
	if len(pos) != 1 {
		return &usageErr{msg: "read requires exactly one HASH/SIZE argument"}
	}
	hash, size, err := parseDigest(pos[0])
	if err != nil {
		return &usageErr{msg: err.Error()}
	}
	if *isTree && *outPath == "" {
		return &usageErr{msg: "--tree requires --output=DIR"}
	}

	client, err := dial(ctx, cf)
	if err != nil {
		return err
	}
	defer client.Close()

	if *isTree {
		return client.downloadTree(ctx, Digest{Hash: hash, Size: size}, *outPath)
	}

	var w *os.File
	if *outPath == "" {
		w = os.Stdout
	} else {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
			return err
		}
		w, err = os.OpenFile(*outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer w.Close()
	}
	return client.byteStreamRead(ctx, Digest{Hash: hash, Size: size}, w)
}

// downloadTree fetches a REAPI Tree message by digest and materializes all
// subdirectories and files under dst.
func (c *Client) downloadTree(ctx context.Context, treeD Digest, dst string) error {
	var buf bytes.Buffer
	if err := c.byteStreamRead(ctx, treeD, &buf); err != nil {
		return fmt.Errorf("read Tree %s: %w", treeD, err)
	}
	tree := &repb.Tree{}
	if err := proto.Unmarshal(buf.Bytes(), tree); err != nil {
		return fmt.Errorf("unmarshal Tree %s: %w", treeD, err)
	}
	if tree.Root == nil {
		return fmt.Errorf("Tree %s has no root directory", treeD)
	}

	children := make(map[string]*repb.Directory, len(tree.Children))
	for _, ch := range tree.Children {
		b, err := proto.Marshal(ch)
		if err != nil {
			return fmt.Errorf("marshal Tree child directory: %w", err)
		}
		d := digestBytes(b)
		children[d.String()] = ch
	}

	var walk func(dir *repb.Directory, localDir string) error
	walk = func(dir *repb.Directory, localDir string) error {
		if err := os.MkdirAll(localDir, 0o755); err != nil {
			return err
		}
		for _, fn := range dir.Files {
			filePath := filepath.Join(localDir, fn.Name)
			mode := os.FileMode(0o644)
			if fn.IsExecutable {
				mode = 0o755
			}
			f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			err = c.byteStreamRead(ctx, Digest{Hash: fn.Digest.Hash, Size: fn.Digest.SizeBytes}, f)
			closeErr := f.Close()
			if err != nil {
				return fmt.Errorf("download %s: %w", filePath, err)
			}
			if closeErr != nil {
				return closeErr
			}
		}
		for _, dn := range dir.Directories {
			key := Digest{Hash: dn.Digest.Hash, Size: dn.Digest.SizeBytes}.String()
			child, ok := children[key]
			if !ok {
				return fmt.Errorf("Tree %s missing child directory %q (%s)", treeD, dn.Name, key)
			}
			if err := walk(child, filepath.Join(localDir, dn.Name)); err != nil {
				return err
			}
		}
		for _, sn := range dir.Symlinks {
			linkPath := filepath.Join(localDir, sn.Name)
			// Remove any pre-existing entry so re-materialization is idempotent.
			if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := os.Symlink(sn.Target, linkPath); err != nil {
				return fmt.Errorf("symlink %s -> %s: %w", linkPath, sn.Target, err)
			}
		}
		return nil
	}
	return walk(tree.Root, dst)
}
