package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	fusefs "github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

// The tree is immutable for the lifetime of the mount. Use separate FUSE
// inodes so forgetting and re-looking up a path never reuses a live inode.
type mountItem struct {
	children map[string]*mountItem
	entry    fs.Entry
}
type mountNode struct {
	fusefs.Inode
	item *mountItem
	view *fs.Superblock
}

func mountTree(sb *fs.Superblock) (*mountNode, error) {
	root := &mountItem{}
	for name, versions := range sb.Entries {
		parent := root
		for _, part := range strings.Split(name, "/") {
			if parent.entry != nil {
				return nil, fmt.Errorf("file and directory conflict at %q", name)
			}
			if parent.children == nil {
				parent.children = make(map[string]*mountItem)
			}
			if parent.children[part] == nil {
				parent.children[part] = &mountItem{}
			}
			parent = parent.children[part]
		}
		if len(parent.children) != 0 {
			return nil, fmt.Errorf("file and directory conflict at %q", name)
		}
		_, parent.entry = versions.Latest()
	}
	return &mountNode{item: root, view: sb}, nil
}
func (m *mountItem) mode() uint32 {
	switch v := m.entry.(type) {
	case *fs.RegularFile:
		return syscall.S_IFREG | 0400 | uint32(v.Mode.Perm()&0111)
	case *fs.Symlink:
		return syscall.S_IFLNK | 0777
	default:
		return syscall.S_IFDIR | 0500
	}
}
func (m *mountItem) attr(a *fuse.Attr) {
	a.Mode = m.mode()
	a.Uid = uint32(os.Getuid())
	a.Gid = uint32(os.Getgid())
	if m.entry != nil {
		s := m.entry.GetFileStats()
		a.Size = uint64(s.SizeBytes())
		if link, ok := m.entry.(*fs.Symlink); ok {
			a.Size = uint64(len(link.Target))
		}
		a.SetTimes(&s.MTime, &s.MTime, &s.MTime)
	}
}
func (n *mountNode) Getattr(_ context.Context, _ fusefs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	n.item.attr(&out.Attr)
	return 0
}
func (n *mountNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	child := n.item.children[name]
	if child == nil {
		return nil, syscall.ENOENT
	}
	child.attr(&out.Attr)
	return n.NewInode(ctx, &mountNode{item: child, view: n.view}, fusefs.StableAttr{Mode: child.mode() & syscall.S_IFMT}), 0
}
func (n *mountNode) Readdir(ctx context.Context) (fusefs.DirStream, syscall.Errno) {
	listing := make([]fuse.DirEntry, 0, len(n.item.children))
	for _, name := range slices.Sorted(maps.Keys(n.item.children)) {
		if ctx.Err() != nil {
			return nil, syscall.EINTR
		}
		listing = append(listing, fuse.DirEntry{Name: name, Mode: n.item.children[name].mode()})
	}
	return fusefs.NewListDirStream(listing), 0
}
func (n *mountNode) Readlink(context.Context) ([]byte, syscall.Errno) {
	link, ok := n.item.entry.(*fs.Symlink)
	if !ok {
		return nil, syscall.EINVAL
	}
	// Even a relative ".." can escape through another link in the chain.
	if filepath.IsAbs(link.Target) || slices.Contains(strings.Split(link.Target, "/"), "..") {
		return nil, syscall.EACCES
	}
	return []byte(link.Target), 0
}
func (n *mountNode) Open(_ context.Context, flags uint32) (fusefs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_ACCMODE|syscall.O_TRUNC|syscall.O_APPEND|syscall.O_CREAT) != 0 {
		return nil, 0, syscall.EROFS
	}
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}
func (n *mountNode) Read(ctx context.Context, _ fusefs.FileHandle, dst []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	f, ok := n.item.entry.(*fs.RegularFile)
	if !ok || off < 0 {
		return nil, syscall.EINVAL
	}
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	if off >= f.SizeBytes() {
		return fuse.ReadResultData(nil), 0
	}
	r, err := n.view.OpenCheckedFileAt(f, off)
	if err != nil {
		return nil, syscall.EIO
	}
	dst = dst[:min(int64(len(dst)), f.SizeBytes()-off)]
	_, err = io.ReadFull(r, dst)
	if errors.Join(err, r.Close()) != nil {
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dst), 0
}
func init() {
	rootCmd.AddCommand(&cobra.Command{Use: "mount DIRECTORY", Short: "Mount a read-only tree in the foreground using FUSE or macFUSE", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("mount point must be an existing directory, not a symlink")
		}
		children, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(children) != 0 {
			return errors.New("mount point must be empty")
		}
		sb, err := readView(options)
		if err != nil {
			return err
		}
		if err := sb.CheckOutput(dir); err != nil {
			return err
		}
		root, err := mountTree(sb)
		if err != nil {
			return err
		}
		server, err := fusefs.Mount(dir, root, &fusefs.Options{MountOptions: fuse.MountOptions{Name: "erwtensoep", FsName: "erwtensoep", Options: []string{"ro", "nodev", "nosuid", "noexec"}}, NullPermissions: true})
		if err != nil {
			return fmt.Errorf("mount failed (requires FUSE or macFUSE): %w", err)
		}
		done := make(chan struct{})
		go func() { server.Wait(); close(done) }()
		select {
		case <-done:
			return nil
		case <-cmd.Context().Done():
			if err := server.Unmount(); err != nil {
				return err
			}
			<-done
			return cmd.Context().Err()
		}
	}})
}
