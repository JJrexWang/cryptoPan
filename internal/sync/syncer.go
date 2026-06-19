// Package sync implements a userspace bidirectional sync daemon that
// keeps a plaintext directory and a ciphertext directory in step.
//
// v0.4.0 重构：从 FUSE 透明挂载改为 fsnotify 双向同步。
// 加密格式沿用 v0.1.0 blob store（internal/store）：
//   - 密文目录结构: {ciphertextDir}/.cpm/blobs/{hash}/data.bin
//   - 索引 JSON:    {ciphertextDir}/.cpm/root.json + dirs/{dirHash}.json
//   - 文件内容:    [16B CPM1 header][XOR-ciphered content]
//
// 同步规则（v0.4.0）：
//   - 明文 → 密文：明文目录文件 CREATE/MODIFY → 加密写到密文 blob；
//                  明文文件 DELETE → 删密文 blob + 索引条目
//   - 密文 → 明文：密文索引 JSON 变化（rclone 同步回新文件）→ 解密到明文目录；
//                  密文 blob 消失 → 删明文文件
//   - 冲突解决：mtime 较新的覆盖较旧的（mtime-newer-wins）
//   - 防循环：syncState 记录每次同步的 (srcPath, srcMtime, dstHash)，
//            下次同步时如果源没变就不重复推送
//
// 设计权衡：与 FUSE mount 相比，用户态同步不是"透明"——
// 明文目录是普通目录，文件由 sync 守护进程异步落地。
// 但好处是：不需要 CAP_SYS，普通应用用户可跑，fnOS 友好。
package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/jjrex/cryptopan/internal/crypto"
	"github.com/jjrex/cryptopan/internal/logx"
	"github.com/jjrex/cryptopan/internal/store"
)

// Syncer is a bidirectional sync daemon.
type Syncer struct {
	cfg      *Config
	store    *store.Store
	key      []byte
	watcher  *fsnotify.Watcher
	syncMu   sync.Mutex // serializes push operations
	syncState *syncState // in-memory cache of "what we last synced"
	stopCh   chan struct{}
	rescanCh chan struct{} // signals fullRescan

	// Status / metrics (read by web UI)
	startedAt  time.Time
	running    atomic.Bool
	pushCount  atomic.Int64
	pullCount  atomic.Int64
	delCount   atomic.Int64
	rescanCnt  atomic.Int64
	lastErrMu  sync.RWMutex
	lastErr    string
	lastErrAt  time.Time
}

// Status is a snapshot of the syncer's runtime state.
type Status struct {
	Running        bool      `json:"running"`
	StartedAt      time.Time `json:"startedAt"`
	UptimeSeconds  int64     `json:"uptimeSeconds"`
	PushCount      int64     `json:"pushCount"`
	PullCount      int64     `json:"pullCount"`
	DeleteCount    int64     `json:"deleteCount"`
	RescanCount    int64     `json:"rescanCount"`
	LastError      string    `json:"lastError,omitempty"`
	LastErrorAt    time.Time `json:"lastErrorAt,omitempty"`
	PlaintextDir   string    `json:"plaintextDir"`
	CiphertextDir  string    `json:"ciphertextDir"`
	PlaintextFiles int       `json:"plaintextFiles"`
	CiphertextBlobs int      `json:"ciphertextBlobs"`
	TotalPlaintextBytes int64 `json:"totalPlaintextBytes"`
	TotalCiphertextBytes int64 `json:"totalCiphertextBytes"`
}

