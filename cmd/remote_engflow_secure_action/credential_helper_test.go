package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunCredentialHelper(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.sh")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" != "get" ]; then
    echo "unexpected arg: ${1:-}" >&2
    exit 1
fi
INPUT="$(cat)"
case "$INPUT" in
    *'"uri":"grpcs://example.com:443"'*) ;;
    *) echo "unexpected stdin: $INPUT" >&2; exit 1 ;;
esac
cat <<'EOF'
{"headers":{"x-engflow-auth-token":["tok-123"],"x-engflow-auth-method":["jwt-v0"],"x-multi":["a","b"]}}
EOF
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := runCredentialHelper(helper, "grpcs://example.com:443")
	if err != nil {
		t.Fatalf("runCredentialHelper failed: %v", err)
	}
	want := [][2]string{
		{"x-engflow-auth-method", "jwt-v0"},
		{"x-engflow-auth-token", "tok-123"},
		{"x-multi", "a"},
		{"x-multi", "b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRunCredentialHelperInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "bad.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho not-json\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := runCredentialHelper(helper, "grpcs://example.com:443"); err == nil {
		t.Fatal("expected error for invalid JSON output")
	}
}

func TestRunCredentialHelperNonZeroExit(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "fail.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho boom >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := runCredentialHelper(helper, "grpcs://example.com:443"); err == nil {
		t.Fatal("expected error for non-zero exit")
	}
}
