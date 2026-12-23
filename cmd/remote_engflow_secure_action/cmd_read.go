package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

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
// subdirectories and files under dst. Directories are created synchronously
// before files are scheduled; unique file digests are fetched in parallel
// (batching small blobs via BatchReadBlobs and streaming larger ones via
// ByteStream.Read) and duplicate paths are hard-linked to the first copy.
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

	type fileTarget struct {
		path   string
		digest Digest
		mode   os.FileMode
	}
	type symlinkTarget struct {
		path   string
		target string
	}

	var filesByDigest = make(map[string][]fileTarget)
	var uniqueDigests []Digest
	var symlinks []symlinkTarget

	var walk func(dir *repb.Directory, localDir string) error
	walk = func(dir *repb.Directory, localDir string) error {
		if err := os.MkdirAll(localDir, 0o755); err != nil {
			return err
		}
		for _, fn := range dir.Files {
			d := Digest{Hash: fn.Digest.Hash, Size: fn.Digest.SizeBytes}
			key := d.String()
			mode := os.FileMode(0o644)
			if fn.IsExecutable {
				mode = 0o755
			}
			if _, seen := filesByDigest[key]; !seen {
				uniqueDigests = append(uniqueDigests, d)
			}
			filesByDigest[key] = append(filesByDigest[key], fileTarget{
				path:   filepath.Join(localDir, fn.Name),
				digest: d,
				mode:   mode,
			})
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
			symlinks = append(symlinks, symlinkTarget{
				path:   filepath.Join(localDir, sn.Name),
				target: sn.Target,
			})
		}
		return nil
	}
	if err := walk(tree.Root, dst); err != nil {
		return err
	}

	linkDuplicates := func(targets []fileTarget) error {
		src := targets[0].path
		for _, dup := range targets[1:] {
			if err := os.Remove(dup.path); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := os.Link(src, dup.path); err != nil {
				if err := copyFile(src, dup.path, dup.mode); err != nil {
					return err
				}
				continue
			}
			if dup.mode != targets[0].mode {
				if err := os.Chmod(dup.path, dup.mode); err != nil {
					return err
				}
			}
		}
		return nil
	}

	threshold := c.batchThresholdBytes()
	maxBatchBytes := c.effectiveBatchMaxBytes(ctx)
	maxBatchCount := c.batchMaxCount()

	var smallDigests []Digest
	var largeDigests []Digest
	for _, d := range uniqueDigests {
		if d.Size < threshold && d.Size <= maxBatchBytes {
			smallDigests = append(smallDigests, d)
		} else {
			largeDigests = append(largeDigests, d)
		}
	}
	batches := packDigestBatches(smallDigests, maxBatchBytes, maxBatchCount)

	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, c.concurrency())
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	recordErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}

	schedule := func(fn func() error) {
		if dctx.Err() != nil {
			return
		}
		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-dctx.Done():
			wg.Done()
			return
		}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if dctx.Err() != nil {
				return
			}
			if err := fn(); err != nil {
				recordErr(err)
			}
		}()
	}

	for _, batch := range batches {
		batch := batch
		schedule(func() error {
			blobs, err := c.batchRead(dctx, batch)
			if err != nil {
				return err
			}
			for _, d := range batch {
				key := d.String()
				data, ok := blobs[key]
				if !ok {
					return fmt.Errorf("BatchReadBlobs: missing response for %s", key)
				}
				targets := filesByDigest[key]
				if err := os.WriteFile(targets[0].path, data, targets[0].mode); err != nil {
					return fmt.Errorf("write %s: %w", targets[0].path, err)
				}
				if err := linkDuplicates(targets); err != nil {
					return err
				}
			}
			return nil
		})
	}

	for _, d := range largeDigests {
		d := d
		schedule(func() error {
			targets := filesByDigest[d.String()]
			first := targets[0]
			f, err := os.OpenFile(first.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, first.mode)
			if err != nil {
				return err
			}
			err = c.byteStreamRead(dctx, d, f)
			closeErr := f.Close()
			if err != nil {
				return fmt.Errorf("download %s: %w", first.path, err)
			}
			if closeErr != nil {
				return closeErr
			}
			return linkDuplicates(targets)
		})
	}

	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	for _, sn := range symlinks {
		// Remove any pre-existing entry so re-materialization is idempotent.
		if err := os.Remove(sn.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Symlink(sn.target, sn.path); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", sn.path, sn.target, err)
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}
