package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
)

type bearerRT struct {
	token string
	base  http.RoundTripper
}

func (b *bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	if b.token != "" {
		r2.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(r2)
}

func connectMCP(t *testing.T, ctx context.Context, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: &bearerRT{token: token, base: http.DefaultTransport}},
		DisableStandaloneSSE: true,
	}
	sess, err := cli.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("MCP connect failed: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func decodeToolJSON(t *testing.T, res *mcp.CallToolResult, dst any) {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("expected non-empty tool content, got %+v", res)
	}
	if res.IsError {
		tc, _ := res.Content[0].(*mcp.TextContent)
		t.Fatalf("unexpected tool error: %v", tc)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	if err := json.Unmarshal([]byte(tc.Text), dst); err != nil {
		t.Fatalf("json unmarshal tool result failed: %v\nraw: %s", err, tc.Text)
	}
}

func TestMCPAllToolsAndScopeEnforcement(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(mountDir, 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "hello.txt"), []byte("hello from cubby mcp"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	u, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()
	shareSvc := share.New(db, g, authSvc, cfg)
	memoSvc := memo.New(db, g)

	mcpSrv := New(cfg, authSvc, g, memoSvc, shareSvc)
	mcpSrv.SetDB(db)
	ts := httptest.NewServer(mcpSrv)
	defer ts.Close()

	// Token without mcp scope must receive 403
	noMCPTok, _, _ := authSvc.CreateAPIToken(ctx, u.ID, "nomcp", []string{"files:read"})
	reqNoScope, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader("{}"))
	reqNoScope.Header.Set("Authorization", "Bearer "+noMCPTok)
	respNoScope, err := http.DefaultClient.Do(reqNoScope)
	if err != nil {
		t.Fatal(err)
	}
	_ = respNoScope.Body.Close()
	if respNoScope.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for token without mcp scope, got %d", respNoScope.StatusCode)
	}

	// Valid MCP token
	mcpTok, _, _ := authSvc.CreateAPIToken(ctx, u.ID, "ai", []string{"mcp", "files:read", "shares", "memos"})
	sess := connectMCP(t, ctx, ts.URL, mcpTok)

	// Verify all 11 tools listed
	toolsRes, err := sess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	expectedTools := map[string]bool{
		"search_memos":    true,
		"create_memo":     true,
		"list_files":      true,
		"read_text_file":  true,
		"share_text":      true,
		"share_file":      true,
		"list_inbox":      true,
		"get_direct_link": true,
		"list_stars":      true,
		"list_memo_tags":  true,
		"search_files":    true,
	}
	if len(toolsRes.Tools) != len(expectedTools) {
		t.Fatalf("expected %d MCP tools, got %d", len(expectedTools), len(toolsRes.Tools))
	}
	for _, tool := range toolsRes.Tools {
		if !expectedTools[tool.Name] {
			t.Errorf("unexpected tool name: %s", tool.Name)
		}
	}

	// Call create_memo -> search_memos
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "create_memo",
		Arguments: map[string]any{"content": "通过MCP创建的中文测试笔记 #AI"},
	}); err != nil {
		t.Fatalf("create_memo failed: %v", err)
	}
	sRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_memos",
		Arguments: map[string]any{"query": "中文测试"},
	})
	if err != nil || len(sRes.Content) == 0 {
		t.Fatalf("search_memos failed: %v", err)
	}

	// Call list_files & read_text_file
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "list_files",
		Arguments: map[string]any{"mount": "home"},
	}); err != nil {
		t.Fatalf("list_files failed: %v", err)
	}
	rRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_text_file",
		Arguments: map[string]any{"mount": "home", "path": "hello.txt"},
	})
	if err != nil || !strings.Contains(rRes.Content[0].(*mcp.TextContent).Text, "hello from cubby mcp") {
		t.Fatalf("read_text_file mismatch: %+v %v", rRes, err)
	}

	// Call share_text, share_file, list_inbox
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "share_text",
		Arguments: map[string]any{"text": "quick snippet"},
	}); err != nil {
		t.Fatalf("share_text failed: %v", err)
	}
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "share_file",
		Arguments: map[string]any{"mount": "home", "path": "hello.txt"},
	}); err != nil {
		t.Fatalf("share_file failed: %v", err)
	}
	inboxRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "list_inbox",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("list_inbox failed: %v", err)
	}
	var inboxOut struct {
		Items   []share.InboxItem `json:"items"`
		Total   int               `json:"total"`
		HasMore bool              `json:"has_more"`
	}
	decodeToolJSON(t, inboxRes, &inboxOut)
	if inboxOut.Total != 0 || len(inboxOut.Items) != 0 {
		t.Fatalf("expected empty inbox, got %+v", inboxOut)
	}
}

