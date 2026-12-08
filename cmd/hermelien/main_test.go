package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVAPIDKeyInDataDir(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "journal.db")
	cfg, path, err := loadPush(db, " http://127.0.0.1:9/sub/ ,, http://[::1]:9/ ")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "vapid.pem"); path != want {
		t.Fatalf("key path %q, want %q", path, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v, want 0600", fi.Mode().Perm())
	}
	if cfg.VAPID == nil || cfg.Sender == nil || cfg.Sender.VAPID != cfg.VAPID {
		t.Fatalf("config not wired: %+v", cfg)
	}
	if got := cfg.AllowEndpoints; len(got) != 2 || got[0] != "http://127.0.0.1:9/sub/" || got[1] != "http://[::1]:9/" {
		t.Fatalf("allow endpoints %q", got)
	}

	again, _, err := loadPush(db, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.VAPID.PublicKey() != cfg.VAPID.PublicKey() {
		t.Fatal("second start made a new key")
	}
	if again.AllowEndpoints != nil {
		t.Fatalf("allow endpoints %q, want none", again.AllowEndpoints)
	}
}

func TestVAPIDKeyUnreadable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vapid.pem"), []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadPush(filepath.Join(dir, "journal.db"), ""); err == nil {
		t.Fatal("a broken key file was accepted")
	}
}
