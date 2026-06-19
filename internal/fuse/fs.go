// Package fuse implements the CryptoPan FUSE filesystem using go-fuse v2.
//
// Wire model:
//
//	Mount point:      /vol1/encrypted-vault  (user sees plaintext)
//	Source directory: /vol1000/cloud/aliyun  (cloud mount, holds blobs)
//
// On every FUSE call, the FUSE layer resolves the plaintext path to a
// (parent dir, file name) pair, looks up the entry in the parent index,
// then performs the underlying I/O against the encrypted blob.
//
// Read path:  header (16B) -> pread ciphertext -> XOR on the fly.
// Write path: header (placeholder) -> XOR on the fly -> pwrite ciphertext.
// Release:    rewrite header with final origSize, update parent index.
package fuse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	cp "github.com/jjrex/cryptopan/internal/crypto"
	"github.com/jjrex/cryptopan/internal/logx"
	"github.com/jjrex/cryptopan/internal/store"
)

// FS holds the FUSE-level state.
type FS struct {
	store    *store.Store
	key      []byte
	opts     FuseOpts
	readOnly bool
}

// FuseOpts mirrors config.FuseOpts.
type FuseOpts struct {
	AllowOther bool
	UID        uint32
	GID        uint32
	ReadOnly   bool
}

func New(s *store.Store, key []byte, opts FuseOpts) *FS {
	return &FS{
		store:    s,
		key:      key,
		opts:     opts,
		readOnly: opts.ReadOnly,
	}
}

