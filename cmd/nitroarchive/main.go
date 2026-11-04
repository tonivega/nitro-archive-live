package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"archive-remote.nitrobutton.com/nitroarchive/internal/mount"
	"archive-remote.nitrobutton.com/nitroarchive/internal/nar"
	"archive-remote.nitrobutton.com/nitroarchive/internal/remote"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nitroarchive:", err)
		os.Exit(1)
	}
}

func run() error {
	var compress, decompress, fuseMode bool
	var input, output, keyText string
	var blockSize, checkpoint int64
	flag.BoolVar(&compress, "c", false, "compress")
	flag.BoolVar(&decompress, "d", false, "decompress")
	flag.BoolVar(&fuseMode, "fuse", false, "mount an archive")
	flag.StringVar(&input, "i", "-", "input file, or - for stdin")
	flag.StringVar(&output, "o", "-", "output file, or - for stdout")
	flag.StringVar(&keyText, "key", "", "AES-256 key in hex or base64 (prefer NITROARCHIVE_KEY)")
	flag.Int64Var(&blockSize, "block-size", 4<<20, "uncompressed bytes per independently seekable block")
	flag.Int64Var(&checkpoint, "checkpoint", 250<<20, "uncompressed bytes between index snapshots")
	flag.Parse()
	if keyText == "" { keyText = os.Getenv("NITROARCHIVE_KEY") }
	key, err := parseKey(keyText)
	if err != nil { return err }
	if fuseMode {
		if compress || decompress { return errors.New("--fuse cannot be combined with -c or -d") }
		if flag.NArg() != 2 { return errors.New("usage: nitroarchive --fuse SOURCE MOUNT_POINT") }
		source, err := remote.Open(context.Background(), flag.Arg(0))
		if err != nil { return err }
		defer source.Close()
		archive, err := nar.Open(source, source.Size(), key)
		if err != nil { return err }
		defer archive.Close()
		return mount.Run(archive, flag.Arg(1))
	}
	if compress == decompress { return errors.New("select exactly one of -c or -d") }
	if blockSize <= 0 || blockSize > int64(^uint32(0)) { return errors.New("invalid --block-size") }
	if checkpoint <= 0 { return errors.New("invalid --checkpoint") }
	in, closeIn, err := openInput(input)
	if err != nil { return err }
	defer closeIn()
	out, closeOut, err := openOutput(output)
	if err != nil { return err }
	ok := false
	defer func() { if !ok { closeOut() } }()
	if compress {
		w, err := nar.NewWriter(out, nar.Options{BlockSize: int(blockSize), CheckpointInterval: checkpoint, Key: key})
		if err != nil { return err }
		if _, err = w.Copy(in); err == nil { err = w.Close() }
		if err != nil { return err }
	} else if err = nar.Decode(in, out, key); err != nil { return err }
	if err = closeOut(); err != nil { return err }
	ok = true
	return nil
}

func parseKey(text string) ([]byte, error) {
	text = strings.TrimSpace(text)
	if text == "" { return nil, nil }
	if strings.HasPrefix(text, "hex:") { text = text[4:] }
	if b, err := hex.DecodeString(text); err == nil && len(b) == 32 { return b, nil }
	if strings.HasPrefix(text, "base64:") { text = text[7:] }
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) != 32 { return nil, errors.New("key must encode exactly 32 bytes as hex or base64") }
	return b, nil
}

func openInput(name string) (io.Reader, func() error, error) {
	if name == "-" { return os.Stdin, func() error { return nil }, nil }
	f, err := os.Open(name)
	if err != nil { return nil, nil, err }
	return f, f.Close, nil
}
func openOutput(name string) (io.Writer, func() error, error) {
	if name == "-" { return os.Stdout, func() error { return nil }, nil }
	f, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil { return nil, nil, err }
	return f, f.Close, nil
}
