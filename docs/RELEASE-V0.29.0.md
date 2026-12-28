# v0.29.0 发布清单

> 发布日：2026-12-28
> **证书签发失败自动重试 + 每日检查时间可设置 + 发布前指令 + 详情弹窗优化 + 弹窗/凭据/MCP 体验修复**

## 功能与改动

### A: 弹窗仅在遮罩上按下并松开时关闭（提交 0caed1c）

- **问题**: 弹窗内拖选文本或滑动鼠标时，指针从内容区滑到遮罩上再松开，会当作点击遮罩直接把弹窗关掉。
- **改动**: 新增全局指令 `v-backdrop-close`（[web/src/lib/backdropClose.ts](web/src/lib/backdropClose.ts) 及其测试），
  只有按下与松开都发生在遮罩自身时才触发关闭；全站 52 处 `@click.self` 统一替换（含证书/运行/凭据等弹窗），
  弹窗内拖选不再误关。

### B: MCP 触发的运行如实标记为 `mcp`（提交 36cc8db）

- **问题**: MCP 工具 `trigger_run` 复用页面手动触发的 `POST /api/projects/{id}/runs`，落库一律记为
  `manual`，运行列表与详情分辨不出是页面点的还是 MCP 触发的。
- **改动**: 触发接口请求体接受可选 `triggerSource: "mcp"`（缺省仍为 `manual`，页面不传），
  领域层新增 `TriggerMCP`，MCP 工具侧固定传 `mcp`，前端运行列表/详情的触发标签同步显示 MCP；
  含后端与前端测试。

### C: 「添加凭据」弹窗凭据类型选择器改为自适应网格（提交 d5a628a）

- **问题**: 8 种凭据类型挤在单行等分的 segmented 里，每格约 50px，中文/英文标签折成两三行且相互顶。
- **改动**: 新增 `.segmented--grid`，默认 4 列 × 2 行、每格等宽等高、标签居中可换行，窄屏自动降列；
  只影响凭据类型选择器（[SettingsVault.vue](web/src/views/settings/SettingsVault.vue)）。

### D: 证书发布落点新增可选「发布前指令」（提交 a694793）

- **需求**: 发布落点此前只有发布后指令（`post_command`，如 reload），像「落文件前先备份旧证书」这样的动作没有落点。
- **改动**:
  - `cert_deployments` 新增 `pre_command`（SQLite/MySQL 迁移 `0097_cert_pre_command.sql`），默认空串。
  - 落文件前在目标机执行：`sh -c "set -e\n<指令>"`，与 `post_command` 同一执行纪律（用户文本作为脚本参数、不拼脚本）。
  - 留空不执行；指令失败即中止该落点，不上传任何文件，旧证书/旧私钥原样保留；原因写进落点 `last_error`。
  - 申请证书弹窗的落点草稿行、落点编辑表单、后端 DTO/输入、前端类型与 8 语言文案同步支持；
    含后端服务、发布流程与 API 契约测试、前端 `certRows` 单测。

### E: 证书签发失败自动重试 + 每日检查时间可设置 + 详情弹窗优化（提交 ee3f6f9）

- **签发重试**: ACME 签发首轮失败后，对可恢复的 ACME 错误（`ErrIssueFailed` / `ErrRegisterFailed`）最多重试
  **5 次**（共最多 6 次尝试），重试前等待并对 ctx 取消敏感；配置类错误不重试；
  重试耗尽后 `lastError` 写明「已重试 5 次仍失败」及最后一次原因。
- **每日检查时间设置**:
  - 新增全局单例表 `cert_settings`（id=1，迁移 `0098_cert_settings.sql`），存每日自动检查时间，默认 `09:00`。
  - 新接口 `GET/PUT /api/certs/settings`：读要 `cert.view`，改要 `cert.manage` 并记审计
    （`cert_settings_update` / `cert_settings`）；输入做 `HH:MM` 归一（`7:30` → `07:30`），非法返回 400 `invalid_cert`。
  - 后台监控默认改为按设置时间在**服务器本地时区**每天巡检，30 秒轮询热更新；仍兼容
    `PIPEWRIGHT_CERT_MONITOR_INTERVAL` 固定间隔（设为 0 可禁用）。
  - 证书页头部新增时间选择控件（无管理权限时禁用并提示），保存后 toast 提示新时间。
- **详情弹窗优化**:
  - 独立 `.modal--detail` 宽 960px、可随视口高度收缩，信息区三列卡片、SAN 通栏，过期时间带完整 tooltip。
  - 续期行改为横向紧凑布局，输入框固定 140px 不再被挤压，错误提示独立一行。
  - 落点表外层加横向滚动容器，表头与短列不换行、路径列可换行；失败原因与发布前/后指令改为紧跟落点的
    独立子行展示，长内容不再撑破列宽；footer 允许换行。
  - 8 语言文案同步；Playwright 1440×900 在一次性实例验证浅色/深色主题、布局无横向溢出、保存时间刷新后回读一致。

