package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"
)

// uploadFilesParallel hashes every entry in in.files concurrently, deduplicates
// by digest, filters via FindMissingBlobs, and uploads missing blobs in
// parallel (batching small blobs via BatchUpdateBlobs and streaming larger ones
// via ByteStream.Write). Successful digests are written back into
// in.fileDigests so the rest of buildRoot treats uploaded files and
// pre-digested files uniformly.
func (in *inputs) uploadFilesParallel(ctx context.Context, c *Client, limit int) error {
	if len(in.files) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = defaultConcurrency
	}
	uctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, limit)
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

	// 1. Hash all files in parallel and deduplicate by digest.
	digestToSrc := make(map[string]string)
	digestByKey := make(map[string]Digest)
	for dst, src := range in.files {
		if uctx.Err() != nil {
			break
		}
		dst, src := dst, src
		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-uctx.Done():
			wg.Done()
			continue
		}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if uctx.Err() != nil {
				return
			}
			d, err := digestFile(src)
			if err != nil {
				recordErr(fmt.Errorf("digest %s: %w", src, err))
				return
			}
			key := d.String()
			mu.Lock()
			in.fileDigests[dst] = d
			if _, seen := digestToSrc[key]; !seen {
				digestToSrc[key] = src
				digestByKey[key] = d
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	// 2. Ask the server which unique digests are missing (batched).
	unique := make([]Digest, 0, len(digestByKey))
	for _, d := range digestByKey {
		unique = append(unique, d)
	}
	maxBatchCount := c.batchMaxCount()
	missingSet := make(map[string]bool)
	for i := 0; i < len(unique); i += maxBatchCount {
		end := i + maxBatchCount
		if end > len(unique) {
			end = len(unique)
		}
		reqs := make([]*repb.Digest, 0, end-i)
		for _, d := range unique[i:end] {
			reqs = append(reqs, d.toProto())
		}
		missing, err := c.findMissingBlobs(uctx, reqs)
		if err != nil {
			return err
		}
		for _, m := range missing {
			missingSet[Digest{Hash: m.Hash, Size: m.SizeBytes}.String()] = true
		}
	}
	if len(missingSet) == 0 {
		return nil
	}

	// 3. Partition missing digests into small (BatchUpdateBlobs) and large
	// (ByteStream.Write).
	threshold := c.batchThresholdBytes()
	maxBatchBytes := c.effectiveBatchMaxBytes(uctx)
	var smallDigests []Digest
	var largeDigests []Digest
	for key := range missingSet {
		d := digestByKey[key]
		if d.Size < threshold && d.Size <= maxBatchBytes {
			smallDigests = append(smallDigests, d)
		} else {
			largeDigests = append(largeDigests, d)
		}
	}
	batches := packDigestBatches(smallDigests, maxBatchBytes, maxBatchCount)

	// 4. Upload batches and large files concurrently.
	schedule := func(fn func() error) {
		if uctx.Err() != nil {
			return
		}
		wg.Add(1)
		select {
		case sem <- struct{}{}:
		case <-uctx.Done():
			wg.Done()
			return
		}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if uctx.Err() != nil {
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
			entries := make([]cASBatchEntry, 0, len(batch))
			for _, d := range batch {
				src := digestToSrc[d.String()]
				data, err := os.ReadFile(src)
				if err != nil {
					return fmt.Errorf("read %s: %w", src, err)
				}
				entries = append(entries, cASBatchEntry{Digest: d, Data: data})
			}
			return c.batchUpdate(uctx, entries)
		})
	}

	for _, d := range largeDigests {
		d := d
		schedule(func() error {
			src := digestToSrc[d.String()]
			f, err := os.Open(src)
			if err != nil {
				return fmt.Errorf("open %s: %w", src, err)
			}
			defer f.Close()
			if err := c.byteStreamWrite(uctx, d, f); err != nil {
				return fmt.Errorf("upload %s: %w", src, err)
			}
			return nil
		})
	}

	wg.Wait()
	return firstErr
}

// inputs describes everything the caller asked to inject into the action's
// exec root. Paths inside the action are always forward-slash relative.
type inputs struct {
	// files to upload from local disk; keyed by action-relative dst path.
	files map[string]string
	// pre-digested files (DST -> Digest) to reference by digest, no upload.
	fileDigests map[string]Digest
	// pre-digested directories (DST -> Digest); the subtree is assumed to
	// already live in CAS, which is the whole point of --input-dir-digest.
	dirDigests map[string]Digest
	// symlinks (DST -> target) to materialize as REAPI SymlinkNodes.
	symlinks map[string]string
	// executable bit for a dst path (default false).
	execBit map[string]bool
}

func newInputs() *inputs {
	return &inputs{
		files:       map[string]string{},
		fileDigests: map[string]Digest{},
		dirDigests:  map[string]Digest{},
		symlinks:    map[string]string{},
		execBit:     map[string]bool{},
	}
}

