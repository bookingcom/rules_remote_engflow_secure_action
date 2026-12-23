package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	longrunningpb "cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	secretv1 "github.com/bookingcom/rules_remote_engflow_secure_action/third_party/engflow/secret/v1"
	"google.golang.org/genproto/googleapis/bytestream"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

type mockREAPIServer struct {
	repb.UnimplementedContentAddressableStorageServer
	repb.UnimplementedExecutionServer
	bytestream.UnimplementedByteStreamServer

	mu            sync.Mutex
	blobs         map[string][]byte
	lastAuthMD    map[string]string
	lastSecrets   string
	lastAction    *repb.Action
	lastCommand   *repb.Command
	lastInputRoot *repb.Directory
	outputFiles   map[string]string
	outputDirName string
	outputDirData map[string]string
}

func newMockREAPIServer() *mockREAPIServer {
	return &mockREAPIServer{
		blobs:       map[string][]byte{},
		lastAuthMD:  map[string]string{},
		outputFiles: map[string]string{},
	}
}

func (m *mockREAPIServer) captureAuth(ctx context.Context) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if vals := md.Get("x-engflow-auth-method"); len(vals) > 0 {
		m.lastAuthMD["x-engflow-auth-method"] = vals[0]
	}
	if vals := md.Get("x-engflow-auth-token"); len(vals) > 0 {
		m.lastAuthMD["x-engflow-auth-token"] = vals[0]
	}
	if vals := md.Get("x-custom-header"); len(vals) > 0 {
		m.lastAuthMD["x-custom-header"] = vals[0]
	}
}

func (m *mockREAPIServer) putBlob(data []byte) Digest {
	d := digestBytes(data)
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.blobs[d.String()] = cp
	return d
}

func (m *mockREAPIServer) getBlob(hash string, size int64) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[Digest{Hash: hash, Size: size}.String()]
	return b, ok
}

func (m *mockREAPIServer) FindMissingBlobs(ctx context.Context, req *repb.FindMissingBlobsRequest) (*repb.FindMissingBlobsResponse, error) {
	m.captureAuth(ctx)
	var missing []*repb.Digest
	for _, d := range req.BlobDigests {
		if _, ok := m.getBlob(d.Hash, d.SizeBytes); !ok {
			missing = append(missing, d)
		}
	}
	return &repb.FindMissingBlobsResponse{MissingBlobDigests: missing}, nil
}

func (m *mockREAPIServer) BatchUpdateBlobs(ctx context.Context, req *repb.BatchUpdateBlobsRequest) (*repb.BatchUpdateBlobsResponse, error) {
	m.captureAuth(ctx)
	resps := make([]*repb.BatchUpdateBlobsResponse_Response, 0, len(req.Requests))
	for _, r := range req.Requests {
		d := m.putBlob(r.Data)
		resps = append(resps, &repb.BatchUpdateBlobsResponse_Response{
			Digest: d.toProto(),
			Status: &rpcstatus.Status{Code: 0},
		})
	}
	return &repb.BatchUpdateBlobsResponse{Responses: resps}, nil
}

func (m *mockREAPIServer) BatchReadBlobs(ctx context.Context, req *repb.BatchReadBlobsRequest) (*repb.BatchReadBlobsResponse, error) {
	m.captureAuth(ctx)
	resps := make([]*repb.BatchReadBlobsResponse_Response, 0, len(req.Digests))
	for _, d := range req.Digests {
		data, ok := m.getBlob(d.Hash, d.SizeBytes)
		if !ok {
			resps = append(resps, &repb.BatchReadBlobsResponse_Response{
				Digest: d,
				Status: &rpcstatus.Status{Code: int32(codes.NotFound), Message: "blob not found"},
			})
			continue
		}
		resps = append(resps, &repb.BatchReadBlobsResponse_Response{
			Digest: d,
			Data:   data,
			Status: &rpcstatus.Status{Code: 0},
		})
	}
	return &repb.BatchReadBlobsResponse{Responses: resps}, nil
}

func (m *mockREAPIServer) Read(req *bytestream.ReadRequest, stream bytestream.ByteStream_ReadServer) error {
	m.captureAuth(stream.Context())
	idx := strings.Index(req.ResourceName, "blobs/")
	if idx < 0 {
		return status.Errorf(codes.InvalidArgument, "bad resource name: %s", req.ResourceName)
	}
	hash, size, err := parseDigest(req.ResourceName[idx+len("blobs/"):])
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "bad digest: %v", err)
	}
	data, ok := m.getBlob(hash, size)
	if !ok {
		return status.Errorf(codes.NotFound, "blob %s/%d not found", hash, size)
	}
	return stream.Send(&bytestream.ReadResponse{Data: data})
}

