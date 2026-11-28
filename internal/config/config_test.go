// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

// isolate points HOME and the working directory at empty temporary directories.
func isolate(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("HOME-based configuration tests run on Unix-like systems")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	chdir(t, t.TempDir())
	return home
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDefaults(t *testing.T) {
	cfg := Defaults()
	if cfg.BlockSize != DefaultBlockSize || cfg.Checkpoint != DefaultCheckpoint {
		t.Fatalf("unexpected defaults %+v", cfg)
	}
}

func TestLoadDefaultsWhenMissing(t *testing.T) {
	isolate(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg != Defaults() {
		t.Fatalf("Load = %+v, want defaults", cfg)
	}
}

func TestLoadFromHome(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".nitroarchiverc"), `{"block_size": 1234, "aws_region": "eu-west-1", "s3_path_style": true}`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BlockSize != 1234 || cfg.Checkpoint != DefaultCheckpoint || cfg.AWSRegion != "eu-west-1" || !cfg.S3PathStyle {
		t.Fatalf("unexpected configuration %+v", cfg)
	}
}

func TestLoadSearchesWorkingDirectoryUpward(t *testing.T) {
	isolate(t)
	project := t.TempDir()
	writeFile(t, filepath.Join(project, ".nitroarchiverc"), `{"checkpoint": 777}`)
	nested := filepath.Join(project, "a", "b")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	chdir(t, nested)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Checkpoint != 777 || cfg.BlockSize != DefaultBlockSize {
		t.Fatalf("unexpected configuration %+v", cfg)
	}
}

func TestHomeConfigTakesPrecedence(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".nitroarchiverc"), `{"block_size": 111}`)
	project := t.TempDir()
	writeFile(t, filepath.Join(project, ".nitroarchiverc"), `{"block_size": 222}`)
	chdir(t, project)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BlockSize != 111 {
		t.Fatalf("BlockSize = %d, want 111", cfg.BlockSize)
	}
}

func TestLoadRejectsInvalidJSON(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".nitroarchiverc"), `{not json`)
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted invalid JSON")
	}
}

func TestSaveRoundTripAndPermissions(t *testing.T) {
	home := isolate(t)
	want := Config{BlockSize: 8 << 20, Checkpoint: 512 << 20, Key: "hex:00", AWSAccessKeyID: "id", AWSSecretAccessKey: "secret", AWSRegion: "gra", S3Endpoint: "https://s3.example.com", S3PathStyle: true}
	if err := Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(filepath.Join(home, ".nitroarchiverc"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("configuration permissions = %o, want 600", perm)
	}
	if _, err := os.Stat(filepath.Join(home, ".nitroarchiverc.tmp")); !os.IsNotExist(err) {
		t.Fatal("temporary file was left behind")
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
}