// Mount starts the FUSE filesystem at mountPoint and returns the server.
// The caller is expected to call server.Wait() to block until unmount.
func (f *FS) Mount(mountPoint string) (*fuse.Server, error) {
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, err
	}
	absMount, _ := filepath.Abs(mountPoint)
	absSource, _ := filepath.Abs(f.store.SourceDir())
	if rel, err := filepath.Rel(absSource, absMount); err == nil && !startsWithDotDot(rel) {
		return nil, fmt.Errorf("mountPoint %q is inside sourceDir %q; pick a different mount point", mountPoint, absSource)
	}

	root := &DirNode{fs: f, path: "/"}
	// Build mount options. "default_permissions" tells the kernel to enforce
	// standard Unix uid/gid-based permission checks on the FUSE files.
	mountOpts := []string{}
	if f.opts.AllowOther {
		mountOpts = append(mountOpts, "default_permissions")
	}
	server, err := fs.Mount(mountPoint, root, &fs.Options{
		MountOptions: fuse.MountOptions{
			FsName:     "cryptopan",
			Name:       "cryptopan",
			Debug:      false,
			AllowOther: f.opts.AllowOther,
			Options:    mountOpts,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("mount failed: %w", err)
	}
	logx.Infof("cryptopan mounted at %s (source=%s)", mountPoint, absSource)
	return server, nil
}

func startsWithDotDot(p string) bool {
	return len(p) >= 2 && p[0] == '.' && p[1] == '.'
}

func joinPath(parent, name string) string {
	if parent == "/" {
		return "/" + name
	}
	return parent + "/" + name
}

func stableIno(path string) uint64 {
	// Cheap stable inode number from path. Collisions are fine.
	h := uint64(1469598103934665603)
	for i := 0; i < len(path); i++ {
		h ^= uint64(path[i])
		h *= 1099511628211
	}
	if h == 0 {
		h = 1
	}
	return h
}

// ----- attr helpers -----

func attrTimeout() time.Duration { return time.Second }
func entryTimeout() time.Duration { return time.Second }

func fillDirAttr(out *fuse.Attr, uid, gid uint32) {
	out.Uid = uid
	out.Gid = gid
	out.Mode = syscall.S_IFDIR | 0o755
	out.Size = 4096
	out.Blksize = 4096
	out.Blocks = 1 // directories always occupy at least one 512-byte block
	// Nlink: a normal empty Unix dir has nlink=2 (".", parent). 0 is what
	// raw FUSE servers get if they don't set it explicitly, and many file
	// managers (including fnOS Web UI) treat nlink=0 as "synthetic /
	// overlay / hidden" and skip the entry entirely. Reporting 2 makes the
	// vault look like an ordinary directory and keeps it discoverable.
	out.Nlink = 2
	// Ino: a non-zero inode is required for many file managers to even
	// consider an entry. go-fuse v2 leaves it 0 by default on the root
	// DirNode (only NewInode'd children get a StableAttr.Ino assigned).
	// Setting a stable value here is safe — the kernel will use the
	// StableAttr.Ino from NewInode for subnodes, and this one for the root
	// (and any path that reuses the root DirNode's Getattr).
	if out.Ino == 0 {
		out.Ino = 1
	}
	now := time.Now()
	setTimes(out, now)
}

func fillFileAttr(out *fuse.Attr, size int64, mode uint32, uid, gid uint32, mtime time.Time) {
	out.Uid = uid
	out.Gid = gid
	if mode == 0 {
		mode = syscall.S_IFREG | 0o644
	}
	out.Mode = mode
	out.Size = uint64(size)
	out.Blksize = 4096
	// Blocks is the number of 512-byte blocks allocated for the file.
	// ceil(size/512), with a minimum of 1 to keep the kernel happy.
	blocks := (uint64(size) + 511) / 512
	if blocks == 0 {
		blocks = 1
	}
	out.Blocks = blocks
	if mtime.IsZero() {
		mtime = time.Now()
	}
	setTimes(out, mtime)
}

func setTimes(out *fuse.Attr, t time.Time) {
	out.Atime = uint64(t.Unix())
	out.Atimensec = uint32(t.Nanosecond())
	out.Mtime = uint64(t.Unix())
	out.Mtimensec = uint32(t.Nanosecond())
	out.Ctime = uint64(t.Unix())
	out.Ctimensec = uint32(t.Nanosecond())
}

// ----- DirNode -----

type DirNode struct {
	fs.Inode
	fs   *FS
	path string
}

var (
	_ fs.NodeReaddirer = (*DirNode)(nil)
	_ fs.NodeLookuper  = (*DirNode)(nil)
	_ fs.NodeMkdirer   = (*DirNode)(nil)
	_ fs.NodeRmdirer   = (*DirNode)(nil)
	_ fs.NodeRenamer   = (*DirNode)(nil)
	_ fs.NodeCreater   = (*DirNode)(nil)
	_ fs.NodeUnlinker  = (*DirNode)(nil)
)

func (d *DirNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	fillDirAttr(&out.Attr, d.fs.opts.UID, d.fs.opts.GID)
	out.SetTimeout(attrTimeout())
	return 0
}

// Statfs reports filesystem-level statistics (capacity, free space, etc.).
//
// Without this, go-fuse returns a zeroed StatfsOut, which makes the kernel
// report f_blocks=0 / f_bavail=0 to user-space. Web file managers and `df`
// then display "no space" / "filesystem full" even though the underlying
// sourceDir has plenty of room.
//
// We pass through the source directory's actual statfs so users see real
// capacity numbers. If statfs on sourceDir fails (rare), we fall back to
// generous synthetic values (1 PiB) so writes still work.
func (d *DirNode) Statfs(ctx context.Context, out *fuse.StatfsOut) syscall.Errno {
	src := d.fs.store.SourceDir()
	var st syscall.Statfs_t
	if err := syscall.Statfs(src, &st); err == nil {
		out.FromStatfsT(&st)
		return 0
	}
	// Fallback: 1 PiB total, 1 PiB free (effectively unlimited).
	const onePiB uint64 = 1 << 50
	out.Bsize = 4096
	out.Frsize = 4096
	out.Blocks = onePiB / 4096
	out.Bfree = onePiB / 4096
	out.Bavail = onePiB / 4096
	out.Files = 1 << 32
	out.Ffree = 1 << 32
	out.NameLen = 255
	return 0
}

func (d *DirNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if name == "" {
		return nil, syscall.ENOENT
	}
	e, err := d.fs.store.Lookup(d.path, name)
	if err != nil {
		return nil, syscall.EIO
	}
	if e == nil {
		return nil, syscall.ENOENT
	}
	if e.IsDir {
		child := &DirNode{fs: d.fs, path: joinPath(d.path, name)}
		fillDirAttr(&out.Attr, d.fs.opts.UID, d.fs.opts.GID)
		out.SetAttrTimeout(attrTimeout())
		out.SetEntryTimeout(entryTimeout())
		return d.NewInode(ctx, child, fs.StableAttr{Mode: syscall.S_IFDIR, Ino: stableIno(child.path)}), 0
	}
	fillFileAttr(&out.Attr, e.Size, e.Mode, d.fs.opts.UID, d.fs.opts.GID, time.Unix(e.MTime, 0))
	out.SetAttrTimeout(attrTimeout())
	out.SetEntryTimeout(entryTimeout())
	child := &FileNode{fs: d.fs, parent: d.path, name: name, hash: e.Hash, size: e.Size, mode: e.Mode, mtime: time.Unix(e.MTime, 0)}
	return d.NewInode(ctx, child, fs.StableAttr{Mode: syscall.S_IFREG, Ino: stableIno(child.parent + "/" + child.name)}), 0
}

func (d *DirNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, err := d.fs.store.List(d.path)
	if err != nil {
		return nil, syscall.EIO
	}
	out := make([]fuse.DirEntry, 0, len(entries)+2)
	out = append(out, fuse.DirEntry{Name: ".", Mode: syscall.S_IFDIR})
	out = append(out, fuse.DirEntry{Name: "..", Mode: syscall.S_IFDIR})
	for _, e := range entries {
		mode := uint32(syscall.S_IFREG | 0o644)
		if e.IsDir {
			mode = syscall.S_IFDIR | 0o755
		}
		out = append(out, fuse.DirEntry{Name: e.Name, Mode: mode})
	}
	return fs.NewListDirStream(out), 0
}

func (d *DirNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if d.fs.readOnly {
		return nil, syscall.EROFS
	}
	if name == "" || name == "." || name == ".." {
		return nil, syscall.EINVAL
	}
	existing, err := d.fs.store.Lookup(d.path, name)
	if err != nil {
		return nil, syscall.EIO
	}
	if existing != nil {
		return nil, syscall.EEXIST
	}
	e := &store.Entry{
		Name:  name,
		Hash:  "",
		Size:  0,
		MTime: time.Now().Unix(),
		Mode:  syscall.S_IFDIR | (mode & 0o777),
		IsDir: true,
	}
	if err := d.fs.store.Insert(d.path, e); err != nil {
		return nil, syscall.EIO
	}
	fillDirAttr(&out.Attr, d.fs.opts.UID, d.fs.opts.GID)
	out.SetAttrTimeout(attrTimeout())
	out.SetEntryTimeout(entryTimeout())
	child := &DirNode{fs: d.fs, path: joinPath(d.path, name)}
	return d.NewInode(ctx, child, fs.StableAttr{Mode: syscall.S_IFDIR, Ino: stableIno(child.path)}), 0
}

func (d *DirNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	if d.fs.readOnly {
		return syscall.EROFS
	}
	e, err := d.fs.store.Lookup(d.path, name)
	if err != nil {
		return syscall.EIO
	}
	if e == nil {
		return syscall.ENOENT
	}
	if !e.IsDir {
		return syscall.ENOTDIR
	}
	childPath := joinPath(d.path, name)
	children, err := d.fs.store.List(childPath)
	if err != nil {
		return syscall.EIO
	}
	if len(children) > 0 {
		return syscall.ENOTEMPTY
	}
	if _, err := d.fs.store.Remove(d.path, name); err != nil {
		return syscall.EIO
	}
	return 0
}

func (d *DirNode) Rename(ctx context.Context, oldName string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	if d.fs.readOnly {
		return syscall.EROFS
	}
	np, ok := newParent.(*DirNode)
	if !ok {
		return syscall.EINVAL
	}
	if oldName == "" || newName == "" {
		return syscall.EINVAL
	}
	e, err := d.fs.store.Lookup(d.path, oldName)
	if err != nil {
		return syscall.EIO
	}
	if e == nil {
		return syscall.ENOENT
	}
	updated := *e
	updated.Name = newName
	if err := np.fs.store.Insert(np.path, &updated); err != nil {
		return syscall.EIO
	}
	if _, err := d.fs.store.Remove(d.path, oldName); err != nil {
		return syscall.EIO
	}
	return 0
}

func (d *DirNode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if d.fs.readOnly {
		return nil, nil, 0, syscall.EROFS
	}
	if name == "" {
		return nil, nil, 0, syscall.EINVAL
	}
	hash, err := store.NewFileHash()
	if err != nil {
		return nil, nil, 0, syscall.EIO
	}
	blobPath, err := d.fs.store.PrepareBlob(hash)
	if err != nil {
		return nil, nil, 0, syscall.EIO
	}
	// Pre-create the blob with the placeholder header (origSize=0).
	if err := d.fs.writeHeader(blobPath, 0); err != nil {
		return nil, nil, 0, syscall.EIO
	}
	now := time.Now()
	e := &store.Entry{
		Name:  name,
		Hash:  hash,
		Size:  0,
		MTime: now.Unix(),
		Mode:  syscall.S_IFREG | (mode & 0o777),
		IsDir: false,
	}
	if err := d.fs.store.Insert(d.path, e); err != nil {
		return nil, nil, 0, syscall.EIO
	}
	fillFileAttr(&out.Attr, 0, e.Mode, d.fs.opts.UID, d.fs.opts.GID, now)
	out.SetAttrTimeout(attrTimeout())
	out.SetEntryTimeout(entryTimeout())
	fn := &FileNode{fs: d.fs, parent: d.path, name: name, hash: hash, size: 0, mode: e.Mode, mtime: now}
	inode := d.NewInode(ctx, fn, fs.StableAttr{Mode: syscall.S_IFREG, Ino: stableIno(fn.parent + "/" + fn.name)})
	h := &FileHandle{
		f:        d.fs,
		parent:   d.path,
		name:     name,
		hash:     hash,
		blobPath: blobPath,
		writing:  true,
	}
	return inode, h, fuse.FOPEN_KEEP_CACHE, 0
}

func (d *DirNode) Unlink(ctx context.Context, name string) syscall.Errno {
	if d.fs.readOnly {
		return syscall.EROFS
	}
	e, err := d.fs.store.Lookup(d.path, name)
	if err != nil {
		return syscall.EIO
	}
	if e == nil {
		return syscall.ENOENT
	}
	if e.IsDir {
		return syscall.EISDIR
	}
	if _, err := d.fs.store.Remove(d.path, name); err != nil {
		return syscall.EIO
	}
	if e.Hash != "" {
		if err := d.fs.store.RemoveBlob(e.Hash); err != nil {
			logx.Errorf("RemoveBlob(%s) failed: %v", e.Hash, err)
		}
	}
	return 0
}

// ----- FileNode -----

type FileNode struct {
	fs.Inode
	fs     *FS
	parent string
	name   string
	hash   string
	size   int64
	mode   uint32
	mtime  time.Time
}

var (
	_ fs.NodeOpener    = (*FileNode)(nil)
	_ fs.NodeGetattrer = (*FileNode)(nil)
	_ fs.NodeSetattrer = (*FileNode)(nil)
)

func (f *FileNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	size := f.size
	mtime := f.mtime

	// Authoritative size comes from the open handle if present
	// (covers in-progress writes), otherwise we re-read the on-disk
	// header to see the latest closed-write size. This is correct in
	// the face of any process writing through the mount.
	if fh != nil {
		if h, ok := fh.(*FileHandle); ok {
			h.mu.Lock()
			live := h.origSize
			if h.written > live {
				live = h.written
			}
			h.mu.Unlock()
			if live > size {
				size = live
			}
		}
	} else {
		if s, err := readOrigSizeFromDisk(f.fs.store.BlobPath(f.hash)); err == nil && s > size {
			size = s
		}
	}

	fillFileAttr(&out.Attr, size, f.mode, f.fs.opts.UID, f.fs.opts.GID, mtime)
	out.SetTimeout(attrTimeout())
	return 0
}

func (f *FileNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if f.fs.readOnly {
		return syscall.EROFS
	}
	if sz, ok := in.GetSize(); ok {
		blobPath := f.fs.store.BlobPath(f.hash)
		if err := f.fs.truncate(blobPath, sz); err != nil {
			return syscall.EIO
		}
		f.size = int64(sz)
	}
	if mt, ok := in.GetMTime(); ok {
		f.mtime = mt
	}
	if mode, ok := in.GetMode(); ok {
		f.mode = mode
	}
	fillFileAttr(&out.Attr, f.size, f.mode, f.fs.opts.UID, f.fs.opts.GID, f.mtime)
	out.SetTimeout(attrTimeout())
	_ = f.fs.store.Insert(f.parent, &store.Entry{
		Name:  f.name,
		Hash:  f.hash,
		Size:  f.size,
		MTime: f.mtime.Unix(),
		Mode:  f.mode,
		IsDir: false,
	})
	return 0
}

func (f *FileNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	h := &FileHandle{
		f:        f.fs,
		parent:   f.parent,
		name:     f.name,
		hash:     f.hash,
		blobPath: f.fs.store.BlobPath(f.hash),
		writing:  !f.fs.readOnly && (flags&(syscall.O_WRONLY|syscall.O_RDWR)) != 0,
	}
	// Eagerly parse the on-disk header so the handle knows the
	// current origSize from the very first Getattr. Without this,
	// tools that call fstat() right after open() (e.g. `wc -c`,
	// `stat`, `ls -l`) see size=0 because the handle's origSize is
	// otherwise only populated lazily on the first Read/Write — and
	// the kernel may have a cached inode (from Create) whose
	// f.size is also 0 until the next Lookup refreshes it.
	// ensureBlob+parseHeader is cheap: one open() + a 16-byte read,
	// and the kernel page cache keeps it near-free on warm paths.
	if err := h.ensureBlob(h.writing); err == nil {
		_ = h.parseHeader()
	}
	fuseFlags := uint32(0)
	if !h.writing {
		// Reads benefit from kernel page cache + FUSE keeping the data
		// around even after Release.
		fuseFlags = fuse.FOPEN_KEEP_CACHE
	}
	return h, fuseFlags, 0
}

// ----- FileHandle -----

// FileHandle wraps an open file. The blob is opened lazily on first
// Read/Write to keep Open cheap.
type FileHandle struct {
	mu sync.Mutex
	f  *FS

	parent   string
	name     string
	hash     string
	blobPath string

	blob *os.File

	headerParsed bool
	origSize     int64

	writing bool
	written int64
}

var (
	_ fs.FileReader    = (*FileHandle)(nil)
	_ fs.FileWriter    = (*FileHandle)(nil)
	_ fs.FileFlusher   = (*FileHandle)(nil)
	_ fs.FileReleaser  = (*FileHandle)(nil)
	_ fs.FileFsyncer   = (*FileHandle)(nil)
	_ fs.FileGetattrer = (*FileHandle)(nil)
)

func (h *FileHandle) Getattr(ctx context.Context, out *fuse.AttrOut) syscall.Errno {
	h.mu.Lock()
	size := h.origSize
	if h.written > size {
		size = h.written
	}
	h.mu.Unlock()
	fillFileAttr(&out.Attr, size, 0, h.f.opts.UID, h.f.opts.GID, time.Time{})
	out.SetTimeout(attrTimeout())
	return 0
}

func (h *FileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if err := h.ensureBlob(false); err != nil {
		logx.Errorf("Read: ensureBlob failed: %v", err)
		return nil, syscall.EIO
	}
	if !h.headerParsed {
		if err := h.parseHeader(); err != nil {
			logx.Errorf("Read: parseHeader failed: %v", err)
			return nil, syscall.EIO
		}
	}

	if off >= h.origSize {
		return fuse.ReadResultData(nil), 0
	}
	want := int64(len(dest))
	if off+want > h.origSize {
		want = h.origSize - off
	}
	if want <= 0 {
		return fuse.ReadResultData(nil), 0
	}

	ctOff := off + int64(cp.HeaderSize)
	buf := make([]byte, want)
	n, err := h.blob.ReadAt(buf, ctOff)
	if err != nil && err != io.EOF {
		logx.Errorf("Read: ReadAt failed: %v", err)
		return nil, syscall.EIO
	}
	if n > 0 {
		cp.XORStream(buf[:n], buf[:n], h.f.key)
	}
	return fuse.ReadResultData(buf[:n]), 0
}

func (h *FileHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	if h.f.readOnly {
		return 0, syscall.EROFS
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	if err := h.ensureBlob(true); err != nil {
		logx.Errorf("Write: ensureBlob failed: %v", err)
		return 0, syscall.EIO
	}
	if !h.headerParsed {
		if err := h.parseHeader(); err != nil {
			logx.Errorf("Write: parseHeader failed: %v", err)
			return 0, syscall.EIO
		}
	}

	ctOff := off + int64(cp.HeaderSize)
	buf := make([]byte, len(data))
	copy(buf, data)
	cp.XORStream(buf, buf, h.f.key)
	n, err := h.blob.WriteAt(buf, ctOff)
	if err != nil {
		logx.Errorf("Write: WriteAt failed: %v", err)
		return 0, syscall.EIO
	}
	if off+int64(n) > h.written {
		h.written = off + int64(n)
	}
	return uint32(n), 0
}

func (h *FileHandle) Release(ctx context.Context) syscall.Errno {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.blob != nil {
		_ = h.blob.Sync()
		_ = h.blob.Close()
		h.blob = nil
	}
	if h.writing {
		final := h.written
		if final < h.origSize {
			final = h.origSize
		}
		if err := h.f.writeHeader(h.blobPath, uint64(final)); err != nil {
			logx.Errorf("writeHeader failed for %s: %v", h.blobPath, err)
			return syscall.EIO
		}
		if err := h.f.store.Insert(h.parent, &store.Entry{
			Name:  h.name,
			Hash:  h.hash,
			Size:  final,
			MTime: time.Now().Unix(),
			Mode:  syscall.S_IFREG | 0o644,
			IsDir: false,
		}); err != nil {
			logx.Errorf("Insert failed for %s/%s: %v", h.parent, h.name, err)
			return syscall.EIO
		}
	}
	return 0
}

func (h *FileHandle) Flush(ctx context.Context) syscall.Errno { return 0 }

func (h *FileHandle) Fsync(ctx context.Context, flags uint32) syscall.Errno {
	if h.blob == nil {
		return 0
	}
	if err := h.blob.Sync(); err != nil {
		return syscall.EIO
	}
	return 0
}

// ----- handle internals -----

func (h *FileHandle) ensureBlob(write bool) error {
	if h.blob != nil {
		return nil
	}
	if h.blobPath == "" {
		return errors.New("empty blob path")
	}
	if !write {
		f, err := os.Open(h.blobPath)
		if err != nil {
			return err
		}
		h.blob = f
		return nil
	}
	f, err := os.OpenFile(h.blobPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	h.blob = f
	// Make sure the header exists.
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < int64(cp.HeaderSize) {
		// Use Write (not WriteAt) because rclone WebDAV / S3FS reject
		// positional writes (ESPIPE). The header is always written at
		// the start of a fresh file, so a plain Write is safe here.
		if _, err := f.Write(cp.EncodeHeader(0)); err != nil {
			return err
		}
	}
	return nil
}

func (h *FileHandle) parseHeader() error {
	// Try to read the 16-byte header. Some FUSE backends (notably rclone
	// mount on WebDAV) can transiently return EACCES/EPERM when a file
	// was just sync'd by us. Retry a few times with a short backoff.
	var hdr cp.Header
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		// Seek to 0 in case a prior read advanced the offset.
		if _, sErr := h.blob.Seek(0, io.SeekStart); sErr != nil {
			return sErr
		}
		hdr, err = cp.DecodeHeader(h.blob)
		if err == nil {
			h.origSize = int64(hdr.OrigSize)
			h.headerParsed = true
			return nil
		}
		// Empty file -> treat as zero-size plaintext.
		if errors.Is(err, io.EOF) {
			h.origSize = 0
			h.headerParsed = true
			return nil
		}
		// Transient backend errors (EACCES/EPERM/EIO on rclone WebDAV) ->
		// retry. Anything else: bail out.
		if !isTransientFSError(err) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	// All retries exhausted. Fall back to "empty file" so the caller's
	// Write/Read can still proceed; subsequent Release() will write the
	// correct final size header, overwriting whatever stale bytes are at
	// offset 0..15 (we only ever write cipher data at offset >= HeaderSize,
	// so the header region is safe to clobber on close).
	h.origSize = 0
	h.headerParsed = true
	return nil
}

// isTransientFSError reports whether err is a kind of permission/I/O error
// that can happen on remote/cloud FUSE backends (rclone WebDAV, S3FS, etc.)
// during the brief window after a local write hits the cache layer.
func isTransientFSError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EIO) ||
		errors.Is(err, syscall.EAGAIN) {
		return true
	}
	// Some backends return a wrapped *fs.PathError / *os.PathError.
	// Unwrap to peek at errno via syscall.Errno.
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.EACCES, syscall.EPERM, syscall.EIO, syscall.EAGAIN:
			return true
		}
	}
	return false
}