func TestMCPEnhancedToolsAndACL(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(filepath.Join(mountDir, "public"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "secret"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "d1/d2/d3/d4/d5/d6/d7"), 0o755)

	_ = os.WriteFile(filepath.Join(mountDir, "deploy.sh"), []byte("#!/bin/sh\necho hi\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "banner.png"), []byte("\x89PNG\r\n\x1a\nfake"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "public", "visible_doc.txt"), []byte("public doc"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "secret", "hidden_doc.txt"), []byte("secret doc"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "d1/d2/d3/d4/d5/d6/depth6_marker.txt"), []byte("ok"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "d1/d2/d3/d4/d5/d6/d7/depth7_marker.txt"), []byte("too deep"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.PublicURL = "https://cubby.example.com/"
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	admin, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")

	// Create normal user "bob" with read-only access to home:/ EXCEPT home:/secret denied (perm 0)
	bobHash, _ := auth.HashPassword("bobpass123")
	bob, err := db.CreateUser(ctx, "bob", bobHash, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	bobID := bob.ID
	if _, err := db.CreateACL(ctx, &bobID, "home", "/", uint8(access.PermRead)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateACL(ctx, &bobID, "home", "/secret", 0); err != nil {
		t.Fatal(err)
	}

	// Create zero-ACL user "charlie"
	charlieHash, _ := auth.HashPassword("charliepass123")
	charlie, err := db.CreateUser(ctx, "charlie", charlieHash, "user", "")
	if err != nil {
		t.Fatal(err)
	}

	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	shareSvc := share.New(db, g, authSvc, cfg)
	memoSvc := memo.New(db, g)

	mcpSrv := New(cfg, authSvc, g, memoSvc, shareSvc)
	ts := httptest.NewServer(mcpSrv)
	defer ts.Close()

	adminTok, _, _ := authSvc.CreateAPIToken(ctx, admin.ID, "admin-mcp", []string{"mcp"})
	bobTok, _, _ := authSvc.CreateAPIToken(ctx, bob.ID, "bob-mcp", []string{"mcp"})
	charlieTok, _, _ := authSvc.CreateAPIToken(ctx, charlie.ID, "charlie-mcp", []string{"mcp"})

	adminSess := connectMCP(t, ctx, ts.URL, adminTok)
	bobSess := connectMCP(t, ctx, ts.URL, bobTok)
	charlieSess := connectMCP(t, ctx, ts.URL, charlieTok)

	// --- 1. get_direct_link ---
	t.Run("get_direct_link", func(t *testing.T) {
		res1, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_direct_link",
			Arguments: map[string]any{"mount_id": "home", "path": "deploy.sh"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var out1 struct {
			RawURL   string `json:"raw_url"`
			Markdown string `json:"markdown"`
			Filename string `json:"filename"`
			ShareID  string `json:"share_id"`
		}
		decodeToolJSON(t, res1, &out1)
		if out1.ShareID == "" || out1.Filename != "deploy.sh" {
			t.Fatalf("unexpected get_direct_link output: %+v", out1)
		}
		if !strings.HasPrefix(out1.RawURL, "https://cubby.example.com/r/") || !strings.HasSuffix(out1.RawURL, "/deploy.sh") {
			t.Fatalf("unexpected raw_url: %s", out1.RawURL)
		}
		if out1.Markdown != "[deploy.sh]("+out1.RawURL+")" {
			t.Fatalf("unexpected markdown for script: %s", out1.Markdown)
		}

		// Idempotent reuse returns exact same share_id and raw_url
		res2, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_direct_link",
			Arguments: map[string]any{"mount_id": "home", "path": "deploy.sh"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var out2 struct {
			RawURL  string `json:"raw_url"`
			ShareID string `json:"share_id"`
		}
		decodeToolJSON(t, res2, &out2)
		if out2.ShareID != out1.ShareID || out2.RawURL != out1.RawURL {
			t.Fatalf("expected idempotent reuse, got %+v vs %+v", out2, out1)
		}

		// Image file generates Markdown image embed ![name](url)
		imgRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_direct_link",
			Arguments: map[string]any{"mount_id": "home", "path": "banner.png"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var imgOut struct {
			RawURL   string `json:"raw_url"`
			Markdown string `json:"markdown"`
		}
		decodeToolJSON(t, imgRes, &imgOut)
		if !strings.HasPrefix(imgOut.Markdown, "![banner.png](") {
			t.Fatalf("expected image embed markdown, got %s", imgOut.Markdown)
		}

		// Directory must fail
		dirRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_direct_link",
			Arguments: map[string]any{"mount_id": "home", "path": "public"},
		})
		if err == nil && !dirRes.IsError {
			t.Fatalf("expected error for directory direct link, got %+v", dirRes)
		}

		// User without PermShare (bob only has PermRead) must be rejected
		bobRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "get_direct_link",
			Arguments: map[string]any{"mount_id": "home", "path": "deploy.sh"},
		})
		if err == nil && !bobRes.IsError {
			t.Fatalf("expected permission error for bob calling get_direct_link, got %+v", bobRes)
		}
	})

	// --- 2. list_inbox (source, query, limit + user isolation) ---
	t.Run("list_inbox", func(t *testing.T) {
		adminID := admin.ID
		_, _ = shareSvc.AddInboxItem(ctx, share.InboxItem{
			Source: "dropzone", Sender: "Alice", Note: "Q4 invoice PDF", MountID: "home",
			Path: "drops/invoice.pdf", Name: "invoice.pdf", Size: 1024, OwnerID: &adminID,
		})
		_, _ = shareSvc.AddInboxItem(ctx, share.InboxItem{
			Source: "localsend", Sender: "Pixel", Note: "LAN photo", MountID: access.ManagedMountID,
			Path: "inbox/localsend/pic.jpg", Name: "pic.jpg", Size: 2048, OwnerID: nil,
		})
		_, _ = shareSvc.AddInboxItem(ctx, share.InboxItem{
			Source: "dropzone", Sender: "BobClient", Note: "bob private drop", MountID: "home",
			Path: "drops/bob.txt", Name: "bob.txt", Size: 64, OwnerID: &bobID,
		})

		// Filter by source + query for admin
		res, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_inbox",
			Arguments: map[string]any{"source": "dropzone", "query": "invoice", "limit": 10},
		})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Items   []share.InboxItem `json:"items"`
			Total   int               `json:"total"`
			HasMore bool              `json:"has_more"`
		}
		decodeToolJSON(t, res, &out)
		if out.Total != 1 || len(out.Items) != 1 || out.Items[0].Name != "invoice.pdf" {
			t.Fatalf("unexpected filtered inbox: %+v", out)
		}

		// Limit pagination
		pageRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_inbox",
			Arguments: map[string]any{"limit": 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		var pageOut struct {
			Items   []share.InboxItem `json:"items"`
			Total   int               `json:"total"`
			HasMore bool              `json:"has_more"`
		}
		decodeToolJSON(t, pageRes, &pageOut)
		if len(pageOut.Items) != 1 || pageOut.Total != 2 || !pageOut.HasMore {
			t.Fatalf("expected 1 item, total=2, has_more=true; got %+v", pageOut)
		}

		// User isolation: bob sees his own drop + unowned localsend, NEVER admin's private dropzone item
		bobRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_inbox",
			Arguments: map[string]any{"query": "invoice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var bobOut struct {
			Items []share.InboxItem `json:"items"`
			Total int               `json:"total"`
		}
		decodeToolJSON(t, bobRes, &bobOut)
		if bobOut.Total != 0 || len(bobOut.Items) != 0 {
			t.Fatalf("bob MUST NOT see admin's dropzone inbox item, got %+v", bobOut)
		}
	})

	// --- 3. list_stars (unwired DB error, group filter, ACL enforcement) ---
	t.Run("list_stars", func(t *testing.T) {
		// Before SetDB is wired, list_stars returns a clean error
		unwiredRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_stars",
			Arguments: map[string]any{},
		})
		if err == nil && !unwiredRes.IsError {
			t.Fatalf("expected error when DB is not wired, got %+v", unwiredRes)
		}

		// Wire DB
		mcpSrv.SetDB(db)
		_ = db.AddStar(ctx, admin.ID, "home", "deploy.sh", "scripts")
		_ = db.AddStar(ctx, admin.ID, "home", "public/visible_doc.txt", "docs")
		_ = db.CreateStarGroup(ctx, admin.ID, "empty-group")

		// Seed bob with one accessible star and one denied star (home/secret/hidden_doc.txt)
		_ = db.AddStar(ctx, bob.ID, "home", "public/visible_doc.txt", "work")
		_ = db.AddStar(ctx, bob.ID, "home", "secret/hidden_doc.txt", "work")

		// All stars for admin
		allRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_stars",
			Arguments: map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		var allOut struct {
			Stars  []store.StarItem `json:"stars"`
			Groups []string         `json:"groups"`
		}
		decodeToolJSON(t, allRes, &allOut)
		if len(allOut.Stars) != 2 || len(allOut.Groups) != 3 {
			t.Fatalf("expected 2 stars and 3 groups, got %+v", allOut)
		}

		// Group filter
		grpRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_stars",
			Arguments: map[string]any{"group_name": "scripts"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var grpOut struct {
			Stars []store.StarItem `json:"stars"`
		}
		decodeToolJSON(t, grpRes, &grpOut)
		if len(grpOut.Stars) != 1 || grpOut.Stars[0].Path != "deploy.sh" {
			t.Fatalf("expected only deploy.sh in scripts group, got %+v", grpOut)
		}

		// ACL enforcement: bob must NOT receive the revoked/denied secret star
		bobStarsRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_stars",
			Arguments: map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		var bobStarsOut struct {
			Stars []store.StarItem `json:"stars"`
		}
		decodeToolJSON(t, bobStarsRes, &bobStarsOut)
		if len(bobStarsOut.Stars) != 1 || bobStarsOut.Stars[0].Path != "public/visible_doc.txt" {
			t.Fatalf("bob stars must filter out denied paths, got %+v", bobStarsOut)
		}
	})

	// --- 4. list_memo_tags ---
	t.Run("list_memo_tags", func(t *testing.T) {
		adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}
		bobP := access.Principal{UserID: bob.ID, Username: bob.Username, Role: "user"}
		_, _ = memoSvc.Create(ctx, adminP, memo.CreateReq{Content: "Admin private note #AdminOnly #Go", Visibility: "private"})
		_, _ = memoSvc.Create(ctx, adminP, memo.CreateReq{Content: "Public note #Go #AI", Visibility: "public"})
		_, _ = memoSvc.Create(ctx, bobP, memo.CreateReq{Content: "Bob private note #BobSecret", Visibility: "private"})

		adminRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_memo_tags",
			Arguments: map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		var adminTags struct {
			Tags []memo.TagCount `json:"tags"`
		}
		decodeToolJSON(t, adminRes, &adminTags)
		tagMap := map[string]int{}
		for _, tc := range adminTags.Tags {
			tagMap[tc.Tag] = tc.Count
		}
		if tagMap["Go"] != 2 || tagMap["AdminOnly"] != 1 || tagMap["AI"] != 1 {
			t.Fatalf("unexpected admin tags: %+v", tagMap)
		}
		if _, leaked := tagMap["BobSecret"]; leaked {
			t.Fatalf("admin should not see bob's private tag, got %+v", tagMap)
		}

		// Bob sees public #Go/#AI and his own #BobSecret, NEVER #AdminOnly
		bobRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "list_memo_tags",
			Arguments: map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		var bobTags struct {
			Tags []memo.TagCount `json:"tags"`
		}
		decodeToolJSON(t, bobRes, &bobTags)
		bobMap := map[string]int{}
		for _, tc := range bobTags.Tags {
			bobMap[tc.Tag] = tc.Count
		}
		if bobMap["BobSecret"] != 1 || bobMap["Go"] != 1 || bobMap["AI"] != 1 {
			t.Fatalf("unexpected bob tags: %+v", bobMap)
		}
		if _, leaked := bobMap["AdminOnly"]; leaked {
			t.Fatalf("bob MUST NOT see admin's private tag, got %+v", bobMap)
		}
	})

	// --- 5. search_files (fallback walk depth cap + ACL, then wired FileSearcher + ACL) ---
	t.Run("search_files_fallback_and_indexed", func(t *testing.T) {
		type searchResp struct {
			Query   string          `json:"query"`
			Mount   string          `json:"mount"`
			Indexed bool            `json:"indexed"`
			Hits    []FileSearchHit `json:"hits"`
		}

		// Fallback walk: depth 6 found, depth 7 skipped
		res, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "marker", "mount_id": "home"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var out searchResp
		decodeToolJSON(t, res, &out)
		if out.Indexed {
			t.Fatalf("expected indexed=false before SetFileSearcher")
		}
		if len(out.Hits) != 1 || out.Hits[0].Name != "depth6_marker.txt" {
			t.Fatalf("expected only depth6_marker.txt (max depth 6), got %+v", out.Hits)
		}

		// Fallback walk ACL: bob sees public/visible_doc.txt, NEVER secret/hidden_doc.txt
		bobRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var bobOut searchResp
		decodeToolJSON(t, bobRes, &bobOut)
		if len(bobOut.Hits) != 1 || bobOut.Hits[0].Path != "public/visible_doc.txt" {
			t.Fatalf("bob fallback walk must respect /secret deny ACL, got %+v", bobOut.Hits)
		}

		// Zero-ACL user charlie: explicit mount forbidden, global search returns 0 hits
		cErrRes, err := charlieSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc", "mount_id": "home"},
		})
		if err == nil && !cErrRes.IsError {
			t.Fatalf("expected forbidden for charlie on home mount, got %+v", cErrRes)
		}
		cGlobalRes, err := charlieSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var cGlobalOut searchResp
		decodeToolJSON(t, cGlobalRes, &cGlobalOut)
		if len(cGlobalOut.Hits) != 0 {
			t.Fatalf("charlie must get 0 hits, got %+v", cGlobalOut.Hits)
		}

		// Wire FTS5-style FileSearcher via SetFileSearchFunc
		mcpSrv.SetFileSearchFunc(func(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]FileSearchHit, error) {
			// Deliberately return both public and secret hits to verify defense-in-depth ACL filtering!
			return []FileSearchHit{
				{MountID: "home", Path: "public/visible_doc.txt", Name: "visible_doc.txt", Size: 10},
				{MountID: "home", Path: "secret/hidden_doc.txt", Name: "hidden_doc.txt", Size: 10},
			}, nil
		})

		// Admin gets both hits with indexed=true
		idxAdminRes, err := adminSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc", "mount_id": "home"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var idxAdminOut searchResp
		decodeToolJSON(t, idxAdminRes, &idxAdminOut)
		if !idxAdminOut.Indexed || len(idxAdminOut.Hits) != 2 {
			t.Fatalf("expected indexed=true with 2 hits for admin, got %+v", idxAdminOut)
		}

		// Bob gets ONLY public/visible_doc.txt (secret hit stripped by Guard ACL check!)
		idxBobRes, err := bobSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc", "mount_id": "home"},
		})
		if err != nil {
			t.Fatal(err)
		}
		var idxBobOut searchResp
		decodeToolJSON(t, idxBobRes, &idxBobOut)
		if !idxBobOut.Indexed || len(idxBobOut.Hits) != 1 || idxBobOut.Hits[0].Path != "public/visible_doc.txt" {
			t.Fatalf("bob indexed search MUST strip denied /secret hit, got %+v", idxBobOut)
		}

		// Charlie still forbidden on home mount even with FileSearcher wired
		cIdxRes, err := charlieSess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "search_files",
			Arguments: map[string]any{"query": "doc", "mount_id": "home"},
		})
		if err == nil && !cIdxRes.IsError {
			t.Fatalf("expected forbidden for charlie on indexed home search, got %+v", cIdxRes)
		}
	})
}
