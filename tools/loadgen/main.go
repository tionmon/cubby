package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Pure Go load generator for Cubby:
//   - Concurrent large file uploads & downloads (constant-memory streaming test)
//   - Concurrent streaming directory ZIP packs
//   - Pickup code brute-force enumeration (verifies IP rate limit & ban)
func main() {
	var (
		baseURL  = flag.String("url", "http://127.0.0.1:8080", "Cubby base URL")
		user     = flag.String("user", "admin", "Username for Basic Auth")
		pass     = flag.String("pass", "adminpass", "Password or API token")
		mount    = flag.String("mount", "home", "Mount ID")
		mode     = flag.String("mode", "all", "Mode: upload|download|zip|enum|all")
		concur   = flag.Int("c", 20, "Concurrent workers for upload/download")
		sizeMB   = flag.Int("size-mb", 16, "File size in MiB per worker (use 1024 for 1 GiB full bench)")
		zipConc  = flag.Int("zip-c", 5, "Concurrent ZIP workers")
		enumReqs = flag.Int("enum-n", 30, "Enumeration requests to test rate limiter")
	)
	flag.Parse()

	cli := &http.Client{Timeout: 0}
	base := strings.TrimRight(*baseURL, "/")

	if *mode == "upload" || *mode == "all" {
		runUpload(cli, base, *user, *pass, *mount, *concur, int64(*sizeMB)*1024*1024)
	}
	if *mode == "download" || *mode == "all" {
		runDownload(cli, base, *user, *pass, *mount, *concur)
	}
	if *mode == "zip" || *mode == "all" {
		runZip(cli, base, *user, *pass, *mount, *zipConc)
	}
	if *mode == "enum" || *mode == "all" {
		runEnum(cli, base, *enumReqs)
	}
}

type zeroPatternReader struct {
	remaining int64
}

func (z *zeroPatternReader) Read(p []byte) (int, error) {
	if z.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > z.remaining {
		n = z.remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = byte((i * 31) & 0xff)
	}
	z.remaining -= n
	return int(n), nil
}

func runUpload(cli *http.Client, base, user, pass, mount string, concur int, sizeBytes int64) {
	fmt.Printf("==> [upload] %d workers x %.1f MiB ...\n", concur, float64(sizeBytes)/(1024*1024))
	start := time.Now()
	var okCnt, errCnt atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < concur; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			u := fmt.Sprintf("%s/dav/%s/loadgen/file_%02d.bin", base, mount, idx)
			req, _ := http.NewRequest(http.MethodPut, u, &zeroPatternReader{remaining: sizeBytes})
			req.ContentLength = sizeBytes
			req.SetBasicAuth(user, pass)
			resp, err := cli.Do(req)
			if err != nil {
				errCnt.Add(1)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				okCnt.Add(1)
			} else {
				errCnt.Add(1)
			}
		}(i)
	}
	wg.Wait()
	dur := time.Since(start)
	totalMB := float64(okCnt.Load()*sizeBytes) / (1024 * 1024)
	fmt.Printf("    upload done: ok=%d err=%d total=%.1f MiB in %v (%.1f MiB/s)\n", okCnt.Load(), errCnt.Load(), totalMB, dur.Round(time.Millisecond), totalMB/dur.Seconds())
	if errCnt.Load() > 0 {
		os.Exit(1)
	}
}

func runDownload(cli *http.Client, base, user, pass, mount string, concur int) {
	fmt.Printf("==> [download] %d concurrent streaming downloads ...\n", concur)
	start := time.Now()
	var totalBytes, okCnt, errCnt atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < concur; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			u := fmt.Sprintf("%s/dav/%s/loadgen/file_%02d.bin", base, mount, idx)
			req, _ := http.NewRequest(http.MethodGet, u, nil)
			req.SetBasicAuth(user, pass)
			resp, err := cli.Do(req)
			if err != nil {
				errCnt.Add(1)
				return
			}
			n, _ := io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				okCnt.Add(1)
				totalBytes.Add(n)
			} else {
				errCnt.Add(1)
			}
		}(i)
	}
	wg.Wait()
	dur := time.Since(start)
	mb := float64(totalBytes.Load()) / (1024 * 1024)
	fmt.Printf("    download done: ok=%d err=%d total=%.1f MiB in %v (%.1f MiB/s)\n", okCnt.Load(), errCnt.Load(), mb, dur.Round(time.Millisecond), mb/dur.Seconds())
}

func runZip(cli *http.Client, base, user, pass, mount string, concur int) {
	fmt.Printf("==> [zip] %d concurrent streaming ZIP downloads ...\n", concur)
	start := time.Now()
	var totalBytes, okCnt, errCnt atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < concur; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u := fmt.Sprintf("%s/dav/%s/loadgen?zip", base, mount)
			req, _ := http.NewRequest(http.MethodGet, u, nil)
			req.SetBasicAuth(user, pass)
			resp, err := cli.Do(req)
			if err != nil {
				errCnt.Add(1)
				return
			}
			n, _ := io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && n > 0 {
				okCnt.Add(1)
				totalBytes.Add(n)
			} else {
				errCnt.Add(1)
			}
		}()
	}
	wg.Wait()
	dur := time.Since(start)
	mb := float64(totalBytes.Load()) / (1024 * 1024)
	fmt.Printf("    zip done: ok=%d err=%d streamed=%.1f MiB in %v\n", okCnt.Load(), errCnt.Load(), mb, dur.Round(time.Millisecond))
}

func runEnum(cli *http.Client, base string, n int) {
	fmt.Printf("==> [enum] simulating %d pickup-code enumeration attempts ...\n", n)
	var hit429, hit404 int
	for i := 0; i < n; i++ {
		body, _ := json.Marshal(map[string]string{"code": fmt.Sprintf("ZZ%04d", i)})
		resp, err := cli.Post(base+"/api/public/pickup", "application/json", bytes.NewReader(body))
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			hit429++
		} else if resp.StatusCode == http.StatusNotFound {
			hit404++
		}
	}
	fmt.Printf("    enum done: 404=%d, 429(rate-limited/banned)=%d (%.0f%% blocked)\n", hit404, hit429, float64(hit429)*100/float64(max(1, n)))
}
