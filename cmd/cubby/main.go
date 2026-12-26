package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/davserver"
	"github.com/fipot/cubby/internal/fetchurl"
	"github.com/fipot/cubby/internal/fileindex"
	"github.com/fipot/cubby/internal/httpapi"
	"github.com/fipot/cubby/internal/imgbed"
	"github.com/fipot/cubby/internal/jobs"
	"github.com/fipot/cubby/internal/localsend"
	"github.com/fipot/cubby/internal/mcpserver"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/thumb"
	"github.com/fipot/cubby/internal/trash"
	"github.com/fipot/cubby/internal/upload"
	"github.com/fipot/cubby/internal/versions"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/webassets"
	"github.com/fipot/cubby/internal/webdrop"
)

var (
	version   = "0.1.0"
	commit    = "dev"
	buildTime = "unknown"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// reorderFlagsFirst moves CLI flags ahead of positional arguments so dufs-style
// invocations like `cubby serve ./photos -a admin:pass@/:rw --listen :8080` work seamlessly.
func reorderFlagsFirst(fs *flag.FlagSet, args []string) []string {
	isBool := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			isBool[f.Name] = true
		}
	})
	var flagsOut, posOut []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posOut = append(posOut, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flagsOut = append(flagsOut, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				if !isBool[name] && i+1 < len(args) {
					i++
					flagsOut = append(flagsOut, args[i])
				}
			}
		} else {
			posOut = append(posOut, arg)
		}
	}
	return append(flagsOut, posOut...)
}

