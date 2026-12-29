package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

// compileFixture builds an app with a clean migrated database.
func compileFixture(t *testing.T) *App {
	t.Helper()
	a := stabilityApp(t)
	if err := a.initListenerSites(); err != nil {
		t.Fatal(err)
	}
	if err := a.initCertificateRequests(); err != nil {
		t.Fatal(err)
	}
	return a
}

func mustExec(t *testing.T, a *App, sql string, args ...any) {
	t.Helper()
	if _, err := a.db.Exec(sql, args...); err != nil {
		t.Fatal(err)
	}
}

func decodeCompiled(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Sites sharing a domain and listener must split by path prefix or regexp.
func TestSameDomainPathSplitting(t *testing.T) {
	a := compileFixture(t)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path) VALUES(1,'dl.test','http://10.0.0.1:8800','proxy','none','http-main','')`)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path) VALUES(2,'dl.test','http://10.0.0.1:8800','proxy','none','http-main','/medias')`)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path_regexp) VALUES(3,'dl.test','http://10.0.0.1:3503','proxy','none','http-main','/medias/.+/thumbnail')`)
	raw, err := a.compileConfig(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"path_regexp"`)) || !bytes.Contains(raw, []byte(`"pattern":"/medias/.+/thumbnail"`)) {
		t.Fatalf("regexp matcher missing: %s", raw)
	}
	// The catch-all site must come after the more specific ones.
	doc := decodeCompiled(t, raw)
	routes := routeList(t, doc)
	order := []string{}
	for _, r := range routes {
		if m, ok := firstMatcherPath(r); ok {
			order = append(order, m)
		} else if _, ok := firstMatcherRegex(r); ok {
			order = append(order, "RE")
		} else {
			order = append(order, "ANY")
		}
	}
	if len(order) < 3 || order[0] != "RE" || order[1] != "/medias" || order[2] != "ANY" {
		t.Fatalf("unexpected route order: %v", order)
	}
}

// The same domain+listener+path is still rejected (the UNIQUE constraint).
func TestSameDomainSamePathRejected(t *testing.T) {
	a := compileFixture(t)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path) VALUES(1,'dup.test','http://10.0.0.1:8800','proxy','none','http-main','/api')`)
	_, err := a.db.Exec(`INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path) VALUES(2,'dup.test','http://10.0.0.1:8800','proxy','none','http-main','/api')`)
	if err == nil {
		t.Fatal("duplicate domain+listener+path accepted")
	}
}

func TestValidatePathRegexp(t *testing.T) {
	h := Host{Domain: "a.test", Type: "proxy", Upstream: "http://127.0.0.1:9000", Path: "/api", PathRegexp: "^/api/.+$"}
	if err := validateHost(&h); err == nil {
		t.Fatal("path and path_regexp accepted together")
	}
	h.Path = ""
	h.PathRegexp = `^/a/.+\.(jpg|png)$`
	if err := validateHost(&h); err != nil {
		t.Fatalf("valid regexp rejected: %v", err)
	}
	h.PathRegexp = "("
	if err := validateHost(&h); err == nil {
		t.Fatal("invalid regexp accepted")
	}
}

// Custom error pages compile to a server-level errors route.
func TestErrorPageSettingsCompile(t *testing.T) {
	a := compileFixture(t)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id) VALUES(1,'app.test','http://10.0.0.1:8800','proxy','none','http-main')`)
	mustExec(t, a, `INSERT INTO panel_settings(key,value) VALUES('error_pages','{"root":"/var/www/errors","file":"/404.html"}')`)
	raw, err := a.compileConfig(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"/var/www/errors"`)) || !bytes.Contains(raw, []byte(`"handler":"error"`)) {
		t.Fatalf("error page route missing: %s", raw)
	}
	// Without the setting the built-in 404 body stays.
	mustExec(t, a, `DELETE FROM panel_settings WHERE key='error_pages'`)
	raw, err = a.compileConfig(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"/var/www/errors"`)) || !bytes.Contains(raw, []byte(`Site unavailable`)) {
		t.Fatalf("default 404 not restored: %s", raw)
	}
}

func TestValidateErrorPageSettings(t *testing.T) {
	for _, bad := range []ErrorPageSettings{
		{Root: "relative/path"},
		{Root: "/var/www/../etc"},
		{Root: "/var/www/errors", File: "404.html"},
		{Root: "/var/www/errors", File: "/a b.html"},
	} {
		if err := validateErrorPageSettings(&bad); err == nil {
			t.Fatalf("invalid settings accepted: %+v", bad)
		}
	}
	ok := ErrorPageSettings{Root: "/var/www/errors"}
	if err := validateErrorPageSettings(&ok); err != nil || ok.File != "/404.html" {
		t.Fatalf("default file not filled: %+v %v", ok, err)
	}
	if err := validateErrorPageSettings(&ErrorPageSettings{}); err != nil {
		t.Fatalf("empty settings rejected: %v", err)
	}
}

// routeList returns the routes of the HTTP server that carries the test sites
// (the plain-HTTP listener), ignoring the empty HTTPS listener.
func routeList(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	apps := doc["apps"].(map[string]any)
	httpApp := apps["http"].(map[string]any)
	servers := httpApp["servers"].(map[string]any)
	out := []map[string]any{}
	for name, s := range servers {
		server := s.(map[string]any)
		routes := server["routes"].([]any)
		if len(routes) <= 1 {
			continue // the other listener only has the fallback 404
		}
		t.Logf("server %s", name)
		for _, r := range routes {
			out = append(out, r.(map[string]any))
		}
	}
	return out
}

func firstMatcherPath(route map[string]any) (string, bool) {
	matches, ok := route["match"].([]any)
	if !ok || len(matches) == 0 {
		return "", false
	}
	m := matches[0].(map[string]any)
	if p, ok := m["path"].([]any); ok && len(p) > 0 {
		return p[0].(string), true
	}
	return "", false
}

func firstMatcherRegex(route map[string]any) (string, bool) {
	matches, ok := route["match"].([]any)
	if !ok || len(matches) == 0 {
		return "", false
	}
	m := matches[0].(map[string]any)
	if re, ok := m["path_regexp"].(map[string]any); ok {
		return re["pattern"].(string), true
	}
	return "", false
}

// Custom response headers are compiled into the response header handler.
func TestResponseHeadersCompile(t *testing.T) {
	a := compileFixture(t)
	mustExec(t, a, `INSERT INTO proxy_hosts(id,domain,upstream,type,tls_mode,listener_id,path,response_headers) VALUES(1,'img.test','http://10.0.0.1:3503','proxy','none','http-main','/medias','{"Cache-Control":"public, max-age=2592000, immutable"}')`)
	raw, err := a.compileConfig(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"Cache-Control":["public, max-age=2592000, immutable"]`)) {
		t.Fatalf("response header missing: %s", raw)
	}
	h := Host{Domain: "x.test", Type: "proxy", Upstream: "http://127.0.0.1:9000", ResponseHeaders: map[string]string{"Cache-Control": "no-store"}}
	if err := validateHost(&h); err != nil {
		t.Fatalf("valid response header rejected: %v", err)
	}
	h.ResponseHeaders = map[string]string{"Bad": "a\nb"}
	if err := validateHost(&h); err == nil {
		t.Fatal("header with newline accepted")
	}
}
