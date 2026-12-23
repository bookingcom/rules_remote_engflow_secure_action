package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// expandHome resolves a leading ~, ~/, $HOME, $HOME/, ${HOME}, or ${HOME}/
// in path to the user's home directory. Other paths are returned unchanged.
// Centralizing this in Go lets the Starlark wrapper pass flag values
// through verbatim instead of trying to tilde-expand inside a shell action
// where $HOME is typically stripped.
func expandHome(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var rest string
	switch {
	case path == "~":
	case strings.HasPrefix(path, "~/"):
		rest = path[2:]
	case path == "$HOME":
	case strings.HasPrefix(path, "$HOME/"):
		rest = path[len("$HOME/"):]
	case path == "${HOME}":
	case strings.HasPrefix(path, "${HOME}/"):
		rest = path[len("${HOME}/"):]
	default:
		return path, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory for %q: %w", path, err)
	}
	if rest == "" {
		return home, nil
	}
	return filepath.Join(home, rest), nil
}

// userHomeDir returns the user's home directory, preferring $HOME and
// falling back to the passwd database. The fallback matters when the tool
// runs inside a Bazel action, where $HOME is stripped from the env unless
// the caller added `--action_env=HOME` to their bazelrc.
func userHomeDir() (string, error) {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h, nil
	}
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("$HOME not set and passwd lookup failed: %w", err)
	}
	if u.HomeDir == "" {
		return "", fmt.Errorf("$HOME not set and passwd entry has no home directory")
	}
	return u.HomeDir, nil
}

// stringList is a flag.Value for repeatable string flags. Order of insertion
// is preserved so --input and --output paths stay stable across runs.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// kvFlag parses a KEY=VALUE string. Used for --env and --platform.
func kvFlag(spec string) (key, value string, err error) {
	i := strings.IndexByte(spec, '=')
	if i < 0 {
		return "", "", fmt.Errorf("expected KEY=VALUE, got %q", spec)
	}
	return spec[:i], spec[i+1:], nil
}

// splitSrcDst parses SRC[=DST] forms used by --input and --output. If no '='
// is present, dst defaults to src.
func splitSrcDst(spec string) (src, dst string, err error) {
	if i := strings.IndexByte(spec, '='); i >= 0 {
		src, dst = spec[:i], spec[i+1:]
	} else {
		src, dst = spec, spec
	}
	if src == "" || dst == "" {
		return "", "", fmt.Errorf("expected PATH or SRC=DST, got %q", spec)
	}
	return src, dst, nil
}

// splitDstDigest parses DST=HASH/SIZE used by --input-file-digest and
// --input-dir-digest to reference an existing CAS blob.
func splitDstDigest(spec string) (dst, hash string, size int64, err error) {
	i := strings.IndexByte(spec, '=')
	if i < 0 {
		return "", "", 0, fmt.Errorf("expected DST=HASH/SIZE, got %q", spec)
	}
	dst = spec[:i]
	hash, size, err = parseDigest(spec[i+1:])
	if err != nil {
		return "", "", 0, err
	}
	if dst == "" {
		return "", "", 0, fmt.Errorf("empty DST in %q", spec)
	}
	return dst, hash, size, nil
}

// parseDigest parses the HASH/SIZE form used for the `read` subcommand's
// positional argument and for the digest half of splitDstDigest.
func parseDigest(spec string) (hash string, size int64, err error) {
	i := strings.IndexByte(spec, '/')
	if i < 0 {
		return "", 0, fmt.Errorf("expected HASH/SIZE, got %q", spec)
	}
	hash = spec[:i]
	if _, scanErr := fmt.Sscanf(spec[i+1:], "%d", &size); scanErr != nil {
		return "", 0, fmt.Errorf("invalid size in %q: %w", spec, scanErr)
	}
	if hash == "" || size < 0 {
		return "", 0, fmt.Errorf("invalid HASH/SIZE value %q", spec)
	}
	return hash, size, nil
}

// clientFlags are the dial + auth options shared by every subcommand.
type clientFlags struct {
	Server        string
	Instance      string
	Insecure      bool
	TLSCA         string
	AuthTokenFile string
	AuthMethod    string
	AuthConfig       string
	CredentialHelper string
	HeaderFlag       stringList

	// CAS I/O performance tuning flags.
	Concurrency         int
	BatchThresholdBytes int64
	BatchMaxBytes       int64
	BatchMaxCount       int

	// AuthToken is populated by resolveAuth() from AuthTokenFile.
	AuthToken string
	// helperHeaders are populated by resolveAuth() from CredentialHelper.
	helperHeaders [][2]string
}

// authConfigFile is the JSON schema accepted by --auth-config.
// Fields map directly to the authentication/dial flags of this tool.
// Explicit CLI flags always override values loaded from --auth-config.
type authConfigFile struct {
	AuthTokenFile string   `json:"auth_token_file,omitempty"`
	AuthMethod    string   `json:"auth_method,omitempty"`
	TLSCA         string   `json:"tls_ca,omitempty"`
	Insecure      *bool    `json:"insecure,omitempty"`
	Headers       []string `json:"header,omitempty"`
}