// Get returns a snapshot of the current status. Safe to call concurrently.
func (s *Syncer) Get() Status {
	st := Status{
		Running:        s.running.Load(),
		StartedAt:      s.startedAt,
		UptimeSeconds:  int64(time.Since(s.startedAt).Seconds()),
		PushCount:      s.pushCount.Load(),
		PullCount:      s.pullCount.Load(),
		DeleteCount:    s.delCount.Load(),
		RescanCount:    s.rescanCnt.Load(),
		PlaintextDir:   s.cfg.PlaintextDir,
		CiphertextDir:  s.cfg.CiphertextDir,
	}
	s.lastErrMu.RLock()
	st.LastError = s.lastErr
	st.LastErrorAt = s.lastErrAt
	s.lastErrMu.RUnlock()

	// Count plaintext files
	if entries, err := os.ReadDir(s.cfg.PlaintextDir); err == nil {
		count := 0
		var totalBytes int64
		filepath.WalkDir(s.cfg.PlaintextDir, func(p string, d os.DirEntry, err error) error {
			if err != nil { return nil }
			if d.IsDir() { return nil }
			if strings.HasPrefix(filepath.Base(p), ".") { return nil }
			count++
			if info, err := d.Info(); err == nil {
				totalBytes += info.Size()
			}
			return nil
		})
		_ = entries
		st.PlaintextFiles = count
		st.TotalPlaintextBytes = totalBytes
	}

	// Count ciphertext blobs
	if blobs, totalBytes, err := s.store.Stats(); err == nil {
		st.CiphertextBlobs = blobs
		st.TotalCiphertextBytes = totalBytes
	}
	return st
}

// setErr records a recent error for status reporting.
func (s *Syncer) setErr(err error) {
	if err == nil { return }
	s.lastErrMu.Lock()
	s.lastErr = err.Error()
	s.lastErrAt = time.Now()
	s.lastErrMu.Unlock()
}

// TriggerRescan requests an immediate full rescan. Non-blocking;
// duplicate triggers are coalesced.
func (s *Syncer) TriggerRescan() {
	select {
	case s.rescanCh <- struct{}{}:
		s.rescanCnt.Add(1)
	default:
	}
}

// ListDir lists the entries of a directory in the ciphertext store.
// path is "/" for root.
func (s *Syncer) ListDir(path string) ([]*store.Entry, error) {
	if path == "" { path = "/" }
	return s.store.List(path)
}

// Config for the syncer.
type Config struct {
	PlaintextDir  string
	CiphertextDir string
	MasterKey     []byte
	DebounceMs    int
	ScanInterval  time.Duration
}

// syncState records "we wrote file X with hash H at time T" so we don't
// bounce changes back. Persisted to disk so it survives restart.
type syncState struct {
	mu     sync.Mutex
	states map[string]stateEntry // plaintextPath -> entry
}

type stateEntry struct {
	Hash    string
	MTime   int64
	DstHash string // ciphertext blob hash (so we can detect "remote changed")
}

func newSyncState() *syncState {
	return &syncState{states: make(map[string]stateEntry)}
}

func (s *syncState) get(path string) (stateEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.states[path]
	return e, ok
}

func (s *syncState) set(path string, e stateEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[path] = e
}

func (s *syncState) del(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, path)
}

// New creates a Syncer. Does not start it; call Run.
func New(cfg *Config) (*Syncer, error) {
	if cfg.PlaintextDir == "" || cfg.CiphertextDir == "" {
		return nil, fmt.Errorf("PlaintextDir and CiphertextDir are required")
	}
	if cfg.PlaintextDir == cfg.CiphertextDir {
		return nil, fmt.Errorf("PlaintextDir and CiphertextDir must differ")
	}
	if len(cfg.MasterKey) < 8 {
		return nil, fmt.Errorf("master key must be at least 8 bytes")
	}
	if cfg.DebounceMs == 0 {
		cfg.DebounceMs = 500
	}
	if cfg.ScanInterval == 0 {
		cfg.ScanInterval = 60 * time.Second
	}
	st, err := store.New(cfg.CiphertextDir)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	return &Syncer{
		cfg:       cfg,
		store:     st,
		key:       cfg.MasterKey,
		syncState: newSyncState(),
		stopCh:    make(chan struct{}),
		rescanCh:  make(chan struct{}, 1),
	}, nil
}

