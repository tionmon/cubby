package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// Config holds the fully merged runtime configuration (CLI > Env > TOML > Defaults).
type Config struct {
	ConfigPath    string `toml:"-"`
	Listen        string `toml:"listen"`
	DataDir       string `toml:"data_dir"`
	MemoryLimit   string `toml:"memory_limit"`
	PublicURL     string `toml:"public_url"`
	PreviewOrigin string `toml:"preview_origin"`
	ReadOnly      bool   `toml:"read_only"`

	Guest     GuestConfig     `toml:"guest"`
	Share     ShareConfig     `toml:"share"`
	LocalSend LocalSendConfig `toml:"localsend"`
	OIDC      OIDCConfig      `toml:"oidc"`
	Thumb     ThumbConfig     `toml:"thumb"`

	// Runtime-populated mounts and rules (not serialized into cubby.toml directly)
	EnvMounts   []MountSpec `toml:"-"`
	QuickMounts []MountSpec `toml:"-"`
	AuthRules   []string    `toml:"-"`
}

type GuestConfig struct {
	UploadEnabled bool   `toml:"upload_enabled"`
	MaxFileSize   string `toml:"max_file_size"`
	MaxExpire     string `toml:"max_expire"`
	Quota         string `toml:"quota"`
}

type ShareConfig struct {
	CodeLength int `toml:"code_length"`
}

type LocalSendConfig struct {
	Enabled    bool   `toml:"enabled"`
	Alias      string `toml:"alias"`
	Port       int    `toml:"port"`
	PIN        string `toml:"pin"`
	AutoAccept bool   `toml:"auto_accept"`
	InboxMount string `toml:"inbox_mount"`
	InboxDir   string `toml:"inbox_dir"`
}

type OIDCConfig struct {
	Enabled      bool   `toml:"enabled"`
	Issuer       string `toml:"issuer"`
	ClientID     string `toml:"client_id"`
	ClientSecret string `toml:"client_secret"`
	RedirectURL  string `toml:"redirect_url"`
	AutoRegister bool   `toml:"auto_register"`
	DisplayName  string `toml:"display_name"`
}

type ThumbConfig struct {
	MaxPixels   int64 `toml:"max_pixels"`
	Concurrency int   `toml:"concurrency"`
	EnableS3    bool  `toml:"enable_s3"`
}

// MountSpec describes a mount from environment variables (STORAGE_N_*) or CLI quick mode.
type MountSpec struct {
	ID       string
	Name     string
	Driver   string // local | s3 | webdav
	ReadOnly bool
	Direct   bool
	Source   string // env | cli | db
	Config   map[string]string
}

// CLIOverrides contains explicitly supplied CLI flag values.
type CLIOverrides struct {
	ConfigPath    string
	Listen        string
	DataDir       string
	MemoryLimit   string
	PublicURL     string
	PreviewOrigin string
	ReadOnly      *bool
	AuthRules     []string
	ServeDirs     []string
	LocalSend     *bool
	LocalSendPort int
	LocalSendPin  string
	LocalSendName string
}

// Default returns the baseline configuration matching the Cubby specification.
func Default() *Config {
	return &Config{
		Listen:      ":8080",
		DataDir:     "./data",
		MemoryLimit: "64MiB",
		Guest: GuestConfig{
			UploadEnabled: false,
			MaxFileSize:   "100MiB",
			MaxExpire:     "24h",
			Quota:         "2GiB",
		},
		Share: ShareConfig{
			CodeLength: 6,
		},
		LocalSend: LocalSendConfig{
			Enabled:    false,
			Alias:      "Cubby",
			Port:       53317,
			PIN:        "",
			AutoAccept: false,
			InboxMount: "store",
			InboxDir:   "/inbox/localsend",
		},
		OIDC: OIDCConfig{
			DisplayName: "OIDC",
		},
		Thumb: ThumbConfig{
			MaxPixels:   50_000_000,
			Concurrency: 2,
			EnableS3:    false,
		},
	}
}

