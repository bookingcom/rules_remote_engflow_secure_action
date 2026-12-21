package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadInputDigestsFile(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "inputs.tsv")
	content := "" +
		"abc/12\t_main/data.txt\n" +
		"\n" +
		"def/34\t_main/tool\t# executable\n" +
		"ghi/56\t_main/pkg\t# directory\n" +
		"target/path\t_main/link\t# symlink\n" +
		"jkl/78\t_main/other.txt\t# regular file\n"
	if err := os.WriteFile(manifest, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	files, execFiles, dirs, symlinks, err := readInputDigestsFile(manifest)
	if err != nil {
		t.Fatalf("readInputDigestsFile returned unexpected error: %v", err)
	}

	wantFiles := []string{"_main/data.txt=abc/12", "_main/other.txt=jkl/78"}
	wantExecFiles := []string{"_main/tool=def/34"}
	wantDirs := []string{"_main/pkg=ghi/56"}
	wantSymlinks := []string{"_main/link=target/path"}

	if !reflect.DeepEqual(files, wantFiles) {
		t.Errorf("files = %v, want %v", files, wantFiles)
	}
	if !reflect.DeepEqual(execFiles, wantExecFiles) {
		t.Errorf("execFiles = %v, want %v", execFiles, wantExecFiles)
	}
	if !reflect.DeepEqual(dirs, wantDirs) {
		t.Errorf("dirs = %v, want %v", dirs, wantDirs)
	}
	if !reflect.DeepEqual(symlinks, wantSymlinks) {
		t.Errorf("symlinks = %v, want %v", symlinks, wantSymlinks)
	}
}

func TestReadInputDigestsFileMissing(t *testing.T) {
	_, _, _, _, err := readInputDigestsFile(filepath.Join(t.TempDir(), "missing.tsv"))
	if err == nil {
		t.Fatal("expected error for missing manifest file")
	}
}

func TestReadInputDigestsFileMalformed(t *testing.T) {
	manifest := filepath.Join(t.TempDir(), "bad.tsv")
	if err := os.WriteFile(manifest, []byte("abc/12\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err := readInputDigestsFile(manifest)
	if err == nil {
		t.Fatal("expected error for malformed manifest line without action path")
	}
}
