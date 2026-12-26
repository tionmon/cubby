package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// DB manages SQLite with separate read (query_only) and write (single connection) pools.
type DB struct {
	Read   *sql.DB
	Write  *sql.DB
	writeM sync.Mutex
	aead   cipher.AEAD
	path   string
}

type PoolStats struct {
	ReadOpen  int `json:"read_open"`
	ReadInUse int `json:"read_in_use"`
	WriteOpen int `json:"write_open"`
}

// Open initializes the SQLite database in WAL mode, runs migrations, and loads/creates secret.key.
func Open(dbPath, secretKeyPath string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	aead, err := loadOrCreateAEAD(secretKeyPath)
	if err != nil {
		return nil, fmt.Errorf("secret key: %w", err)
	}

	baseParams := []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=busy_timeout(5000)",
		"_pragma=foreign_keys(ON)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=cache_size(-2000)",
		"_pragma=temp_store(MEMORY)",
	}
	encodedPath := (&url.URL{Path: filepath.ToSlash(dbPath)}).EscapedPath()
	writeDSN := "file:" + encodedPath + "?" + strings.Join(append(append([]string{}, baseParams...), "_txlock=immediate"), "&")
	readDSN := "file:" + encodedPath + "?" + strings.Join(append(append([]string{}, baseParams...), "_pragma=query_only(ON)"), "&")

	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open write db: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	if err := writeDB.Ping(); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("ping write db: %w", err)
	}

	db := &DB{
		Write: writeDB,
		aead:  aead,
		path:  dbPath,
	}

	if err := db.migrate(); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("open read db: %w", err)
	}
	readDB.SetMaxOpenConns(4)
	readDB.SetMaxIdleConns(4)
	if err := readDB.Ping(); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("ping read db: %w", err)
	}
	db.Read = readDB
	return db, nil
}

func (db *DB) Close() error {
	var err1, err2 error
	if db.Read != nil {
		err1 = db.Read.Close()
	}
	if db.Write != nil {
		err2 = db.Write.Close()
	}
	return errors.Join(err1, err2)
}

func (db *DB) Stats() PoolStats {
	rs := db.Read.Stats()
	ws := db.Write.Stats()
	return PoolStats{
		ReadOpen:  rs.OpenConnections,
		ReadInUse: rs.InUse,
		WriteOpen: ws.OpenConnections,
	}
}

// WriteTx executes fn inside a serialized BEGIN IMMEDIATE transaction.
// Callers MUST NOT perform file or network I/O inside fn.
func (db *DB) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	db.writeM.Lock()
	defer db.writeM.Unlock()

	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// WriteExec runs a single write statement serialized through the write mutex.
func (db *DB) WriteExec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	db.writeM.Lock()
	defer db.writeM.Unlock()
	return db.Write.ExecContext(ctx, query, args...)
}

// WriteQueryRow runs a RETURNING write query serialized through the write mutex.
func (db *DB) WriteQueryRow(ctx context.Context, scanFn func(*sql.Row) error, query string, args ...any) error {
	db.writeM.Lock()
	defer db.writeM.Unlock()
	return scanFn(db.Write.QueryRowContext(ctx, query, args...))
}

// Maintenance runs PRAGMA optimize and WAL checkpoint.
func (db *DB) Maintenance(ctx context.Context) error {
	db.writeM.Lock()
	defer db.writeM.Unlock()
	if _, err := db.Write.ExecContext(ctx, "PRAGMA optimize"); err != nil {
		return err
	}
	_, err := db.Write.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

func (db *DB) migrate() error {
	var currentVer int
	if err := db.Write.QueryRow("PRAGMA user_version").Scan(&currentVer); err != nil {
		return err
	}

	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	type mig struct {
		ver  int
		name string
	}
	var migs []mig
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			continue
		}
		ver, err := strconv.Atoi(prefix)
		if err != nil {
			continue
		}
		migs = append(migs, mig{ver: ver, name: e.Name()})
	}
	sort.Slice(migs, func(i, j int) bool { return migs[i].ver < migs[j].ver })

	for _, m := range migs {
		if m.ver <= currentVer {
			continue
		}
		sqlBytes, err := migrationFS.ReadFile("migrations/" + m.name)
		if err != nil {
			return err
		}
		tx, err := db.Write.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.ver)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func loadOrCreateAEAD(keyPath string) (cipher.AEAD, error) {
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		return nil, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		key = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		if err := os.WriteFile(keyPath, key, 0o600); err != nil {
			return nil, err
		}
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid secret.key length %d (expected 32)", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt encrypts sensitive payloads (like mount credentials) with AES-256-GCM.
func (db *DB) Encrypt(plain []byte) ([]byte, error) {
	nonce := make([]byte, db.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return db.aead.Seal(nonce, nonce, plain, nil), nil
}

// Decrypt decrypts payloads previously encrypted by Encrypt.
func (db *DB) Decrypt(ciphertext []byte) ([]byte, error) {
	ns := db.aead.NonceSize()
	if len(ciphertext) < ns {
		return nil, errors.New("ciphertext too short")
	}
	return db.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}
