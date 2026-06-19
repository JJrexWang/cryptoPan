// Package web provides the cryptoPan HTTP/Web UI server.
//
// Endpoints:
//
//	GET  /                 Dashboard (status + recent events)
//	GET  /browse?path=...  Directory browser
//	GET  /download?path=.. Download a file
//	POST /upload?path=...  Upload a file (multipart/form-data)
//	POST /delete           Delete a file (JSON body: {"path": "..."})
//	POST /mkdir            Create a directory (JSON body: {"path": "..."})
//	POST /rescan           Trigger a full rescan
//	GET  /logs?n=100       Recent log events
//	GET  /api/status       JSON status snapshot
//	GET  /api/info         JSON config info (no master key)
//	GET  /healthz          Liveness check (no auth)
package web

import (
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jjrex/cryptopan/internal/logx"
	"github.com/jjrex/cryptopan/internal/sync"
	"github.com/jjrex/cryptopan/internal/store"
)

//go:embed templates/*
var tmplFS embed.FS

// Options for the web server.
type Options struct {
	// Bind address, e.g. "127.0.0.1" or "0.0.0.0"
	Bind string
	// Port (e.g. 8080)
	Port int
	// Basic auth credentials. Empty user = no auth (LOCALHOST only).
	User     string
	Password string
}

// Server wraps the syncer and exposes the HTTP API.
type Server struct {
	syncer *sync.Syncer
	opts   Options
	tmpl   *template.Template
}

// New creates a new web server.
func New(syncer *sync.Syncer, opts Options) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcMap).ParseFS(tmplFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	return &Server{
		syncer: syncer,
		opts:   opts,
		tmpl:   tmpl,
	}, nil
}

// Start blocks running the HTTP server until the listener is closed.
func (s *Server) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleDashboard)
	mux.HandleFunc("/browse", s.handleBrowse)
	mux.HandleFunc("/download", s.handleDownload)
	mux.HandleFunc("/upload", s.handleUpload)
	mux.HandleFunc("/delete", s.handleDelete)
	mux.HandleFunc("/mkdir", s.handleMkdir)
	mux.HandleFunc("/rescan", s.handleRescan)
	mux.HandleFunc("/logs", s.handleLogs)
	mux.HandleFunc("/api/status", s.handleAPIStatus)
	mux.HandleFunc("/api/info", s.handleAPIInfo)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	addr := fmt.Sprintf("%s:%d", s.opts.Bind, s.opts.Port)
	logx.Infof("web UI: http://%s (auth=%v)", addr, s.opts.User != "")

	srv := &http.Server{
		Addr:              addr,
		Handler:           s.middleware(mux),
		ReadHeaderTimeout: 30 * time.Second,
	}
	return srv.ListenAndServe()
}

