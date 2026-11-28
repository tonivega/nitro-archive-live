//go:build linux || darwin

// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/nar"
	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type callStats struct {
	getattr atomic.Uint64
	open    atomic.Uint64
	read    atomic.Uint64
	bytes   atomic.Uint64
	errors  atomic.Uint64
}

type root struct { fs.Inode; archive *nar.Reader; stats *callStats }
type archiveFile struct { fs.Inode; archive *nar.Reader; stats *callStats }

func (r *root) OnAdd(ctx context.Context) {
	child := r.NewPersistentInode(ctx, &archiveFile{archive: r.archive, stats: r.stats}, fs.StableAttr{Mode: syscall.S_IFREG, Ino: 2})
	r.AddChild("data", child, false)
}
func (f *archiveFile) Getattr(ctx context.Context, handle fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	f.stats.getattr.Add(1)
	out.Mode = syscall.S_IFREG | 0444
	out.Size = uint64(f.archive.Size())
	return 0
}
func (f *archiveFile) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	f.stats.open.Add(1)
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 { f.stats.errors.Add(1); return nil, 0, syscall.EROFS }
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}
func (f *archiveFile) Read(ctx context.Context, handle fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	f.stats.read.Add(1)
	n, err := f.archive.ReadAt(dest, off)
	f.stats.bytes.Add(uint64(n))
	if err != nil && err != io.EOF { f.stats.errors.Add(1); return nil, syscall.EIO }
	return fuse.ReadResultData(dest[:n]), 0
}

const unmountTimeout = 5 * time.Second

func Run(archive *nar.Reader, mountPoint string) error {
	return RunWithLogger(archive, mountPoint, nil)
}

func RunWithLogger(archive *nar.Reader, mountPoint string, logger func(string, ...any)) error {
	stats := &callStats{}
	server, err := fs.Mount(mountPoint, &root{archive: archive, stats: stats}, &fs.Options{MountOptions: fuse.MountOptions{
		AllowOther: true,
		Options:    []string{"ro"},
		Name:       "nitro-archive-live",
		FsName:     "nitro-archive-live",
	}})
	if err != nil { return err }

	stopStats := make(chan struct{})
	if logger != nil {
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					r := archive.Stats()
					logger("FUSE stats: getattr=%d open=%d read=%d bytes=%d errors=%d archive_reads=%d block_loads=%d cache_hits=%d", stats.getattr.Load(), stats.open.Load(), stats.read.Load(), stats.bytes.Load(), stats.errors.Load(), r.ReadCalls, r.BlockLoads, r.CacheHits)
				case <-stopStats:
					return
				}
			}
		}()
	}
	defer func() {
		close(stopStats)
		if logger != nil {
			r := archive.Stats()
			logger("FUSE final stats: getattr=%d open=%d read=%d bytes=%d errors=%d archive_reads=%d block_loads=%d cache_hits=%d", stats.getattr.Load(), stats.open.Load(), stats.read.Load(), stats.bytes.Load(), stats.errors.Load(), r.ReadCalls, r.BlockLoads, r.CacheHits)
		}
	}()

	stopped := make(chan struct{})
	go func() {
		server.Wait()
		close(stopped)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	select {
	case <-stopped:
		return nil
	case <-signals:
	}

	graceful := make(chan error, 1)
	go func() { graceful <- server.Unmount() }()
	timer := time.NewTimer(unmountTimeout)
	defer timer.Stop()

	var gracefulErr error
	select {
	case <-stopped:
		return nil
	case gracefulErr = <-graceful:
		if gracefulErr == nil {
			select {
			case <-stopped:
				return nil
			case <-timer.C:
			}
		}
	case <-timer.C:
	}

	forceErr := forceUnmount(mountPoint)
	if forceErr != nil {
		if gracefulErr != nil {
			return errors.Join(fmt.Errorf("graceful unmount: %w", gracefulErr), fmt.Errorf("forced unmount: %w", forceErr))
		}
		return fmt.Errorf("forced unmount: %w", forceErr)
	}

	select {
	case <-stopped:
		return nil
	case <-time.After(unmountTimeout):
		return errors.New("FUSE server did not stop after forced unmount")
	}
}

func forceUnmount(mountPoint string) error {
	commands := []struct {
		name string
		args []string
	}{
		{name: "fusermount3", args: []string{"-uz", mountPoint}},
		{name: "fusermount", args: []string{"-uz", mountPoint}},
		{name: "umount", args: []string{"-f", mountPoint}},
		{name: "umount", args: []string{"-l", mountPoint}},
	}
	var attempts []error
	for _, command := range commands {
		path, err := exec.LookPath(command.name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), unmountTimeout)
		err = exec.CommandContext(ctx, path, command.args...).Run()
		cancel()
		if err == nil {
			return nil
		}
		attempts = append(attempts, fmt.Errorf("%s: %w", command.name, err))
	}
	if len(attempts) == 0 {
		return errors.New("no fusermount or umount command is available")
	}
	return errors.Join(attempts...)
}