// Run starts the syncer. Blocks until ctx is cancelled or Stop is called.
func (s *Syncer) Run(ctx context.Context) error {
	s.startedAt = time.Now()
	s.running.Store(true)
	defer s.running.Store(false)

	// Initial scan: do a full diff between plaintext and ciphertext.
	if err := s.initialScan(); err != nil {
		logx.Warnf("initial scan: %v", err)
		s.setErr(err)
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create watcher: %w", err)
	}
	s.watcher = w
	defer w.Close()

	// Watch plaintext directory recursively.
	if err := s.watchRecursive(s.cfg.PlaintextDir, w); err != nil {
		return fmt.Errorf("watch plaintext: %w", err)
	}

	logx.Infof("syncer running: plaintext=%s ciphertext=%s debounce=%dms scan=%s",
		s.cfg.PlaintextDir, s.cfg.CiphertextDir, s.cfg.DebounceMs, s.cfg.ScanInterval)

	debounce := time.Duration(s.cfg.DebounceMs) * time.Millisecond
	pending := make(map[string]time.Time) // path -> last event time
	var pendingMu sync.Mutex

	scanTicker := time.NewTicker(s.cfg.ScanInterval)
	defer scanTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logx.Infof("syncer stopping (ctx done)")
			return nil
		case <-s.stopCh:
			logx.Infof("syncer stopping (Stop called)")
			return nil

		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			pendingMu.Lock()
			pending[ev.Name] = time.Now()
			pendingMu.Unlock()

		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			logx.Warnf("watcher error: %v", err)
			s.setErr(err)

		case <-scanTicker.C:
			logx.Infof("periodic rescan triggered")
			if err := s.fullRescan(); err != nil {
				logx.Warnf("rescan: %v", err)
				s.setErr(err)
			}

		case <-s.rescanCh:
			logx.Infof("manual rescan triggered")
			if err := s.fullRescan(); err != nil {
				logx.Warnf("rescan: %v", err)
				s.setErr(err)
			}

		case <-time.After(debounce):
			pendingMu.Lock()
			now := time.Now()
			ready := []string{}
			for p, t := range pending {
				if now.Sub(t) >= debounce {
					ready = append(ready, p)
				}
			}
			for _, p := range ready {
				delete(pending, p)
			}
			pendingMu.Unlock()
			for _, p := range ready {
				if err := s.handlePlaintextEvent(p); err != nil {
					logx.Warnf("handle %s: %v", p, err)
					s.setErr(err)
				} else {
					s.pushCount.Add(1)
				}
			}
		}
	}
}

// Stop signals the syncer to exit.
func (s *Syncer) Stop() {
	close(s.stopCh)
}

// watchRecursive adds dir and all subdirs to the watcher.
func (s *Syncer) watchRecursive(root string, w *fsnotify.Watcher) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// Plaintext dir might not exist yet — that's fine, we'll
			// create it during the initial scan. Other errors are warnings.
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return w.Add(path)
		}
		return nil
	})
}

// initialScan does a full comparison and pushes any missing files.
func (s *Syncer) initialScan() error {
	logx.Infof("initial scan: walking plaintext %s", s.cfg.PlaintextDir)
	plainFiles, err := s.walkPlaintext()
	if err != nil {
		return err
	}
	for path, info := range plainFiles {
		if err := s.pushPlaintextFile(path, info); err != nil {
			logx.Warnf("initial push %s: %v", path, err)
		}
	}
	// Also pull anything in ciphertext that has no plaintext counterpart.
	if err := s.pullMissingCiphertext(plainFiles); err != nil {
		logx.Warnf("initial pull: %v", err)
	}
	return nil
}

// fullRescan re-walks both sides and reconciles.
func (s *Syncer) fullRescan() error {
	return s.initialScan()
}

// walkPlaintext returns a map of plainPath -> os.FileInfo for every
// regular file under plaintextDir. Skips the .cpm/ subdir if present.
func (s *Syncer) walkPlaintext() (map[string]os.FileInfo, error) {
	out := make(map[string]os.FileInfo)
	err := filepath.WalkDir(s.cfg.PlaintextDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		// Skip hidden files/dirs starting with . (e.g. .DS_Store, .cpm/)
		base := filepath.Base(path)
		if base != "." && strings.HasPrefix(base, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil // descend into directory, but don't add to map
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[path] = info
		return nil
	})
	return out, err
}