// ----- FS-level helpers -----

// writeHeader rewrites the 16-byte magic+size header at the start of the
// blob while preserving any existing ciphertext (the bytes after the
// header). The cipher is truncated to origSize if the new size is
// smaller.
//
// We must NOT use O_TRUNC: the FUSE Release path calls this after a
// successful Write, and truncating would destroy the cipher we just
// wrote. Earlier versions of this function used O_TRUNC + plain Write
// (motivated by FUSE backends like rclone WebDAV that reject positional
// writes with ESPIPE), but that approach silently truncated the file
// to just the 16-byte header on close, making the next read return zero
// bytes and breaking round-trips.
//
// The fix: read the existing cipher, build the new blob (header + kept
// cipher) in a sibling temp file, then rename atomically. This works on
// every backend that supports rename (local fs, rclone WebDAV, S3FS) and
// never destroys previously written cipher data.
func (f *FS) writeHeader(blobPath string, origSize uint64) error {
	// Read whatever is currently in the blob so we can preserve its
	// cipher bytes. On a fresh Create, this is just the 16-byte
	// placeholder header (or nothing). On a Release after a Write,
	// this is header + the cipher we just wrote.
	content, err := os.ReadFile(blobPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var cipher []byte
	if len(content) > cp.HeaderSize {
		cipher = content[cp.HeaderSize:]
	}
	// If the new origSize is smaller than the existing cipher, drop
	// the trailing bytes.
	if uint64(len(cipher)) > origSize {
		cipher = cipher[:origSize]
	}

	dir := filepath.Dir(blobPath)
	tmp, err := os.CreateTemp(dir, ".data.bin.tmp.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// Best-effort cleanup if anything below fails before the rename.
	defer func() {
		if _, statErr := os.Stat(tmpName); statErr == nil {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(cp.EncodeHeader(origSize)); err != nil {
		tmp.Close()
		return err
	}
	if len(cipher) > 0 {
		if _, err := tmp.Write(cipher); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, blobPath)
}

// truncate sets the blob's logical size (the origSize in the header) to
// `size`. Implemented as a writeHeader call so the cipher-preservation
// logic is shared. If the existing cipher is longer than `size`, the
// trailing bytes are dropped; if shorter, no padding is added.
func (f *FS) truncate(blobPath string, size uint64) error {
	return f.writeHeader(blobPath, size)
}

// readOrigSizeFromDisk returns the origSize stored in the file header
// of an existing blob, or 0 if the file is missing / corrupt. We
// open+close on every call to stay correct after external writes.
func readOrigSizeFromDisk(blobPath string) (int64, error) {
	fp, err := os.Open(blobPath)
	if err != nil {
		return 0, err
	}
	defer fp.Close()
	hdr, err := cp.DecodeHeader(fp)
	if err != nil {
		if err == io.EOF {
			return 0, nil
		}
		return 0, err
	}
	return int64(hdr.OrigSize), nil
}