func (m *mockREAPIServer) Write(stream bytestream.ByteStream_WriteServer) error {
	m.captureAuth(stream.Context())
	var buf bytes.Buffer
	var resource string
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if resource == "" {
			resource = req.ResourceName
		}
		buf.Write(req.Data)
	}
	m.putBlob(buf.Bytes())
	return stream.SendAndClose(&bytestream.WriteResponse{CommittedSize: int64(buf.Len())})
}

func (m *mockREAPIServer) Execute(req *repb.ExecuteRequest, stream repb.Execution_ExecuteServer) error {
	m.captureAuth(stream.Context())

	md, ok := metadata.FromIncomingContext(stream.Context())
	if !ok {
		return status.Error(codes.Unauthenticated, "missing metadata")
	}
	if vals := md.Get("x-engflow-user-secrets-bin"); len(vals) > 0 {
		env := &secretv1.UserSecrets{}
		if err := proto.Unmarshal([]byte(vals[0]), env); err != nil {
			return status.Errorf(codes.InvalidArgument, "unmarshal UserSecrets: %v", err)
		}
		ctHash := hex.EncodeToString(env.CiphertextDigest.Hash)
		ctSize := int64(env.CiphertextDigest.SizeBytes)
		ctBlob, found := m.getBlob(ctHash, ctSize)
		if !found {
			return status.Errorf(codes.NotFound, "ciphertext %s/%d not found", ctHash, ctSize)
		}
		block, err := aes.NewCipher(env.Key)
		if err != nil {
			return status.Errorf(codes.Internal, "aes: %v", err)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return status.Errorf(codes.Internal, "gcm: %v", err)
		}
		ns := gcm.NonceSize()
		pt, err := gcm.Open(nil, ctBlob[:ns], ctBlob[ns:], nil)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "decrypt user secrets: %v", err)
		}
		m.mu.Lock()
		m.lastSecrets = string(pt)
		m.mu.Unlock()
	}

	actionBytes, ok := m.getBlob(req.ActionDigest.Hash, req.ActionDigest.SizeBytes)
	if !ok {
		return status.Error(codes.NotFound, "action not found")
	}
	action := &repb.Action{}
	if err := proto.Unmarshal(actionBytes, action); err != nil {
		return err
	}
	cmdBytes, ok := m.getBlob(action.CommandDigest.Hash, action.CommandDigest.SizeBytes)
	if !ok {
		return status.Error(codes.NotFound, "command not found")
	}
	cmd := &repb.Command{}
	if err := proto.Unmarshal(cmdBytes, cmd); err != nil {
		return err
	}
	rootBytes, ok := m.getBlob(action.InputRootDigest.Hash, action.InputRootDigest.SizeBytes)
	if !ok {
		return status.Error(codes.NotFound, "input root not found")
	}
	rootDir := &repb.Directory{}
	if err := proto.Unmarshal(rootBytes, rootDir); err != nil {
		return err
	}

	m.mu.Lock()
	m.lastAction = action
	m.lastCommand = cmd
	m.lastInputRoot = rootDir
	m.mu.Unlock()

	ar := &repb.ActionResult{ExitCode: 0}
	for path, content := range m.outputFiles {
		d := m.putBlob([]byte(content))
		ar.OutputFiles = append(ar.OutputFiles, &repb.OutputFile{
			Path:   path,
			Digest: d.toProto(),
		})
	}
	if m.outputDirName != "" {
		subDir := &repb.Directory{
			Symlinks: []*repb.SymlinkNode{
				{Name: "nested_link", Target: "nested.sh"},
			},
		}
		for rel, content := range m.outputDirData {
			fd := m.putBlob([]byte(content))
			subDir.Files = append(subDir.Files, &repb.FileNode{
				Name:         rel,
				Digest:       fd.toProto(),
				IsExecutable: strings.HasSuffix(rel, ".sh"),
			})
		}
		subBytes, err := proto.Marshal(subDir)
		if err != nil {
			return err
		}
		subDigest := m.putBlob(subBytes)
		tree := &repb.Tree{
			Root: &repb.Directory{
				Directories: []*repb.DirectoryNode{
					{Name: "sub", Digest: subDigest.toProto()},
				},
			},
			Children: []*repb.Directory{subDir},
		}
		treeBytes, err := proto.Marshal(tree)
		if err != nil {
			return err
		}
		treeDigest := m.putBlob(treeBytes)
		ar.OutputDirectories = append(ar.OutputDirectories, &repb.OutputDirectory{
			Path:       m.outputDirName,
			TreeDigest: treeDigest.toProto(),
		})
	}
	ar.OutputSymlinks = append(ar.OutputSymlinks, &repb.OutputSymlink{
		Path:   "out_link",
		Target: "out.txt",
	})

	execResp := &repb.ExecuteResponse{Result: ar, Status: &rpcstatus.Status{Code: 0}}
	anyResp, err := anypb.New(execResp)
	if err != nil {
		return err
	}
	return stream.Send(&longrunningpb.Operation{
		Done:   true,
		Result: &longrunningpb.Operation_Response{Response: anyResp},
	})
}

