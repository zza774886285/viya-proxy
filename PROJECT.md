# viya-proxy（自家 fork）

- fork: `https://github.com/zza774886285/viya-proxy`（上游 ringer520/viya-proxy）
- 本地: `/opt/data/projects/viya-proxy`；开发分支 `home-split`（已 push）
- 目的: 替代 144 上只读的 caddy-panel(7788)，用可编辑面板管理现网 777/8080 的 Caddy

## 已写的改造（home-split）

- `UNIQUE(domain,listener_id,path,path_regexp)`：同域名+端口可多个站点按路径/正则分流（旧库自动迁移）
- `path_regexp` 字段（Caddy path_regexp 匹配），与 `path` 互斥；排序：正则 → 路径前缀(长优先) → 兜底
- 自定义错误页：`panel_settings.key=error_pages` JSON `{root,file}`，编译成 server `errors.routes`，未命中路由改用 error handler；API `GET/PUT /api/v1/error-pages`
- 自定义响应头：`proxy_hosts.response_headers` JSON，编译成 Caddy `headers` handler 的 `response.set`，覆盖同名安全头；校验不允许换行
- `PUT /api/v1/custom-certificates/{id}`（multipart `certificate`/`private_key`）：原地替换已有证书的 PEM（同 id/同路径）并重新 apply，写文件/写库/apply 任一步失败一起回滚文件+元数据
- 前端：SiteFormModal「访问路径正则」；站点编辑 → 展开「Access & security」→「响应头」文本域（仅 proxy）；面板设置 → Access and security 顶部「自定义错误页」；en.json 新词条

## 证书续期同步（acme.sh → viya）

- 仓库脚本 `scripts/viya-cert-sync.py`（安装说明在脚本头注释），144 上装到 `/usr/local/bin/viya-cert-sync.py`（原 `.sh` 包装仍保留）
- 用 `/root/.viya-sync-pw` 登录面板，按名 `zz-com` / `zz-cc` 把 `/etc/caddy/ssl/zhouzhiang{,_cc}.{crt,key}` PUT 给 viya 对应证书 id；失败返回非零
- acme.sh 两张证书 `Le_ReloadCmd` = `/usr/local/bin/viya-cert-sync.sh`（2026-12-29 已去掉 `systemctl reload caddy`；`acme.sh --install-cert ... --reloadcmd` 重设时别加回去）

## 构建

- Go 1.27 工具链: `/opt/data/tools/go127`（PATH 里加 `/opt/data/tools/go127/bin`）
- 前端: `pnpm --dir web install --frozen-lockfile && pnpm --dir web build`（会输出 internal/web/dist 供 embed）
- 二进制: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=home-split -X main.requiredCaddyEngineTag=caddy-v2.11.7-r1" -o /opt/data/cache/scratch/viya-home ./cmd/viya`
- 测试: `go test ./cmd/viya/`（含 TestResponseHeadersCompile、TestUpdateCustomCertificate*、path split / error page 测试）

## 144 现网实例（2026-12-29 已切换，原 caddy.service 停用）

- systemd `viya.service`（enabled），二进制 /opt/viya/bin/viya + /opt/viya/bin/caddy（caddy-v2.11.7-r1），
  数据 /var/lib/viya，admin 127.0.0.1:2020，面板 http://10.1.1.144:8181（kirin / ViyaHome!2026）
- 2026-12-29：`systemctl disable --now caddy.service`，viya 监听改为 **777(https)/8080(http)** 接管现网；
  原 `/etc/caddy/Caddyfile` 与 `/etc/caddy/ssl/` 保留未删。测试端口 7443/7180 已不再监听。
- 27 个站点：`.com` 13 + `.cc.cd` 13（points/blog+img/imgphoto/dl+media/thumb/bitwarde/eb-speedtest/mt/ez/car/trek）+ IPTV（10.1.1.144:8080 静态 /srv/iptv）
- 实测：两域名各站点 200、图片 Cache-Control 双头、未知域名 404、http 8080 自动 308 跳 https 777、证书 *.zhouzhiang.com / *.zhouzhiang.cc.cd 正常
- 回滚：先 `systemctl stop viya`（释放 777/8080），再 `systemctl enable --now caddy.service`（旧 Caddyfile 仍可用）
- 剩余未做: transport read/write_timeout 未建模（非阻塞）