// Load merges Defaults -> TOML file -> Environment -> CLI overrides.
func Load(cli CLIOverrides) (*Config, error) {
	cfg := Default()

	// 1. Load TOML config if specified or cubby.toml exists in working dir.
	cfgPath := cli.ConfigPath
	if cfgPath == "" {
		cfgPath = os.Getenv("CUBBY_CONFIG")
	}
	if cfgPath != "" {
		if err := loadTOML(cfgPath, cfg); err != nil {
			return nil, fmt.Errorf("load config %s: %w", cfgPath, err)
		}
		cfg.ConfigPath = cfgPath
	} else if _, err := os.Stat("cubby.toml"); err == nil {
		if err := loadTOML("cubby.toml", cfg); err != nil {
			return nil, fmt.Errorf("load cubby.toml: %w", err)
		}
		cfg.ConfigPath = "cubby.toml"
	}

	// 2. Apply environment variables.
	applyEnv(cfg, os.Environ())

	// 3. Apply CLI overrides.
	applyCLI(cfg, cli)

	// Normalize & validate.
	if cfg.Share.CodeLength < 4 || cfg.Share.CodeLength > 12 {
		cfg.Share.CodeLength = 6
	}
	if cfg.Thumb.MaxPixels <= 0 {
		cfg.Thumb.MaxPixels = 50_000_000
	}
	if cfg.Thumb.Concurrency <= 0 {
		cfg.Thumb.Concurrency = 2
	}
	if cfg.LocalSend.Port <= 0 || cfg.LocalSend.Port > 65535 {
		cfg.LocalSend.Port = 53317
	}
	if cfg.LocalSend.Alias == "" {
		cfg.LocalSend.Alias = "Cubby"
	}
	if cfg.LocalSend.InboxDir == "" {
		cfg.LocalSend.InboxDir = "/inbox/localsend"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	cfg.PreviewOrigin = strings.TrimRight(cfg.PreviewOrigin, "/")

	if _, err := ParseByteSize(cfg.MemoryLimit); err != nil {
		return nil, fmt.Errorf("invalid memory_limit %q: %w", cfg.MemoryLimit, err)
	}
	if _, err := ParseByteSize(cfg.Guest.MaxFileSize); err != nil {
		return nil, fmt.Errorf("invalid guest.max_file_size %q: %w", cfg.Guest.MaxFileSize, err)
	}
	if _, err := ParseByteSize(cfg.Guest.Quota); err != nil {
		return nil, fmt.Errorf("invalid guest.quota %q: %w", cfg.Guest.Quota, err)
	}
	if _, err := time.ParseDuration(cfg.Guest.MaxExpire); err != nil {
		return nil, fmt.Errorf("invalid guest.max_expire %q: %w", cfg.Guest.MaxExpire, err)
	}

	return cfg, nil
}

func loadTOML(path string, cfg *Config) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return toml.Unmarshal(b, cfg)
}

func applyEnv(cfg *Config, environ []string) {
	envMap := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			envMap[k] = v
		}
	}

	if v := envMap["CUBBY_LISTEN"]; v != "" {
		cfg.Listen = v
	}
	if v := envMap["CUBBY_DATA_DIR"]; v != "" {
		cfg.DataDir = v
	}
	if v := envMap["CUBBY_MEMORY_LIMIT"]; v != "" {
		cfg.MemoryLimit = v
	}
	if v := envMap["CUBBY_PUBLIC_URL"]; v != "" {
		cfg.PublicURL = v
	}
	if v := envMap["CUBBY_PREVIEW_ORIGIN"]; v != "" {
		cfg.PreviewOrigin = v
	}
	if v, ok := parseEnvBool(envMap["CUBBY_READ_ONLY"]); ok {
		cfg.ReadOnly = v
	}
	if v, ok := parseEnvBool(envMap["CUBBY_GUEST_UPLOAD_ENABLED"]); ok {
		cfg.Guest.UploadEnabled = v
	}
	if v := envMap["CUBBY_GUEST_MAX_FILE_SIZE"]; v != "" {
		cfg.Guest.MaxFileSize = v
	}
	if v := envMap["CUBBY_GUEST_MAX_EXPIRE"]; v != "" {
		cfg.Guest.MaxExpire = v
	}
	if v := envMap["CUBBY_GUEST_QUOTA"]; v != "" {
		cfg.Guest.Quota = v
	}
	if v := envMap["CUBBY_SHARE_CODE_LENGTH"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Share.CodeLength = n
		}
	}
	if v, ok := parseEnvBool(envMap["CUBBY_LOCALSEND_ENABLED"]); ok {
		cfg.LocalSend.Enabled = v
	}
	if v := envMap["CUBBY_LOCALSEND_ALIAS"]; v != "" {
		cfg.LocalSend.Alias = v
	}
	if v := envMap["CUBBY_LOCALSEND_PORT"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.LocalSend.Port = n
		}
	}
	if v, exists := envMap["CUBBY_LOCALSEND_PIN"]; exists {
		cfg.LocalSend.PIN = v
	}
	if v, ok := parseEnvBool(envMap["CUBBY_LOCALSEND_AUTO_ACCEPT"]); ok {
		cfg.LocalSend.AutoAccept = v
	}
	if v := envMap["CUBBY_OIDC_ISSUER"]; v != "" {
		cfg.OIDC.Issuer = v
		cfg.OIDC.Enabled = true
	}
	if v := envMap["CUBBY_OIDC_CLIENT_ID"]; v != "" {
		cfg.OIDC.ClientID = v
	}
	if v := envMap["CUBBY_OIDC_CLIENT_SECRET"]; v != "" {
		cfg.OIDC.ClientSecret = v
	}
	if v := envMap["CUBBY_OIDC_REDIRECT_URL"]; v != "" {
		cfg.OIDC.RedirectURL = v
	}
	if v, ok := parseEnvBool(envMap["CUBBY_OIDC_AUTO_REGISTER"]); ok {
		cfg.OIDC.AutoRegister = v
	}
	if v := envMap["CUBBY_AUTH"]; v != "" {
		for _, r := range strings.Split(v, ";") {
			if r = strings.TrimSpace(r); r != "" {
				cfg.AuthRules = append(cfg.AuthRules, r)
			}
		}
	}

	// Parse storageui-style STORAGE_<N>_* env vars.
	cfg.EnvMounts = ParseStorageEnv(envMap)
}

