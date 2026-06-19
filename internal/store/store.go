// Package store manages the on-disk layout of CryptoPan's encrypted store.
//
// Storage layout under {source_dir}/.cpm/:
//
//	blobs/
//	  {fileHash}/
//	    data.bin         (16B header + ciphertext)
//	dirs/
//	  {dirHash}.json    (list of DirEntry for that directory)
//	root.json          (alias for "/" directory, identical schema to dirs/*.json)
//
// fileHash: 16 random bytes hex-encoded, generated at file creation. Acts
//   as a random opaque ID — the cloud provider sees a flat namespace of
//   32-char hex filenames with no relationship to plaintext content.
//
// dirHash: first 8 bytes of SHA-256(dirPath) hex-encoded. Deterministic
//   from path so the FUSE layer can locate the index JSON for a given
//   directory without an extra lookup table. Cloud provider cannot easily
//   correlate the hash to the plaintext path.
//
// Metadata JSON shape (per directory):
//
//	{
//	  "version": 1,
//	  "entries": [
//	    {"name":"vacation.mp4","hash":"a3f1...","size":12345,"mtime":1700000000,"mode":33188,"isDir":false},
//	    {"name":"subdir",      "hash":"b2c4...","size":0,    "mtime":1700000000,"mode":2147484141,"isDir":true }
//	  ]
//	}
//
// The entry "hash" for a file points to blobs/{hash}/data.bin; for a
// directory it is unused (the dirHash is derived from path).
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

const (
	StoreDirName  = ".cpm"
	BlobsDirName  = "blobs"
	DirsDirName   = "dirs"
	RootIndexName = "root.json"
	BlobFileName  = "data.bin"

	// Index schema version. Bumped on incompatible changes.
	IndexVersion = 1
)

