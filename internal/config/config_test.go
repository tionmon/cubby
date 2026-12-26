package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseByteSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"64MiB", 64 * 1024 * 1024},
		{"100MB", 100 * 1000 * 1000},
		{"2GiB", 2 * 1024 * 1024 * 1024},
		{"512KiB", 512 * 1024},
		{"1024", 1024},
		{"10B", 10},
	}
	for _, tc := range cases {
		got, err := ParseByteSize(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseByteSize(%q) = (%d, %v), want (%d, nil)", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseByteSize("bad"); err == nil {
		t.Fatal("expected error for invalid size")
	}
}

func TestMergePriority(t *testing.T) {
	dir := t.TempDir()
	tomlPath := filepath.Join(dir, "cubby.toml")
	if err := os.WriteFile(tomlPath, []byte(`
listen = ":9000"
data_dir = "./from-toml"
memory_limit = "96MiB"
[share]
code_length = 8
[guest]
upload_enabled = true
`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CUBBY_LISTEN", ":9001")
	t.Setenv("STORAGE_1_NAME", "R2 Bucket")
	t.Setenv("STORAGE_1_TYPE", "s3")
	t.Setenv("STORAGE_1_ENDPOINT", "https://r2.example.com")
	t.Setenv("STORAGE_1_BUCKET", "my-bucket")
	t.Setenv("STORAGE_1_READ_ONLY", "true")
	t.Setenv("STORAGE_1_DIRECT", "true")

	cfg, err := Load(CLIOverrides{
		ConfigPath: tomlPath,
		Listen:     ":9002",
		ServeDirs:  []string{dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9002" {
		t.Fatalf("expected CLI listen :9002, got %s", cfg.Listen)
	}
	if cfg.DataDir != "./from-toml" {
		t.Fatalf("expected TOML data_dir, got %s", cfg.DataDir)
	}
	if cfg.Share.CodeLength != 8 {
		t.Fatalf("expected code_length 8, got %d", cfg.Share.CodeLength)
	}
	if !cfg.Guest.UploadEnabled {
		t.Fatal("expected guest.upload_enabled=true from TOML")
	}
	if len(cfg.EnvMounts) != 1 || cfg.EnvMounts[0].Driver != "s3" || !cfg.EnvMounts[0].ReadOnly || !cfg.EnvMounts[0].Direct || cfg.EnvMounts[0].Source != "env" {
		t.Fatalf("unexpected EnvMounts: %+v", cfg.EnvMounts)
	}
	if len(cfg.QuickMounts) != 1 || cfg.QuickMounts[0].Driver != "local" || cfg.QuickMounts[0].Source != "cli" {
		t.Fatalf("unexpected QuickMounts: %+v", cfg.QuickMounts)
	}
}

func TestReservedStoreMountIDAndDeduplication(t *testing.T) {
	mounts := ParseStorageEnv(map[string]string{
		"STORAGE_1_NAME": "store",
		"STORAGE_1_PATH": "/tmp/a",
		"STORAGE_2_NAME": "store",
		"STORAGE_2_PATH": "/tmp/b",
		"STORAGE_3_NAME": "Photos",
		"STORAGE_3_PATH": "/tmp/c",
		"STORAGE_4_NAME": "Photos",
		"STORAGE_4_PATH": "/tmp/d",
	})
	if len(mounts) != 4 {
		t.Fatalf("expected 4 env mounts, got %d", len(mounts))
	}
	wantIDs := []string{"mount-store", "mount-store-2", "photos", "photos-2"}
	for i, want := range wantIDs {
		if mounts[i].ID != want {
			t.Errorf("mount[%d].ID = %q, want %q", i, mounts[i].ID, want)
		}
	}

	dir := t.TempDir()
	storeDir1 := filepath.Join(dir, "a", "store")
	storeDir2 := filepath.Join(dir, "b", "store")
	_ = os.MkdirAll(storeDir1, 0o755)
	_ = os.MkdirAll(storeDir2, 0o755)

	cfg, err := Load(CLIOverrides{ServeDirs: []string{storeDir1, storeDir2}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.QuickMounts) != 2 {
		t.Fatalf("expected 2 quick mounts, got %d", len(cfg.QuickMounts))
	}
	if cfg.QuickMounts[0].ID != "mount-store" || cfg.QuickMounts[1].ID != "mount-store-2" {
		t.Fatalf("unexpected CLI quick mount IDs: %q, %q", cfg.QuickMounts[0].ID, cfg.QuickMounts[1].ID)
	}
}
