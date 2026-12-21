package main

import (
	"context"
	"strings"
	"testing"
)

func TestResolveSecretCommandsSuccess(t *testing.T) {
	ctx := context.Background()
	names := []string{"MULTI", "SIMPLE"}
	cmdKV := map[string]string{
		"SIMPLE": "printf 'hello-secret\\n'",
		"MULTI":  "printf 'line1\\nline2\\r\\n'",
	}
	got, err := resolveSecretCommands(ctx, names, cmdKV)
	if err != nil {
		t.Fatalf("resolveSecretCommands returned unexpected error: %v", err)
	}
	if got["SIMPLE"] != "hello-secret" {
		t.Errorf("SIMPLE = %q, want %q", got["SIMPLE"], "hello-secret")
	}
	if got["MULTI"] != "line1\nline2" {
		t.Errorf("MULTI = %q, want %q", got["MULTI"], "line1\nline2")
	}
}

func TestResolveSecretCommandsFailure(t *testing.T) {
	ctx := context.Background()
	names := []string{"BAD"}
	cmdKV := map[string]string{
		"BAD": "echo 'boom' >&2; exit 42",
	}
	_, err := resolveSecretCommands(ctx, names, cmdKV)
	if err == nil {
		t.Fatal("expected error for failing command, got nil")
	}
	if !strings.Contains(err.Error(), "BAD") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("error %q should mention secret name and stderr", err.Error())
	}
}

func TestResolveSecretCommandsEmptyOutput(t *testing.T) {
	ctx := context.Background()
	names := []string{"EMPTY"}
	cmdKV := map[string]string{
		"EMPTY": "printf '\\n'",
	}
	_, err := resolveSecretCommands(ctx, names, cmdKV)
	if err == nil {
		t.Fatal("expected error for empty output, got nil")
	}
	if !strings.Contains(err.Error(), "empty output") {
		t.Errorf("error %q should mention empty output", err.Error())
	}
}

func TestResolveSecretCommandsEmptyPath(t *testing.T) {
	t.Setenv("PATH", "")
	ctx := context.Background()
	names := []string{"TOKEN"}
	cmdKV := map[string]string{
		"TOKEN": "echo fallback-ok",
	}
	got, err := resolveSecretCommands(ctx, names, cmdKV)
	if err != nil {
		t.Fatalf("resolveSecretCommands failed with empty PATH: %v", err)
	}
	if got["TOKEN"] != "fallback-ok" {
		t.Errorf("TOKEN = %q, want %q", got["TOKEN"], "fallback-ok")
	}
}

func TestResolveSecretCommandsReconstructsEnv(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USER", "")
	t.Setenv("LOGNAME", "")
	t.Setenv("PATH", "")
	t.Setenv("TMPDIR", "")
	t.Setenv("SHELL", "")
	ctx := context.Background()
	cmdKV := map[string]string{
		"CHECK": `printf '%s|%s|%s|%s|%s|%s' "$HOME" "$USER" "$LOGNAME" "$PATH" "$TMPDIR" "$SHELL"`,
	}
	got, err := resolveSecretCommands(ctx, []string{"CHECK"}, cmdKV)
	if err != nil {
		t.Fatalf("resolveSecretCommands failed: %v", err)
	}
	parts := strings.Split(got["CHECK"], "|")
	if len(parts) != 6 {
		t.Fatalf("expected 6 env parts, got %q", got["CHECK"])
	}
	labels := []string{"HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "SHELL"}
	for i, p := range parts {
		if p == "" {
			t.Errorf("%s was empty in reconstructed env", labels[i])
		}
	}
}

func TestResolveSecretCommandsRespectsFilterOrder(t *testing.T) {
	ctx := context.Background()
	allNames := []string{"KEEP", "SKIP"}
	allKV := map[string]string{
		"KEEP": "echo ok",
		"SKIP": "exit 1",
	}
	names, kv, err := filterSecrets(allNames, allKV, []string{"KEEP"})
	if err != nil {
		t.Fatalf("filterSecrets failed: %v", err)
	}
	got, err := resolveSecretCommands(ctx, names, kv)
	if err != nil {
		t.Fatalf("resolveSecretCommands should not run skipped command, got error: %v", err)
	}
	if len(got) != 1 || got["KEEP"] != "ok" {
		t.Errorf("got %v, want map[KEEP:ok]", got)
	}
}
