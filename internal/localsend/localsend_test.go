package localsend

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
)

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":    "passwd",
		`C:\Windows\evil.exe`: "evil.exe",
		"normal-file.pdf":     "normal-file.pdf",
		"..":                  "file",
		"a\x00b.txt":          "a_b.txt",
	}
	for in, want := range cases {
		if got := SanitizeFileName(in); got != want {
			t.Errorf("SanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoopbackSendReceiveSHA256AndPIN(t *testing.T) {
	makeNode := func(name, pin string, autoAccept bool) (*Service, *share.Service, string, func()) {
		dir := t.TempDir()
		mountDir := filepath.Join(dir, "files")
		_ = os.MkdirAll(mountDir, 0o755)
		cfg := config.Default()
		cfg.DataDir = filepath.Join(dir, "data")
		_ = cfg.EnsureDataDirs()
		cfg.LocalSend.Alias = name
		cfg.LocalSend.PIN = pin
		cfg.LocalSend.AutoAccept = autoAccept
		cfg.QuickMounts = []config.MountSpec{{
			ID: "files", Name: "files", Driver: "local", Source: "cli",
			Config: map[string]string{"path": mountDir},
		}}
		db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		authSvc, _ := auth.NewService(ctx, db)
		g, _ := access.NewGuard(ctx, cfg, db, authSvc)
		shSvc := share.New(db, g, authSvc, cfg)
		ls, err := New(cfg, db, g, shSvc)
		if err != nil {
			t.Fatal(err)
		}
		if err := ls.Start(ctx, "127.0.0.1:0", false); err != nil {
			t.Fatal(err)
		}
		return ls, shSvc, mountDir, func() {
			ls.Stop()
			_ = g.Close()
			_ = db.Close()
		}
	}

	sender, _, senderFiles, cleanA := makeNode("Cubby-A", "", true)
	defer cleanA()
	sender.allowLoopback = true
	receiver, recvShare, _, cleanB := makeNode("Cubby-B", "2468", true)
	defer cleanB()
	receiver.allowLoopback = true

	_ = os.WriteFile(filepath.Join(senderFiles, "hello.txt"), []byte("localsend loopback payload!"), 0o644)

	_, portStr, _ := net.SplitHostPort(receiver.ListenAddr())
	port, _ := strconv.Atoi(portStr)

	ctx := context.Background()
	peer, err := sender.RegisterPeer(ctx, "127.0.0.1", port)
	if err != nil || peer.Alias != "Cubby-B" {
		t.Fatalf("RegisterPeer failed: %+v %v", peer, err)
	}

	admin := access.Principal{UserID: 1, Role: "admin"}

	// 1. Wrong PIN must be rejected (401)
	if err := sender.SendFiles(ctx, admin, peer.ID, "files", []string{"hello.txt"}, "0000"); err == nil {
		t.Fatal("expected wrong PIN to fail")
	}

	// 2. Correct PIN succeeds and creates an inbox entry on receiver!
	if err := sender.SendFiles(ctx, admin, peer.ID, "files", []string{"hello.txt"}, "2468"); err != nil {
		t.Fatalf("SendFiles with valid PIN failed: %v", err)
	}
	inbox, err := recvShare.ListInbox(ctx, 1, true, "localsend")
	if err != nil || len(inbox) != 1 || inbox[0].Name != "hello.txt" {
		t.Fatalf("expected 1 localsend inbox item, got %+v (err=%v)", inbox, err)
	}

	// 3. Direct upload with bad SHA-256 must return 422!
	cli := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	prepBody, _ := json.Marshal(PrepareUploadReq{
		Info: sender.deviceInfo(false),
		Files: map[string]FileMeta{
			"f1": {ID: "f1", FileName: "../../evil.txt", Size: 4, FileType: "text/plain", SHA256: "0000000000000000000000000000000000000000000000000000000000000000"},
		},
	})
	resp, err := cli.Post("https://"+receiver.ListenAddr()+"/api/localsend/v2/prepare-upload?pin=2468", "application/json", bytes.NewReader(prepBody))
	if err != nil {
		t.Fatal(err)
	}
	var pr PrepareUploadResp
	_ = json.NewDecoder(resp.Body).Decode(&pr)
	_ = resp.Body.Close()

	upResp, err := cli.Post("https://"+receiver.ListenAddr()+"/api/localsend/v2/upload?sessionId="+pr.SessionID+"&fileId=f1&token="+pr.Files["f1"], "application/octet-stream", bytes.NewReader([]byte("test")))
	if err != nil {
		t.Fatal(err)
	}
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for sha256 mismatch, got %d", upResp.StatusCode)
	}

	// 4. Cancel endpoint
	cancelResp, err := cli.Post("https://"+receiver.ListenAddr()+"/api/localsend/v2/cancel?sessionId="+pr.SessionID, "", nil)
	if err != nil || cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel failed: %v %v", err, cancelResp)
	}
	_ = cancelResp.Body.Close()
}