## 迁移

本版两个新增迁移，均为**兼容性非破坏**变更，老库启动即自动升级：

- `0097_cert_pre_command.sql`（SQLite/MySQL）：`ALTER TABLE cert_deployments ADD COLUMN pre_command ... DEFAULT ''`，
  只加可空默认列，不改已有数据。
- `0098_cert_settings.sql`（SQLite/MySQL）：`CREATE TABLE IF NOT EXISTS cert_settings ...` +
  插入默认行（SQLite `INSERT OR IGNORE` / MySQL `INSERT IGNORE`），无 DROP/RENAME/UPDATE 既有数据。

## 版本号

新增证书签发重试、每日检查时间、发布前指令等向后兼容功能 → **minor**：v0.28.0 → **v0.29.0**。

## 发版实况

- **推送与 tag**：tag `v0.29.0`（标注对象）指向 `ee3f6f9`，先推 `master`（`d10e486..ee3f6f9`）
  再推 tag。本版提交：`0caed1c`（弹窗遮罩关闭修复）→ `36cc8db`（MCP 触发标记）→
  `d5a628a`（凭据类型自适应网格）→ `a694793`（发布前指令）→ `ee3f6f9`（签发重试 + 每日检查时间 + 详情弹窗）。
- **本地门禁**：`make fmt-check` / `make vet` 干净；`make test` 全绿（新增签发重试、每日检查时间、发布前指令、
  MCP 触发来源等后端测试）；前端 `vue-tsc` 通过、vitest 118 文件 / 1390 用例通过、`vite build` 入口为
  `index-Dv2b-cid.js`。
- **workflow 结论**（sha `ee3f6f9` 共 5 条，**一次全绿**）：
  - `ci` #84（master 推）07:10:26Z→07:15:35Z success（5m09s）；
  - `ci` #85（tag 推）07:10:32Z→07:14:51Z success（4m19s）；
  - `aliyun-image` #31 07:10:32Z→07:15:09Z success（4m37s）；
  - `release` #32 07:10:32Z→07:16:10Z success（5m38s）；
  - `caddy-image` #33 07:10:32Z→07:22:16Z success（11m44s，本版最慢）。
- **产物级终检**：
  - `releases/latest` 的 302 落在 `/releases/tag/v0.29.0`（非草稿非预发布）；资产 7 个
    （六平台包 + `checksums.txt`）。GitHub API 返回的 6 个资产 sha256 摘要与本地 `checksums.txt`
    六行逐项一致；因发布当日 `release-assets.githubusercontent.com` 极慢（数 KB/s 级），只有
    `windows_arm64.zip` 完整下载并 `shasum -a 256 -c` 实测 OK，其余五个大包以 API 摘要 +
    校验和交叉核对为准。解包该包得到的 `pipewright.exe` 内嵌 ldflags 元数据为
    `Version=0.29.0 Commit=ee3f6f9 Date=2026-12-28T07:10:13Z`，`vcs.revision=ee3f6f9fde83ab3f81e95d38ddb0d549fbd348bb`
    （与 tag 指向一致）；本地按 tag 构建的 `--version` 为
    `pipewright v0.29.0 (commit ee3f6f9, built 2026-12-28T07:26:40Z, go1.27.1, darwin/arm64)`。
  - ghcr `pipewright:latest` = `0.29.0` = `sha256:f6d720d79c8f8803b3ae14baedc79c74c11388e80c74fe0f3f83bf4a25cf2f14`，
    含 `linux/amd64` + `linux/arm64`。
  - ACR `pipewright:latest` = `0.29.0` = `sha256:58a8085d62dc79f4a62370c87c213ff3f85cb2d6cd09df3c78b0188a33854621`，
    `latest-docker` = `0.29.0-docker` = `sha256:60fa1af5120ed8ad85dc441f6b4a97b80ef1eba344ecafff0dd99ffa4782ade2`，
    两档均含 `linux/amd64` + `linux/arm64`。
  - 随车 `pipewright-caddy:latest` = `v0.29.0` = `sha256:d1540ae5b91feb3a580d80370aadb3096f40f5cbc6c4f5ff439c225f6816c02f`，
    含 `linux/amd64` + `linux/arm64`（沿用脚本按带 `v` 的 tag 手工核对）。
  - 本机 Docker daemon 未运行，镜像内二进制自述未能重跑（层下载受慢网影响只取到部分）；
    版本自述以上述发布资产内嵌元数据与本地同 tag 构建为准。空目录跑
    `reset-admin-password --generate` 退出码 2 且不留 `.db`/任何文件。
- **本地实例**：`:8080` 原生二进制已按 tag 重新编译重启
  （`make go-build VERSION=v0.29.0 COMMIT=ee3f6f9`），`/version` 返回
  `v0.29.0 / commit ee3f6f9`，入口 `index-Dv2b-cid.js` 与 `web/dist/index.html` 一致；`:8081` Docker
  实例因本机 Docker daemon 未运行未刷新。
