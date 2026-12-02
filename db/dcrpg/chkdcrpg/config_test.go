package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

func TestLogWriterNilRotatorAndDefaultLogPath(t *testing.T) {
	// Writing before initializeLogging (logRotator == nil) must not panic.
	logRotator = nil
	if _, err := (logWriter{}).Write([]byte("startup check\n")); err != nil {
		t.Fatalf("logWriter.Write with nil logRotator failed: %v", err)
	}

	// Empty LogPath must resolve to filepath.Join(AppDirectory, "logs"), not double AppDirectory.
	flag.Parse()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = os.Args[:1]

	appDir := t.TempDir()
	cfgPath := filepath.Join(appDir, "chkdcrpg.conf")
	if err := os.WriteFile(cfgPath, nil, 0600); err != nil {
		t.Fatalf("write temp conf: %v", err)
	}
	t.Setenv("CHKDCRPG_APPDIR_PATH", appDir)
	t.Setenv("CHKDCRPG_LOG_PATH", "")
	t.Setenv("CHKDCRPG_CONFIG_PATH", cfgPath)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	want := filepath.Join(appDir, defaultLogDirname)
	if cfg.LogPath != want {
		t.Fatalf("cfg.LogPath = %q, want %q", cfg.LogPath, want)
	}
}

func TestLoadConfigQuietAndLogDir(t *testing.T) {
	flag.Parse()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	appDir := t.TempDir()
	customLogDir := filepath.Join(appDir, "custom-logs")
	cfgPath := filepath.Join(appDir, "chkdcrpg.conf")
	if err := os.WriteFile(cfgPath, nil, 0600); err != nil {
		t.Fatalf("write temp conf: %v", err)
	}
	t.Setenv("CHKDCRPG_APPDIR_PATH", appDir)
	t.Setenv("CHKDCRPG_LOG_PATH", "")
	t.Setenv("CHKDCRPG_CONFIG_PATH", cfgPath)
	os.Args = []string{origArgs[0], "--quiet", "--logdir", customLogDir}

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if cfg.DebugLevel != "error" {
		t.Fatalf("cfg.DebugLevel = %q, want %q when --quiet is set", cfg.DebugLevel, "error")
	}
	if cfg.LogPath != customLogDir {
		t.Fatalf("cfg.LogPath = %q, want %q when --logdir is set", cfg.LogPath, customLogDir)
	}
}