func (c *clientFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.Server, "server", "", "Remote execution endpoint, e.g. grpcs://remote.example.com:443")
	fs.StringVar(&c.Instance, "instance", "", "REAPI instance_name (optional; many servers use \"default\")")
	fs.BoolVar(&c.Insecure, "insecure", false, "Use plaintext gRPC (no TLS)")
	fs.StringVar(&c.TLSCA, "tls-ca", "", "Path to a PEM-encoded CA bundle to trust (optional)")
	fs.StringVar(&c.AuthTokenFile, "auth-token-file", "", "Path to a file containing the EngFlow auth token to send as x-engflow-auth-token")
	fs.StringVar(&c.AuthMethod, "auth-method", "jwt-v0", "Value sent as the x-engflow-auth-method request metadata header")
	fs.StringVar(&c.AuthConfig, "auth-config", "", "Path to a JSON file containing authentication/dial flags (auth_token_file, auth_method, tls_ca, insecure, header)")
	fs.StringVar(&c.CredentialHelper, "credential-helper", "", "Path to a Bazel-compatible credential helper executable invoked with `get` and {\"uri\": ...} on stdin")
	fs.Var(&c.HeaderFlag, "header", "Extra gRPC metadata header to attach, NAME=VALUE (repeatable)")
	fs.IntVar(&c.Concurrency, "concurrency", defaultConcurrency, "Maximum concurrent CAS upload/download operations")
	fs.Int64Var(&c.BatchThresholdBytes, "batch-threshold-bytes", defaultBatchThresholdBytes, "Blobs smaller than this size use BatchReadBlobs/BatchUpdateBlobs instead of ByteStream (0 disables batching)")
	fs.Int64Var(&c.BatchMaxBytes, "batch-max-bytes", 0, "Maximum total payload bytes per BatchReadBlobs/BatchUpdateBlobs request (0 queries server capabilities, falling back to 4 MiB)")
	fs.IntVar(&c.BatchMaxCount, "batch-max-count", defaultBatchMaxCount, "Maximum number of blobs per BatchReadBlobs/BatchUpdateBlobs request")
}

// applyAuthConfig merges values from --auth-config into c for any flag that
// was not explicitly set on the command line. Call after fs.Parse and before
// resolveAuth.
func (c *clientFlags) applyAuthConfig(fs *flag.FlagSet) error {
	if c.AuthConfig == "" {
		return nil
	}
	expanded, err := expandHome(c.AuthConfig)
	if err != nil {
		return fmt.Errorf("--auth-config: %w", err)
	}
	c.AuthConfig = expanded
	data, err := os.ReadFile(c.AuthConfig)
	if err != nil {
		return fmt.Errorf("--auth-config: %w", err)
	}
	var cfg authConfigFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("--auth-config %s: %w", c.AuthConfig, err)
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	if !explicit["auth-token-file"] && cfg.AuthTokenFile != "" {
		c.AuthTokenFile = cfg.AuthTokenFile
	}
	if !explicit["auth-method"] && cfg.AuthMethod != "" {
		c.AuthMethod = cfg.AuthMethod
	}
	if !explicit["tls-ca"] && cfg.TLSCA != "" {
		c.TLSCA = cfg.TLSCA
	}
	if !explicit["insecure"] && cfg.Insecure != nil {
		c.Insecure = *cfg.Insecure
	}
	if !explicit["header"] && len(cfg.Headers) > 0 {
		c.HeaderFlag = append(c.HeaderFlag, cfg.Headers...)
	}
	return nil
}

// resolveAuth expands ~/ in AuthTokenFile and TLSCA (values may come from
// either CLI flags or --auth-config JSON, both of which can be home-relative)
// and reads AuthTokenFile into AuthToken. Call after fs.Parse.
func (c *clientFlags) resolveAuth() error {
	if c.AuthConfig != "" && c.CredentialHelper != "" {
		return fmt.Errorf("--auth-config and --credential-helper are mutually exclusive")
	}
	if c.TLSCA != "" {
		expanded, err := expandHome(c.TLSCA)
		if err != nil {
			return fmt.Errorf("--tls-ca: %w", err)
		}
		c.TLSCA = expanded
	}
	if c.CredentialHelper != "" {
		expanded, err := expandHome(c.CredentialHelper)
		if err != nil {
			return fmt.Errorf("--credential-helper: %w", err)
		}
		c.CredentialHelper = expanded
		headers, err := runCredentialHelper(c.CredentialHelper, c.Server)
		if err != nil {
			return fmt.Errorf("--credential-helper: %w", err)
		}
		c.helperHeaders = headers
	}
	if c.AuthTokenFile == "" {
		return nil
	}
	expanded, err := expandHome(c.AuthTokenFile)
	if err != nil {
		return fmt.Errorf("--auth-token-file: %w", err)
	}
	c.AuthTokenFile = expanded
	data, err := readFileTrimmed(c.AuthTokenFile)
	if err != nil {
		return fmt.Errorf("--auth-token-file: %w", err)
	}
	c.AuthToken = data
	return nil
}

// validate checks the invariants that are independent of the subcommand.
func (c *clientFlags) validate() error {
	if c.Server == "" {
		return &usageErr{msg: "--server is required"}
	}
	if c.Concurrency < 0 {
		return &usageErr{msg: "--concurrency must be >= 0"}
	}
	if c.BatchThresholdBytes < 0 {
		return &usageErr{msg: "--batch-threshold-bytes must be >= 0"}
	}
	if c.BatchMaxBytes < 0 {
		return &usageErr{msg: "--batch-max-bytes must be >= 0"}
	}
	if c.BatchMaxCount < 0 {
		return &usageErr{msg: "--batch-max-count must be >= 0"}
	}
	return nil
}

// extraHeaders returns parsed NAME=VALUE pairs from --header.
func (c *clientFlags) extraHeaders() ([][2]string, error) {
	out := make([][2]string, 0, len(c.HeaderFlag))
	for _, h := range c.HeaderFlag {
		k, v, err := kvFlag(h)
		if err != nil {
			return nil, fmt.Errorf("--header: %w", err)
		}
		out = append(out, [2]string{k, v})
	}
	return out, nil
}
