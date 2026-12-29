package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// ErrorPageSettings serves custom error pages (Caddyfile handle_errors). An
// empty Root disables the feature and keeps the built-in 404 response.
type ErrorPageSettings struct {
	Root string `json:"root"`
	File string `json:"file"`
}

func defaultErrorPageSettings() ErrorPageSettings { return ErrorPageSettings{} }

func validateErrorPageSettings(v *ErrorPageSettings) error {
	v.Root = strings.TrimSpace(v.Root)
	v.File = strings.TrimSpace(v.File)
	if v.Root == "" && v.File == "" {
		return nil
	}
	if !strings.HasPrefix(v.Root, "/") || strings.Contains(v.Root, "..") || strings.ContainsAny(v.Root, "\r\n\x00") {
		return errors.New("错误页目录必须是绝对路径，且不能包含 ..")
	}
	if v.File == "" {
		v.File = "/404.html"
	}
	if !strings.HasPrefix(v.File, "/") || strings.Contains(v.File, "..") || strings.ContainsAny(v.File, "?#\\\r\n\x00\t ") {
		return errors.New("错误页文件名须以 / 开始，不能包含空格、查询参数或 ..")
	}
	return nil
}

func (a *App) loadErrorPageSettings() (ErrorPageSettings, error) {
	v := defaultErrorPageSettings()
	var raw string
	e := a.db.QueryRow(`SELECT value FROM panel_settings WHERE key='error_pages'`).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return v, nil
	}
	if e != nil {
		return v, e
	}
	if json.Unmarshal([]byte(raw), &v) != nil {
		return v, errors.New("已保存的错误页设置无效")
	}
	return v, validateErrorPageSettings(&v)
}

func (a *App) getErrorPageSettings(w http.ResponseWriter, r *http.Request) {
	v, e := a.loadErrorPageSettings()
	if e != nil {
		fail(w, 500, e)
		return
	}
	writeJSON(w, 200, v)
}

func (a *App) updateErrorPageSettings(w http.ResponseWriter, r *http.Request) {
	var v ErrorPageSettings
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&v) != nil {
		fail(w, 400, errors.New("错误页设置无效"))
		return
	}
	if e := validateErrorPageSettings(&v); e != nil {
		fail(w, 400, e)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old, e := a.loadErrorPageSettings()
	if e != nil {
		fail(w, 500, e)
		return
	}
	raw, _ := json.Marshal(v)
	if _, e = a.db.ExecContext(r.Context(), `INSERT INTO panel_settings(key,value) VALUES('error_pages',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw)); e != nil {
		fail(w, 500, e)
		return
	}
	if e = a.applyLocked(r.Context()); e != nil {
		raw, _ = json.Marshal(old)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		defer cancel()
		if _, err := a.db.ExecContext(ctx, `UPDATE panel_settings SET value=? WHERE key='error_pages'`, string(raw)); err != nil {
			fail(w, 500, errors.New("错误页设置恢复失败，请查看程序日志"))
			return
		}
		a.confirmRestoredApplication(ctx, nil)
		fail(w, 502, errors.New("错误页设置未能应用，已恢复原设置"))
		return
	}
	writeJSON(w, 200, v)
}
