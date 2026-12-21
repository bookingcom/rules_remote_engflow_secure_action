package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"sort"
	"strings"

	secretv1 "github.com/bookingcom/rules_remote_engflow_secure_action/third_party/engflow/secret/v1"
	engflowtype "github.com/bookingcom/rules_remote_engflow_secure_action/third_party/engflow/type"
	"google.golang.org/protobuf/proto"
)

// The EngFlow user-secrets flow (engflow.secret.v1.UserSecrets):
//
//  1. Serialize the per-run secrets into a plaintext blob.
//  2. Generate a 256-bit key and a 96-bit nonce, encrypt the blob with
//     AES-256-GCM. The server contract on this ruleset is: the ciphertext
//     stored in the CAS is the 12-byte nonce followed by the GCM output
//     (ciphertext || tag).
//  3. Upload the ciphertext to the CAS; record its digest.
//  4. Build a UserSecrets proto {digest, algorithm="aes-256-gcm", key} and
//     ship it as the `x-engflow-user-secrets-bin` gRPC metadata header on
//     the Execute RPC — see client.execute() for the attachment.
//
// Note on the plaintext format: EngFlow's public proto does not define the
// plaintext encoding. This client writes NUL-terminated `NAME=VALUE` entries
// (UTF-8) — the server surfaces them as action env vars, and rejects a
// trailing byte that isn't NUL ("user secret plaintext not NUL-terminated").
// NUL as the separator lets values carry newlines unchanged, which `\n`
// couldn't. If a given EngFlow server expects a different format (e.g. a
// protobuf map or JSON), edit marshalUserSecretsPlaintext — it is the only
// place that needs to change.

// readSecretsFile reads a JSON object mapping secret name to secret value
// from disk. Returned names are sorted for stable output and a stable
// plaintext encoding (so the ciphertext digest is deterministic given the
// key+nonce).
func readSecretsFile(path string) ([]string, map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var kv map[string]string
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&kv); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w (expected {\"NAME\":\"VALUE\",...})", path, err)
	}
	for name, val := range kv {
		if name == "" {
			return nil, nil, fmt.Errorf("parse %s: empty secret name", path)
		}
		if val == "" {
			return nil, nil, fmt.Errorf("parse %s: secret %q has empty value", path, name)
		}
	}
	names := make([]string, 0, len(kv))
	for n := range kv {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, kv, nil
}

// marshalUserSecretsPlaintext serializes the name/value map into the blob
// the server will decrypt and parse. Uses NUL-terminated NAME=VALUE entries;
// see the file-level doc for the format caveat.
func marshalUserSecretsPlaintext(names []string, kv map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	for _, n := range names {
		v := kv[n]
		// NUL is the entry terminator — a value containing it would split
		// into two entries and silently corrupt the stream. Names with '='
		// would make the server split the pair at the wrong byte.
		if bytes.ContainsRune([]byte(v), 0) {
			return nil, fmt.Errorf("secret %q contains NUL; the plaintext format uses NUL as the entry terminator and cannot encode it (see secrets.go)", n)
		}
		if bytes.ContainsRune([]byte(n), '=') {
			return nil, fmt.Errorf("secret name %q contains '='; the plaintext format uses '=' to split NAME from VALUE (see secrets.go)", n)
		}
		buf.WriteString(n)
		buf.WriteByte('=')
		buf.WriteString(v)
		buf.WriteByte(0)
	}
	return buf.Bytes(), nil
}

// filterSecrets narrows (names, kv) to only the entries listed in requested.
// When requested is empty, all entries are returned unchanged. Returns an
// error if any requested secret name is absent from the store.
func filterSecrets(names []string, kv map[string]string, requested []string) ([]string, map[string]string, error) {
	if len(requested) == 0 {
		return names, kv, nil
	}
	filtered := make(map[string]string, len(requested))
	for _, name := range requested {
		val, ok := kv[name]
		if !ok {
			return nil, nil, fmt.Errorf("requested user secret %q not found in secrets file", name)
		}
		filtered[name] = val
	}
	outNames := make([]string, 0, len(filtered))
	for n := range filtered {
		outNames = append(outNames, n)
	}
	sort.Strings(outNames)
	return outNames, filtered, nil
}

// buildUserSecretsHeader wraps a secrets file into a UserSecrets envelope
// ready for attachment as `x-engflow-user-secrets-bin` metadata on an
// Execute call. It uploads the ciphertext to the CAS as a side effect.
// Returns the marshaled proto message bytes (raw proto bytes, since
// metadata ending in `-bin` carries binary values).
//
// If requestedNames is non-empty, only those secrets are included in the
// envelope and missing names are reported as an error.
func (c *Client) buildUserSecretsHeader(ctx context.Context, path string, requestedNames []string) ([]byte, []string, error) {
	names, kv, err := readSecretsFile(path)
	if err != nil {
		return nil, nil, err
	}
	names, kv, err = filterSecrets(names, kv, requestedNames)
	if err != nil {
		return nil, nil, err
	}
	return c.encryptUserSecretsHeader(ctx, names, kv)
}

