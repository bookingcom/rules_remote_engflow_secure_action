package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

const runUsage = `usage: remote_engflow_secure_action run [flags] -- command [args...]

Required:
  --server=HOST[:PORT]       Remote execution endpoint (grpc:// or grpcs://)

Common:
  --instance=NAME            REAPI instance_name
  --env=KEY=VALUE            Env var set on the action (repeatable; visible in cache key)
  --platform=KEY=VALUE       Platform property (repeatable; visible in cache key)
  --working-directory=DIR    Action working directory, relative to the input root
  --timeout=10m              Action execution timeout
  --do-not-cache             Do not cache the action's result
  --invocation-id=ID         Tool invocation id surfaced to the server

Inputs:
  --input=SRC[=DST]              Upload file or directory from local disk (repeatable)
  --input-file-digest=DST=HASH/SIZE       Reference an existing CAS file blob (repeatable)
  --input-exec-file-digest=DST=HASH/SIZE  Reference an existing executable CAS file blob (repeatable)
  --input-dir-digest=DST=HASH/SIZE        Reference an existing CAS Directory (repeatable)
  --input-symlink=DST=TARGET              Create a symlink in the input root (repeatable)
  --input-digests-file=FILE               Read input digest manifest TSV produced by write

Outputs:
  --output=SRC[=DST]         Declare SRC as an output file and download it
                             to DST (defaults to SRC) on the local filesystem.
                             Repeatable.
  --output-dir=SRC[=DST]     Declare SRC as an output directory. Not
                             downloaded by this tool — use --output-digest=SRC
                             as well if you want the tree digest echoed so you
                             can feed it into a later --input-dir-digest.
                             Repeatable.
  --output-digest=PATH       Declare PATH as an output but do NOT download it.
                             After execution, its digest is written to the
                             manifest selected by --output-digests-file.
                             Works for both file and directory outputs; the
                             directory entry reports the Tree digest. Mutually
                             exclusive with --output / --output-dir for the
                             same path. Repeatable.
  --output-digests-file=FILE Destination for the manifest emitted by
                             --output-digest. One "HASH/SIZE\tPATH" line per
                             declared path, sorted lexicographically by PATH
                             so the file is reproducible across invocations.
                             Required whenever --output-digest is used.

Secrets (see user_secrets.proto in the engflow/secret/v1 vendored tree):
  --user-secrets=FILE.json   JSON object {NAME: VALUE, ...}. Each value is
                             encrypted with AES-256-GCM, the ciphertext is
                             uploaded to the CAS, and the UserSecrets envelope
                             is attached to the Execute call as the binary
                             metadata header "x-engflow-user-secrets-bin".
                             Values are exposed to the action as env vars
                             server-side. Nothing is persisted on the server.
  --user-secrets-cmd=FILE.json
                             JSON object {NAME: COMMAND, ...}. Each command is
                             executed locally (via sh -c) inside this process;
                             its stdout (with trailing newlines trimmed) is
                             used as the secret value and delivered via the
                             same UserSecrets envelope as --user-secrets.
                             Mutually exclusive with --user-secrets.
  --user-secret-name=NAME    Limit --user-secrets or --user-secrets-cmd to the
                             named secret(s) (repeatable). Errors if a
                             requested name is absent. For --user-secrets-cmd,
                             filtering happens before executing commands.

Dial:
  --insecure                 Plaintext gRPC
  --tls-ca=FILE              Trust this PEM bundle instead of the system roots
  --auth-token-file=FILE     EngFlow JWT, sent as x-engflow-auth-token
  --auth-method=jwt-v0       Value of x-engflow-auth-method (default jwt-v0)
  --auth-config=FILE         JSON file containing auth/dial flags
  --header=NAME=VALUE        Extra gRPC metadata header (repeatable)

Stdout/stderr of the remote action are streamed live to this tool's stdout
and stderr via REAPI LogStream when the server advertises stream names; if
not, the full streams are flushed after the action completes.
`

