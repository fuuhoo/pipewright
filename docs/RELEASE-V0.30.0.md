# v0.30.0 发布清单

> 发布日：2026-12-29
> **证书操作流水（检查 / 签发续期 / 替换正文 / 发布）+ 详情弹窗记录时间线**

## 功能与改动

### A: 证书操作流水（提交 acb6e70）

- **问题**: 证书此前只留「上次检查」一个时间戳。证书在有效期内被换过正文、续期过、
  发布到落点上，页面上一概看不到；出了问题只能去翻管理员审计 —— 而审计记的是
  「谁调了哪个接口」，既不对口，证书操作员（`cert.view`）也看不到。
- **改动**:
  - 新增表 `cert_events`（迁移 `0099_cert_events.sql`，SQLite/MySQL 双份）：
    按 `cert_id` 记下动作种类（`check` / `issue` / `replace` / `deploy`）、来源
    （`auto` / `manual`）、是否正常（`ok`）、一句结论（`summary`）与原因（`detail`）、
    动作后的到期时间（`not_after`）与发生时间（`created_at`）；
    外键 `ON DELETE CASCADE` —— 删证书时这些历史跟着走，不留指不到东西的行。
  - 埋点放在**领域层**而不是 HTTP 层：后台定时巡检（没有请求经过）也能留痕。
    `CheckOnce` 每张证书一轮只写一条汇总（连同续期与自动铺发结果），轮内的
    `Issue` / `DeployAuto` 不再各写一条 —— 一次续期在时间线上应该是一条，不是三条。
  - 内容只到人读结论与原因，**绝不写私钥、证书正文与用户指令正文**；
    写库为 best-effort，失败只记日志，不影响签发 / 续期 / 发布主流程。
  - 新增接口 `GET /api/certs/{id}/events`（`cert.view` 即可读，`limit` 默认 50、上限 200）。

### B: 详情弹窗「检查与发布记录」时间线（提交 40c3adb）

- 证书详情弹窗在落点之后新增记录区块：按时间倒序列出每条流水，
  色点区分「一切正常」与「失败 / 需要人工处理」，标注动作类型与「后台自动 / 手动」，
  并显示结论与原因；无记录时给出说明（升级后的动作才从这里开始记）。
- 列表最多 50 条、区内自带滚动；配色沿用现有 CSS 变量，深浅两套主题各自适配。
- 8 语言文案同步补齐。

## 迁移

本版一个新增迁移，**兼容性非破坏**变更，老库启动即自动升级：

- `0099_cert_events.sql`（SQLite/MySQL）：`CREATE TABLE IF NOT EXISTS cert_events ...` +
  索引，无 DROP / RENAME / UPDATE 既有数据；`cert_id` 外键指向 `certificates(id)`，
  删除证书时其记录随行级联删除。

## 版本号

新增证书操作流水与只读接口，向后兼容 → **minor**：v0.29.0 → **v0.30.0**。

## 发版实况

- **推送与 tag**：tag `v0.30.0`（标注对象）指向 `40c3adb`，先推 `master`（`298d766..40c3adb`）
  再推 tag。本版提交：`acb6e70`（后端：流水表 + 埋点 + 接口）→ `40c3adb`（前端：详情记录时间线）。
- **本地门禁**：`make fmt-check` / `make vet` 干净；`make test` 全绿（新增领域层与 HTTP 契约用例）；
  前端 `vue-tsc` 通过、vitest 118 文件 / 1390 用例通过、`vite build` 入口为 `index-vTwx-mpf.js`。
- **workflow 结论**（sha `40c3adb` 共 5 条，**一次全绿**）：
  - `ci` #86（master 推）08:06:14Z→08:10:57Z success（4m43s）；
  - `ci` #87（tag 推）08:06:25Z→08:10:23Z success（3m58s）；
  - `release` #33 08:06:25Z→08:11:36Z success（5m11s）；
  - `aliyun-image` #32 08:06:25Z→08:11:29Z success（5m04s）；
  - `caddy-image` #34 08:06:25Z→08:28:22Z success（21m57s，本版最慢）。
- **产物级终检**：
  - `releases/latest` 的 302 落在 `/releases/tag/v0.30.0`（非草稿非预发布）；资产 7 个
    （六平台包 + `checksums.txt`）。GitHub API 返回的 6 个资产 sha256 摘要与本地 `checksums.txt`
    六行逐项一致。发布当日 `release-assets.githubusercontent.com` 依旧极慢（整包下载超时），
    故未做整包 `shasum -c`，以 API 摘要 + 校验和交叉核对为准。
  - ghcr `pipewright:latest` = `0.30.0` = `sha256:9311e10ebf954f652b700643d016622a60b3afa90441e5a61b5cfb6fd64dd820`，
    含 `linux/amd64` + `linux/arm64`。
  - ACR `pipewright:latest` = `0.30.0` = `sha256:0f46bf992d0dbcd682a192ec0f69ec0c097080ee2d464b274feeeafc1226e3bd`，
    `latest-docker` = `0.30.0-docker` = `sha256:5f7983161665ba205efbd7c724a83e4dbe1873ad84f0f71ea3e1e931a35709b7`，
    两档均含 `linux/amd64` + `linux/arm64`。
  - 随车 `pipewright-caddy:v0.30.0` = `latest` = `sha256:8bccf434a47ecc6645e8c53ce8caed5201d197b76c6c8773c87be91740b47fd8`。
    **注意**：终检脚本按不带 `v` 的 tag 查 caddy 会报 MISMATCH（本仓库 caddy 标签是 `v<ver>`），
    手工复核 `v0.30.0` 与 `latest` 同 digest —— 别当成没发出去。
  - 本机 Docker daemon 未运行，镜像内二进制自述未能重跑；按 tag 构建的本地二进制自述
    `pipewright v0.30.0 (commit 40c3adb, …)`。空目录跑 `reset-admin-password --generate`
    退出码 2 且不留任何文件。
- **本地实例**：`:8080` 原生二进制已按 tag 重新编译重启（`make go-build VERSION=v0.30.0 COMMIT=40c3adb`），
  `/version` 返回 `v0.30.0 / commit 40c3adb`；`:8081` Docker 实例因本机 Docker daemon 未运行未刷新。

## 已知问题（下一版修）

- 本版发布出去的 `v0.30.0` 里，「检查与发布记录」是**内嵌在详情弹窗底部**的区块，
  且落在了 `.detail-body` 之外，标题与空态文案贴着弹窗最左边、与上方各块缩进对不齐（用户截图反馈）。
  修复在提交 `dbbbf6d`：记录改为**独立弹窗**（详情底栏加「查看记录」按钮，关掉回到详情），
  记录按需拉取。因已推送的 tag 不可移动，该修复需随 **v0.30.1** 发出。