// secretCommandEnv returns the environment for local secret-resolution
// commands. Bazel invokes engflow_run_with_user_secrets with `exec env -`,
// stripping standard variables like HOME, USER, LOGNAME, PATH, TMPDIR, and
// SHELL. Any of those that are missing or empty are reconstructed from the
// passwd database and standard Linux defaults without overriding values that
// are already set.
func secretCommandEnv() []string {
	env := os.Environ()
	has := make(map[string]bool, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && v != "" {
			has[k] = true
		}
	}
	setDefault := func(k, v string) {
		if !has[k] && v != "" {
			env = append(env, k+"="+v)
			has[k] = true
		}
	}
	if u, err := user.Current(); err == nil {
		setDefault("HOME", u.HomeDir)
		setDefault("USER", u.Username)
		setDefault("LOGNAME", u.Username)
	}
	if !has["HOME"] {
		if h, err := userHomeDir(); err == nil {
			setDefault("HOME", h)
		}
	}
	setDefault("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	setDefault("TMPDIR", "/tmp")
	setDefault("SHELL", "/bin/sh")
	return env
}

// resolveSecretCommands executes each command in kv (via `sh -c`, falling
// back to `/bin/sh` when `sh` is not in $PATH, e.g. under Bazel's `env -`)
// and returns a new map containing the trimmed stdout of each command.
// Trailing CR/LF characters are stripped. If a command fails or produces an
// empty value, an error is returned without leaking stdout.
func resolveSecretCommands(ctx context.Context, names []string, kv map[string]string) (map[string]string, error) {
	sh := "/bin/sh"
	if found, err := exec.LookPath("sh"); err == nil {
		sh = found
	}
	cmdEnv := secretCommandEnv()
	resolved := make(map[string]string, len(names))
	for _, name := range names {
		cmdStr := kv[name]
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, sh, "-c", cmdStr)
		cmd.Env = cmdEnv
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			errMsg := strings.TrimSpace(stderr.String())
			if errMsg != "" {
				return nil, fmt.Errorf("resolve secret %q: %w: %s", name, err, errMsg)
			}
			return nil, fmt.Errorf("resolve secret %q: %w", name, err)
		}
		val := strings.TrimRight(stdout.String(), "\r\n")
		if val == "" {
			return nil, fmt.Errorf("resolve secret %q: command produced empty output", name)
		}
		resolved[name] = val
	}
	return resolved, nil
}

// buildUserSecretsCmdHeader reads a JSON mapping of secret name to local shell
// command, filters to requestedNames (before executing any commands), runs each
// selected command inside this process, and wraps the resolved values into a
// UserSecrets envelope uploaded to CAS.
func (c *Client) buildUserSecretsCmdHeader(ctx context.Context, path string, requestedNames []string) ([]byte, []string, error) {
	names, cmdKV, err := readSecretsFile(path)
	if err != nil {
		return nil, nil, err
	}
	names, cmdKV, err = filterSecrets(names, cmdKV, requestedNames)
	if err != nil {
		return nil, nil, err
	}
	kv, err := resolveSecretCommands(ctx, names, cmdKV)
	if err != nil {
		return nil, nil, err
	}
	return c.encryptUserSecretsHeader(ctx, names, kv)
}

func (c *Client) encryptUserSecretsHeader(ctx context.Context, names []string, kv map[string]string) ([]byte, []string, error) {
	plaintext, err := marshalUserSecretsPlaintext(names, kv)
	if err != nil {
		return nil, nil, err
	}

	// AES-256-GCM. Key: 32 bytes random; Nonce: 12 bytes random (GCM
	// standard). Wire format: nonce || Seal(nonce, plaintext).
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, nil, fmt.Errorf("generate AES key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, fmt.Errorf("init AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, fmt.Errorf("init GCM: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("generate nonce: %w", err)
	}
	// Prepend the nonce to the ciphertext per the file-level doc; Seal
	// returns ciphertext||tag, so the final blob is nonce||ct||tag.
	blob := gcm.Seal(nonce, nonce, plaintext, nil)

	// Zero out the plaintext best-effort now that it's encrypted; nothing
	// else holds a reference after this returns.
	for i := range plaintext {
		plaintext[i] = 0
	}

	ctD, err := c.uploadBlob(ctx, blob)
	if err != nil {
		return nil, nil, fmt.Errorf("upload user-secrets ciphertext: %w", err)
	}

	rawHash, err := hex.DecodeString(ctD.Hash)
	if err != nil {
		return nil, nil, fmt.Errorf("digest hash is not hex: %w", err)
	}

	envelope := &secretv1.UserSecrets{
		CiphertextDigest: &engflowtype.CompactDigest{
			Hash:      rawHash,
			SizeBytes: uint64(ctD.Size),
		},
		Algorithm: "aes-256-gcm",
		Key:       key,
	}
	out, err := proto.Marshal(envelope)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal UserSecrets: %w", err)
	}
	return out, names, nil
}
