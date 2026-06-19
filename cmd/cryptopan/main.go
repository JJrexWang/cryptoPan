// Command cryptopan is the CryptoPan entry point.
//
// v0.6.0: web UI (cryptopan serve).
// v0.5.0: standard Docker image distribution.
// v0.4.0: replaced FUSE mount with a userspace bidirectional sync
// daemon. The `sync` subcommand runs the syncer; `mount` is kept for
// reference but no longer the recommended path.
//
// Subcommands:
//
//	genkey    Generate a random 16-byte key (hex)
//	init      Create a fresh config in a directory
//	sync      Run the bidirectional sync daemon (v0.4.0+, userspace)
//	serve     Run sync daemon + web UI (v0.6.0+)
//	mount     Mount the FUSE filesystem (v0.1-v0.3, requires root)
//	unmount   Unmount the FUSE filesystem (fusermount)
//	info      Print vault status
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jjrex/cryptopan/internal/config"
	cpfuse "github.com/jjrex/cryptopan/internal/fuse"
	"github.com/jjrex/cryptopan/internal/logx"
	"github.com/jjrex/cryptopan/internal/store"
	cpsync "github.com/jjrex/cryptopan/internal/sync"
	cpweb "github.com/jjrex/cryptopan/internal/web"
)

const usage = `cryptopan — single-key XOR obfuscation for cloud drives

Usage:
  cryptopan <command> [flags]

Commands:
  genkey                        Generate a random 16-byte key (prints hex)
  init  <configDir>             Create a new config.yaml in <configDir>
  sync   <configPath>           Run the v0.4.0+ sync daemon (userspace)
  serve  <configPath>           Run sync daemon + web UI (v0.6.0+)
  mount  <configPath>           Mount the FUSE filesystem (v0.1-v0.3, requires root)
  unmount <mountPoint>          Unmount the FUSE filesystem (fusermount)
  info   <configPath>           Print vault status
  version                       Print version

Examples:
  cryptopan genkey
  cryptopan init /etc/cryptopan
  cryptopan sync /etc/cryptopan/cryptopan.yaml
  cryptopan serve /etc/cryptopan/cryptopan.yaml --port 8080
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "genkey":
		err = runGenKey(args)
	case "init":
		err = runInit(args)
	case "sync":
		err = runSync(args)
	case "serve":
		err = runServe(args)
	case "mount":
		err = runMount(args)
	case "unmount":
		err = runUnmount(args)
	case "info":
		err = runInfo(args)
	case "version", "-v", "--version":
		fmt.Println("cryptopan 0.6.0")
		return
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cryptopan %s: %v\n", cmd, err)
		os.Exit(1)
	}
}

func runGenKey(args []string) error {
	fs := flag.NewFlagSet("genkey", flag.ExitOnError)
	bytes := fs.Int("bytes", 16, "key length in bytes (8-32 recommended)")
	fs.Parse(args)
	b := make([]byte, *bytes)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	fmt.Println(hex.EncodeToString(b))
	return nil
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	key := fs.String("key", "", "hex key (if empty, generate one)")
	ciphertextDir := fs.String("ciphertext", "", "ciphertext (cloud) directory")
	plaintextDir := fs.String("plaintext", "", "plaintext directory")
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 1 {
		return errors.New("init: expected exactly one positional arg: <configDir>")
	}
	configDir := rest[0]
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return err
	}
	if *key == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		*key = hex.EncodeToString(b)
	}
	if *ciphertextDir == "" {
		return errors.New("--ciphertext is required")
	}
	if *plaintextDir == "" {
		return errors.New("--plaintext is required")
	}
	cfgPath := filepath.Join(configDir, "cryptopan.yaml")
	yaml := fmt.Sprintf(`masterKey: %q
ciphertextDir: %q
plaintextDir: %q
logFile: %q
sync:
  debounceMs: 500
  conflictPolicy: mtime-newer-wins
  scanIntervalSeconds: 60