func cmdRun(ctx context.Context, args []string) error {
	fs := newFlagSet("run")
	fs.Usage = func() { fmt.Fprint(os.Stderr, runUsage) }

	cf := &clientFlags{}
	cf.register(fs)

	var envs, platforms, inputs, inputFileDigests, inputExecFileDigests, inputDirDigests, inputSymlinks stringList
	var outputs, outputDirs, outputDigests, userSecretNames stringList
	fs.Var(&envs, "env", "Environment variable for the action, KEY=VALUE (repeatable)")
	fs.Var(&platforms, "platform", "Platform property, KEY=VALUE (repeatable)")
	fs.Var(&inputs, "input", "Local file or directory to upload, SRC[=DST] (repeatable)")
	fs.Var(&inputFileDigests, "input-file-digest", "Reference existing CAS file, DST=HASH/SIZE (repeatable)")
	fs.Var(&inputExecFileDigests, "input-exec-file-digest", "Reference existing executable CAS file, DST=HASH/SIZE (repeatable)")
	fs.Var(&inputDirDigests, "input-dir-digest", "Reference existing CAS directory, DST=HASH/SIZE (repeatable)")
	fs.Var(&inputSymlinks, "input-symlink", "Create symlink in the input root, DST=TARGET (repeatable)")
	inputDigestsFile := fs.String("input-digests-file", "", "Path on disk to a TSV manifest of input digests")
	fs.Var(&outputs, "output", "Declare an output file and download it, SRC[=DST] (repeatable)")
	fs.Var(&outputDirs, "output-dir", "Declare an output directory, SRC[=DST] (repeatable; not downloaded)")
	fs.Var(&outputDigests, "output-digest", "Declare an output and record its digest in the manifest, PATH (repeatable)")
	outputDigestsFile := fs.String("output-digests-file", "", "Path on disk to write the --output-digest manifest to")

	workDir := fs.String("working-directory", "", "Working directory for the action, relative to the input root")
	timeout := fs.Duration("timeout", 10*time.Minute, "Action execution timeout")
	doNotCache := fs.Bool("do-not-cache", false, "Do not cache the action's result")
	invocationID := fs.String("invocation-id", "", "Tool invocation id surfaced to the server")
	userSecrets := fs.String("user-secrets", "", "Path to a JSON file mapping NAME -> VALUE of user secrets")
	userSecretsCmd := fs.String("user-secrets-cmd", "", "Path to a JSON file mapping NAME -> COMMAND to execute locally to resolve user secrets")
	fs.Var(&userSecretNames, "user-secret-name", "Limit --user-secrets or --user-secrets-cmd to this secret name (repeatable)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &usageErr{msg: err.Error()}
	}
	cmd := fs.Args()
	if len(cmd) == 0 {
		return &usageErr{msg: "no command specified after flags"}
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
	if len(outputDigests) > 0 && *outputDigestsFile == "" {
		return &usageErr{msg: "--output-digest requires --output-digests-file=PATH"}
	}
	if *inputDigestsFile != "" {
		files, execFiles, dirs, symlinks, err := readInputDigestsFile(*inputDigestsFile)
		if err != nil {
			return err
		}
		inputFileDigests = append(inputFileDigests, files...)
		inputExecFileDigests = append(inputExecFileDigests, execFiles...)
		inputDirDigests = append(inputDirDigests, dirs...)
		inputSymlinks = append(inputSymlinks, symlinks...)
	}

	client, err := dial(ctx, cf)
	if err != nil {
		return err
	}
	defer client.Close()

	// ---- Inputs --------------------------------------------------------
	in := newInputs()
	for _, spec := range inputs {
		src, dst, err := splitSrcDst(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--input: %s", err)}
		}
		fi, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("--input %s: %w", src, err)
		}
		if fi.IsDir() {
			if err := in.expandDir(src, dst); err != nil {
				return fmt.Errorf("--input %s: %w", src, err)
			}
		} else if fi.Mode().IsRegular() {
			if err := in.addFile(src, dst, fi.Mode()&0o111 != 0); err != nil {
				return fmt.Errorf("--input: %w", err)
			}
		} else {
			return fmt.Errorf("--input %s: not a regular file or directory (mode %v)", src, fi.Mode())
		}
	}
	for _, spec := range inputFileDigests {
		dst, hash, size, err := splitDstDigest(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--input-file-digest: %s", err)}
		}
		if err := in.addFileDigest(dst, Digest{Hash: hash, Size: size}, false); err != nil {
			return fmt.Errorf("--input-file-digest: %w", err)
		}
	}
	for _, spec := range inputExecFileDigests {
		dst, hash, size, err := splitDstDigest(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--input-exec-file-digest: %s", err)}
		}
		if err := in.addFileDigest(dst, Digest{Hash: hash, Size: size}, true); err != nil {
			return fmt.Errorf("--input-exec-file-digest: %w", err)
		}
	}
	for _, spec := range inputDirDigests {
		dst, hash, size, err := splitDstDigest(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--input-dir-digest: %s", err)}
		}
		if err := in.addDirDigest(dst, Digest{Hash: hash, Size: size}); err != nil {
			return fmt.Errorf("--input-dir-digest: %w", err)
		}
	}
	for _, spec := range inputSymlinks {
		dst, target, err := kvFlag(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--input-symlink: %s", err)}
		}
		if err := in.addSymlink(dst, target); err != nil {
			return fmt.Errorf("--input-symlink: %w", err)
		}
	}

	rootD, err := in.buildRoot(ctx, client)
	if err != nil {
		return fmt.Errorf("build input tree: %w", err)
	}

	// ---- Platform properties -------------------------------------------
	platformKV := make(map[string]string)
	for _, p := range platforms {
		k, v, err := kvFlag(p)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--platform: %s", err)}
		}
		if _, dup := platformKV[k]; dup {
			return &usageErr{msg: fmt.Sprintf("--platform: duplicate key %q", k)}
		}
		platformKV[k] = v
	}
	if *userSecrets != "" && *userSecretsCmd != "" {
		return &usageErr{msg: "--user-secrets and --user-secrets-cmd are mutually exclusive"}
	}
	if _, used := platformKV["engflow:secrets"]; used && (*userSecrets != "" || *userSecretsCmd != "") {
		// engflow:secrets selects INSTANCE secrets stored via the Secret
		// service; it has nothing to do with --user-secrets /
		// --user-secrets-cmd (which use the per-request UserSecrets
		// envelope). Refuse the combination so the user picks one intent.
		return &usageErr{msg: "--platform engflow:secrets=... conflicts with --user-secrets / --user-secrets-cmd; the first is for instance secrets, the second is for per-run user secrets"}
	}

	// ---- Output declarations -------------------------------------------
	outputPaths, downloads, digestReports, err := parseOutputs(outputs, outputDirs, outputDigests)
	if err != nil {
		return err
	}

	// ---- Build Command + Action ---------------------------------------
	envVars := make([]*repb.Command_EnvironmentVariable, 0, len(envs))
	for _, spec := range envs {
		k, v, err := kvFlag(spec)
		if err != nil {
			return &usageErr{msg: fmt.Sprintf("--env: %s", err)}
		}
		envVars = append(envVars, &repb.Command_EnvironmentVariable{Name: k, Value: v})
	}
	// REAPI requires env vars be sorted by name for canonical cache keys.
	sort.Slice(envVars, func(i, j int) bool { return envVars[i].Name < envVars[j].Name })

	platProps := make([]*repb.Platform_Property, 0, len(platformKV))
	for _, k := range sortedKeys(platformKV) {
		platProps = append(platProps, &repb.Platform_Property{Name: k, Value: platformKV[k]})
	}

	command := &repb.Command{
		Arguments:            cmd,
		EnvironmentVariables: envVars,
		OutputPaths:          outputPaths,
		WorkingDirectory:     cleanActionPath(*workDir),
		Platform:             &repb.Platform{Properties: platProps},
	}
	commandD, err := client.uploadMessage(ctx, command)
	if err != nil {
		return fmt.Errorf("upload Command: %w", err)
	}

	action := &repb.Action{
		CommandDigest:   commandD.toProto(),
		InputRootDigest: rootD.toProto(),
		Timeout:         durationpb.New(*timeout),
		DoNotCache:      *doNotCache,
		Platform:        command.Platform,
	}
	actionD, err := client.uploadMessage(ctx, action)
	if err != nil {
		return fmt.Errorf("upload Action: %w", err)
	}

	// ---- User secrets (attached as gRPC metadata on Execute only) ------
	var execMD metadata.MD
	if *userSecrets != "" {
		expanded, err := expandHome(*userSecrets)
		if err != nil {
			return fmt.Errorf("--user-secrets: %w", err)
		}
		envelope, names, err := client.buildUserSecretsHeader(ctx, expanded, userSecretNames)
		if err != nil {
			return fmt.Errorf("--user-secrets: %w", err)
		}
		execMD = metadata.Pairs("x-engflow-user-secrets-bin", string(envelope))
		fmt.Fprintf(os.Stderr, "user-secrets: delivered %d secret(s) [%s] via x-engflow-user-secrets-bin\n",
			len(names), joinNames(names))
	} else if *userSecretsCmd != "" {
		expanded, err := expandHome(*userSecretsCmd)
		if err != nil {
			return fmt.Errorf("--user-secrets-cmd: %w", err)
		}
		envelope, names, err := client.buildUserSecretsCmdHeader(ctx, expanded, userSecretNames)
		if err != nil {
			return fmt.Errorf("--user-secrets-cmd: %w", err)
		}
		execMD = metadata.Pairs("x-engflow-user-secrets-bin", string(envelope))
		fmt.Fprintf(os.Stderr, "user-secrets: delivered %d secret(s) [%s] via x-engflow-user-secrets-bin\n",
			len(names), joinNames(names))
	}

	// ---- Execute (live-streams stdout/stderr) --------------------------
	result, err := client.execute(ctx, actionD, *invocationID, execMD, os.Stdout, os.Stderr)
	if err != nil {
		return err
	}

	// Write the digest manifest before any download attempt so a later
	// download failure still leaves the caller with usable digests.
	if err := writeDigestsFile(*outputDigestsFile, result, digestReports); err != nil {
		return err
	}
	if err := downloadOutputs(ctx, client, result, downloads); err != nil {
		return err
	}

	if result.ExitCode != 0 {
		return fmt.Errorf("action exited with code %d", result.ExitCode)
	}
	return nil
}