func (in *inputs) addSymlink(dst, target string) error {
	dst = cleanActionPath(dst)
	if dst == "" {
		return fmt.Errorf("empty --input-symlink dst")
	}
	if _, ok := in.symlinks[dst]; ok {
		return fmt.Errorf("duplicate --input-symlink dst %q", dst)
	}
	if _, ok := in.files[dst]; ok {
		return fmt.Errorf("--input-symlink dst %q also set via --input", dst)
	}
	if _, ok := in.fileDigests[dst]; ok {
		return fmt.Errorf("--input-symlink dst %q also set via --input-file-digest", dst)
	}
	if _, ok := in.dirDigests[dst]; ok {
		return fmt.Errorf("--input-symlink dst %q also set via --input-dir-digest", dst)
	}
	in.symlinks[dst] = target
	return nil
}

func (in *inputs) addFile(src, dst string, executable bool) error {
	dst = cleanActionPath(dst)
	if _, ok := in.files[dst]; ok {
		return fmt.Errorf("duplicate --input dst %q", dst)
	}
	if _, ok := in.fileDigests[dst]; ok {
		return fmt.Errorf("--input dst %q also set via --input-file-digest", dst)
	}
	in.files[dst] = src
	if executable {
		in.execBit[dst] = true
	}
	return nil
}

func (in *inputs) addFileDigest(dst string, d Digest, executable bool) error {
	dst = cleanActionPath(dst)
	if _, ok := in.fileDigests[dst]; ok {
		return fmt.Errorf("duplicate --input-file-digest dst %q", dst)
	}
	if _, ok := in.files[dst]; ok {
		return fmt.Errorf("--input-file-digest dst %q also set via --input", dst)
	}
	in.fileDigests[dst] = d
	if executable {
		in.execBit[dst] = true
	}
	return nil
}

func (in *inputs) addDirDigest(dst string, d Digest) error {
	dst = cleanActionPath(dst)
	if _, ok := in.dirDigests[dst]; ok {
		return fmt.Errorf("duplicate --input-dir-digest dst %q", dst)
	}
	in.dirDigests[dst] = d
	return nil
}

// expandDir recursively walks `local` and feeds every regular file into
// inputs under the given action-relative prefix. Used when the user points
// --input at a directory on disk.
func (in *inputs) expandDir(local, actionPrefix string) error {
	actionPrefix = cleanActionPath(actionPrefix)
	return filepath.WalkDir(local, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(local, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dst := rel
		if actionPrefix != "" {
			dst = actionPrefix + "/" + rel
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("readlink %s: %w", p, err)
			}
			return in.addSymlink(dst, target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("--input: %s is not a regular file or symlink (mode %v)", p, info.Mode())
		}
		return in.addFile(p, dst, info.Mode()&0o111 != 0)
	})
}

// cleanActionPath normalizes an action-relative path: forward slashes, no
// leading "/" or "./", no "." or ".." segments.
func cleanActionPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)[1:]
	return p
}

