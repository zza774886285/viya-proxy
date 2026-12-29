package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CustomCertificate struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	DNSNames []string `json:"dns_names"`
	NotAfter string   `json:"not_after"`
}

func certificateMatchesDomain(names []string, domain string) bool {
	for _, name := range names {
		if strings.EqualFold(name, domain) {
			return true
		}
		if strings.HasPrefix(domain, "*.") && strings.EqualFold(name, domain) {
			return true
		}
		if strings.HasPrefix(name, "*.") && !strings.HasPrefix(domain, "*.") {
			suffix := strings.TrimPrefix(strings.ToLower(name), "*")
			if strings.HasSuffix(strings.ToLower(domain), suffix) && strings.Count(strings.TrimSuffix(strings.ToLower(domain), suffix), ".") == 0 {
				return true
			}
		}
	}
	return false
}
func (a *App) listCustomCertificates(w http.ResponseWriter, r *http.Request) {
	rows, e := a.db.QueryContext(r.Context(), `SELECT id,name,dns_names_json,not_after FROM custom_certificates ORDER BY name`)
	if e != nil {
		fail(w, 500, errors.New("无法读取证书"))
		return
	}
	defer rows.Close()
	out := []CustomCertificate{}
	for rows.Next() {
		var v CustomCertificate
		var names string
		if rows.Scan(&v.ID, &v.Name, &names, &v.NotAfter) != nil {
			fail(w, 500, errors.New("无法读取证书"))
			return
		}
		if json.Unmarshal([]byte(names), &v.DNSNames) != nil {
			fail(w, 500, errors.New("已保存的证书信息无效"))
			return
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}
func (a *App) createCustomCertificate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if e := r.ParseMultipartForm(2 << 20); e != nil {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
		fail(w, 400, errors.New("证书上传超过 2 MiB 或格式有误"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len(name) > 100 {
		fail(w, 400, errors.New("证书名称需为 1-100 个字符"))
		return
	}
	readPart := func(field string, limit int64) ([]byte, error) {
		f, _, e := r.FormFile(field)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		b, e := io.ReadAll(io.LimitReader(f, limit+1))
		if e != nil || int64(len(b)) > limit {
			return nil, errors.New("上传内容过大")
		}
		return b, nil
	}
	certPEM, e := readPart("certificate", 1<<20)
	if e != nil {
		fail(w, 400, errors.New("请提供证书 PEM，且小于 1 MiB"))
		return
	}
	keyPEM, e := readPart("private_key", 1<<20)
	if e != nil {
		fail(w, 400, errors.New("请提供私钥 PEM，且小于 1 MiB"))
		return
	}
	pair, e := tls.X509KeyPair(certPEM, keyPEM)
	if e != nil {
		fail(w, 400, errors.New("证书与私钥无效或不匹配"))
		return
	}
	leaf, e := x509.ParseCertificate(pair.Certificate[0])
	if e != nil {
		fail(w, 400, errors.New("证书无效"))
		return
	}
	if time.Now().After(leaf.NotAfter) {
		fail(w, 400, errors.New("证书已过期"))
		return
	}
	if time.Now().Before(leaf.NotBefore) {
		fail(w, 400, errors.New("证书尚未生效"))
		return
	}
	if len(leaf.DNSNames) == 0 {
		fail(w, 400, errors.New("证书必须包含 DNS 域名"))
		return
	}
	names := leaf.DNSNames
	namesJSON, _ := json.Marshal(names)
	a.mu.Lock()
	defer a.mu.Unlock()
	// Write the PEM files before touching the database. If the process dies or
	// the disk fills up mid-upload, the worst that can happen is a pair of
	// orphan files — never a database row whose cert_path/key_path are empty,
	// which would make every subsequent Caddy apply fail validation.
	dir := filepath.Join(a.dataDir, "custom-certs")
	if e = os.MkdirAll(dir, 0700); e != nil {
		fail(w, 500, errors.New("无法创建证书存储目录"))
		return
	}
	if e = os.Chmod(dir, 0700); e != nil {
		fail(w, 500, errors.New("无法设置证书存储权限"))
		return
	}
	suffix, e := randomSecret()
	if e != nil {
		fail(w, 500, errors.New("无法分配证书存储"))
		return
	}
	certPath := filepath.Join(dir, fmt.Sprintf("cert-%s.pem", suffix))
	keyPath := filepath.Join(dir, fmt.Sprintf("key-%s.pem", suffix))
	if e = os.WriteFile(certPath, certPEM, 0600); e == nil {
		e = os.WriteFile(keyPath, keyPEM, 0600)
	}
	if e != nil {
		_ = os.Remove(certPath)
		_ = os.Remove(keyPath)
		fail(w, 500, errors.New("无法保存证书文件"))
		return
	}
	res, e := a.db.ExecContext(r.Context(), `INSERT INTO custom_certificates(name,cert_path,key_path,dns_names_json,not_after) VALUES(?,?,?,?,?)`, name, certPath, keyPath, string(namesJSON), leaf.NotAfter.UTC().Format(time.RFC3339))
	if e != nil {
		_ = os.Remove(certPath)
		_ = os.Remove(keyPath)
		slog.Error("store certificate metadata", "error", e)
		fail(w, 500, errors.New("无法保存证书信息"))
		return
	}
	id, e := res.LastInsertId()
	if e != nil {
		_ = os.Remove(certPath)
		_ = os.Remove(keyPath)
		slog.Error("read certificate id", "error", e)
		fail(w, 500, errors.New("无法保存证书信息"))
		return
	}
	writeJSON(w, 201, CustomCertificate{ID: id, Name: name, DNSNames: names, NotAfter: leaf.NotAfter.UTC().Format(time.RFC3339)})
}

// updateCustomCertificateContent replaces the PEM files of an existing
// certificate in place (same paths, same id), so sites referencing it pick up a
// renewed certificate after an external ACME client (acme.sh) runs a reload hook.
func (a *App) updateCustomCertificateContent(w http.ResponseWriter, r *http.Request) {
	id, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil || id < 1 {
		fail(w, 400, errors.New("证书 ID 无效"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if e := r.ParseMultipartForm(2 << 20); e != nil {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
		fail(w, 400, errors.New("证书上传超过 2 MiB 或格式有误"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	readPart := func(field string, limit int64) ([]byte, error) {
		f, _, err := r.FormFile(field)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil || int64(len(b)) > limit {
			return nil, errors.New("上传内容过大")
		}
		return b, nil
	}
	certPEM, e := readPart("certificate", 1<<20)
	if e != nil {
		fail(w, 400, errors.New("请提供证书 PEM，且小于 1 MiB"))
		return
	}
	keyPEM, e := readPart("private_key", 1<<20)
	if e != nil {
		fail(w, 400, errors.New("请提供私钥 PEM，且小于 1 MiB"))
		return
	}
	pair, e := tls.X509KeyPair(certPEM, keyPEM)
	if e != nil {
		fail(w, 400, errors.New("证书与私钥无效或不匹配"))
		return
	}
	leaf, e := x509.ParseCertificate(pair.Certificate[0])
	if e != nil {
		fail(w, 400, errors.New("证书无效"))
		return
	}
	if time.Now().After(leaf.NotAfter) {
		fail(w, 400, errors.New("证书已过期"))
		return
	}
	if time.Now().Before(leaf.NotBefore) {
		fail(w, 400, errors.New("证书尚未生效"))
		return
	}
	if len(leaf.DNSNames) == 0 {
		fail(w, 400, errors.New("证书必须包含 DNS 域名"))
		return
	}
	namesJSON, _ := json.Marshal(leaf.DNSNames)
	a.mu.Lock()
	defer a.mu.Unlock()
	var name, certPath, keyPath, oldNames, oldNotAfter string
	e = a.db.QueryRowContext(r.Context(), `SELECT name,cert_path,key_path,dns_names_json,not_after FROM custom_certificates WHERE id=?`, id).Scan(&name, &certPath, &keyPath, &oldNames, &oldNotAfter)
	if errors.Is(e, sql.ErrNoRows) {
		fail(w, 404, errors.New("证书不存在"))
		return
	}
	if e != nil {
		fail(w, 500, errors.New("无法读取证书"))
		return
	}
	if certPath == "" || keyPath == "" {
		fail(w, 400, errors.New("证书文件路径不存在，请重新上传"))
		return
	}
	oldCert, _ := os.ReadFile(certPath)
	oldKey, _ := os.ReadFile(keyPath)
	writeFile := func(path string, data []byte) error {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	// Roll the PEM files and the metadata row back together: a half-applied
	// renewal must never leave the database pointing at a different expiry or
	// SAN list than the files Caddy actually serves.
	rollback := func() {
		if len(oldCert) > 0 {
			_ = writeFile(certPath, oldCert)
		}
		if len(oldKey) > 0 {
			_ = writeFile(keyPath, oldKey)
		}
		_, _ = a.db.ExecContext(context.Background(), `UPDATE custom_certificates SET dns_names_json=?,not_after=? WHERE id=?`, oldNames, oldNotAfter, id)
	}
	if e = writeFile(certPath, certPEM); e == nil {
		e = writeFile(keyPath, keyPEM)
	}
	if e != nil {
		rollback()
		fail(w, 500, errors.New("无法保存证书文件"))
		return
	}
	if _, e = a.db.ExecContext(r.Context(), `UPDATE custom_certificates SET dns_names_json=?,not_after=? WHERE id=?`, string(namesJSON), leaf.NotAfter.UTC().Format(time.RFC3339), id); e != nil {
		rollback()
		fail(w, 500, errors.New("无法保存证书信息"))
		return
	}
	if e = a.applyLocked(r.Context()); e != nil {
		rollback()
		fail(w, 502, errors.New("证书已更新，但未能应用到 Caddy，请稍后重试"))
		return
	}
	writeJSON(w, 200, CustomCertificate{ID: id, Name: name, DNSNames: leaf.DNSNames, NotAfter: leaf.NotAfter.UTC().Format(time.RFC3339)})
}

func (a *App) deleteCustomCertificate(w http.ResponseWriter, r *http.Request) {
	id, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil || id < 1 {
		fail(w, 400, errors.New("证书 ID 无效"))
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var used int
	if e = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM proxy_hosts WHERE custom_certificate_id=?`, id).Scan(&used); e != nil {
		fail(w, 500, errors.New("无法检查证书引用"))
		return
	}
	if used > 0 {
		fail(w, 409, errors.New("该证书正在被站点使用"))
		return
	}
	var certPath, keyPath string
	e = a.db.QueryRowContext(r.Context(), `SELECT cert_path,key_path FROM custom_certificates WHERE id=?`, id).Scan(&certPath, &keyPath)
	if errors.Is(e, sql.ErrNoRows) {
		fail(w, 404, errors.New("证书不存在"))
		return
	}
	if e != nil {
		fail(w, 500, errors.New("无法读取证书"))
		return
	}
	if _, e = a.db.ExecContext(r.Context(), `DELETE FROM custom_certificates WHERE id=?`, id); e != nil {
		fail(w, 500, errors.New("无法删除证书"))
		return
	}
	_ = os.Remove(certPath)
	_ = os.Remove(keyPath)
	w.WriteHeader(204)
}
