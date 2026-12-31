package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	_ "github.com/lib/pq"
	"info-radar/internal/app"
	"info-radar/internal/auth"
	"info-radar/internal/backup"
	"info-radar/internal/collector"
	"info-radar/internal/jobs"
	"info-radar/internal/model"
	"info-radar/internal/search"
	"info-radar/internal/store"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func env(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}
func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
func run() error {
	mode := "api"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ping, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	err = db.PingContext(ping)
	cancelPing()
	if err != nil {
		return errors.New("database connection failed")
	}
	if err := migrate(db); err != nil {
		return fmt.Errorf("migration failed: %w", err)
	}
	switch mode {
	case "migrate":
		log.Print("migrations applied")
		return nil
	case "init-admin", "reset-admin":
		return admin(db, mode, os.Args[2:])
	case "backup":
		flags := flag.NewFlagSet("backup", flag.ContinueOnError)
		output := flags.String("output", "", "backup file path")
		if err := flags.Parse(os.Args[2:]); err != nil {
			return err
		}
		manifest, err := backup.Create(ctx, db, dsn, *output)
		if err != nil {
			return err
		}
		raw, _ := json.MarshalIndent(manifest, "", "  ")
		fmt.Println(string(raw))
		return nil
	case "restore":
		flags := flag.NewFlagSet("restore", flag.ContinueOnError)
		input := flags.String("input", "", "backup file path")
		manifestPath := flags.String("manifest", "", "manifest path (default input + .manifest.json)")
		target := flags.String("target-url", env("RESTORE_DATABASE_URL", ""), "isolated target database URL")
		if err := flags.Parse(os.Args[2:]); err != nil {
			return err
		}
		report, err := backup.Restore(ctx, *input, *manifestPath, *target)
		if err != nil {
			return err
		}
		raw, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(raw))
		return nil
	case "worker":
		prices, err := model.LoadPrices(os.Getenv("MODEL_PRICE_FILE"))
		if err != nil {
			return err
		}
		name := env("DEEPSEEK_MODEL", "deepseek-flash")
		_, _ = db.Exec(`UPDATE provider SET model=$1 WHERE id='deepseek' AND revision=1 AND model<>$1`, name)
		rss := collector.New()
		engine := collector.NewEngineWithClient(rss.Client)
		engine.GitHubTokenFile = os.Getenv("GITHUB_TOKEN_FILE")
		worker := &jobs.Worker{DB: db, RSS: rss, Engine: engine, Search: search.NewRegistryFromEnv(), Gateway: &model.Gateway{DB: db, Client: model.NewDeepSeek(os.Getenv("DEEPSEEK_API_KEY_FILE"), name), Model: name, Prices: prices, Slots: make(chan struct{}, 2), UseRoutes: true}}
		log.Print("Worker started: 4 job slots, 15 second schedule polling")
		worker.Run(ctx)
		return nil
	case "api":
		addr := env("HTTP_ADDR", "127.0.0.1:8080")
		origin := env("PUBLIC_ORIGIN", "http://127.0.0.1:8080")
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Host == "" || parsed.Path != "" || parsed.User != nil {
			return errors.New("PUBLIC_ORIGIN must be an origin without a path")
		}
		insecure := os.Getenv("DEV_INSECURE_COOKIE") == "true"
		if insecure {
			host, _, err := net.SplitHostPort(addr)
			ip := net.ParseIP(host)
			originIP := net.ParseIP(parsed.Hostname())
			if err != nil || ip == nil || !ip.IsLoopback() || originIP == nil || !originIP.IsLoopback() {
				return errors.New("insecure cookies are only allowed on explicit loopback development addresses")
			}
		} else if parsed.Scheme != "https" {
			return errors.New("PUBLIC_ORIGIN must use https; for loopback development explicitly set DEV_INSECURE_COOKIE=true")
		}
		handler := app.New(db, app.Config{Origin: origin, WebDir: env("WEB_DIR", "web/dist"), Model: env("DEEPSEEK_MODEL", "deepseek-flash"), KeyFile: os.Getenv("DEEPSEEK_API_KEY_FILE"), Secure: !insecure})
		server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
		done := make(chan error, 1)
		go func() { log.Printf("API listening on %s", addr); done <- server.ListenAndServe() }()
		select {
		case err := <-done:
			if err == http.ErrServerClosed {
				return nil
			}
			return err
		case <-ctx.Done():
			shutdown, c := context.WithTimeout(context.Background(), 10*time.Second)
			defer c()
			return server.Shutdown(shutdown)
		}
	default:
		return errors.New("usage: radar api|worker|migrate|init-admin|reset-admin|backup|restore")
	}
}
func migrate(db *sql.DB) error { return store.Migrate(db) }
func admin(db *sql.DB, mode string, args []string) error {
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	file := flags.String("password-file", "", "read password from a local 0600 file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var password string
	if *file != "" {
		info, err := os.Stat(*file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("password file must be a regular file readable only by its owner (0600)")
		}
		b, err := os.ReadFile(*file)
		if err != nil {
			return errors.New("cannot read password file")
		}
		password = strings.TrimSpace(string(b))
	} else {
		fmt.Fprint(os.Stderr, "管理员口令（至少12字节，输入不回显）：")
		hide := exec.Command("stty", "-echo")
		hide.Stdin = os.Stdin
		if err := hide.Run(); err != nil {
			return errors.New("interactive terminal required; use --password-file for automation")
		}
		restore := func() {
			cmd := exec.Command("stty", "echo")
			cmd.Stdin = os.Stdin
			_ = cmd.Run()
			fmt.Fprintln(os.Stderr)
		}
		defer restore()
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			return errors.New("password input failed")
		}
		password = strings.TrimSpace(line)
	}
	hash, err := auth.Hash(password)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if mode == "init-admin" {
		if _, err := tx.Exec(`INSERT INTO admin_account(singleton,password_hash) VALUES(true,$1)`, hash); err != nil {
			return errors.New("administrator initialization failed; an existing account must use reset-admin")
		}
	} else {
		if _, err := tx.Exec(`INSERT INTO admin_account(singleton,password_hash) VALUES(true,$1) ON CONFLICT(singleton) DO UPDATE SET password_hash=excluded.password_hash,updated_at=now()`, hash); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM auth_session`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Print("administrator credential saved; sessions revoked")
	return nil
}