// parseOutputs splits the three output flag groups into (REAPI output_paths,
// per-path local destination to download to, per-path to report-digest for).
// Paths may not overlap across the three groups.
func parseOutputs(files, dirs, digests stringList) (
	outputPaths []string,
	downloads map[string]string,
	digestReports []string,
	err error,
) {
	downloads = map[string]string{}
	seen := map[string]bool{}
	addDownload := func(spec string) error {
		src, dst, err := splitSrcDst(spec)
		if err != nil {
			return err
		}
		src = cleanActionPath(src)
		if seen[src] {
			return fmt.Errorf("duplicate output path %q", src)
		}
		seen[src] = true
		outputPaths = append(outputPaths, src)
		// ef semantics: bare PATH downloads to the same local path; SRC=DST
		// downloads to DST.
		if dst == src {
			downloads[src] = src
		} else {
			downloads[src] = dst
		}
		return nil
	}
	for _, spec := range files {
		if err := addDownload(spec); err != nil {
			return nil, nil, nil, &usageErr{msg: fmt.Sprintf("--output: %s", err)}
		}
	}
	// --output-dir declares an output_paths entry but is NOT downloaded by
	// this tool (directory downloads need a GetTree walk the caller can do
	// via a separate `read`-style invocation once we expose one).
	for _, spec := range dirs {
		src, _, err := splitSrcDst(spec)
		if err != nil {
			return nil, nil, nil, &usageErr{msg: fmt.Sprintf("--output-dir: %s", err)}
		}
		src = cleanActionPath(src)
		if seen[src] {
			return nil, nil, nil, &usageErr{msg: fmt.Sprintf("--output-dir: duplicate output path %q", src)}
		}
		seen[src] = true
		outputPaths = append(outputPaths, src)
	}
	for _, spec := range digests {
		path := cleanActionPath(spec)
		if path == "" {
			return nil, nil, nil, &usageErr{msg: "--output-digest: empty path"}
		}
		if seen[path] {
			return nil, nil, nil, &usageErr{msg: fmt.Sprintf("--output-digest: %q is also declared by --output or --output-dir", path)}
		}
		seen[path] = true
		outputPaths = append(outputPaths, path)
		digestReports = append(digestReports, path)
	}
	sort.Strings(outputPaths) // REAPI canonical form
	return outputPaths, downloads, digestReports, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// joinNames is a trivial helper so the user-secrets log line stays readable
// even when many names are passed; cap to the first few plus a count.
func joinNames(names []string) string {
	const maxShown = 6
	if len(names) <= maxShown {
		return listJoin(names)
	}
	return fmt.Sprintf("%s, +%d more", listJoin(names[:maxShown]), len(names)-maxShown)
}

func listJoin(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// writeDigestsFile writes a "HASH/SIZE\tPATH" line to `path` for every entry
// in `want`. Missing paths (declared but absent from the action result) are
// a hard error — we asked the server for them. The file is written
// atomically via a sibling tmp file so a partial manifest never remains on
// disk if the write is interrupted.
func writeDigestsFile(path string, r *execResult, want []string) error {
	if path == "" {
		return nil
	}
	if len(want) == 0 {
		// Still produce an empty file so callers that unconditionally read
		// the manifest see an explicit "no digests" signal.
		return os.WriteFile(path, nil, 0o644)
	}
	byPath := make(map[string]*repb.OutputFile, len(r.OutputFiles))
	for _, f := range r.OutputFiles {
		byPath[f.Path] = f
	}
	dirByPath := make(map[string]*repb.OutputDirectory, len(r.OutputDirectories))
	for _, od := range r.OutputDirectories {
		dirByPath[od.Path] = od
	}
	linkByPath := make(map[string]*repb.OutputSymlink, len(r.OutputSymlinks))
	for _, osym := range r.OutputSymlinks {
		linkByPath[osym.Path] = osym
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("--output-digests-file: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("--output-digests-file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once we rename past it

	// Sort by action-relative path so the manifest is byte-identical across
	// invocations regardless of the order --output-digest flags were given.
	// Downstream consumers can then use the file itself as a stable input
	// (e.g. as an --input-file-digest source for a chained action).
	ordered := make([]string, len(want))
	copy(ordered, want)
	sort.Strings(ordered)

	bw := bufio.NewWriter(tmp)
	for _, p := range ordered {
		if of, ok := byPath[p]; ok {
			fmt.Fprintf(bw, "%s/%d\t%s\n", of.Digest.Hash, of.Digest.SizeBytes, p)
			continue
		}
		if od, ok := dirByPath[p]; ok {
			fmt.Fprintf(bw, "%s/%d\t%s\t# tree digest (directory)\n",
				od.TreeDigest.Hash, od.TreeDigest.SizeBytes, p)
			continue
		}
		if osym, ok := linkByPath[p]; ok {
			fmt.Fprintf(bw, "%s\t%s\t# symlink\n", osym.Target, p)
			continue
		}
		tmp.Close()
		return fmt.Errorf("--output-digest %q: path not present in action result", p)
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// emitStdStream writes an action's stdout/stderr to w. REAPI servers either
// inline the bytes (StdoutRaw/StderrRaw) or ship a digest pointer; handle
// both.
func emitStdStream(ctx context.Context, c *Client, digest *repb.Digest, raw []byte, w io.Writer) error {
	if len(raw) > 0 {
		_, err := w.Write(raw)
		return err
	}
	if digest == nil || digest.SizeBytes == 0 {
		return nil
	}
	return c.byteStreamRead(ctx, Digest{Hash: digest.Hash, Size: digest.SizeBytes}, w)
}

// downloadOutputs pulls each declared output listed in `want` from the
// action result's output files and saves it to the mapped local path. Only
// files are downloaded; output directories are logged with their digest so
// the user can fetch them separately via `ef read` equivalents.
func downloadOutputs(ctx context.Context, c *Client, r *execResult, want map[string]string) error {
	if len(want) == 0 {
		return nil
	}
	byPath := make(map[string]*repb.OutputFile, len(r.OutputFiles))
	for _, f := range r.OutputFiles {
		byPath[f.Path] = f
	}
	for path, local := range want {
		of, ok := byPath[path]
		if !ok {
			for _, od := range r.OutputDirectories {
				if od.Path == path {
					fmt.Fprintf(os.Stderr,
						"output %q is a directory (tree digest %s/%d); download it via `read` + REAPI GetTree, or use --output-digest to capture the digest in the manifest\n",
						path, od.TreeDigest.Hash, od.TreeDigest.SizeBytes)
					break
				}
			}
			return fmt.Errorf("declared output %q not present in action result", path)
		}
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(local, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if of.IsExecutable {
			if err := f.Chmod(0o755); err != nil {
				f.Close()
				return err
			}
		}
		if err := c.byteStreamRead(ctx, Digest{Hash: of.Digest.Hash, Size: of.Digest.SizeBytes}, f); err != nil {
			f.Close()
			return fmt.Errorf("download %s: %w", path, err)
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

// execResult is a thin alias of repb.ActionResult so downstream helpers
// don't need to chase through the full ExecuteResponse.
type execResult struct {
	*repb.ActionResult
}

// execute calls Execution.Execute, streams stdout/stderr to stdoutW/stderrW
// as the server produces them (via REAPI LogStream when available), and
// returns the ActionResult once the Operation is Done.
//
// extraMD is overlaid onto the client's base metadata for the Execute call
// only — use it for per-call headers like x-engflow-user-secrets-bin that
// must not leak to CAS / LogStream RPCs.
func (c *Client) execute(
	ctx context.Context,
	actionD Digest,
	invocationID string,
	extraMD metadata.MD,
	stdoutW, stderrW io.Writer,
) (*execResult, error) {
	// callCtx carries extraMD (notably x-engflow-user-secrets-bin) ONLY on
	// the Execute RPC. LogStream reads below use `ctx` so they don't leak
	// the secrets envelope on unrelated calls.
	callCtx := c.attach(ctx)
	if len(extraMD) > 0 {
		callCtx = metadata.AppendToOutgoingContext(callCtx, mdPairs(extraMD)...)
	}
	svc := repb.NewExecutionClient(c.Conn)
	opStream, err := svc.Execute(callCtx, &repb.ExecuteRequest{
		InstanceName:    c.Instance,
		ActionDigest:    actionD.toProto(),
		SkipCacheLookup: false,
	})
	if err != nil {
		return nil, fmt.Errorf("Execute: %w", err)
	}
	_ = invocationID // reserved for future BuildEventStream integration

	streamCtx, cancelStreams := context.WithCancel(ctx)
	defer cancelStreams()
	var streamsWG sync.WaitGroup
	var stdoutStream, stderrStream string
	start := func(name string, w io.Writer, label string) {
		streamsWG.Add(1)
		go func() {
			defer streamsWG.Done()
			if err := c.byteStreamReadResource(streamCtx, name, w); err != nil &&
				!errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "warning: read remote %s stream: %v\n", label, err)
			}
		}()
	}

	for {
		op, err := opStream.Recv()
		if err == io.EOF {
			cancelStreams()
			streamsWG.Wait()
			return nil, fmt.Errorf("Execute: stream closed before completion")
		}
		if err != nil {
			cancelStreams()
			streamsWG.Wait()
			return nil, fmt.Errorf("Execute recv: %w", err)
		}
		// Watch every Operation update for new LogStream names — the server
		// may advertise them only once execution actually starts, not on
		// the very first metadata message.
		if op.Metadata != nil {
			em := &repb.ExecuteOperationMetadata{}
			if err := op.Metadata.UnmarshalTo(em); err == nil {
				if em.StdoutStreamName != "" && stdoutStream == "" {
					stdoutStream = em.StdoutStreamName
					start(stdoutStream, stdoutW, "stdout")
				}
				if em.StderrStreamName != "" && stderrStream == "" {
					stderrStream = em.StderrStreamName
					start(stderrStream, stderrW, "stderr")
				}
			}
		}
		if !op.Done {
			continue
		}
		// Let the stream readers see the server's close before we hand
		// control back; they return naturally on EOF.
		streamsWG.Wait()

		if e := op.GetError(); e != nil {
			return nil, status.Error(codes.Code(e.Code), e.Message)
		}
		anyResp := op.GetResponse()
		if anyResp == nil {
			return nil, fmt.Errorf("Execute: operation done with no result")
		}
		resp := &repb.ExecuteResponse{}
		if err := proto.Unmarshal(anyResp.Value, resp); err != nil {
			return nil, fmt.Errorf("unmarshal ExecuteResponse: %w", err)
		}
		if resp.Status != nil && resp.Status.Code != 0 {
			return nil, status.Error(codes.Code(resp.Status.Code), resp.Status.Message)
		}
		if resp.Result == nil {
			return nil, fmt.Errorf("ExecuteResponse has no result")
		}
		// Fallback: when the server did NOT advertise a log stream for a
		// given fd, flush the full result bytes now. When it did advertise
		// one, the stream already carried everything — we skip the fallback
		// to avoid double-printing.
		if stdoutStream == "" {
			if err := emitStdStream(ctx, c, resp.Result.StdoutDigest, resp.Result.StdoutRaw, stdoutW); err != nil {
				fmt.Fprintf(os.Stderr, "warning: fetch stdout: %v\n", err)
			}
		}
		if stderrStream == "" {
			if err := emitStdStream(ctx, c, resp.Result.StderrDigest, resp.Result.StderrRaw, stderrW); err != nil {
				fmt.Fprintf(os.Stderr, "warning: fetch stderr: %v\n", err)
			}
		}
		return &execResult{ActionResult: resp.Result}, nil
	}
}

// readInputDigestsFile parses a TSV manifest produced by the upload step into
// the four input digest/symlink flag slices. Each non-empty line has the form:
//
//	DIGEST\tACTION_PATH[\tANNOTATION]
//
// Lines without a digest are skipped. Annotations containing "# directory",
// "# executable", or "# symlink" select the corresponding entry kind; all
// other entries are treated as regular files.
func readInputDigestsFile(path string) (files, execFiles, dirs, symlinks []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("--input-digests-file %s: %w", path, err)
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	lineNum := 0
	for {
		line, readErr := reader.ReadString('\n')
		eof := errors.Is(readErr, io.EOF)
		if readErr != nil && !eof {
			return nil, nil, nil, nil, fmt.Errorf("--input-digests-file %s: read line %d: %w", path, lineNum+1, readErr)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if eof {
				break
			}
			continue
		}
		lineNum++
		parts := strings.SplitN(line, "\t", 3)
		digest := parts[0]
		if digest == "" {
			if eof {
				break
			}
			continue
		}
		if len(parts) < 2 || parts[1] == "" {
			return nil, nil, nil, nil, fmt.Errorf("--input-digests-file %s: line %d missing action path", path, lineNum)
		}
		actionPath := parts[1]
		annotation := ""
		if len(parts) == 3 {
			annotation = parts[2]
		}
		entry := actionPath + "=" + digest
		switch {
		case strings.Contains(annotation, "# directory"):
			dirs = append(dirs, entry)
		case strings.Contains(annotation, "# executable"):
			execFiles = append(execFiles, entry)
		case strings.Contains(annotation, "# symlink"):
			symlinks = append(symlinks, entry)
		default:
			files = append(files, entry)
		}
		if eof {
			break
		}
	}
	return files, execFiles, dirs, symlinks, nil
}

// mdPairs flattens metadata.MD into the alternating k, v, k, v… slice that
// metadata.AppendToOutgoingContext takes.
func mdPairs(md metadata.MD) []string {
	out := make([]string, 0, 2*len(md))
	for k, vs := range md {
		for _, v := range vs {
			out = append(out, k, v)
		}
	}
	return out
}
