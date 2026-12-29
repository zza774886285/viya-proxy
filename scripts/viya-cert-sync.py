#!/usr/bin/env python3
"""Sync acme.sh-renewed PEMs into viya's stored custom certificates.

Called from acme.sh's Le_ReloadCmd after --install-cert has copied the new
fullchain/key to /etc/caddy/ssl. Each matching viya custom certificate is
replaced in place via PUT /api/v1/custom-certificates/{id} (multipart
`certificate` + `private_key`), so sites referencing it serve the new cert
without re-uploading through the panel.

Install (144):
    install -m 700 viya-cert-sync.py /usr/local/bin/viya-cert-sync.py
    printf '%s' '<panel password>' > /root/.viya-sync-pw && chmod 600 /root/.viya-sync-pw
    # acme.sh hook (both certs):
    acme.sh --install-cert -d '*.zhouzhiang.com' --ecc \
      --fullchain-file /etc/caddy/ssl/zhouzhiang.crt \
      --key-file /etc/caddy/ssl/zhouzhiang.key \
      --reloadcmd 'systemctl reload caddy; /usr/local/bin/viya-cert-sync.py'
    acme.sh --install-cert -d '*.zhouzhiang.cc.cd' --ecc \
      --fullchain-file /etc/caddy/ssl/zhouzhiang_cc.crt \
      --key-file /etc/caddy/ssl/zhouzhiang_cc.key \
      --reloadcmd 'systemctl reload caddy; /usr/local/bin/viya-cert-sync.py'

Override defaults with env vars:
    VIYA_SYNC_BASE   default http://10.1.1.144:8181
    VIYA_SYNC_USER   default kirin
    VIYA_SYNC_PW     path to password file, default /root/.viya-sync-pw

Exit code is non-zero when any certificate fails to update, so acme.sh cron
shows the failure instead of silently keeping a stale copy.
"""
import http.cookiejar
import json
import os
import sys
import urllib.error
import urllib.request

BASE = os.environ.get("VIYA_SYNC_BASE", "http://10.1.1.144:8181").rstrip("/")
USER = os.environ.get("VIYA_SYNC_USER", "kirin")
PW_FILE = os.environ.get("VIYA_SYNC_PW", "/root/.viya-sync-pw")

# viya custom-certificate name -> (fullchain path, key path)
MAPPING = {
    "zz-com": ("/etc/caddy/ssl/zhouzhiang.crt", "/etc/caddy/ssl/zhouzhiang.key"),
    "zz-cc": ("/etc/caddy/ssl/zhouzhiang_cc.crt", "/etc/caddy/ssl/zhouzhiang_cc.key"),
}


def main() -> int:
    password = open(PW_FILE).read().strip()
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

    def call(method, path, raw_body=None, csrf=None, ctype=None):
        req = urllib.request.Request(BASE + path, data=raw_body, method=method)
        if ctype:
            req.add_header("Content-Type", ctype)
        if csrf:
            req.add_header("X-CSRF-Token", csrf)
        try:
            with opener.open(req, timeout=60) as r:
                raw = r.read().decode()
                try:
                    return r.status, json.loads(raw)
                except ValueError:
                    return r.status, raw[:200]
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read().decode())
            except ValueError:
                return e.code, "err"

    code, _ = call("POST", "/api/v1/auth/login",
                   raw_body=json.dumps({"username": USER, "password": password}).encode(),
                   ctype="application/json")
    if code != 200:
        print(f"viya-cert-sync: login failed ({code})", file=sys.stderr)
        return 1
    _, me = call("GET", "/api/v1/auth/me")
    csrf = me.get("csrf_token") if isinstance(me, dict) else None
    if not csrf:
        print("viya-cert-sync: no CSRF token in /auth/me", file=sys.stderr)
        return 1
    code, certs = call("GET", "/api/v1/custom-certificates")
    if code != 200 or not isinstance(certs, list):
        print(f"viya-cert-sync: cannot list certificates ({code})", file=sys.stderr)
        return 1
    by_name = {c["name"]: c["id"] for c in certs}

    failed = False
    updated = 0
    for name, (cert_file, key_file) in MAPPING.items():
        if name not in by_name or not os.path.exists(cert_file) or not os.path.exists(key_file):
            continue
        boundary = "----viya-sync"
        parts = []
        for field, path in (("certificate", cert_file), ("private_key", key_file)):
            data = open(path, "rb").read()
            parts.append(
                f'--{boundary}\r\nContent-Disposition: form-data; name="{field}"; '
                f'filename="{os.path.basename(path)}"\r\n'
                f"Content-Type: application/octet-stream\r\n\r\n".encode() + data + b"\r\n"
            )
        parts.append(f"--{boundary}--\r\n".encode())
        code, _ = call("PUT", f"/api/v1/custom-certificates/{by_name[name]}",
                       raw_body=b"".join(parts), csrf=csrf,
                       ctype=f"multipart/form-data; boundary={boundary}")
        print(name, code)
        if code == 200:
            updated += 1
        else:
            failed = True
    if updated == 0 and not failed:
        print("viya-cert-sync: no matching certificates found", file=sys.stderr)
        return 1
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
