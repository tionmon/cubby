package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/memo"
)

// handleLLMsTxt serves a Markdown AI-agent discovery index at GET /llms.txt.
// It ONLY exposes genuinely public memos and active, passwordless, non-expired,
// non-exhausted single-file text/script/code/markdown direct links, and NEVER
// exposes private/protected memos, passworded/revoked/expired shares, dropzones,
// or internal mount paths.
func (s *Server) handleLLMsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=30")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	base := s.llmsBaseURL(r)
	ctx := r.Context()

	type publicMemoRow struct {
		uid     string
		content string
		tags    []string
	}
	var memos []publicMemoRow

	type publicScriptRow struct {
		id    string
		slug  string
		title string
		name  string
		size  int64
	}
	var scripts []publicScriptRow

	if s.db != nil {
		if rows, err := s.db.Read.QueryContext(ctx, `
			SELECT uid, content, updated_at
			FROM memos
			WHERE visibility = 'public' AND archived = 0
			ORDER BY pinned DESC, updated_at DESC
			LIMIT 100
		`); err == nil {
			for rows.Next() {
				var uid, content string
				var updatedAt int64
				if err := rows.Scan(&uid, &content, &updatedAt); err != nil {
					continue
				}
				memos = append(memos, publicMemoRow{
					uid:     uid,
					content: content,
					tags:    memo.ExtractTags(content),
				})
			}
			_ = rows.Close()
		}

		now := time.Now().Unix()
		if rows, err := s.db.Read.QueryContext(ctx, `
			SELECT s.id, COALESCE(s.slug,''), s.title, si.name, si.size
			FROM shares s
			JOIN share_items si ON si.share_id = s.id
			WHERE s.kind = 'link'
			  AND s.revoked = 0
			  AND (s.mount_id IS NULL OR s.mount_id = '')
			  AND (s.password_hash IS NULL OR s.password_hash = '')
			  AND (s.expires_at IS NULL OR s.expires_at = 0 OR s.expires_at > ?)
			  AND (s.max_downloads IS NULL OR s.max_downloads = 0 OR s.downloads < s.max_downloads)
			  AND (SELECT COUNT(*) FROM share_items x WHERE x.share_id = s.id) = 1
			ORDER BY s.created_at DESC
			LIMIT 100
		`, now); err == nil {
			for rows.Next() {
				var row publicScriptRow
				if err := rows.Scan(&row.id, &row.slug, &row.title, &row.name, &row.size); err != nil {
					continue
				}
				if !isDirectRawTextFilename(row.name) {
					continue
				}
				scripts = append(scripts, row)
			}
			_ = rows.Close()
		}
	}

	var b strings.Builder
	b.WriteString("# Cubby\n\n")
	b.WriteString("> Public knowledge notes, scripts, and AI-accessible endpoints hosted on this Cubby instance.\n")

	if len(memos) > 0 {
		b.WriteString("\n## Public Memos\n\n")
		for _, m := range memos {
			title := llmsMemoTitle(m.content, m.uid)
			link := base + "/m/" + url.PathEscape(m.uid) + ".md"
			fmt.Fprintf(&b, "- [%s](%s)", escapeMDLabel(title), escapeMDURL(link))
			if len(m.tags) > 0 {
				b.WriteString(": ")
				for i, tag := range m.tags {
					if i > 0 {
						b.WriteByte(' ')
					}
					b.WriteByte('#')
					b.WriteString(tag)
				}
			}
			b.WriteByte('\n')
		}
	}

	if len(scripts) > 0 {
		b.WriteString("\n## Public Direct-Link Scripts & Docs\n\n")
		for _, sc := range scripts {
			token := sc.id
			if sc.slug != "" {
				token = sc.slug
			}
			rawPath := "/r/" + url.PathEscape(token)
			if sc.slug == "" || !strings.Contains(sc.slug, ".") {
				rawPath += "/" + url.PathEscape(sc.name)
			}
			link := base + rawPath
			fmt.Fprintf(&b, "- [%s](%s)", escapeMDLabel(sc.name), escapeMDURL(link))
			var meta []string
			if t := strings.TrimSpace(sc.title); t != "" && t != sc.name {
				meta = append(meta, llmsSingleLine(t, 80))
			}
			if sc.size > 0 {
				meta = append(meta, formatHumanBytes(sc.size))
			}
			if len(meta) > 0 {
				b.WriteString(": ")
				b.WriteString(strings.Join(meta, " · "))
			}
			b.WriteByte('\n')
		}
	}

	b.WriteString("\n## AI & Protocol Endpoints\n\n")
	fmt.Fprintf(&b, "- [MCP Server](%s): Model Context Protocol endpoint (Bearer API token with `mcp` scope required)\n", escapeMDURL(base+"/mcp"))
	fmt.Fprintf(&b, "- [WebDAV](%s): WebDAV file access endpoint\n", escapeMDURL(base+"/dav/"))

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) llmsBaseURL(r *http.Request) string {
	if s.cfg != nil {
		if pub := strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/"); pub != "" {
			return pub
		}
	}
	host := strings.TrimSpace(r.Host)
	host = strings.NewReplacer("\r", "", "\n", "").Replace(host)
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
		first, _, _ := strings.Cut(xfp, ",")
		if strings.EqualFold(strings.TrimSpace(first), "https") {
			scheme = "https"
		}
	}
	return scheme + "://" + host
}

func isDirectRawTextFilename(name string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if base == "" || base == "." || base == "/" {
		return false
	}
	ext := strings.ToLower(path.Ext(base))
	return directRawTextExt[ext] || directRawTextNames[base] || strings.HasPrefix(base, ".env.")
}

func llmsMemoTitle(content, fallbackUID string) string {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		line = strings.TrimLeft(line, "#>*- ")
		line = llmsSingleLine(line, 80)
		if line != "" {
			return line
		}
	}
	return "Memo " + fallbackUID
}

func llmsSingleLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return s
}

func escapeMDLabel(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", `\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(s)
}

func escapeMDURL(u string) string {
	return strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29").Replace(u)
}

func formatHumanBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