var storageEnvRe = regexp.MustCompile(`^STORAGE_(\d+)_([A-Z0-9_]+)$`)

// ParseStorageEnv parses storageui-compatible STORAGE_N_* variables into MountSpecs.
func ParseStorageEnv(envMap map[string]string) []MountSpec {
	groups := map[int]map[string]string{}
	for k, v := range envMap {
		m := storageEnvRe.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if groups[idx] == nil {
			groups[idx] = map[string]string{}
		}
		groups[idx][m[2]] = v
	}
	if len(groups) == 0 {
		return nil
	}
	keys := make([]int, 0, len(groups))
	for idx := range groups {
		keys = append(keys, idx)
	}
	sort.Ints(keys)

	var mounts []MountSpec
	usedIDs := map[string]bool{}
	for _, idx := range keys {
		g := groups[idx]
		driver := strings.ToLower(strings.TrimSpace(g["TYPE"]))
		if driver == "" {
			if g["BUCKET"] != "" || g["ENDPOINT"] != "" {
				driver = "s3"
			} else if g["URL"] != "" {
				driver = "webdav"
			} else if g["PATH"] != "" {
				driver = "local"
			}
		}
		if driver != "local" && driver != "s3" && driver != "webdav" {
			continue
		}
		name := strings.TrimSpace(g["NAME"])
		if name == "" {
			name = fmt.Sprintf("storage-%d", idx)
		}
		id := slugifyID(name)
		if id == "" {
			id = fmt.Sprintf("env-%d", idx)
		}
		if id == "store" {
			id = "mount-store"
		}
		if usedIDs[id] {
			baseID := id
			for n := 2; ; n++ {
				cand := fmt.Sprintf("%s-%d", baseID, n)
				if !usedIDs[cand] {
					id = cand
					break
				}
			}
		}
		usedIDs[id] = true
		ro, _ := parseEnvBool(g["READ_ONLY"])
		direct, _ := parseEnvBool(g["DIRECT"])
		mc := map[string]string{}
		for _, field := range []string{"ENDPOINT", "REGION", "BUCKET", "ACCESS_KEY", "SECRET_KEY", "PREFIX", "PATH", "URL", "USER", "USERNAME", "PASS", "PASSWORD", "USE_SSL", "FORCE_PATH_STYLE"} {
			if val, ok := g[field]; ok && val != "" {
				mc[strings.ToLower(field)] = val
			}
		}
		// Normalize aliases
		if mc["username"] != "" && mc["user"] == "" {
			mc["user"] = mc["username"]
		}
		if mc["password"] != "" && mc["pass"] == "" {
			mc["pass"] = mc["password"]
		}
		mounts = append(mounts, MountSpec{
			ID:       id,
			Name:     name,
			Driver:   driver,
			ReadOnly: ro,
			Direct:   direct,
			Source:   "env",
			Config:   mc,
		})
	}
	return mounts
}

