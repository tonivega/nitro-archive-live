package mount

import (
	"context"
	"io"
	"syscall"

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

func Run(archive *nar.Reader, mountPoint string) error {
	server, err := fs.Mount(mountPoint, &root{archive: archive}, &fs.Options{MountOptions: fuse.MountOptions{Options: []string{"ro"}, Name: "nitroarchive", FsName: "nitrobutton-archive-remote"}})
	if err != nil { return err }
	server.Wait()
	return nil
}
