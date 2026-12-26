package webdrop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func recvEvent(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel unexpectedly closed")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func assertNoEvent(t *testing.T, ch <-chan Event) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if ok {
			t.Fatalf("unexpected event received: %+v", ev)
		}
	case <-time.After(40 * time.Millisecond):
	}
}

func TestNormalizeRoom(t *testing.T) {
	valid := map[string]string{
		"":                 "lan",
		"   ":              "lan",
		"lan":              "lan",
		"LAN":              "lan",
		"Room1":            "room1",
		"abcd":             "abcd",
		"A1B2C3D4E5F6G7H8": "a1b2c3d4e5f6g7h8",
	}
	for in, want := range valid {
		got, err := NormalizeRoom(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRoom(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	invalid := []string{"ab", "abc", "12345678901234567", "room-1", "room_1", "../lan", "ab cd"}
	for _, in := range invalid {
		if got, err := NormalizeRoom(in); !errors.Is(err, ErrInvalidRoom) {
			t.Errorf("NormalizeRoom(%q) = (%q, %v), want ErrInvalidRoom", in, got, err)
		}
	}
}

func TestJoinBroadcastTextAndRoomIsolation(t *testing.T) {
	hub := New(t.TempDir())
	defer hub.Close()

	// Peer A joins default "lan" room
	peerA, chA, leaveA, err := hub.Join("", "Alice iPhone", "mobile", "192.168.1.10")
	if err != nil {
		t.Fatal(err)
	}
	evInitA := recvEvent(t, chA)
	if evInitA.Type != EventInit {
		t.Fatalf("expected init event, got %+v", evInitA)
	}
	initA := evInitA.Data.(InitPayload)
	if initA.Self.ID != peerA.ID || initA.Secret == "" || len(initA.Peers) != 1 {
		t.Fatalf("unexpected initA payload: %+v", initA)
	}

	// Peer B joins same "lan" room -> A receives peers update
	peerB, chB, leaveB, err := hub.Join("LAN", "Bob Desktop", "desktop", "192.168.1.11")
	if err != nil {
		t.Fatal(err)
	}
	initB := recvEvent(t, chB).Data.(InitPayload)
	if len(initB.Peers) != 2 {
		t.Fatalf("expected 2 peers in lan, got %d", len(initB.Peers))
	}
	evPeersA := recvEvent(t, chA)
	if evPeersA.Type != EventPeers || len(evPeersA.Data.([]Peer)) != 2 {
		t.Fatalf("expected peers broadcast with 2 peers to A, got %+v", evPeersA)
	}

	// Peer C joins separate room "team42" -> A & B do NOT see C
	peerC, chC, leaveC, err := hub.Join("TEAM42", "Carol", "tablet", "192.168.1.12")
	if err != nil {
		t.Fatal(err)
	}
	defer leaveC()
	initC := recvEvent(t, chC).Data.(InitPayload)
	if initC.Self.Room != "team42" || len(initC.Peers) != 1 {
		t.Fatalf("unexpected initC: %+v", initC)
	}
	assertNoEvent(t, chA)
	assertNoEvent(t, chB)

	// SendText auth checks
	if err := hub.SendText(peerA.ID, "wrong-secret", peerB.ID, "hi"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong secret expected ErrUnauthorized, got %v", err)
	}
	if err := hub.SendText(peerA.ID, initA.Secret, peerC.ID, "hi"); !errors.Is(err, ErrRoomMismatch) {
		t.Fatalf("cross-room expected ErrRoomMismatch, got %v", err)
	}
	if err := hub.SendText(peerA.ID, initA.Secret, "missing", "hi"); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("missing target expected ErrPeerNotFound, got %v", err)
	}
	if err := hub.SendText(peerA.ID, initA.Secret, peerB.ID, ""); !errors.Is(err, ErrEmptyText) {
		t.Fatalf("empty text expected ErrEmptyText, got %v", err)
	}
	if err := hub.SendText(peerA.ID, initA.Secret, peerB.ID, strings.Repeat("x", MaxTextBytes+1)); !errors.Is(err, ErrTextTooLarge) {
		t.Fatalf("oversize text expected ErrTextTooLarge, got %v", err)
	}

	// Targeted text A -> B
	if err := hub.SendText(peerA.ID, initA.Secret, peerB.ID, "hello bob"); err != nil {
		t.Fatal(err)
	}
	evTxt := recvEvent(t, chB)
	if evTxt.Type != EventText {
		t.Fatalf("expected text event, got %+v", evTxt)
	}
	tp := evTxt.Data.(TextPayload)
	if tp.FromID != peerA.ID || tp.FromAlias != "Alice iPhone" || tp.Text != "hello bob" {
		t.Fatalf("unexpected text payload: %+v", tp)
	}
	assertNoEvent(t, chA)
	assertNoEvent(t, chC)

	// Broadcast text A -> "*" delivers to B only (not A, not C in other room)
	if err := hub.SendText(peerA.ID, initA.Secret, "*", "lan broadcast"); err != nil {
		t.Fatal(err)
	}
	evBc := recvEvent(t, chB)
	if evBc.Data.(TextPayload).Text != "lan broadcast" {
		t.Fatalf("unexpected broadcast payload: %+v", evBc)
	}
	assertNoEvent(t, chA)
	assertNoEvent(t, chC)

	// Leave B (and double leave is idempotent) -> A receives updated 1-peer list and chB closes
	leaveB()
	leaveB()
	if _, open := <-chB; open {
		t.Fatal("expected chB to be closed after leave")
	}
	evAfterLeave := recvEvent(t, chA)
	if evAfterLeave.Type != EventPeers || len(evAfterLeave.Data.([]Peer)) != 1 {
		t.Fatalf("expected 1 peer left in room, got %+v", evAfterLeave)
	}
	leaveA()
}

func TestRegisterPeerAndSubscribeFlow(t *testing.T) {
	hub := New(t.TempDir())
	defer hub.Close()

	peer, secret, err := hub.RegisterPeer("work99", "Laptop", "desktop", "10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hub.Subscribe(peer.ID, "bad"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad subscribe secret expected ErrUnauthorized, got %v", err)
	}
	ch, leave, err := hub.Subscribe(peer.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	ev := recvEvent(t, ch)
	if ev.Type != EventInit || ev.Data.(InitPayload).Self.ID != peer.ID {
		t.Fatalf("unexpected subscribe init event: %+v", ev)
	}
}

func TestUploadFileOpenFileExpiryPruneAndClose(t *testing.T) {
	tmpDir := t.TempDir()
	hub := New(tmpDir)

	curTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	hub.nowFn = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}
	hub.maxFileSize = 1024 // small cap for testing oversize cleanly

	peerA, chA, leaveA, err := hub.Join("lan", "Sender", "desktop", "192.168.1.2")
	if err != nil {
		t.Fatal(err)
	}
	defer leaveA()
	secretA := recvEvent(t, chA).Data.(InitPayload).Secret

	peerB, chB, leaveB, err := hub.Join("lan", "Receiver", "mobile", "192.168.1.3")
	if err != nil {
		t.Fatal(err)
	}
	defer leaveB()
	_ = recvEvent(t, chB) // init
	_ = recvEvent(t, chA) // peers

	// Oversize upload rejected & temp file cleaned
	if _, err := hub.UploadFile(peerA.ID, secretA, peerB.ID, "huge.bin", bytes.NewReader(make([]byte, 2048))); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}
	entries, _ := os.ReadDir(tmpDir)
	if len(entries) != 0 {
		t.Fatalf("expected 0 leftover temp files after oversize rejection, found %d", len(entries))
	}

	// Valid upload A -> B
	payload := []byte("hello webdrop file transfer")
	offer, err := hub.UploadFile(peerA.ID, secretA, peerB.ID, "../../notes.txt", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if offer.Name != "notes.txt" || offer.Size != int64(len(payload)) || offer.Token == "" {
		t.Fatalf("unexpected FileOffer: %+v", offer)
	}

	// Check FileOffer JSON tags
	rawJSON, _ := json.Marshal(offer)
	var obj map[string]any
	_ = json.Unmarshal(rawJSON, &obj)
	for _, k := range []string{"id", "from_id", "from_alias", "name", "size", "mime", "token", "expires_at"} {
		if _, ok := obj[k]; !ok {
			t.Fatalf("missing JSON key %q in %s", k, string(rawJSON))
		}
	}

	// Receiver B got the file event
	evFile := recvEvent(t, chB)
	if evFile.Type != EventFile || evFile.Data.(FileOffer).ID != offer.ID {
		t.Fatalf("expected file event on B, got %+v", evFile)
	}

	// OpenFile validates token
	if _, _, _, _, ok := hub.OpenFile(offer.ID, "wrong-token"); ok {
		t.Fatal("OpenFile must reject invalid token")
	}
	if _, _, _, _, ok := hub.OpenFile("missing", offer.Token); ok {
		t.Fatal("OpenFile must reject unknown file ID")
	}
	fpath, name, mimeType, size, ok := hub.OpenFile(offer.ID, offer.Token)
	if !ok || name != "notes.txt" || size != int64(len(payload)) || !strings.HasPrefix(mimeType, "text/plain") {
		t.Fatalf("OpenFile mismatch: ok=%v name=%q mime=%q size=%d", ok, name, mimeType, size)
	}
	data, err := os.ReadFile(fpath)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("temp file content mismatch: %q err=%v", string(data), err)
	}

	// Advance clock past 15-min TTL -> OpenFile fails, PruneExpired deletes file on disk!
	timeMu.Lock()
	curTime = curTime.Add(FileTTL + time.Second)
	timeMu.Unlock()

	if _, _, _, _, ok := hub.OpenFile(offer.ID, offer.Token); ok {
		t.Fatal("OpenFile must reject expired file")
	}
	if pruned := hub.PruneExpired(); pruned != 1 {
		t.Fatalf("expected PruneExpired() == 1, got %d", pruned)
	}
	if _, err := os.Stat(fpath); !os.IsNotExist(err) {
		t.Fatalf("expected expired temp file to be deleted, stat err=%v", err)
	}

	// Upload another file then verify Close() cleans up temp file and closes channels
	offer2, err := hub.UploadFile(peerA.ID, secretA, "*", "a.txt", strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	fpath2, _, _, _, ok := hub.OpenFile(offer2.ID, offer2.Token)
	if !ok {
		t.Fatal("expected offer2 openable before Close")
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fpath2); !os.IsNotExist(err) {
		t.Fatalf("expected Close() to delete temp file %s", fpath2)
	}
	// Extra orphan drop-*.bin file check
	entriesAfter, _ := os.ReadDir(tmpDir)
	for _, e := range entriesAfter {
		if strings.HasPrefix(e.Name(), "drop-") {
			t.Fatalf("leftover drop temp file %s after Close()", filepath.Join(tmpDir, e.Name()))
		}
	}
}

func TestLimitsAndConcurrentRaceSafety(t *testing.T) {
	hub := New(t.TempDir())
	defer hub.Close()

	// Fill up to MaxPeers (64)
	leaves := make([]func(), 0, MaxPeers)
	for i := 0; i < MaxPeers; i++ {
		_, _, lv, err := hub.Join("lan", fmt.Sprintf("peer-%d", i), "web", "127.0.0.1")
		if err != nil {
			t.Fatalf("join %d failed: %v", i, err)
		}
		leaves = append(leaves, lv)
	}
	if _, _, _, err := hub.Join("lan", "overflow", "web", "127.0.0.1"); !errors.Is(err, ErrTooManyPeers) {
		t.Fatalf("expected ErrTooManyPeers at %d+1, got %v", MaxPeers, err)
	}
	for _, lv := range leaves {
		lv()
	}

	// File count cap (100)
	hub.maxFiles = 5
	p1, ch1, lv1, _ := hub.Join("room1", "P1", "web", "127.0.0.1")
	defer lv1()
	sec1 := recvEvent(t, ch1).Data.(InitPayload).Secret
	for i := 0; i < 5; i++ {
		if _, err := hub.UploadFile(p1.ID, sec1, "*", fmt.Sprintf("f%d.txt", i), strings.NewReader("hi")); err != nil {
			t.Fatalf("upload %d failed: %v", i, err)
		}
	}
	if _, err := hub.UploadFile(p1.ID, sec1, "*", "f6.txt", strings.NewReader("hi")); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("expected ErrTooManyFiles, got %v", err)
	}

	// Concurrent stress test under -race
	hub2 := New(t.TempDir())
	defer hub2.Close()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, ch, leave, err := hub2.Join("lan", fmt.Sprintf("worker-%d", idx), "web", "10.0.0.1")
			if err != nil {
				return
			}
			defer leave()

			ev := <-ch
			initData, ok := ev.Data.(InitPayload)
			if !ok {
				return
			}
			doneDrain := make(chan struct{})
			go func() {
				defer close(doneDrain)
				for range ch {
				}
			}()
			_ = hub2.SendText(p.ID, initData.Secret, "*", "concurrent hello")
			if off, err := hub2.UploadFile(p.ID, initData.Secret, "*", "c.txt", strings.NewReader("data")); err == nil {
				_, _, _, _, _ = hub2.OpenFile(off.ID, off.Token)
			}
			_ = hub2.PruneExpired()
			leave()
			<-doneDrain
		}(i)
	}
	wg.Wait()
}