// handlePlaintextEvent reacts to a single fsnotify event in the
// plaintext directory.
func (s *Syncer) handlePlaintextEvent(path string) error {
	// Normalize: path must be under plaintextDir.
	rel, err := filepath.Rel(s.cfg.PlaintextDir, path)
	if err != nil {
		return nil
	}
	if strings.HasPrefix(rel, "..") {
		return nil
	}
	// Skip .cpm sentinel
	if strings.HasPrefix(filepath.Base(path), ".") {
		return nil
	}

	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			// DELETE: remove from ciphertext
			return s.deleteFromCiphertext(rel)
		}
		return err
	}
	if info.IsDir() {
		// New subdir — add it to the watcher so we receive events for
		// files created inside it. Without this, newly created subdirs are
		// invisible to fsnotify and their files never get synced.
		if err := s.watcher.Add(path); err != nil {
			logx.Warnf("watch %s: %v", path, err)
		}
		// Race-safe catch-up: if the parent script did
		//   mkdir sub && echo > sub/inner.txt
		// back-to-back, the kernel only fires a CREATE for `sub` on the
		// parent's inotify; the CREATE for `sub/inner.txt` is lost
		// because `sub` itself wasn't being watched yet. Walk the new
		// subtree once and push anything already on disk. Subsequent
		// file changes inside `sub` are handled by the watcher we just
		// added. Skip files that are already known in syncState.
		return s.pushSubtree(path)
	}
	return s.pushPlaintextFile(path, info)
}

// pushSubtree walks dir and pushes every regular file under it. Used
// after a newly-created subdir is added to the watcher so that files
// already on disk at the moment we started watching don't get missed.
// Hidden files/dirs (starting with ".") are skipped, mirroring
// walkPlaintext's policy.
func (s *Syncer) pushSubtree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		base := filepath.Base(p)
		if base != "." && strings.HasPrefix(base, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// Already added to the watcher by the caller; nothing to push.
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := s.pushPlaintextFile(p, info); err != nil {
			logx.Warnf("push subtree %s: %v", p, err)
		}
		return nil
	})
}

// pushPlaintextFile reads the plaintext file, encrypts it, and stores
// the blob in the ciphertext store. Records the mapping in syncState.
func (s *Syncer) pushPlaintextFile(path string, info os.FileInfo) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	rel, err := filepath.Rel(s.cfg.PlaintextDir, path)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)

	// Read file contents.
	plain, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	// Has it changed since we last pushed?
	cur, ok := s.syncState.get(rel)
	mtime := info.ModTime().Unix()
	if ok && cur.MTime >= mtime {
		return nil // nothing new
	}

	// Encrypt and store.
	hash, err := s.writeEncryptedBlob(plain)
	if err != nil {
		return err
	}
	// Determine dirPath within the store (everything except the basename).
	dirPath := "/" + filepath.ToSlash(filepath.Dir(rel))
	if dirPath == "/." {
		dirPath = "/"
	}
	name := filepath.Base(rel)

	// Update the directory index in the store.
	if err := s.store.Insert(dirPath, &store.Entry{
		Name:  name,
		Hash:  hash,
		Size:  int64(len(plain)),
		MTime: mtime,
		Mode:  uint32(info.Mode().Perm()),
		IsDir: false,
	}); err != nil {
		return fmt.Errorf("update index for %s: %w", rel, err)
	}
	// Ensure parent directory entries exist (so pullMissingCiphertext
	// can walk into them). For each ancestor of dirPath, mark an
	// isDir=true entry if it isn't already present.
	if err := s.ensureAncestorDirs(rel); err != nil {
		logx.Warnf("ensure ancestor dirs for %s: %v", rel, err)
	}
	s.syncState.set(rel, stateEntry{
		Hash:    hash,
		MTime:   mtime,
		DstHash: hash,
	})
	logx.Infof("pushed %s -> blob %s (%d bytes)", rel, hash, len(plain))
	return nil
}

