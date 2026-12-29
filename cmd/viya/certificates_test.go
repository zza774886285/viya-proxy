package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func selfSignedCertPEM(t *testing.T, dnsNames []string, notBefore, notAfter time.Time) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     dnsNames,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func certUpdateRequest(t *testing.T, id string, certPEM, keyPEM []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, part := range []struct {
		field string
		data  []byte
	}{{"certificate", certPEM}, {"private_key", keyPEM}} {
		fw, err := mw.CreateFormFile(part.field, part.field+".pem")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(part.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/custom-certificates/"+id, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetPathValue("id", id)
	return req
}

// fakeCaddyAdmin serves GET with the current config and accepts or rejects
// /load according to the supplied status sequence.
func fakeCaddyAdmin(t *testing.T, live []byte, loadStatuses ...int) *httptest.Server {
	t.Helper()
	call := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write(live)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		status := http.StatusOK
		if call < len(loadStatuses) {
			status = loadStatuses[call]
		}
		call++
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func certFixture(t *testing.T, admin *httptest.Server) (*App, string, string, string) {
	t.Helper()
	a := compileFixture(t)
	if admin != nil {
		a.adminURL = admin.URL
		a.setCaddyReady(true)
	}
	dir := filepath.Join(a.dataDir, "custom-certs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(dir, "cert-old.pem")
	keyPath := filepath.Join(dir, "key-old.pem")
	oldCert, oldKey := selfSignedCertPEM(t, []string{"old.example"}, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	if err := os.WriteFile(certPath, oldCert, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, oldKey, 0600); err != nil {
		t.Fatal(err)
	}
	notAfter := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	mustExec(t, a, `INSERT INTO custom_certificates(id,name,cert_path,key_path,dns_names_json,not_after) VALUES(1,'zz-old',?,?,?,?)`,
		certPath, keyPath, `["old.example"]`, notAfter)
	return a, certPath, keyPath, string(oldCert)
}

func TestUpdateCustomCertificateContent(t *testing.T) {
	live, err := json.Marshal(map[string]any{"apps": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	admin := fakeCaddyAdmin(t, live)
	a, certPath, keyPath, _ := certFixture(t, admin)

	certPEM, keyPEM := selfSignedCertPEM(t, []string{"*.example.com", "example.com"}, time.Now().Add(-time.Hour), time.Now().Add(90*24*time.Hour))
	rec := httptest.NewRecorder()
	a.updateCustomCertificateContent(rec, certUpdateRequest(t, "1", certPEM, keyPEM))
	if rec.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", rec.Code, rec.Body.String())
	}
	gotCert, _ := os.ReadFile(certPath)
	gotKey, _ := os.ReadFile(keyPath)
	if !bytes.Equal(gotCert, certPEM) || !bytes.Equal(gotKey, keyPEM) {
		t.Fatal("certificate files were not replaced in place")
	}
	var names, notAfter string
	if err := a.db.QueryRow(`SELECT dns_names_json,not_after FROM custom_certificates WHERE id=1`).Scan(&names, &notAfter); err != nil {
		t.Fatal(err)
	}
	var parsed []string
	if err := json.Unmarshal([]byte(names), &parsed); err != nil || len(parsed) != 2 || parsed[0] != "*.example.com" {
		t.Fatalf("dns names not refreshed: %q", names)
	}
	if !strings.Contains(rec.Body.String(), `"*.example.com"`) {
		t.Fatalf("response missing new SANs: %s", rec.Body.String())
	}

	// A mismatched key is rejected before anything is written.
	_, otherKey := selfSignedCertPEM(t, []string{"x.test"}, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	rec = httptest.NewRecorder()
	a.updateCustomCertificateContent(rec, certUpdateRequest(t, "1", certPEM, otherKey))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched key status = %d", rec.Code)
	}
	if got, _ := os.ReadFile(certPath); !bytes.Equal(got, certPEM) {
		t.Fatal("rejected upload modified the stored certificate")
	}

	// Unknown ids report 404 and leave the existing row intact.
	rec = httptest.NewRecorder()
	a.updateCustomCertificateContent(rec, certUpdateRequest(t, "99", certPEM, keyPEM))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}

	// An expired certificate is rejected just like on create.
	expiredCert, expiredKey := selfSignedCertPEM(t, []string{"expired.example"}, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
	rec = httptest.NewRecorder()
	a.updateCustomCertificateContent(rec, certUpdateRequest(t, "1", expiredCert, expiredKey))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expired certificate status = %d", rec.Code)
	}
	if got, _ := os.ReadFile(certPath); !bytes.Equal(got, certPEM) {
		t.Fatal("expired upload modified the stored certificate")
	}
}

func TestUpdateCustomCertificateRollsBackWhenApplyFails(t *testing.T) {
	live, err := json.Marshal(map[string]any{"apps": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	// First /load fails; the runtime recovery reload right after succeeds.
	admin := fakeCaddyAdmin(t, live, http.StatusInternalServerError, http.StatusOK)
	a, certPath, keyPath, oldCert := certFixture(t, admin)
	oldKey, _ := os.ReadFile(keyPath)
	var oldNames, oldNotAfter string
	if err := a.db.QueryRow(`SELECT dns_names_json,not_after FROM custom_certificates WHERE id=1`).Scan(&oldNames, &oldNotAfter); err != nil {
		t.Fatal(err)
	}

	certPEM, keyPEM := selfSignedCertPEM(t, []string{"*.example.com", "example.com"}, time.Now().Add(-time.Hour), time.Now().Add(90*24*time.Hour))
	rec := httptest.NewRecorder()
	a.updateCustomCertificateContent(rec, certUpdateRequest(t, "1", certPEM, keyPEM))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("apply failure status = %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(certPath); !bytes.Equal(got, []byte(oldCert)) {
		t.Fatal("certificate file not rolled back after apply failure")
	}
	if got, _ := os.ReadFile(keyPath); !bytes.Equal(got, oldKey) {
		t.Fatal("key file not rolled back after apply failure")
	}
	var names, notAfter string
	if err := a.db.QueryRow(`SELECT dns_names_json,not_after FROM custom_certificates WHERE id=1`).Scan(&names, &notAfter); err != nil {
		t.Fatal(err)
	}
	if names != oldNames || notAfter != oldNotAfter {
		t.Fatalf("metadata not rolled back: names=%q not_after=%q", names, notAfter)
	}
}
