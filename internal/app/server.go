package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/auth"
	"info-radar/internal/collector"
	"info-radar/internal/search"
	"info-radar/internal/store"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Origin, WebDir, Model, KeyFile string
	Secure                         bool
}
type Server struct {
	DB     *sql.DB
	Config Config
	RSS    *collector.RSS
	Engine *collector.Engine
	Search *search.Registry
}

func New(db *sql.DB, c Config) *Server {
	rss := collector.New()
	engine := collector.NewEngineWithClient(rss.Client)
	engine.GitHubTokenFile = os.Getenv("GITHUB_TOKEN_FILE")
	return &Server{DB: db, Config: c, RSS: rss, Engine: engine, Search: search.NewRegistryFromEnv()}
}

func (s *Server) collectorEngine() *collector.Engine {
	token := ""
	if s.Engine != nil {
		token = s.Engine.GitHubTokenFile
	}
	if s.RSS != nil {
		e := collector.NewEngineWithClient(s.RSS.Client)
		e.GitHubTokenFile = token
		return e
	}
	if s.Engine != nil {
		return s.Engine
	}
	return collector.NewEngine()
}

func keyFileConfigured(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

type contextKey string

const developerUntilKey contextKey = "developer_until"

func developerActive(r *http.Request) bool {
	v, _ := r.Context().Value(developerUntilKey).(sql.NullTime)
	return v.Valid && v.Time.After(time.Now())
}

type apiError struct {
	Status        int
	Code, Message string
}

func (e *apiError) Error() string         { return e.Code }
func fail(code int, message string) error { return &apiError{code, http.StatusText(code), message} }
func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("randomness unavailable")
	}
	return hex.EncodeToString(b)
}
func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func errorResponse(w http.ResponseWriter, r *http.Request, err error) {
	status := 500
	code := "internal_error"
	message := "服务暂时不可用，请查看任务状态或稍后重试"
	var ae *apiError
	if errors.As(err, &ae) {
		status = ae.Status
		code = ae.Code
		message = ae.Message
	} else if errors.Is(err, sql.ErrNoRows) {
		status = 404
		code = "not_found"
		message = "资源不存在"
	}
	write(w, status, map[string]any{"code": code, "message": message, "request_id": w.Header().Get("X-Request-ID"), "retryable": status >= 500 || status == 429})
}
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1024*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fail(422, "请求字段不正确")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fail(422, "请求只允许一个 JSON 对象")
	}
	return nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validID(s string) bool { return uuidPattern.MatchString(s) }
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Request-ID", token()[:16])
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
	r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
	if r.URL.Path == "/healthz" {
		if r.Method != "GET" {
			errorResponse(w, r, fail(405, "仅支持 GET"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if s.DB.PingContext(ctx) != nil {
			errorResponse(w, r, fail(503, "数据库不可用"))
			return
		}
		write(w, 200, map[string]string{"status": "ok"})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		path := filepath.Join(s.Config.WebDir, filepath.Clean("/"+r.URL.Path))
		if _, err := os.Stat(path); err != nil || r.URL.Path == "/" {
			path = filepath.Join(s.Config.WebDir, "index.html")
		}
		http.ServeFile(w, r, path)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("Origin") != s.Config.Origin {
		errorResponse(w, r, fail(403, "请求来源不匹配"))
		return
	}
	if r.URL.Path == "/api/v1/session" && r.Method == "POST" {
		if err := s.login(w, r); err != nil {
			errorResponse(w, r, err)
		}
		return
	}
	cookie, err := r.Cookie("radar_session")
	if err != nil {
		errorResponse(w, r, fail(401, "请登录"))
		return
	}
	var csrf string
	var developerUntil sql.NullTime
	err = s.DB.QueryRowContext(r.Context(), `UPDATE auth_session SET last_seen_at=now() WHERE token_hash=$1 AND expires_at>now() AND last_seen_at>now()-interval '12 hours' RETURNING csrf_token,developer_until`, digest(cookie.Value)).Scan(&csrf, &developerUntil)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			errorResponse(w, r, fail(401, "会话已失效，请重新登录"))
		} else {
			errorResponse(w, r, err)
		}
		return
	}
	if r.Method != "GET" && subtle.ConstantTimeCompare([]byte(csrf), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
		errorResponse(w, r, fail(403, "CSRF 校验失败"))
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), developerUntilKey, developerUntil))
	if r.URL.Path == "/api/v1/developer/session" {
		switch r.Method {
		case "POST":
			err = s.enableDeveloper(w, r, cookie.Value)
		case "DELETE":
			err = s.disableDeveloper(w, r, cookie.Value)
		default:
			err = fail(405, "方法不支持")
		}
		if err != nil {
			errorResponse(w, r, err)
		}
		return
	}
	if r.URL.Path == "/api/v1/session" {
		switch r.Method {
		case "GET":
			var devUntil any
			active := developerActive(r)
			if active {
				devUntil = developerUntil.Time
			}
			write(w, 200, map[string]any{"csrf_token": csrf, "authenticated": true, "developer_mode": active, "developer_until": devUntil})
		case "DELETE":
			_, err = s.DB.ExecContext(r.Context(), `DELETE FROM auth_session WHERE token_hash=$1`, digest(cookie.Value))
			if err != nil {
				errorResponse(w, r, err)
				return
			}
			s.cookie(w, "", -1)
			write(w, 200, map[string]bool{"ok": true})
		default:
			errorResponse(w, r, fail(405, "方法不支持"))
		}
		return
	}
	if err := s.route(w, r); err != nil {
		errorResponse(w, r, err)
	}
}
func (s *Server) verifyAdminPassword(r *http.Request, password, prefix string) error {
	if len(password) > 1024 {
		return fail(401, "验证失败")
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	for _, key := range []string{prefix + "-account", prefix + "-ip-" + digest(ip)} {
		var count int
		err := s.DB.QueryRowContext(r.Context(), `INSERT INTO login_limit(key,attempts,window_start) VALUES($1,1,now()) ON CONFLICT(key) DO UPDATE SET attempts=CASE WHEN login_limit.window_start<now()-interval '1 minute' THEN 1 ELSE login_limit.attempts+1 END,window_start=CASE WHEN login_limit.window_start<now()-interval '1 minute' THEN now() ELSE login_limit.window_start END RETURNING attempts`, key).Scan(&count)
		if err != nil {
			return err
		}
		if count > 10 {
			return fail(429, "尝试过多，请一分钟后重试")
		}
	}
	var hash string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT password_hash FROM admin_account WHERE singleton`).Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fail(401, "验证失败")
		}
		return err
	}
	if !auth.Verify(hash, password) {
		return fail(401, "验证失败")
	}
	return nil
}

func (s *Server) enableDeveloper(w http.ResponseWriter, r *http.Request, sessionValue string) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := s.verifyAdminPassword(r, in.Password, "developer"); err != nil {
		return err
	}
	var until time.Time
	err := s.DB.QueryRowContext(r.Context(), `UPDATE auth_session SET developer_until=now()+interval '15 minutes' WHERE token_hash=$1 AND expires_at>now() RETURNING developer_until`, digest(sessionValue)).Scan(&until)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fail(401, "会话已失效，请重新登录")
		}
		return err
	}
	write(w, 200, map[string]any{"developer_mode": true, "expires_at": until})
	return nil
}

func (s *Server) disableDeveloper(w http.ResponseWriter, r *http.Request, sessionValue string) error {
	if _, err := s.DB.ExecContext(r.Context(), `UPDATE auth_session SET developer_until=NULL WHERE token_hash=$1`, digest(sessionValue)); err != nil {
		return err
	}
	write(w, 200, map[string]any{"developer_mode": false})
	return nil
}

func (s *Server) cookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "radar_session", Value: value, Path: "/", HttpOnly: true, Secure: s.Config.Secure, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if len(in.Password) > 1024 {
		return fail(401, "登录失败")
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	for _, key := range []string{"account", digest(ip)} {
		var count int
		err := s.DB.QueryRowContext(r.Context(), `INSERT INTO login_limit(key,attempts,window_start) VALUES($1,1,now()) ON CONFLICT(key) DO UPDATE SET attempts=CASE WHEN login_limit.window_start<now()-interval '1 minute' THEN 1 ELSE login_limit.attempts+1 END,window_start=CASE WHEN login_limit.window_start<now()-interval '1 minute' THEN now() ELSE login_limit.window_start END RETURNING attempts`, key).Scan(&count)
		if err != nil {
			return err
		}
		if count > 10 {
			return fail(429, "登录尝试过多，请一分钟后重试")
		}
	}
	var hash string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT password_hash FROM admin_account WHERE singleton`).Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fail(401, "登录失败")
		}
		return err
	}
	if !auth.Verify(hash, in.Password) {
		return fail(401, "登录失败")
	}
	raw := token()
	csrf := token()
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if old, err := r.Cookie("radar_session"); err == nil {
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM auth_session WHERE token_hash=$1`, digest(old.Value)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM auth_session WHERE expires_at<now() OR last_seen_at<now()-interval '12 hours'`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO auth_session(token_hash,csrf_token,expires_at) VALUES($1,$2,now()+interval '7 days')`, digest(raw), csrf); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.cookie(w, raw, 7*86400)
	write(w, 200, map[string]any{"csrf_token": csrf, "authenticated": true})
	return nil
}
func rev(r *http.Request) (int64, error) {
	v, err := strconv.ParseInt(strings.Trim(r.Header.Get("If-Match"), `"`), 10, 64)
	if err != nil || v < 0 {
		return 0, fail(422, "请提供有效的 If-Match revision")
	}
	return v, nil
}
func (s *Server) mutate(w http.ResponseWriter, r *http.Request, input any, status int, fn func(*sql.Tx) (any, error)) error {
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 8 || len(key) > 200 {
		return fail(422, "请提供 8–200 字符的 Idempotency-Key")
	}
	raw, _ := json.Marshal(input)
	hash := digest(string(raw))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key); err != nil {
		return err
	}
	var oldRoute, oldHash string
	var response []byte
	var oldStatus int
	err = tx.QueryRowContext(r.Context(), `SELECT route,request_hash,response,status FROM idempotency WHERE key=$1`, key).Scan(&oldRoute, &oldHash, &response, &oldStatus)
	if err == nil {
		if oldRoute != r.URL.Path || oldHash != hash {
			return fail(409, "幂等键已用于其他请求")
		}
		write(w, oldStatus, json.RawMessage(response))
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	out, err := fn(tx)
	if err != nil {
		return err
	}
	response, err = json.Marshal(out)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO idempotency(key,route,request_hash,response,status) VALUES($1,$2,$3,$4,$5)`, key, r.URL.Path, hash, string(response), status); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	write(w, status, json.RawMessage(response))
	return nil
}
func (s *Server) list(w http.ResponseWriter, r *http.Request, query string, args ...any) error {
	items, err := store.List(r.Context(), s.DB, query, args...)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"items": items, "next_cursor": nil, "as_of": time.Now().UTC()})
	return nil
}
func queryJSON(tx *sql.Tx, r *http.Request, q string, args ...any) (any, error) {
	var data []byte
	err := tx.QueryRowContext(r.Context(), q, args...).Scan(&data)
	return json.RawMessage(data), err
}
func checkRows(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fail(412, "数据已更新，请刷新后重试")
	}
	return nil
}
func intQuery(r *http.Request, name string, def, max int) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > max {
		return 0, fail(422, fmt.Sprintf("%s 参数无效", name))
	}
	return n, nil
}
