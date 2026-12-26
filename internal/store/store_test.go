package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenMigrateAndFTS5Trigram(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "cubby.db"), filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()

	// Encryption round-trip
	ct, err := db.Encrypt([]byte("super-secret-s3-key"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := db.Decrypt(ct)
	if err != nil || string(pt) != "super-secret-s3-key" {
		t.Fatalf("decrypt mismatch: %q %v", pt, err)
	}

	// Create user + mount
	u, err := db.CreateUser(ctx, "admin", "hash", "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMount(ctx, MountRecord{
		ID: "s3test", Name: "S3", Driver: "s3",
		Config: map[string]string{"secret_key": "topsecret"}, Direct: true,
	}); err != nil {
		t.Fatal(err)
	}
	ms, err := db.ListMounts(ctx)
	if err != nil || len(ms) != 1 || ms[0].Config["secret_key"] != "topsecret" {
		t.Fatalf("mount roundtrip failed: %+v %v", ms, err)
	}

	// Verify FTS5 trigram Chinese search works
	_, err = db.WriteExec(ctx,
		"INSERT INTO memos(uid, creator_id, content, visibility, created_at, updated_at) VALUES(?, ?, ?, 'private', 100, 100)",
		"m1", u.ID, "今天测试文件快递柜和局域网传输，顺便复习计算机系统 #读书",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, kw := range []string{"文件快递", "局域网", "计算机系统"} {
		var count int
		if err := db.Read.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM memo_fts WHERE memo_fts MATCH ?`,
			`"`+kw+`"`,
		).Scan(&count); err != nil || count != 1 {
			t.Fatalf("FTS5 trigram query %q expected 1 hit, got %d (err=%v)", kw, count, err)
		}
	}

	// Verify read pool enforces query_only=ON
	if _, err := db.Read.ExecContext(ctx, "INSERT INTO settings(key, value) VALUES('x','y')"); err == nil {
		t.Fatal("expected read pool to reject write query")
	}
}
