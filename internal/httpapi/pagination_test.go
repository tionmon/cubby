package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/share"
)

func TestPaginationSearchAndAuditPrune(t *testing.T) {
	srv, db, authSvc, shSvc, _, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	adminTok, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}

	// Seed 5 shares (3 link + 2 code) and 4 inbox items
	for i := 1; i <= 5; i++ {
		kind := "link"
		if i > 3 {
			kind = "code"
		}
		_, err := shSvc.Create(ctx, adminP, share.CreateReq{
			Kind:        kind,
			Title:       fmt.Sprintf("item-%d-script", i),
			TextContent: "hello",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 4; i++ {
		_, err := shSvc.AddInboxItem(ctx, share.InboxItem{
			Source:  "dropzone",
			Sender:  fmt.Sprintf("sender-%d", i),
			Note:    fmt.Sprintf("note-%d", i),
			MountID: "home",
			Path:    fmt.Sprintf("f%d.txt", i),
			Name:    fmt.Sprintf("drop-%d.txt", i),
			Size:    10,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	getJSON := func(url string, dst any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s -> %d: %s", url, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Shares pagination + kind filter + keyword search
	var shPage1 struct {
		Shares     []share.Share `json:"shares"`
		Total      int           `json:"total"`
		HasMore    bool          `json:"has_more"`
		NextOffset int           `json:"next_offset"`
	}
	getJSON("/api/shares?limit=2&offset=0", &shPage1)
	if shPage1.Total != 5 || len(shPage1.Shares) != 2 || !shPage1.HasMore || shPage1.NextOffset != 2 {
		t.Fatalf("shares page 1 mismatch: total=%d len=%d has_more=%v next=%d", shPage1.Total, len(shPage1.Shares), shPage1.HasMore, shPage1.NextOffset)
	}
	var shFiltered struct {
		Shares []share.Share `json:"shares"`
		Total  int           `json:"total"`
	}
	getJSON("/api/shares?kind=link&q=item-2", &shFiltered)
	if shFiltered.Total != 1 || len(shFiltered.Shares) != 1 || shFiltered.Shares[0].Title != "item-2-script" {
		t.Fatalf("shares filter mismatch: %+v", shFiltered)
	}

	// 2. Inbox pagination + search
	var inPage1 struct {
		Items      []share.InboxItem `json:"items"`
		Total      int               `json:"total"`
		HasMore    bool              `json:"has_more"`
		NextOffset int               `json:"next_offset"`
	}
	getJSON("/api/inbox?limit=2&offset=0", &inPage1)
	if inPage1.Total != 4 || len(inPage1.Items) != 2 || !inPage1.HasMore {
		t.Fatalf("inbox page 1 mismatch: %+v", inPage1)
	}
	var inSearch struct {
		Items []share.InboxItem `json:"items"`
		Total int               `json:"total"`
	}
	getJSON("/api/inbox?q=sender-3", &inSearch)
	if inSearch.Total != 1 || len(inSearch.Items) != 1 || inSearch.Items[0].Sender != "sender-3" {
		t.Fatalf("inbox search mismatch: %+v", inSearch)
	}

	// 3. Audit cursor pagination + action filter + PruneAudit maxRows cap
	for i := 0; i < 8; i++ {
		db.RecordAudit(ctx, &admin.ID, "127.0.0.1", "auth.login", fmt.Sprintf("u%d", i))
	}
	var aud1 struct {
		Audit      []struct{ ID int64 } `json:"audit"`
		NextCursor int64                `json:"next_cursor"`
		HasMore    bool                 `json:"has_more"`
	}
	getJSON("/api/admin/audit?action=auth.&limit=3", &aud1)
	if len(aud1.Audit) != 3 || !aud1.HasMore || aud1.NextCursor <= 0 {
		t.Fatalf("audit page 1 mismatch: %+v", aud1)
	}
	var aud2 struct {
		Audit []struct{ ID int64 } `json:"audit"`
	}
	getJSON(fmt.Sprintf("/api/admin/audit?action=auth.&limit=3&before_id=%d", aud1.NextCursor), &aud2)
	if len(aud2.Audit) != 3 || aud2.Audit[0].ID >= aud1.NextCursor {
		t.Fatalf("audit cursor page 2 mismatch: page1_cursor=%d page2=%+v", aud1.NextCursor, aud2.Audit)
	}

	pruned, err := db.PruneAudit(ctx, 90, 5)
	if err != nil {
		t.Fatal(err)
	}
	if pruned <= 0 {
		t.Fatalf("expected PruneAudit to prune excess rows, pruned=%d", pruned)
	}
	remaining, err := db.ListAudit(ctx, 100)
	if err != nil || len(remaining) != 5 {
		t.Fatalf("expected 5 audit rows after PruneAudit(90, 5), got %d (err=%v)", len(remaining), err)
	}
}