func main() {
	if len(os.Args) < 2 {
		runServe(nil)
		return
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "user":
		runUser(os.Args[2:])
	case "hash-password":
		runHashPassword(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("cubby %s (%s) built %s %s\n", version, commit, buildTime, runtime.Version())
	case "help", "-h", "--help":
		printUsage()
	default:
		// Support shorthand: `cubby ./dir` or `cubby --listen :8080 ./dir`
		runServe(os.Args[1:])
	}
}

func printUsage() {
	fmt.Print(`Cubby (格子) — Six-in-one self-hosted File · Share · Memo · LocalSend hub

Usage:
  cubby serve [flags] [dir ...]   Start the Cubby server (dufs quick-serve supported)
  cubby user <add|passwd|delete|list> [flags]
  cubby hash-password [password]  Generate an argon2id PHC password hash
  cubby version                   Print version info

Examples:
  cubby serve
  cubby serve ./photos -a admin:pass@/:rw -a @/public
  cubby serve --listen :8080 --data-dir ./data --localsend
`)
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var (
		cfgPath       string
		listen        string
		dataDir       string
		memLimit      string
		publicURL     string
		previewOrigin string
		readOnly      bool
		localSendOn   bool
		localSendPort int
		localSendPin  string
		localSendName string
		authRules     stringSliceFlag
	)
	fs.StringVar(&cfgPath, "config", "", "Path to cubby.toml")
	fs.StringVar(&cfgPath, "c", "", "Path to cubby.toml (shorthand)")
	fs.StringVar(&listen, "listen", "", "HTTP listen address (default :8080)")
	fs.StringVar(&listen, "l", "", "HTTP listen address (shorthand)")
	fs.StringVar(&dataDir, "data-dir", "", "Single data directory (default ./data)")
	fs.StringVar(&dataDir, "d", "", "Single data directory (shorthand)")
	fs.StringVar(&memLimit, "memory-limit", "", "Go soft memory limit (default 64MiB)")
	fs.StringVar(&publicURL, "public-url", "", "Public base URL for generated links")
	fs.StringVar(&previewOrigin, "preview-origin", "", "Optional isolated origin for untrusted previews")
	fs.BoolVar(&readOnly, "read-only", false, "Mount quick-serve directories read-only")
	fs.BoolVar(&localSendOn, "localsend", false, "Enable LocalSend v2.2 LAN transfer server")
	fs.IntVar(&localSendPort, "localsend-port", 0, "LocalSend port (default 53317)")
	fs.StringVar(&localSendPin, "localsend-pin", "", "LocalSend PIN code")
	fs.StringVar(&localSendName, "localsend-alias", "", "LocalSend device alias")
	fs.Var(&authRules, "a", "dufs-style ACL rule (e.g. admin:pass@/:rw or @/public), repeatable")
	fs.Var(&authRules, "auth", "dufs-style ACL rule, repeatable")

	// Allow flags AFTER positional dirs (e.g. `cubby serve ./photos -a admin:pass@/:rw --listen :8080`)
	reordered := reorderFlagsFirst(fs, args)
	_ = fs.Parse(reordered)

	cli := config.CLIOverrides{
		ConfigPath:    cfgPath,
		Listen:        listen,
		DataDir:       dataDir,
		MemoryLimit:   memLimit,
		PublicURL:     publicURL,
		PreviewOrigin: previewOrigin,
		AuthRules:     authRules,
		ServeDirs:     fs.Args(),
		LocalSendPort: localSendPort,
		LocalSendPin:  localSendPin,
		LocalSendName: localSendName,
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "read-only" {
			v := readOnly
			cli.ReadOnly = &v
		}
		if f.Name == "localsend" {
			v := localSendOn
			cli.LocalSend = &v
		}
	})

	cfg, err := config.Load(cli)
	if err != nil {
		slog.Error("load config failed", "err", err)
		os.Exit(1)
	}

	// Apply Go soft memory limit (GOMEMLIMIT equivalent) and tighter GC ratio for low idle RSS
	if limitBytes, err := config.ParseByteSize(cfg.MemoryLimit); err == nil && limitBytes > 0 {
		debug.SetMemoryLimit(limitBytes)
		debug.SetGCPercent(50)
	}

	if err := cfg.EnsureDataDirs(); err != nil {
		slog.Error("ensure data dirs failed", "err", err)
		os.Exit(1)
	}
	if warn := config.WarnNetworkFS(cfg.DataDir); warn != "" {
		slog.Warn(warn, "data_dir", cfg.DataDir)
	}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		slog.Error("open sqlite failed", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	authSvc, err := auth.NewService(ctx, db)
	if err != nil {
		slog.Error("init auth failed", "err", err)
		os.Exit(1)
	}
	guard, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		slog.Error("init guard failed", "err", err)
		os.Exit(1)
	}
	defer guard.Close()

	shareSvc := share.New(db, guard, authSvc, cfg)
	memoSvc := memo.New(db, guard)
	tusSvc := upload.New(cfg.UploadsDir(), guard, db)
	thumbSvc := thumb.New(cfg.ThumbsDir(), cfg.Thumb.MaxPixels, cfg.Thumb.Concurrency, cfg.Thumb.EnableS3)
	trashSvc := trash.New(db, guard, trash.DefaultTTLDays)
	verSvc := versions.New(db, guard)
	fileIdx := fileindex.New(db, guard)
	imgBedSvc := imgbed.New(guard, shareSvc)
	fetchSvc := fetchurl.NewWithStore(db, guard, filepath.Join(cfg.UploadsDir(), "fetch"), fetchurl.DefaultMaxBytes)
	fetchSvc.OnBeforeOverwrite = func(octx context.Context, op access.Principal, mountID, relPath string) {
		_ = verSvc.SnapshotExistingFile(octx, op, mountID, relPath)
	}
	fetchSvc.OnSaved = func(mountID, relPath, name string, size int64) {
		_ = fileIdx.UpsertPath(context.Background(), mountID, relPath, name, false, size, vfs.GuessMime(name), time.Now().Unix())
	}
	fetchSvc.StartScheduler(ctx)
	webDropHub := webdrop.New(filepath.Join(cfg.UploadsDir(), "webdrop"))
	defer webDropHub.Close()

	davSrv := davserver.New(guard, authSvc)
	mcpSrv := mcpserver.New(cfg, authSvc, guard, memoSvc, shareSvc)
	mcpSrv.SetDB(db)
	mcpSrv.SetFileSearchFunc(func(sctx context.Context, p access.Principal, mountID, query string, limit int) ([]mcpserver.FileSearchHit, error) {
		hits, err := fileIdx.Search(sctx, p, mountID, query, limit)
		if err != nil {
			return nil, err
		}
		out := make([]mcpserver.FileSearchHit, 0, len(hits))
		for _, h := range hits {
			out = append(out, mcpserver.FileSearchHit{
				MountID: h.MountID,
				Path:    h.Path,
				Name:    h.Name,
				IsDir:   h.IsDir,
				Size:    h.Size,
				Mime:    h.Mime,
				ModTime: h.ModTime,
			})
		}
		return out, nil
	})
	oidcMgr := auth.NewOIDCManager(authSvc, db, cfg.OIDC)

	lanSvc, err := localsend.New(cfg, db, guard, shareSvc)
	if err != nil {
		slog.Warn("init localsend failed", "err", err)
	} else {
		defer lanSvc.Stop()
		if lanSvc.Settings().Enabled {
			if err := lanSvc.Start(ctx, fmt.Sprintf(":%d", lanSvc.Settings().Port), true); err != nil {
				slog.Warn("start localsend failed", "err", err)
			}
		}
	}

	fileIdx.StartBackground(ctx)

	jobRunner := jobs.New(db, shareSvc, tusSvc)
	jobRunner.OnMinute = append(jobRunner.OnMinute, func(_ context.Context) {
		webDropHub.PruneExpired()
	})
	jobRunner.OnDaily = append(jobRunner.OnDaily, func(dctx context.Context) {
		if n, err := trashSvc.PruneExpired(dctx); err == nil && n > 0 {
			slog.Info("pruned expired trash items", "count", n)
		}
		if n := thumbSvc.Prune(256<<20, 30*24*time.Hour); n > 0 {
			slog.Info("pruned cached thumbnails", "count", n)
		}
	})
	jobRunner.Start(ctx)

	apiSrv := httpapi.New(httpapi.Deps{
		Config:    cfg,
		DB:        db,
		Auth:      authSvc,
		OIDC:      oidcMgr,
		Guard:     guard,
		Share:     shareSvc,
		Memo:      memoSvc,
		Upload:    tusSvc,
		Thumb:     thumbSvc,
		DAV:       davSrv,
		MCP:       mcpSrv,
		LocalSend: lanSvc,
		Trash:     trashSvc,
		Versions:  verSvc,
		FileIndex: fileIdx,
		ImgBed:    imgBedSvc,
		FetchURL:  fetchSvc,
		WebDrop:   webDropHub,
		Assets:    webassets.New(),
		Version:   version,
	})

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           apiSrv,
		ReadHeaderTimeout: 15 * time.Second,
	}

	// Return startup/migration temporary heap pages to the OS before serving.
	runtime.GC()
	debug.FreeOSMemory()

	if tok := authSvc.SetupToken(); tok != "" {
		base := cfg.PublicURL
		if base == "" {
			addr := cfg.Listen
			if strings.HasPrefix(addr, ":") {
				addr = "http://localhost" + addr
			} else if !strings.HasPrefix(addr, "http") {
				addr = "http://" + addr
			}
			base = addr
		}
		fmt.Printf("\n================================================================\n")
		fmt.Printf(" Cubby 首次启动初始化链接（一次性有效）：\n")
		fmt.Printf("   %s/login?setup=%s\n", base, tok)
		fmt.Printf("================================================================\n\n")
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	slog.Info("Cubby server listening", "addr", cfg.Listen, "data_dir", cfg.DataDir, "memory_limit", cfg.MemoryLimit, "version", version)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("http server error", "err", err)
		os.Exit(1)
	}
}

