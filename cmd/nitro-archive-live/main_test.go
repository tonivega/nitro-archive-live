// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package main

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseKeyEmpty(t *testing.T) {
	key, err := parseKey("   ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if key != nil {
		t.Fatalf("expected no key, got %d bytes", len(key))
	}
}

func TestParseKeyHex(t *testing.T) {
	for _, text := range []string{strings.Repeat("ab", 32), "hex:" + strings.Repeat("ab", 32)} {
		key, err := parseKey(text)
		if err != nil {
			t.Fatalf("parseKey(%q): %v", text, err)
		}
		if len(key) != 32 {
			t.Fatalf("parseKey(%q) returned %d bytes, want 32", text, len(key))
		}
	}
}

func TestParseKeyBase64(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	for _, text := range []string{encoded, "base64:" + encoded} {
		key, err := parseKey(text)
		if err != nil {
			t.Fatalf("parseKey(%q): %v", text, err)
		}
		if !bytes.Equal(key, raw) {
			t.Fatalf("parseKey(%q) returned unexpected bytes", text)
		}
	}
}

func TestParseKeyInvalid(t *testing.T) {
	for _, text := range []string{"not-a-key", "hex:00", strings.Repeat("ab", 16)} {
		if _, err := parseKey(text); err == nil {
			t.Fatalf("parseKey(%q) accepted an invalid key", text)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		0:           "0B",
		512:         "512B",
		1024:        "1.00KiB",
		1536:        "1.50KiB",
		1 << 20:     "1.00MiB",
		3 << 30:     "3.00GiB",
	}
	for input, want := range cases {
		if got := formatBytes(input); got != want {
			t.Fatalf("formatBytes(%d) = %q, want %q", input, got, want)
		}
	}
}

func TestSafeCompressionUploadEstimate(t *testing.T) {
	if got := safeCompressionUploadEstimate(-1); got != 0 {
		t.Fatalf("unknown input size should produce 0, got %d", got)
	}
	if got, want := safeCompressionUploadEstimate(1<<20), int64(1<<20)*2+(64<<20); got != want {
		t.Fatalf("safeCompressionUploadEstimate(1MiB) = %d, want %d", got, want)
	}
}

func TestAttributionBanner(t *testing.T) {
	var buf bytes.Buffer
	printAttribution(&buf)
	banner := buf.String()
	for _, want := range []string{programVersion, projectURL, contactAddress} {
		if !strings.Contains(banner, want) {
			t.Fatalf("banner %q does not contain %q", banner, want)
		}
	}
}
