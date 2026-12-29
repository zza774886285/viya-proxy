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
- acme.sh 两张证书 `Le_ReloadCmd` = `systemctl reload caddy; /usr/local/bin/viya-cert-sync.sh`（`acme.sh --install-cert ... --reloadcmd` 重设时别漏）

## 构建

- Go 1.27 工具链: `/opt/data/tools/go127`（PATH 里加 `/opt/data/tools/go127/bin`）
- 前端: `pnpm --dir web install --frozen-lockfile && pnpm --dir web build`（会输出 internal/web/dist 供 embed）
- 二进制: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=home-split -X main.requiredCaddyEngineTag=caddy-v2.11.7-r1" -o /opt/data/cache/scratch/viya-home ./cmd/viya`
- 测试: `go test ./cmd/viya/`（含 TestResponseHeadersCompile、TestUpdateCustomCertificate*、path split / error page 测试）

## 144 测试实例（未切现网）

- systemd `viya.service`，二进制 /opt/viya/bin/viya + /opt/viya/bin/caddy（caddy-v2.11.7-r1），
  数据 /var/lib/viya，admin 127.0.0.1:2020，面板 http://10.1.1.144:8181（kirin / ViyaHome!2026）
- viya 的 Caddy 监听 7443(https)/7180(http)，与现网 777/8080 并行
- 喂了 7 个站点（points/blog/blog-img/blog-imgphoto/dl/dl-media/dl-thumb）+ 两张 acme.sh 证书 + error_pages=/var/www/errors 404.html
- 实测对比 7443 与 777：points/blog/正则图片/路径分流/未知域名 404 页/图片 Cache-Control 全部一致
- 三项原缺口已补齐并实测：响应头、证书续期 hook（手跑 `zz-com 200`/`zz-cc 200`）、错误页 UI（面板可见并回显值）
- 剩余未做: transport read/write_timeout 未建模（非阻塞）