func runHashPassword(args []string) {
	var pw string
	if len(args) > 0 {
		pw = args[0]
	} else {
		fmt.Fprint(os.Stderr, "Enter password: ")
		_, _ = fmt.Scanln(&pw)
	}
	h, err := auth.HashPassword(pw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(h)
}

func runUser(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: cubby user <add|passwd|delete|list> [--data-dir ./data] ...")
		os.Exit(1)
	}
	sub := args[0]
	fs := flag.NewFlagSet("user "+sub, flag.ExitOnError)
	var dataDir, role string
	fs.StringVar(&dataDir, "data-dir", "./data", "Data directory")
	fs.StringVar(&role, "role", "user", "Role for add (admin|user)")
	_ = fs.Parse(reorderFlagsFirst(fs, args[1:]))

	cfg := config.Default()
	cfg.DataDir = dataDir
	_ = cfg.EnsureDataDirs()
	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	ctx := context.Background()

	switch sub {
	case "list":
		users, err := db.ListUsers(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		for _, u := range users {
			fmt.Printf("%d\t%s\t%s\tdisabled=%v\n", u.ID, u.Username, u.Role, u.Disabled)
		}
	case "add":
		if fs.NArg() < 2 {
			fmt.Fprintln(os.Stderr, "Usage: cubby user add [--data-dir ./data] [--role admin|user] <username> <password>")
			os.Exit(1)
		}
		hash, err := auth.HashPassword(fs.Arg(1))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		u, err := db.CreateUser(ctx, fs.Arg(0), hash, role, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Created user %s (id=%d, role=%s)\n", u.Username, u.ID, u.Role)
	case "passwd":
		if fs.NArg() < 2 {
			fmt.Fprintln(os.Stderr, "Usage: cubby user passwd [--data-dir ./data] <username> <new-password>")
			os.Exit(1)
		}
		u, err := db.GetUserByUsername(ctx, fs.Arg(0))
		if err != nil || u == nil {
			fmt.Fprintln(os.Stderr, "user not found")
			os.Exit(1)
		}
		hash, err := auth.HashPassword(fs.Arg(1))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if err := db.UpdateUserPassword(ctx, u.ID, hash); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Updated password for %s\n", u.Username)
	case "delete":
		if fs.NArg() < 1 {
			fmt.Fprintln(os.Stderr, "Usage: cubby user delete [--data-dir ./data] <username>")
			os.Exit(1)
		}
		u, err := db.GetUserByUsername(ctx, fs.Arg(0))
		if err != nil || u == nil {
			fmt.Fprintln(os.Stderr, "user not found")
			os.Exit(1)
		}
		if err := db.DeleteUser(ctx, u.ID); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Deleted user %s\n", u.Username)
	default:
		fmt.Fprintf(os.Stderr, "unknown user subcommand %q\n", sub)
		os.Exit(1)
	}
}