func TestSSRFIPv6SingleUseTokenSizeLimitSendTextAndUniqueName(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.LocalSend.AutoAccept = true

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()
	shSvc := share.New(db, g, authSvc, cfg)

	ls, err := New(cfg, db, g, shSvc)
	if err != nil {
		t.Fatal(err)
	}
	// Production default MUST reject loopback, unspecified, link-local/metadata, multicast, and invalid strings
	badIPs := []string{
		"127.0.0.1",
		"127.1.2.3",
		"::1",
		"::ffff:127.0.0.1",
		"0.0.0.0",
		"::",
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"fe80::1",
		"224.0.0.167",
		"metadata.google.internal",
		"192.168.1.1/evil#",
		"192.168.1.1:8080",
	}
	for _, bad := range badIPs {
		if _, err := ls.RegisterPeer(ctx, bad, 53317); err == nil {
			t.Errorf("RegisterPeer(%q) should have been rejected for SSRF/invalid IP", bad)
		}
	}

	// IPv6 peer URL must be properly bracketed via net.JoinHostPort
	u6, err := ls.peerBaseURL(Peer{IP: "fd00::1", Port: 53317, Protocol: "https"})
	if err != nil || u6 != "https://[fd00::1]:53317" {
		t.Fatalf("IPv6 peerBaseURL = %q err=%v, want https://[fd00::1]:53317", u6, err)
	}

	// uniqueName must cap total bytes <= 255 and preserve valid UTF-8
	longChinese := strings.Repeat("测试文件名称", 40) + ".pdf"
	un := uniqueName(longChinese)
	if len(un) > 255 || !utf8.ValidString(un) || !strings.HasSuffix(un, ".pdf") {
		t.Fatalf("uniqueName invalid: len=%d valid=%v name=%q", len(un), utf8.ValidString(un), un)
	}

	// Start server for upload tests (single-use token, 413 oversize rejection, transfer_error SSE)
	ls.allowLoopback = true
	if err := ls.Start(ctx, "127.0.0.1:0", false); err != nil {
		t.Fatal(err)
	}
	defer ls.Stop()

	evCh, unsub := ls.Subscribe()
	defer unsub()

	cli := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}

	// Prepare upload with 2 files: f1 (size 4), f2 (size 3)
	prepBody, _ := json.Marshal(PrepareUploadReq{
		Info: DeviceInfo{Alias: "Remote", Fingerprint: "remote-fp-1", Port: 53317, Protocol: "https"},
		Files: map[string]FileMeta{
			"f1": {ID: "f1", FileName: "small.txt", Size: 4, FileType: "text/plain"},
			"f2": {ID: "f2", FileName: "exact.txt", Size: 3, FileType: "text/plain"},
		},
	})
	resp, err := cli.Post("https://"+ls.ListenAddr()+"/api/localsend/v2/prepare-upload", "application/json", bytes.NewReader(prepBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("prepare-upload failed: err=%v resp=%v", err, resp)
	}
	var pr PrepareUploadResp
	_ = json.NewDecoder(resp.Body).Decode(&pr)
	_ = resp.Body.Close()

	// Send oversized body (10 bytes > declared Size 4) for f1 -> MUST return 413 & emit transfer_error!
	upOversize, err := cli.Post("https://"+ls.ListenAddr()+"/api/localsend/v2/upload?sessionId="+pr.SessionID+"&fileId=f1&token="+pr.Files["f1"],
		"application/octet-stream", bytes.NewReader([]byte("0123456789")))
	if err != nil {
		t.Fatal(err)
	}
	_ = upOversize.Body.Close()
	if upOversize.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", upOversize.StatusCode)
	}

	// Replaying f1 token MUST be rejected (single-use token)!
	upReplay, err := cli.Post("https://"+ls.ListenAddr()+"/api/localsend/v2/upload?sessionId="+pr.SessionID+"&fileId=f1&token="+pr.Files["f1"],
		"application/octet-stream", bytes.NewReader([]byte("1234")))
	if err != nil {
		t.Fatal(err)
	}
	_ = upReplay.Body.Close()
	if upReplay.StatusCode != http.StatusForbidden && upReplay.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400/403 on token replay, got %d", upReplay.StatusCode)
	}

	// Upload f2 exact size -> 200 OK, and session evicted when last token consumed!
	upOK, err := cli.Post("https://"+ls.ListenAddr()+"/api/localsend/v2/upload?sessionId="+pr.SessionID+"&fileId=f2&token="+pr.Files["f2"],
		"application/octet-stream", bytes.NewReader([]byte("abc")))
	if err != nil {
		t.Fatal(err)
	}
	_ = upOK.Body.Close()
	if upOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for exact upload, got %d", upOK.StatusCode)
	}
	ls.mu.RLock()
	_, stillExists := ls.sessions[pr.SessionID]
	ls.mu.RUnlock()
	if stillExists {
		t.Fatal("expected session to be deleted once all tokens were consumed")
	}

	// Verify transfer_error event was broadcast for oversized upload
	sawErrEvent := false
	deadline := time.After(500 * time.Millisecond)
drainLoop:
	for {
		select {
		case ev := <-evCh:
			if ev.Type == "transfer_error" {
				sawErrEvent = true
				break drainLoop
			}
		case <-deadline:
			break drainLoop
		}
	}
	if !sawErrEvent {
		t.Fatal("expected transfer_error SSE event on oversized upload")
	}

	// SendText must return error when peer's /upload returns non-200
	badPeer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/prepare-upload") {
			_ = json.NewEncoder(w).Encode(PrepareUploadResp{SessionID: "s1", Files: map[string]string{"txt1": "tok1"}})
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer badPeer.Close()
	host, portStr, _ := net.SplitHostPort(badPeer.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	ls.mu.Lock()
	ls.peers["bad-text-peer"] = &Peer{ID: "bad-text-peer", Alias: "Bad", IP: host, Port: port, Protocol: "https", LastSeen: time.Now().Unix()}
	ls.mu.Unlock()
	if err := ls.SendText(ctx, "bad-text-peer", "hello", ""); err == nil {
		t.Fatal("expected SendText to fail when peer /upload returns 500")
	}
}