func applyCLI(cfg *Config, cli CLIOverrides) {
	if cli.Listen != "" {
		cfg.Listen = cli.Listen
	}
	if cli.DataDir != "" {
		cfg.DataDir = cli.DataDir
	}
	if cli.MemoryLimit != "" {
		cfg.MemoryLimit = cli.MemoryLimit
	}
	if cli.PublicURL != "" {
		cfg.PublicURL = cli.PublicURL
	}
	if cli.PreviewOrigin != "" {
		cfg.PreviewOrigin = cli.PreviewOrigin
	}
	if cli.ReadOnly != nil {
		cfg.ReadOnly = *cli.ReadOnly
	}
	if len(cli.AuthRules) > 0 {
		cfg.AuthRules = append(cfg.AuthRules, cli.AuthRules...)
	}
	if cli.LocalSend != nil {
		cfg.LocalSend.Enabled = *cli.LocalSend
	}
	if cli.LocalSendPort > 0 {
		cfg.LocalSend.Port = cli.LocalSendPort
	}
	if cli.LocalSendPin != "" {
		cfg.LocalSend.PIN = cli.LocalSendPin
	}
	if cli.LocalSendName != "" {
		cfg.LocalSend.Alias = cli.LocalSendName
	}

	usedIDs := map[string]bool{}
	for _, m := range cfg.EnvMounts {
		usedIDs[m.ID] = true
	}
	for i, dir := range cli.ServeDirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = dir
		}
		base := filepath.Base(abs)
		if base == "" || base == "." || base == string(filepath.Separator) {
			base = "home"
		}
		id := slugifyID(base)
		if id == "" {
			id = fmt.Sprintf("dir-%d", i+1)
		}
		if id == "store" {
			id = "mount-store"
		}
		if usedIDs[id] {
			baseID := id
			for n := 2; ; n++ {
				cand := fmt.Sprintf("%s-%d", baseID, n)
				if !usedIDs[cand] {
					id = cand
					break
				}
			}
		}
		usedIDs[id] = true
		cfg.QuickMounts = append(cfg.QuickMounts, MountSpec{
			ID:       id,
			Name:     base,
			Driver:   "local",
			ReadOnly: cfg.ReadOnly,
			Source:   "cli",
			Config:   map[string]string{"path": abs},
		})
	}
}

func parseEnvBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func slugifyID(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// ParseByteSize parses human-readable byte sizes (e.g., "64MiB", "100MB", "2GiB", "512K").
func ParseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty byte size")
	}
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("missing numeric value in %q", s)
	}
	num, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil || num < 0 {
		return 0, fmt.Errorf("invalid number in %q", s)
	}
	unit := strings.ToUpper(strings.TrimSpace(s[i:]))
	var mult int64 = 1
	switch unit {
	case "", "B":
		mult = 1
	case "K", "KB":
		mult = 1000
	case "KIB":
		mult = 1024
	case "M", "MB":
		mult = 1000 * 1000
	case "MIB":
		mult = 1024 * 1024
	case "G", "GB":
		mult = 1000 * 1000 * 1000
	case "GIB":
		mult = 1024 * 1024 * 1024
	case "T", "TB":
		mult = 1000 * 1000 * 1000 * 1000
	case "TIB":
		mult = 1024 * 1024 * 1024 * 1024
	default:
		return 0, fmt.Errorf("unknown byte unit %q", unit)
	}
	return num * mult, nil
}

// DataPaths returns standardized subdirectories inside DataDir.
func (c *Config) DBPath() string        { return filepath.Join(c.DataDir, "cubby.db") }
func (c *Config) SecretKeyPath() string { return filepath.Join(c.DataDir, "secret.key") }
func (c *Config) StoreDir() string      { return filepath.Join(c.DataDir, "store") }
func (c *Config) ThumbsDir() string     { return filepath.Join(c.DataDir, "thumbs") }
func (c *Config) UploadsDir() string    { return filepath.Join(c.DataDir, "tmp", "uploads") }
func (c *Config) LocalSendDir() string  { return filepath.Join(c.DataDir, "localsend") }

// EnsureDataDirs creates the single-data-directory layout.
func (c *Config) EnsureDataDirs() error {
	for _, d := range []string{
		c.DataDir,
		c.StoreDir(),
		c.ThumbsDir(),
		c.UploadsDir(),
		c.LocalSendDir(),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	return nil
}