`, *key, *ciphertextDir, *plaintextDir, filepath.Join(configDir, "cryptopan.log"))
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %s\nkey: %s\n", cfgPath, *key)
	return nil
}

// runServe starts the sync daemon AND a web UI in the same process.
// Blocks until SIGINT/SIGTERM.
func runServe(args []string) error {
	rest := []string(nil)
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	portFlag := fs.Int("port", 0, "HTTP port for web UI (default: from config web.port, else 8080)")
	bindFlag := fs.String("bind", os.Getenv("CRYPTOPAN_WEB_BIND"), "bind address (default: from CRYPTOPAN_WEB_BIND or config web.bind, else 127.0.0.1)")
	webUser := fs.String("web-user", os.Getenv("CRYPTOPAN_WEB_USER"), "basic auth user (overrides CRYPTOPAN_WEB_USER)")
	webPass := fs.String("web-password", os.Getenv("CRYPTOPAN_WEB_PASSWORD"), "basic auth password (overrides CRYPTOPAN_WEB_PASSWORD)")
	cfgFlag := fs.String("config", "", "path to cryptopan.yaml (alternative to positional arg)")
	fs.Parse(args)
	rest = fs.Args()
	cfgPath := *cfgFlag
	if cfgPath == "" {
		if len(rest) != 1 {
			return errors.New("serve: expected exactly one positional arg: <configPath> (or use --config)")
		}
		cfgPath = rest[0]
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	// Resolve effective bind/port: flag > env (CRYPTOPAN_WEB_BIND already used as default) > config > fallback
	bind := *bindFlag
	if bind == "" {
		bind = cfg.Web.Bind
	}
	port := *portFlag
	if port == 0 {
		if envPort := os.Getenv("CRYPTOPAN_WEB_PORT"); envPort != "" {
			if n, err := strconv.Atoi(envPort); err == nil {
				port = n
			}
		}
	}
	if port == 0 {
		port = cfg.Web.Port
	}
	if port == 0 {
		port = 8080
	}
	logFile, err := logx.InitFile(cfg.LogFile)
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	logx.Infof("starting cryptopan serve; config=%s plaintext=%s ciphertext=%s web=%s:%d auth=%v",
		cfgPath, cfg.PlaintextDir, cfg.CiphertextDir, bind, port, *webUser != "")

	if err := os.MkdirAll(cfg.PlaintextDir, 0o755); err != nil {
		return fmt.Errorf("create plaintext dir: %w", err)
	}

	sc, err := cpsync.New(&cpsync.Config{
		PlaintextDir:  cfg.PlaintextDir,
		CiphertextDir: cfg.CiphertextDir,
		MasterKey:     key,
		DebounceMs:    cfg.Sync.DebounceMs,
		ScanInterval:  time.Duration(cfg.Sync.ScanIntervalSeconds) * time.Second,
	})
	if err != nil {
		return err
	}
	srv, err := cpweb.New(sc, cpweb.Options{
		Bind:     bind,
		Port:     port,
		User:     *webUser,
		Password: *webPass,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		logx.Infof("received signal; shutting down")
		cancel()
	}()

	// Run sync + web concurrently. If either fails, cancel the other.
	errCh := make(chan error, 2)
	go func() { errCh <- sc.Run(ctx) }()
	go func() {
		if err := srv.Start(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		} else {
			errCh <- nil
		}
	}()

	// Wait for first error (or context done).
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			cancel()
			return err
		}
	}
	return nil
}

// runSync starts the v0.4.0+ userspace bidirectional sync daemon.
// Blocks until SIGINT/SIGTERM.
func runSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 1 {
		return errors.New("sync: expected exactly one positional arg: <configPath>")
	}
	cfgPath := rest[0]
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	logFile, err := logx.InitFile(cfg.LogFile)
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	logx.Infof("starting cryptopan sync; config=%s plaintext=%s ciphertext=%s debounce=%dms scan=%ds",
		cfgPath, cfg.PlaintextDir, cfg.CiphertextDir, cfg.Sync.DebounceMs, cfg.Sync.ScanIntervalSeconds)

	// Ensure plaintext dir exists (we manage it; we don't create it for
	// the user since install_callback already did that).
	if err := os.MkdirAll(cfg.PlaintextDir, 0o755); err != nil {
		return fmt.Errorf("create plaintext dir: %w", err)
	}

	sc, err := cpsync.New(&cpsync.Config{
		PlaintextDir:  cfg.PlaintextDir,
		CiphertextDir: cfg.CiphertextDir,
		MasterKey:     key,
		DebounceMs:    cfg.Sync.DebounceMs,
		ScanInterval:  time.Duration(cfg.Sync.ScanIntervalSeconds) * time.Second,
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// SIGINT/SIGTERM → cancel
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		logx.Infof("received signal; shutting down")
		cancel()
	}()
	return sc.Run(ctx)
}

// runMount is the v0.1-v0.3 FUSE mount (kept for reference; v0.4.0+
// uses the sync daemon instead and does not need CAP_SYS_ADMIN).
func runMount(args []string) error {
	fs := flag.NewFlagSet("mount", flag.ExitOnError)
	foreground := fs.Bool("foreground", true, "run in foreground (default true)")
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 1 {
		return errors.New("mount: expected exactly one positional arg: <configPath>")
	}
	cfgPath := rest[0]
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	logFile, err := logx.InitFile(cfg.LogFile)
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	// v0.4.0 prefers plaintextDir (new name); fall back to mountPoint (legacy).
	plaintextDir := cfg.PlaintextDir
	if plaintextDir == "" {
		plaintextDir = cfg.MountPoint
	}
	logx.Infof("starting cryptopan (FUSE legacy); config=%s source=%s mount=%s readOnly=%v",
		cfgPath, cfg.CiphertextDir, plaintextDir, false)
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	st, err := store.New(cfg.CiphertextDir)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	fsImpl := cpfuse.New(st, key, cpfuse.FuseOpts{
		AllowOther: true,
		UID:        0,
		GID:        0,
		ReadOnly:   false,
	})
	server, err := fsImpl.Mount(plaintextDir)
	if err != nil {
		return err
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		logx.Infof("unmounting on signal")
		_ = server.Unmount()
	}()
	if *foreground {
		server.Wait()
	} else {
		logx.Infof("running in background; use cryptopan unmount to stop")
	}
	return nil
}

func runUnmount(args []string) error {
	if len(args) != 1 {
		return errors.New("unmount: expected exactly one positional arg: <mountPoint>")
	}
	mp := args[0]
	if path, err := exec.LookPath("fusermount3"); err == nil {
		cmd := exec.Command(path, "-u", mp)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		fmt.Printf("unmounted %s\n", mp)
		return nil
	}
	if path, err := exec.LookPath("fusermount"); err == nil {
		cmd := exec.Command(path, "-u", mp)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		fmt.Printf("unmounted %s\n", mp)
		return nil
	}
	return errors.New("fusermount not found")
}

func runInfo(args []string) error {
	if len(args) != 1 {
		return errors.New("info: expected exactly one positional arg: <configPath>")
	}
	cfg, err := config.Load(args[0])
	if err != nil {
		return err
	}
	plaintextDir := cfg.PlaintextDir
	if plaintextDir == "" {
		plaintextDir = cfg.MountPoint
	}
	fmt.Printf("config: %s\n", args[0])
	fmt.Printf("  masterKey:     %s...\n", truncateStr(cfg.MasterKey, 16))
	fmt.Printf("  ciphertextDir: %s\n", cfg.CiphertextDir)
	fmt.Printf("  plaintextDir:  %s\n", plaintextDir)
	fmt.Printf("  sync.debounce: %dms\n", cfg.Sync.DebounceMs)
	fmt.Printf("  sync.policy:   %s\n", cfg.Sync.ConflictPolicy)

	st, err := store.New(cfg.CiphertextDir)
	if err != nil {
		return err
	}
	rootEntries, err := st.List("/")
	if err != nil {
		return err
	}
	fmt.Printf("vault:\n  root entries: %d\n", len(rootEntries))
	for _, e := range rootEntries {
		kind := "file"
		if e.IsDir {
			kind = "dir "
		}
		fmt.Printf("    %s %8d  %s\n", kind, e.Size, e.Name)
	}
	return nil
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + strings.Repeat("…", 1)
}