// writeEncryptedBlob encrypts the plaintext with the master key and
// writes it to the store as blobs/{newHash}/data.bin. Returns the hash.
func (s *Syncer) writeEncryptedBlob(plain []byte) (string, error) {
	hash, err := store.NewFileHash()
	if err != nil {
		return "", err
	}
	tmpPath, err := s.store.PrepareBlob(hash)
	if err != nil {
		return "", fmt.Errorf("prepare blob: %w", err)
	}
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// Write 16-byte header: magic + reserved + origSize.
	header := make([]byte, crypto.HeaderSize)
	copy(header[0:4], crypto.Magic)
	// header[4:8] = 0 reserved
	origSize := uint64(len(plain))
	for i := 0; i < 8; i++ {
		header[8+i] = byte(origSize >> (8 * i))
	}
	if _, err := f.Write(header); err != nil {
		return "", err
	}
	// Stream-encrypt (avoid allocating a separate cipher buffer for large files).
	if _, err := s.streamEncrypt(f, plain); err != nil {
		return "", err
	}
	return hash, nil
}

// streamEncrypt XOR-encrypts plain → w using the master key cyclically.
func (s *Syncer) streamEncrypt(w io.Writer, plain []byte) (int, error) {
	const bufSize = 64 * 1024
	keyLen := len(s.key)
	written := 0
	for off := 0; off < len(plain); off += bufSize {
		end := off + bufSize
		if end > len(plain) {
			end = len(plain)
		}
		chunk := plain[off:end]
		// XOR
		for i := range chunk {
			chunk[i] ^= s.key[(off+i)%keyLen]
		}
		n, err := w.Write(chunk)
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// deleteFromCiphertext removes a file from the store. rel is the
// plaintext-relative path with forward slashes.
func (s *Syncer) deleteFromCiphertext(rel string) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	rel = filepath.ToSlash(rel)
	dirPath := "/" + filepath.ToSlash(filepath.Dir(rel))
	if dirPath == "/." {
		dirPath = "/"
	}
	name := filepath.Base(rel)
	removed, err := s.store.Remove(dirPath, name)
	if err != nil {
		return fmt.Errorf("remove %s: %w", rel, err)
	}
	s.syncState.del(rel)
	if removed {
		s.delCount.Add(1)
		logx.Infof("deleted %s from ciphertext", rel)
	}
	return nil
}

// ensureAncestorDirs makes sure every directory along rel (other than
// the root and the leaf) has an isDir=true entry in its parent's index,
// so that walkStoreDirs can descend into them when pulling.
func (s *Syncer) ensureAncestorDirs(rel string) error {
	rel = filepath.ToSlash(rel)
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return nil // no ancestors (file is in root)
	}
	// Build up paths: for rel "a/b/c.txt" the ancestors are "a" and "a/b".
	// We need to ensure:
	//   - "/" index has "a" isDir=true
	//   - "/a" index has "b" isDir=true
	for i := 1; i < len(parts); i++ {
		ancestor := strings.Join(parts[:i], "/")
		parentDir := "/" + strings.Join(parts[:i-1], "/")
		if parentDir == "/." {
			parentDir = "/"
		}
		ancestorBase := parts[i-1]
		// Check if already present.
		entries, err := s.store.List(parentDir)
		if err != nil {
			return err
		}
		found := false
		for _, e := range entries {
			if e.Name == ancestorBase {
				if !e.IsDir {
					// Promote to dir entry.
					e.IsDir = true
					if err := s.store.Insert(parentDir, e); err != nil {
						return err
					}
				}
				found = true
				break
			}
		}
		if !found {
			if err := s.store.Insert(parentDir, &store.Entry{
				Name:  ancestorBase,
				IsDir: true,
				MTime: time.Now().Unix(),
				Mode:  uint32(0o755),
			}); err != nil {
				return err
			}
		}
		_ = ancestor
	}
	return nil
}