type Entry struct {
	Name  string `json:"name"`
	Hash  string `json:"hash"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Mode  uint32 `json:"mode"`
	IsDir bool   `json:"isDir"`
}

type Index struct {
	Version int      `json:"version"`
	Entries []*Entry `json:"entries"`
}

type Store struct {
	sourceDir string
	root      string // = filepath.Join(sourceDir, StoreDirName)

	// Per-process mutex to serialize index mutations. We do not need
	// cross-process locking tonight.
	mu sync.Mutex
}

// New opens or initializes the store under sourceDir.
func New(sourceDir string) (*Store, error) {
	root := filepath.Join(sourceDir, StoreDirName)
	s := &Store{sourceDir: sourceDir, root: root}
	if err := os.MkdirAll(filepath.Join(root, BlobsDirName), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(root, DirsDirName), 0o755); err != nil {
		return nil, err
	}
	// root.json is the index for the top-level directory.
	if _, err := os.Stat(filepath.Join(root, RootIndexName)); os.IsNotExist(err) {
		if err := writeIndexAtomic(filepath.Join(root, RootIndexName), &Index{Version: IndexVersion}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// SourceDir returns the original source directory the store was opened on.
func (s *Store) SourceDir() string { return s.sourceDir }

// Root returns the absolute path of the .cpm/ directory.
func (s *Store) Root() string { return s.root }

// ----- path hashing -----

// DirHash returns the deterministic 16-char hex hash for a directory path.
// dirPath must be a clean, slash-separated path beginning with "/".
func DirHash(dirPath string) string {
	h := sha256.Sum256([]byte(dirPath))
	return hex.EncodeToString(h[:8])
}

// NewFileHash returns 32-char hex of 16 random bytes. Used for new files
// only; existing files keep the hash recorded in their parent index.
func NewFileHash() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ----- index I/O -----

// indexPath returns the on-disk path of the index for dirPath.
// "/" maps to root.json; other paths map to dirs/{DirHash}.json.
func (s *Store) indexPath(dirPath string) string {
	dirPath = cleanDirPath(dirPath)
	if dirPath == "/" {
		return filepath.Join(s.root, RootIndexName)
	}
	return filepath.Join(s.root, DirsDirName, DirHash(dirPath)+".json")
}

// ensureIndex loads (or creates) the index for dirPath.
func (s *Store) ensureIndex(dirPath string) (*Index, error) {
	p := s.indexPath(dirPath)
	if data, err := os.ReadFile(p); err == nil {
		var idx Index
		if jerr := json.Unmarshal(data, &idx); jerr != nil {
			return nil, fmt.Errorf("index %s corrupt: %w", p, jerr)
		}
		return &idx, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	idx := &Index{Version: IndexVersion, Entries: []*Entry{}}
	if err := writeIndexAtomic(p, idx); err != nil {
		return nil, err
	}
	return idx, nil
}

// writeIndexAtomic writes the index to a temp file in the same directory
// and renames into place. On a cloud drive rename may be slow but it is
// still safer than partial writes.
func writeIndexAtomic(p string, idx *Index) error {
	tmp := p + ".tmp"
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (s *Store) readIndex(dirPath string) (*Index, error) {
	p := s.indexPath(dirPath)
	var data []byte
	var err error
	// v0.3.3 retry: rclone WebDAV 偶发 EIO/EACCES（云盘同步中或刚同步完）
	for try := 0; try < 5; try++ {
		data, err = os.ReadFile(p)
		if err == nil {
			break
		}
		if os.IsNotExist(err) {
			return nil, err
		}
		// EACCES, EIO, EINTR 重试
		if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EIO) {
			// 其他错误不重试（比如 ENOENT）
			if !isTransientReadErr(err) {
				return nil, err
			}
		}
		time.Sleep(time.Duration(100*(try+1)) * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	return &idx, nil
}

// isTransientReadErr returns true for errors that may succeed on retry
// (rclone WebDAV mid-sync, fuse timing issues).
func isTransientReadErr(err error) bool {
	if err == nil {
		return false
	}
	// syscall.EIO = input/output error (rclone WebDAV during sync)
	if errors.Is(err, syscall.EIO) {
		return true
	}
	// syscall.EAGAIN/EINTR
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
		return true
	}
	// "operation not permitted" on rclone after fresh sync (v0.3.3 pattern)
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	return false
}

func (s *Store) writeIndex(dirPath string, idx *Index) error {
	return writeIndexAtomic(s.indexPath(dirPath), idx)
}

// ----- entry queries -----

// Lookup returns the entry for name in dirPath, or (nil, nil) if absent.
func (s *Store) Lookup(dirPath, name string) (*Entry, error) {
	idx, err := s.readIndex(dirPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	for _, e := range idx.Entries {
		if e.Name == name {
			return e, nil
		}
	}
	return nil, nil
}

// List returns all entries in dirPath, sorted by name.
func (s *Store) List(dirPath string) ([]*Entry, error) {
	idx, err := s.readIndex(dirPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []*Entry{}, nil
		}
		return nil, err
	}
	out := make([]*Entry, len(idx.Entries))
	copy(out, idx.Entries)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Insert adds or replaces an entry in dirPath.
func (s *Store) Insert(dirPath string, e *Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.ensureIndex(dirPath)
	if err != nil {
		return err
	}
	replaced := false
	for i, existing := range idx.Entries {
		if existing.Name == e.Name {
			idx.Entries[i] = e
			replaced = true
			break
		}
	}
	if !replaced {
		idx.Entries = append(idx.Entries, e)
	}
	return s.writeIndex(dirPath, idx)
}

// Remove deletes the entry for name in dirPath. Returns true if a
// deletion actually happened.
func (s *Store) Remove(dirPath, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.readIndex(dirPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	out := idx.Entries[:0]
	removed := false
	for _, e := range idx.Entries {
		if e.Name == name && !removed {
			removed = true
			continue
		}
		out = append(out, e)
	}
	if !removed {
		return false, nil
	}
	idx.Entries = out
	return true, s.writeIndex(dirPath, idx)
}

// ----- blob path -----

// BlobPath returns the path to the on-disk data file for a file hash.
func (s *Store) BlobPath(hash string) string {
	return filepath.Join(s.root, BlobsDirName, hash, BlobFileName)
}

// Stats returns the number of blob directories and the total bytes used
// by all blobs under .cpm/blobs/. Used by the web UI.
func (s *Store) Stats() (blobs int, totalBytes int64, err error) {
	blobsDir := filepath.Join(s.root, BlobsDirName)
	entries, err := os.ReadDir(blobsDir)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dataBin := filepath.Join(blobsDir, e.Name(), BlobFileName)
		if info, err := os.Stat(dataBin); err == nil {
			totalBytes += info.Size()
			blobs++
		}
	}
	return blobs, totalBytes, nil
}

// PrepareBlob creates the {hash}/ directory and returns the data.bin path
// inside it. Callers should create the file for writing after this.
func (s *Store) PrepareBlob(hash string) (string, error) {
	dir := filepath.Join(s.root, BlobsDirName, hash)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(dir, BlobFileName), nil
}

// RemoveBlob deletes the directory holding a blob. Used on file delete.
func (s *Store) RemoveBlob(hash string) error {
	return os.RemoveAll(filepath.Join(s.root, BlobsDirName, hash))
}

// ----- helpers -----

func cleanDirPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	return filepath.Clean(p)
}

// Now is a tiny indirection so tests can override it.
var Now = func() time.Time { return time.Now() }