func (s *Server) middleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /healthz is always public (used by Docker healthcheck)
		if r.URL.Path == "/healthz" {
			h.ServeHTTP(w, r)
			return
		}
		// Auth: if user is set, require basic auth.
		if s.opts.User != "" {
			user, pass, ok := r.BasicAuth()
			if !ok ||
				subtle.ConstantTimeCompare([]byte(user), []byte(s.opts.User)) != 1 ||
				subtle.ConstantTimeCompare([]byte(pass), []byte(s.opts.Password)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="cryptoPan"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		} else {
			// No auth configured: refuse to listen on public interfaces.
			host, _, _ := net.SplitHostPort(r.Host)
			if host == "" {
				host = r.Host
			}
			if !isLocalhost(host) {
				logx.Warnf("web: refusing non-localhost request from %s (no auth configured)", r.RemoteAddr)
				http.Error(w, "Web UI requires CRYPTOPAN_WEB_USER/PASSWORD when bound to non-localhost", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func isLocalhost(host string) bool {
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// ---- Handlers ----

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data := map[string]any{
		"Status":       s.syncer.Get(),
		"RecentLogs":   logx.ParseRecent(20),
		"Title":        "cryptoPan Dashboard",
		"BodyTemplate": "dashboard",
	}
	s.render(w, "layout", data)
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = "/"
	}
	entries, err := s.syncer.ListDir(p)
	if err != nil {
		http.Error(w, "list: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Sort: directories first, then by name
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	data := map[string]any{
		"Status":       s.syncer.Get(),
		"Path":         p,
		"Parent":       parentPath(p),
		"Entries":      entries,
		"Title":        "Browse: " + p,
		"BodyTemplate": "browse",
	}
	s.render(w, "layout", data)
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	// Map ciphertext path to plaintext file (decrypt on the fly).
	plainPath, err := s.resolvePlaintext(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	// Find blob entry for size
	e, err := s.findEntry(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	f, err := os.Open(plainPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filepath.Base(plainPath)))
	w.Header().Set("X-Decrypted-Bytes", strconv.FormatInt(e.Size, 10))
	_, _ = io.Copy(w, f)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	targetDir := r.URL.Query().Get("path")
	if targetDir == "" {
		targetDir = "/"
	}
	// Multipart with max 100MB
	if err := r.ParseMultipartForm(100 << 20); err != nil {
		http.Error(w, "parse: "+err.Error(), http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "form: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	plainDir, err := s.resolvePlaintextDir(targetDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		http.Error(w, "mkdir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	dst := filepath.Join(plainDir, filepath.Base(header.Filename))
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		http.Error(w, "open: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer out.Close()
	written, err := io.Copy(out, file)
	if err != nil {
		http.Error(w, "write: "+err.Error(), http.StatusInternalServerError)
		return
	}
	logx.Infof("web: uploaded %s (%d bytes) to %s", header.Filename, written, plainDir)
	// Redirect back to the directory listing
	http.Redirect(w, r, "/browse?path="+url.QueryEscape(targetDir), http.StatusSeeOther)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "json: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Delete from plaintext; syncer will detect and remove from ciphertext.
	plainPath, err := s.resolvePlaintext(body.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := os.RemoveAll(plainPath); err != nil {
		http.Error(w, "remove: "+err.Error(), http.StatusInternalServerError)
		return
	}
	logx.Infof("web: deleted %s", body.Path)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "json: "+err.Error(), http.StatusBadRequest)
		return
	}
	plainDir, err := s.resolvePlaintextDir(body.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	full := filepath.Join(plainDir, filepath.Base(body.Name))
	if err := os.MkdirAll(full, 0o755); err != nil {
		http.Error(w, "mkdir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	logx.Infof("web: created dir %s", full)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleRescan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	s.syncer.TriggerRescan()
	logx.Infof("web: rescan triggered")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 {
		n = 100
	}
	data := map[string]any{
		"Status":       s.syncer.Get(),
		"Events":       logx.ParseRecent(n),
		"Title":        "Recent Logs",
		"BodyTemplate": "logs",
	}
	s.render(w, "layout", data)
}

func (s *Server) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.syncer.Get())
}

func (s *Server) handleAPIInfo(w http.ResponseWriter, r *http.Request) {
	st := s.syncer.Get()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"version":          "0.6.0",
		"plaintextDir":     st.PlaintextDir,
		"ciphertextDir":    st.CiphertextDir,
		"startedAt":        st.StartedAt,
		"uptimeSeconds":    st.UptimeSeconds,
		"plaintextFiles":   st.PlaintextFiles,
		"ciphertextBlobs":  st.CiphertextBlobs,
	})
}

// ---- helpers ----

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Layout is the base; data must include "BodyTemplate" pointing to
	// the inner template ("dashboard", "browse", "logs").
	if err := s.tmpl.ExecuteTemplate(w, "layout", data); err != nil {
		http.Error(w, "template: "+err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) resolvePlaintext(vpath string) (string, error) {
	if vpath == "" || vpath == "/" {
		return s.syncer.Get().PlaintextDir, nil
	}
	// Sanitize: forbid ".."
	clean := filepath.Clean("/" + vpath)
	if strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid path: %q", vpath)
	}
	full := filepath.Join(s.syncer.Get().PlaintextDir, clean)
	return full, nil
}

func (s *Server) resolvePlaintextDir(vpath string) (string, error) {
	if vpath == "" {
		vpath = "/"
	}
	clean := filepath.Clean("/" + vpath)
	if strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid path: %q", vpath)
	}
	return filepath.Join(s.syncer.Get().PlaintextDir, clean), nil
}

func (s *Server) findEntry(vpath string) (*store.Entry, error) {
	if vpath == "" || vpath == "/" {
		return nil, fmt.Errorf("path is a directory")
	}
	dir := "/" + filepath.ToSlash(filepath.Dir(vpath))
	if dir == "/." {
		dir = "/"
	}
	name := filepath.Base(vpath)
	entries, err := s.syncer.ListDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name == name {
			return e, nil
		}
	}
	return nil, fmt.Errorf("not found: %q", vpath)
}

func parentPath(p string) string {
	if p == "" || p == "/" {
		return ""
	}
	parent := filepath.Dir(p)
	if parent == "." {
		parent = "/"
	}
	return parent
}

// shortenHex returns the first n hex chars of a longer hex string.
func shortenHex(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ShortKeyFingerprint returns a short, non-reversible fingerprint of a hex key.
func ShortKeyFingerprint(hexKey string) string {
	raw, err := hex.DecodeString(hexKey)
	if err != nil || len(raw) < 4 {
		return "?"
	}
	return hex.EncodeToString(raw[:4]) // 8 hex chars
}

// ---- template helpers ----

var funcMap = template.FuncMap{
	"shortenHex":     shortenHex,
	"humanBytes":     humanBytes,
	"fmtTime":        fmtTime,
	"fmtTimeShort":   fmtTimeShort,
	"pathJoin":       pathJoin,
	"pathBreadcrumb": pathBreadcrumb,
}

func humanBytes(n int64) string {
	const k = 1024
	if n < k {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(k), 0
	for n2 := n / k; n2 >= k; n2 /= k {
		div *= k
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Format("2006-01-02 15:04:05")
}

func fmtTimeShort(epochSec int64) string {
	if epochSec == 0 {
		return "—"
	}
	return time.Unix(epochSec, 0).Format("2006-01-02 15:04")
}

func pathJoin(parts ...string) string {
	return filepath.ToSlash(filepath.Join(parts...))
}

// pathBreadcrumb returns ["Vault", "subdir1", "subdir2", "file.txt"] for "/subdir1/subdir2/file.txt"
func pathBreadcrumb(p string) []map[string]string {
	if p == "" {
		p = "/"
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	out := []map[string]string{{"Name": "Vault", "Path": "/"}}
	acc := "/"
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i > 0 {
			acc += "/"
		}
		acc += part
		out = append(out, map[string]string{"Name": part, "Path": acc})
	}
	return out
}