// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package remote

import (
	"strings"
	"testing"
)

func TestChoosePartSizeUnknownSize(t *testing.T) {
	size, determined := choosePartSize(0, 0)
	if determined {
		t.Fatal("an unknown object size must not produce a determined part size")
	}
	if size != DefaultUnknownPartSize {
		t.Fatalf("part size = %d, want %d", size, DefaultUnknownPartSize)
	}
}

func TestChoosePartSizeFromExpectedSize(t *testing.T) {
	expected := int64(100) << 30
	size, determined := choosePartSize(expected, 0)
	if !determined {
		t.Fatal("a known object size must produce a determined part size")
	}
	if size < MinimumPartSize || size > MaximumPartSize {
		t.Fatalf("part size %d is outside the allowed range", size)
	}
	if (expected+size-1)/size > maxParts {
		t.Fatalf("part size %d would exceed the %d part limit", size, maxParts)
	}
}

func TestChoosePartSizeRequested(t *testing.T) {
	size, determined := choosePartSize(0, 16<<20)
	if !determined || size != 16<<20 {
		t.Fatalf("requested part size not honored: size=%d determined=%v", size, determined)
	}
	if size, _ := choosePartSize(0, 1024); size != MinimumPartSize {
		t.Fatalf("small requested part size = %d, want %d", size, MinimumPartSize)
	}
	if size, _ := choosePartSize(0, MaximumPartSize*4); size != MaximumPartSize {
		t.Fatalf("large requested part size = %d, want %d", size, MaximumPartSize)
	}
}

func TestFormatSize(t *testing.T) {
	if got := formatSize(1 << 30); got != "1 GiB" {
		t.Fatalf("formatSize(1GiB) = %q", got)
	}
	if got := formatSize(16 << 20); got != "16 MiB" {
		t.Fatalf("formatSize(16MiB) = %q", got)
	}
	if got := formatSize(1024); !strings.Contains(got, "bytes") {
		t.Fatalf("formatSize(1024) = %q", got)
	}
}

func TestParseS3URL(t *testing.T) {
	bucket, key, err := parseS3URL("s3://bucket/path/object.nar")
	if err != nil {
		t.Fatalf("parseS3URL: %v", err)
	}
	if bucket != "bucket" || key != "path/object.nar" {
		t.Fatalf("parseS3URL returned bucket=%q key=%q", bucket, key)
	}
	if _, _, err := parseS3URL("s3://bucket"); err == nil {
		t.Fatal("an S3 URL without a key must be rejected")
	}
	if _, _, err := parseS3URL("https://example.com/object"); err == nil {
		t.Fatal("a non-S3 URL must be rejected")
	}
}
