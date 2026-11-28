// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSampleInputMapAndETA(t *testing.T) {
	size := 10 << 20
	data := make([]byte, size)
	for i := size / 2; i < size; i++ {
		data[i] = byte(i%251 + 1)
	}
	m, err := sampleInput(bytes.NewReader(data), int64(size))
	if err != nil {
		t.Fatalf("sampleInput: %v", err)
	}
	want := strings.Repeat(".", 25) + strings.Repeat("#", 25)
	if got := m.mapString(); got != want {
		t.Fatalf("map = %q, want %q", got, want)
	}
	if z := m.zeroBytes(); z != int64(size/2) {
		t.Fatalf("zeroBytes = %d, want %d", z, size/2)
	}
	eta, ok := m.estimateRemaining(int64(size/2), time.Second)
	if !ok {
		t.Fatal("no estimate")
	}
	if eta < 9*time.Second || eta > 11*time.Second {
		t.Fatalf("eta = %s, want about 10s", eta)
	}
	if len(m.describe()) == 0 {
		t.Fatal("empty description")
	}
}

func TestSampleInputRejectsStreams(t *testing.T) {
	if _, err := sampleInput(&bytes.Buffer{}, 100); err == nil {
		t.Fatal("a non-random-access reader was sampled")
	}
	if _, err := sampleInput(bytes.NewReader(nil), 0); err == nil {
		t.Fatal("an empty input was sampled")
	}
}

func TestSampleInputSmall(t *testing.T) {
	m, err := sampleInput(bytes.NewReader([]byte{0, 1, 0}), 3)
	if err != nil {
		t.Fatalf("sampleInput: %v", err)
	}
	if got := m.mapString(); got != ".#." {
		t.Fatalf("map = %q", got)
	}
}
