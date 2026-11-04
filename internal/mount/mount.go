package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"archive-remote.nitrobutton.com/nitroarchive/internal/nar"
	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type root struct { fs.Inode; archive *nar.Reader }
type archiveFile struct { fs.Inode; archive *nar.Reader }

func (r *root) OnAdd(ctx context.Context) {
	child := r.NewPersistentInode(ctx, &archiveFile{archive: r.archive}, fs.StableAttr{Mode: syscall.S_IFREG, Ino: 2})
	r.AddChild("data", child, false)
}
func (f *archiveFile) Getattr(ctx context.Context, handle fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444
	out.Size = uint64(f.archive.Size())
	return 0
}
func (f *archiveFile) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 { return nil, 0, syscall.EROFS }
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}
func (f *archiveFile) Read(ctx context.Context, handle fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	n, err := f.archive.ReadAt(dest, off)
	if err != nil && err != io.EOF { return nil, syscall.EIO }
	return fuse.ReadResultData(dest[:n]), 0
}

const unmountTimeout = 5 * time.Second

func Run(archive *nar.Reader, mountPoint string) error {
	server, err := fs.Mount(mountPoint, &root{archive: archive}, &fs.Options{MountOptions: fuse.MountOptions{
		AllowOther: true,
		Options:    []string{"ro"},
		Name:       "nitroarchive",
		FsName:     "nitrobutton-archive-remote",
	}})
	if err != nil { return err }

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