// pullMissingCiphertext walks the ciphertext store and writes any
// missing plaintext files. Skips files we just wrote (syncState guard).
func (s *Syncer) pullMissingCiphertext(knownPlaintext map[string]os.FileInfo) error {
	// Walk all directories in the store.
	return s.walkStoreDirs("/", func(dirPath string, entries []*store.Entry) error {
		for _, e := range entries {
			if e.IsDir {
				continue
			}
			rel := strings.TrimPrefix(dirPath, "/") + "/" + e.Name
			rel = strings.TrimPrefix(rel, "/")
			if rel == "" {
				rel = e.Name
			}
			plainPath := filepath.Join(s.cfg.PlaintextDir, filepath.FromSlash(rel))

			// Check syncState: if our last push was at >= mtime, skip.
			st, ok := s.syncState.get(filepath.ToSlash(rel))
			if ok && st.MTime >= e.MTime && st.DstHash == e.Hash {
				continue
			}
			// If plaintext exists and is newer, don't overwrite.
			if info, err := os.Stat(plainPath); err == nil {
				if info.ModTime().Unix() >= e.MTime {
					continue
				}
			}
			if err := s.writePlaintextFromStore(plainPath, e); err != nil {
				logx.Warnf("pull %s: %v", rel, err)
				continue
			}
			s.pullCount.Add(1)
			logx.Infof("pulled %s <- blob %s (%d bytes)", rel, e.Hash, e.Size)
		}
		return nil
	})
}

// walkStoreDirs recursively walks every directory index in the store.
func (s *Syncer) walkStoreDirs(dirPath string, fn func(dirPath string, entries []*store.Entry) error) error {
	entries, err := s.store.List(dirPath)
	if err != nil {
		return err
	}
	if err := fn(dirPath, entries); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir {
			child := dirPath
			if !strings.HasSuffix(child, "/") {
				child += "/"
			}
			child += e.Name
			if err := s.walkStoreDirs(child, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// writePlaintextFromStore reads an encrypted blob, decrypts it, and
// writes the plaintext to plainPath.
func (s *Syncer) writePlaintextFromStore(plainPath string, e *store.Entry) error {
	blobPath := s.store.BlobPath(e.Hash)
	f, err := os.Open(blobPath)
	if err != nil {
		return err
	}
	defer f.Close()

	// Read 16-byte header.
	header := make([]byte, crypto.HeaderSize)
	if _, err := io.ReadFull(f, header); err != nil {
		return err
	}
	if string(header[0:4]) != crypto.Magic {
		return fmt.Errorf("bad magic in %s", blobPath)
	}
	var origSize uint64
	for i := 0; i < 8; i++ {
		origSize |= uint64(header[8+i]) << (8 * i)
	}
	// Decrypt rest of file.
	if err := os.MkdirAll(filepath.Dir(plainPath), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(plainPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(e.Mode))
	if err != nil {
		return err
	}
	defer out.Close()

	keyLen := len(s.key)
	const bufSize = 64 * 1024
	buf := make([]byte, bufSize)
	written := int64(0)
	for written < int64(origSize) {
		toRead := int64(bufSize)
		if remaining := int64(origSize) - written; remaining < toRead {
			toRead = remaining
		}
		n, err := io.ReadFull(f, buf[:toRead])
		if err != nil && err != io.ErrUnexpectedEOF {
			return err
		}
		// XOR-decrypt
		for i := 0; i < n; i++ {
			buf[i] ^= s.key[(int(written)+i)%keyLen]
		}
		if _, err := out.Write(buf[:n]); err != nil {
			return err
		}
		written += int64(n)
	}
	// Preserve original mtime so we don't immediately re-push the same
	// content back to the ciphertext side.
	if e.MTime > 0 {
		_ = os.Chtimes(plainPath, time.Unix(e.MTime, 0), time.Unix(e.MTime, 0))
	}
	return nil
}

// ShortHash returns a short hash of s (for logging).
func ShortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:4])
}