// buildRoot uploads every file blob the caller named by --input, then builds
// a Merkle tree combining uploaded files, pre-digested files, and pre-
// digested directory subtrees. Returns the digest of the root Directory,
// which is Action.input_root_digest.
func (in *inputs) buildRoot(ctx context.Context, c *Client) (Digest, error) {
	// Upload --input files in parallel using the client's configured concurrency.
	if err := in.uploadFilesParallel(ctx, c, c.concurrency()); err != nil {
		return Digest{}, err
	}

	type entryKind int
	const (
		kindFile entryKind = iota
		kindDir
		kindSymlink
	)
	type entry struct {
		dst        string
		kind       entryKind
		fileD      Digest
		dirD       Digest
		linkTarget string
		executable bool
	}
	all := make([]entry, 0, len(in.fileDigests)+len(in.dirDigests)+len(in.symlinks))
	for dst, d := range in.fileDigests {
		all = append(all, entry{dst: dst, kind: kindFile, fileD: d, executable: in.execBit[dst]})
	}
	for dst, d := range in.dirDigests {
		all = append(all, entry{dst: dst, kind: kindDir, dirD: d})
	}
	for dst, target := range in.symlinks {
		all = append(all, entry{dst: dst, kind: kindSymlink, linkTarget: target})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].dst < all[j].dst })
	for i := 1; i < len(all); i++ {
		if all[i-1].dst == all[i].dst {
			return Digest{}, fmt.Errorf("duplicate input dst %q", all[i].dst)
		}
	}

	// Build the tree. Each dirNode is either a synthesized directory we
	// materialize ourselves, or a pointer to an existing CAS Directory
	// supplied via --input-dir-digest.
	type dirNode struct {
		files     map[string]*repb.FileNode
		subs      map[string]*dirNode
		symlinks  map[string]*repb.SymlinkNode
		dirDigest *Digest
	}
	newDir := func() *dirNode {
		return &dirNode{
			files:    map[string]*repb.FileNode{},
			subs:     map[string]*dirNode{},
			symlinks: map[string]*repb.SymlinkNode{},
		}
	}
	root := newDir()

	ensureDir := func(components []string) (*dirNode, error) {
		cur := root
		for i, name := range components {
			if cur.dirDigest != nil {
				return nil, fmt.Errorf("input path shadows pre-digested directory %q", strings.Join(components[:i], "/"))
			}
			next, ok := cur.subs[name]
			if !ok {
				next = newDir()
				cur.subs[name] = next
			}
			cur = next
		}
		return cur, nil
	}

	for _, e := range all {
		components := strings.Split(e.dst, "/")
		if len(components) == 0 || e.dst == "" {
			return Digest{}, fmt.Errorf("empty dst path")
		}
		parent, err := ensureDir(components[:len(components)-1])
		if err != nil {
			return Digest{}, err
		}
		leaf := components[len(components)-1]
		switch e.kind {
		case kindFile:
			if _, clash := parent.subs[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a directory entry", e.dst)
			}
			if _, clash := parent.symlinks[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a symlink entry", e.dst)
			}
			parent.files[leaf] = &repb.FileNode{
				Name:         leaf,
				Digest:       e.fileD.toProto(),
				IsExecutable: e.executable,
			}
		case kindDir:
			if _, clash := parent.files[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a file entry", e.dst)
			}
			if _, clash := parent.symlinks[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a symlink entry", e.dst)
			}
			sub, ok := parent.subs[leaf]
			if ok && (len(sub.files) > 0 || len(sub.subs) > 0 || len(sub.symlinks) > 0) {
				return Digest{}, fmt.Errorf("--input-dir-digest dst %q also has children materialized via other flags", e.dst)
			}
			d := Digest{Hash: e.dirD.Hash, Size: e.dirD.Size}
			parent.subs[leaf] = &dirNode{dirDigest: &d}
		case kindSymlink:
			if _, clash := parent.files[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a file entry", e.dst)
			}
			if _, clash := parent.subs[leaf]; clash {
				return Digest{}, fmt.Errorf("input dst %q collides with a directory entry", e.dst)
			}
			parent.symlinks[leaf] = &repb.SymlinkNode{
				Name:   leaf,
				Target: e.linkTarget,
			}
		}
	}

	// Walk bottom-up, marshaling each Directory and collecting unique blobs
	// so we can issue a batched FindMissingBlobs + BatchUpdateBlobs instead
	// of one round-trip per directory. Pre-digested subtrees are inlined
	// without re-materialization.
	dirBlobs := make(map[string]cASBatchEntry)
	var materialize func(d *dirNode) (Digest, error)
	materialize = func(d *dirNode) (Digest, error) {
		if d.dirDigest != nil {
			return *d.dirDigest, nil
		}
		dir := &repb.Directory{}
		fileNames := make([]string, 0, len(d.files))
		for n := range d.files {
			fileNames = append(fileNames, n)
		}
		sort.Strings(fileNames)
		for _, n := range fileNames {
			dir.Files = append(dir.Files, d.files[n])
		}
		subNames := make([]string, 0, len(d.subs))
		for n := range d.subs {
			subNames = append(subNames, n)
		}
		sort.Strings(subNames)
		for _, n := range subNames {
			childD, err := materialize(d.subs[n])
			if err != nil {
				return Digest{}, err
			}
			dir.Directories = append(dir.Directories, &repb.DirectoryNode{
				Name:   n,
				Digest: childD.toProto(),
			})
		}
		linkNames := make([]string, 0, len(d.symlinks))
		for n := range d.symlinks {
			linkNames = append(linkNames, n)
		}
		sort.Strings(linkNames)
		for _, n := range linkNames {
			dir.Symlinks = append(dir.Symlinks, d.symlinks[n])
		}
		b, err := proto.Marshal(dir)
		if err != nil {
			return Digest{}, err
		}
		dd := digestBytes(b)
		key := dd.String()
		if _, seen := dirBlobs[key]; !seen {
			dirBlobs[key] = cASBatchEntry{Digest: dd, Data: b}
		}
		return dd, nil
	}
	rootD, err := materialize(root)
	if err != nil {
		return Digest{}, err
	}
	if len(dirBlobs) == 0 {
		return rootD, nil
	}
	unique := make([]Digest, 0, len(dirBlobs))
	for _, e := range dirBlobs {
		unique = append(unique, e.Digest)
	}
	maxBatchCount := c.batchMaxCount()
	var missing []Digest
	for i := 0; i < len(unique); i += maxBatchCount {
		end := i + maxBatchCount
		if end > len(unique) {
			end = len(unique)
		}
		reqs := make([]*repb.Digest, 0, end-i)
		for _, d := range unique[i:end] {
			reqs = append(reqs, d.toProto())
		}
		m, err := c.findMissingBlobs(ctx, reqs)
		if err != nil {
			return Digest{}, err
		}
		for _, md := range m {
			missing = append(missing, Digest{Hash: md.Hash, Size: md.SizeBytes})
		}
	}
	if len(missing) == 0 {
		return rootD, nil
	}
	maxBatchBytes := c.effectiveBatchMaxBytes(ctx)
	for _, batch := range packDigestBatches(missing, maxBatchBytes, maxBatchCount) {
		entries := make([]cASBatchEntry, 0, len(batch))
		for _, d := range batch {
			entries = append(entries, dirBlobs[d.String()])
		}
		if err := c.batchUpdate(ctx, entries); err != nil {
			return Digest{}, err
		}
	}
	return rootD, nil
}