func startMockServer(t *testing.T, srv *mockREAPIServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	repb.RegisterContentAddressableStorageServer(gs, srv)
	repb.RegisterExecutionServer(gs, srv)
	bytestream.RegisterByteStreamServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() { gs.Stop(); _ = lis.Close() })
	return "grpc://" + lis.Addr().String()
}

func TestFullThreeStepSimulation(t *testing.T) {
	srv := newMockREAPIServer()
	srv.outputFiles["out.txt"] = "hello-from-remote\n"
	srv.outputDirName = "out_dir"
	srv.outputDirData = map[string]string{
		"nested.sh": "#!/bin/sh\necho ok\n",
	}
	addr := startMockServer(t, srv)

	tmp := t.TempDir()
	tokenFile := filepath.Join(tmp, "rpc.jwt")
	if err := os.WriteFile(tokenFile, []byte("mock-jwt-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	authCfgPath := filepath.Join(tmp, "auth.json")
	authCfgBytes, _ := json.Marshal(map[string]any{
		"auth_token_file": tokenFile,
		"auth_method":     "jwt-v0",
		"header":          []string{"x-custom-header=sim-value"},
	})
	if err := os.WriteFile(authCfgPath, authCfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	secretsStore := filepath.Join(tmp, "secrets.json")
	if err := os.WriteFile(secretsStore, []byte(`{"API_KEY":"s3cr3t","UNUSED":"should-not-be-sent"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	toolPath := filepath.Join(tmp, "run.sh")
	if err := os.WriteFile(toolPath, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	inputFile := filepath.Join(tmp, "in.txt")
	if err := os.WriteFile(inputFile, []byte("input-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	inputDir := filepath.Join(tmp, "indir")
	if err := os.MkdirAll(inputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inputDir, "a.txt"), []byte("dir-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(inputDir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	// Simulate a Bazel sandbox symlink pointing at a regular file:
	// with --kind=file it must be dereferenced and uploaded as a blob.
	sandboxFileLink := filepath.Join(tmp, "sandbox_in.txt")
	if err := os.Symlink(inputFile, sandboxFileLink); err != nil {
		t.Fatal(err)
	}
	// Simulate a true Bazel declared symlink: with --kind=symlink it must
	// be preserved as a symlink target without dereferencing.
	realSymPath := filepath.Join(tmp, "real_link.txt")
	if err := os.Symlink("in.txt", realSymPath); err != nil {
		t.Fatal(err)
	}

	// ---- Step 1: upload inputs using write ----
	ctx := context.Background()
	captureWrite := func(args ...string) string {
		t.Helper()
		oldStdout := os.Stdout
		rPipe, wPipe, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = wPipe
		writeErr := cmdWrite(ctx, args)
		wPipe.Close()
		os.Stdout = oldStdout
		if writeErr != nil {
			t.Fatalf("cmdWrite %v: %v", args, writeErr)
		}
		var out bytes.Buffer
		_, _ = io.Copy(&out, rPipe)
		return strings.TrimSpace(out.String())
	}

	toolLine := captureWrite(
		"--kind=file", "--server="+addr, "--insecure",
		"--auth-method=jwt-v0", "--auth-token-file="+tokenFile, toolPath,
	)
	inFileLine := captureWrite(
		"--kind=file", "--server="+addr, "--insecure",
		"--auth-method=jwt-v0", "--auth-token-file="+tokenFile, sandboxFileLink,
	)
	inDirLine := captureWrite(
		"--kind=dir", "--server="+addr, "--insecure",
		"--auth-method=jwt-v0", "--auth-token-file="+tokenFile, inputDir,
	)
	symLine := captureWrite(
		"--kind=symlink", "--server="+addr, "--insecure",
		"--auth-method=jwt-v0", "--auth-token-file="+tokenFile, realSymPath,
	)

	toolDigest := strings.Split(toolLine, "\t")[0]
	inFileDigest := strings.Split(inFileLine, "\t")[0]
	inDirDigest := strings.Split(inDirLine, "\t")[0]
	symTarget := strings.Split(symLine, "\t")[0]
	if !strings.Contains(toolLine, "# executable") {
		t.Errorf("expected executable annotation on tool, got %q", toolLine)
	}
	if !strings.Contains(inDirLine, "# directory") {
		t.Errorf("expected directory annotation on dir, got %q", inDirLine)
	}
	if !strings.Contains(symLine, "# symlink") || symTarget != "in.txt" {
		t.Errorf("expected symlink annotation with target in.txt, got %q", symLine)
	}
	// Verify uploaded input directory contains the preserved symlink node.
	dirHash, dirSize, err := parseDigest(inDirDigest)
	if err != nil {
		t.Fatalf("parse input dir digest: %v", err)
	}
	rawDir, ok := srv.getBlob(dirHash, dirSize)
	if !ok {
		t.Fatalf("input dir blob %s not found in mock CAS", inDirDigest)
	}
	uploadedDir := &repb.Directory{}
	if err := proto.Unmarshal(rawDir, uploadedDir); err != nil {
		t.Fatalf("unmarshal uploaded input dir: %v", err)
	}
	if len(uploadedDir.Symlinks) != 1 || uploadedDir.Symlinks[0].Name != "link.txt" || uploadedDir.Symlinks[0].Target != "a.txt" {
		t.Errorf("expected preserved symlink link.txt->a.txt in input dir, got %+v", uploadedDir.Symlinks)
	}

	// ---- Step 2: run remotely with user secrets (no local download) ----
	manifestPath := filepath.Join(tmp, "out_digests.tsv")
	runErr := cmdRun(ctx, []string{
		"--server=" + addr,
		"--insecure",
		"--auth-config=" + authCfgPath,
		"--user-secrets=" + secretsStore,
		"--user-secret-name=API_KEY",
		"--platform=Pool=secure",
		"--input-exec-file-digest=run.sh=" + toolDigest,
		"--input-file-digest=in.txt=" + inFileDigest,
		"--input-dir-digest=indir=" + inDirDigest,
		"--input-symlink=real_link.txt=" + symTarget,
		"--output-digest=out.txt",
		"--output-digest=out_dir",
		"--output-digest=out_link",
		"--output-digests-file=" + manifestPath,
		"--",
		"run.sh",
		"arg1",
	})
	if runErr != nil {
		t.Fatalf("cmdRun: %v", runErr)
	}

	// Verify auth metadata came from --auth-config.
	if srv.lastAuthMD["x-engflow-auth-method"] != "jwt-v0" {
		t.Errorf("auth method = %q, want jwt-v0", srv.lastAuthMD["x-engflow-auth-method"])
	}
	if srv.lastAuthMD["x-engflow-auth-token"] != "mock-jwt-token" {
		t.Errorf("auth token mismatch: %q", srv.lastAuthMD["x-engflow-auth-token"])
	}
	if srv.lastAuthMD["x-custom-header"] != "sim-value" {
		t.Errorf("custom header = %q, want sim-value", srv.lastAuthMD["x-custom-header"])
	}

	// Verify only requested secret was encrypted and sent.
	if srv.lastSecrets != "API_KEY=s3cr3t\x00" {
		t.Errorf("decrypted user secrets = %q, want %q", srv.lastSecrets, "API_KEY=s3cr3t\x00")
	}

	// Verify platform property from exec_properties.
	if len(srv.lastAction.Platform.Properties) != 1 ||
		srv.lastAction.Platform.Properties[0].Name != "Pool" ||
		srv.lastAction.Platform.Properties[0].Value != "secure" {
		t.Errorf("unexpected platform properties: %+v", srv.lastAction.Platform.Properties)
	}

	// Verify executable bit preserved on run.sh in input root.
	var foundExec bool
	for _, fn := range srv.lastInputRoot.Files {
		if fn.Name == "run.sh" && fn.IsExecutable {
			foundExec = true
		}
	}
	if !foundExec {
		t.Errorf("run.sh not marked executable in Action input root: %+v", srv.lastInputRoot.Files)
	}
	// Verify top-level symlink preserved in Action input root.
	if len(srv.lastInputRoot.Symlinks) != 1 ||
		srv.lastInputRoot.Symlinks[0].Name != "real_link.txt" ||
		srv.lastInputRoot.Symlinks[0].Target != "in.txt" {
		t.Errorf("unexpected symlinks in Action input root: %+v", srv.lastInputRoot.Symlinks)
	}

	// Verify out.txt was NOT downloaded locally by step 2.
	if _, err := os.Stat(filepath.Join(tmp, "out.txt")); !os.IsNotExist(err) {
		t.Errorf("step 2 must not download outputs locally")
	}

	// ---- Step 3: download outputs from manifest via read ----
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var outFileDigest, outDirDigest, outLinkLine string
	for _, line := range strings.Split(strings.TrimSpace(string(manifestData)), "\n") {
		parts := strings.Split(line, "\t")
		switch parts[1] {
		case "out.txt":
			outFileDigest = parts[0]
		case "out_dir":
			outDirDigest = parts[0]
		case "out_link":
			outLinkLine = line
		}
	}
	if outFileDigest == "" || outDirDigest == "" {
		t.Fatalf("missing digests in manifest:\n%s", string(manifestData))
	}
	if !strings.HasPrefix(outLinkLine, "out.txt\tout_link\t# symlink") {
		t.Errorf("expected symlink entry for out_link in manifest, got %q", outLinkLine)
	}

	dlFile := filepath.Join(tmp, "downloaded", "out.txt")
	if err := cmdRead(ctx, []string{
		"--server=" + addr,
		"--insecure",
		"--auth-method=jwt-v0",
		"--auth-token-file=" + tokenFile,
		"--output=" + dlFile,
		outFileDigest,
	}); err != nil {
		t.Fatalf("cmdRead file: %v", err)
	}
	got, err := os.ReadFile(dlFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello-from-remote\n" {
		t.Errorf("downloaded file = %q, want %q", string(got), "hello-from-remote\n")
	}

	dlDir := filepath.Join(tmp, "downloaded", "out_dir")
	if err := cmdRead(ctx, []string{
		"--server=" + addr,
		"--insecure",
		"--tree",
		"--auth-method=jwt-v0",
		"--auth-token-file=" + tokenFile,
		"--output=" + dlDir,
		outDirDigest,
	}); err != nil {
		t.Fatalf("cmdRead tree: %v", err)
	}
	nestedPath := filepath.Join(dlDir, "sub", "nested.sh")
	nestedBytes, err := os.ReadFile(nestedPath)
	if err != nil {
		t.Fatalf("read nested tree file: %v", err)
	}
	if string(nestedBytes) != "#!/bin/sh\necho ok\n" {
		t.Errorf("nested file = %q, want %q", string(nestedBytes), "#!/bin/sh\necho ok\n")
	}
	info, err := os.Stat(nestedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("expected executable bit on %s, got mode %v", nestedPath, info.Mode())
	}
	nestedLinkPath := filepath.Join(dlDir, "sub", "nested_link")
	gotTarget, err := os.Readlink(nestedLinkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", nestedLinkPath, err)
	}
	if gotTarget != "nested.sh" {
		t.Errorf("nested_link target = %q, want %q", gotTarget, "nested.sh")
	}
}

func TestFilterSecretsMissingErrors(t *testing.T) {
	names := []string{"A", "B"}
	kv := map[string]string{"A": "1", "B": "2"}
	if _, _, err := filterSecrets(names, kv, []string{"A", "MISSING"}); err == nil {
		t.Fatal("expected error for missing requested secret")
	}
	gotNames, gotKV, err := filterSecrets(names, kv, []string{"B"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(gotNames, []string{"B"}) || gotKV["B"] != "2" || len(gotKV) != 1 {
		t.Fatalf("unexpected filtered result: %v %v", gotNames, gotKV)
	}
}

func TestAuthConfigCLIOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth_method":"from-file","auth_token_file":"/tmp/tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := newFlagSet("test")
	cf := &clientFlags{}
	cf.register(fs)
	if err := fs.Parse([]string{"--server=grpc://localhost:1", "--auth-config=" + cfgPath, "--auth-method=from-cli"}); err != nil {
		t.Fatal(err)
	}
	if err := cf.applyAuthConfig(fs); err != nil {
		t.Fatal(err)
	}
	if cf.AuthMethod != "from-cli" {
		t.Errorf("AuthMethod = %q, want from-cli", cf.AuthMethod)
	}
	if cf.AuthTokenFile != "/tmp/tok" {
		t.Errorf("AuthTokenFile = %q, want /tmp/tok", cf.AuthTokenFile)
	}
}

func TestAuthConfigRejectsUnknownField(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "bad.json")
	if err := os.WriteFile(cfgPath, []byte(`{"unknown_field":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := newFlagSet("test")
	cf := &clientFlags{}
	cf.register(fs)
	if err := fs.Parse([]string{"--server=grpc://localhost:1", "--auth-config=" + cfgPath}); err != nil {
		t.Fatal(err)
	}
	if err := cf.applyAuthConfig(fs); err == nil {
		t.Fatal("expected error for unknown JSON field in --auth-config")
	}
}
