package access

import (
	"errors"
	"fmt"
	"strings"
)

// Perm is a bitmask of file access permissions.
type Perm uint8

const (
	PermRead   Perm = 1 << iota // 1
	PermWrite                   // 2
	PermDelete                  // 4
	PermShare                   // 8
	PermAll    Perm = PermRead | PermWrite | PermDelete | PermShare
)

func (p Perm) Has(need Perm) bool {
	return (p & need) == need
}

func (p Perm) String() string {
	var b strings.Builder
	if p.Has(PermRead) {
		b.WriteByte('r')
	}
	if p.Has(PermWrite) {
		b.WriteByte('w')
	}
	if p.Has(PermDelete) {
		b.WriteByte('d')
	}
	if p.Has(PermShare) {
		b.WriteByte('s')
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// ParsePermString parses strings like "r", "ro", "rw", "rwd", "rwds", "w".
func ParsePermString(s string) (Perm, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "r", "ro":
		return PermRead, nil
	case "rw":
		return PermAll, nil
	case "all":
		return PermAll, nil
	}
	var p Perm
	for _, ch := range s {
		switch ch {
		case 'r':
			p |= PermRead
		case 'w':
			p |= PermWrite
		case 'd':
			p |= PermDelete
		case 's':
			p |= PermShare
		default:
			return 0, fmt.Errorf("unknown perm flag %q in %q", ch, s)
		}
	}
	return p, nil
}

// ParsedPathRule is one mount+path+perm entry from a dufs-style -a flag.
type ParsedPathRule struct {
	MountID    string // empty means default/all quick mounts
	PathPrefix string // normalized leading "/" e.g. "/" or "/public"
	Perm       Perm
}

// ParsedAuthRule represents a dufs-style ACL rule, e.g.:
//
//	admin:pass@/:rw,/dir1:ro
//	user:$argon2id$...@/:rw
//	@/public
type ParsedAuthRule struct {
	Anonymous bool
	Username  string
	Password  string // raw password or $argon2id$... hash
	Rules     []ParsedPathRule
}

// ParseDufsAuthRule parses a single dufs -a rule string.
func ParseDufsAuthRule(input string) (*ParsedAuthRule, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("empty auth rule")
	}
	// Split on the LAST '@' in case password contains '@'
	at := strings.LastIndexByte(input, '@')
	if at < 0 {
		return nil, fmt.Errorf("invalid auth rule %q: missing '@'", input)
	}
	credPart := input[:at]
	pathsPart := strings.TrimSpace(input[at+1:])
	if pathsPart == "" {
		return nil, fmt.Errorf("invalid auth rule %q: missing paths after '@'", input)
	}

	out := &ParsedAuthRule{}
	if credPart == "" {
		out.Anonymous = true
	} else {
		user, pass, ok := strings.Cut(credPart, ":")
		if !ok || user == "" || pass == "" {
			return nil, fmt.Errorf("invalid credentials in auth rule %q (expected user:pass)", input)
		}
		out.Username = user
		out.Password = pass
	}

	for _, item := range strings.Split(pathsPart, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		// Formats supported:
		//   /dir:rw
		//   /dir
		//   mount:/dir:rw
		var mountID, rawPath, permStr string
		if strings.HasPrefix(item, "/") {
			if p, perm, ok := strings.Cut(item, ":"); ok {
				rawPath = p
				permStr = perm
			} else {
				rawPath = item
			}
		} else {
			m, rest, ok := strings.Cut(item, ":")
			if !ok {
				return nil, fmt.Errorf("invalid path entry %q", item)
			}
			mountID = m
			if p, perm, ok := strings.Cut(rest, ":"); ok {
				rawPath = p
				permStr = perm
			} else {
				rawPath = rest
			}
		}
		perm, err := ParsePermString(permStr)
		if err != nil {
			return nil, err
		}
		norm := normalizePrefix(rawPath)
		out.Rules = append(out.Rules, ParsedPathRule{
			MountID:    mountID,
			PathPrefix: norm,
			Perm:       perm,
		})
	}
	if len(out.Rules) == 0 {
		return nil, fmt.Errorf("auth rule %q contains no paths", input)
	}
	return out, nil
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" || p == "." {
		return "/"
	}
	p = "/" + strings.Trim(p, "/")
	return p
}

// matchPrefix checks whether relPath (without leading slash, e.g. "dir1/a.txt" or "") is covered by prefix ("/" or "/dir1").
// Returns (matched, matchLen) for longest-prefix resolution.
func matchPrefix(prefix, relPath string) (bool, int) {
	normPfx := normalizePrefix(prefix)
	if normPfx == "/" {
		return true, 1
	}
	pfxNoSlash := strings.TrimPrefix(normPfx, "/")
	if relPath == pfxNoSlash {
		return true, len(normPfx)
	}
	if strings.HasPrefix(relPath, pfxNoSlash+"/") {
		return true, len(normPfx)
	}
	return false, 0
}
