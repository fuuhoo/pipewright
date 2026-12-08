# v0.27.0 发布清单

> 发布日：2026-12-08
> **修复：指定 commit 支持短 sha + 构建日志打印实际检出的提交 +
> MCP `trigger_run` 补上 tag / 候选主机透传**

> 本清单因发布当日 `release-assets.githubusercontent.com` 持续
> `SSL_ERROR_SYSCALL`（六个资产只验到 `darwin_arm64`）而延后入库；
> 资产逐行校验已在 v0.28.0 发版时补齐（六行全 OK），一并提交。

## 功能与改动

### A: 指定 commit 支持短 sha（提交 16f45dd）

- **问题**: go-git 的 `plumbing.NewHash` 只认 40 位完整 sha，传 7 位短 sha 会静默得到全零
  hash，例如 MCP / 运行触发里记录的多为 7 位短 sha，按 commit 触发会克隆失败。
- **改动**: 克隆与仓库镜像检出都改用 `repo.ResolveRevision(plumbing.Revision(s))`
  解析完整 / 短 sha 与 ref 名；克隆结果新增 `CommitShort` / `CommitSubject`
  （`CommitSubject` 取提交消息首行，超 120 字符截断），供日志与回填使用。
  `repocache.checkoutFromMirror` 同步改用同一解析路径。
- **验证**: 新增 `cloner_test.go`（本地仓库夹具：短 sha、完整 sha、未知 commit → `ErrCloneFailed`，
  断言提交标题）与 `repocache` 短 sha 检出用例。

### B: 构建日志打印实际检出的提交，`git_source` 不再写占位（提交 c628b4d）

- **问题**: 克隆成功后在日志里看不到「到底检出了哪个提交」；`git_source` 里写的是
  「提交：未指定」这类占位，无法确认这一次构建含不含最新代码。
- **改动**:
  - 各 job 工作区检出后打一行 `· 已检出 <short> <subject>`；经典克隆路径打
    `已克隆 <url> @ <short> <subject>`；克隆失败信息带上触发提交短 sha。
  - `git_source` 的提交行改为
    `提交:未指定(构建阶段克隆后按 HEAD 解析,实际提交见构建日志「已检出」一行)`，
    末行说明浅克隆 / 全量克隆的形态差异。

### C: MCP `trigger_run` 透传 tag 与 serverId（提交 4eaa059）

- **问题**: REST 触发早已支持 `tag`（平台解析成对应提交）与 `serverId`（候选主机校验），
  MCP 的 `trigger_run` 只透传 branch / commit / params，已有能力在 MCP 面不可用。
- **改动**: 输入结构补 `tag`、`serverId` 并原样透传；描述写明短 sha 可用、tag 与 commit
  二选一（同时给会 422）、`serverId` 必须是候选主机。目录漂移守卫与请求断言同步更新。

## 迁移

**零迁移**。本版只改构建克隆、日志与 MCP 工具层，表结构未动，老库直接升。

## 版本号

修复短 sha 克隆缺陷 + 补齐构建可观测信息 + 补齐 MCP 已有能力（接口向后兼容）→ **minor**：
v0.26.1 → **v0.27.0**。

## 发版实况

- **推送与 tag**：tag `v0.27.0`（标注对象）指向 `4eaa059`，先推 `master` 再推 tag，
  tag 未移动。本版提交：`16f45dd` → `c628b4d` → `4eaa059`。
- **本地门禁**：`make fmt-check` / `make vet` 干净；`make test` 全绿（含新增克隆短 sha 与
  MCP 透传断言）；`make go-build` 走 ldflags，`--version` 不是 `dev`。
- **workflow 结论**（sha `4eaa059` 共 5 条，**一次全绿**）：
  - `ci` #80（master 推）03:18:21Z→03:23:05Z success（4m44s）；
  - `ci` #81（tag 推）03:18:27Z→03:24:19Z success（5m52s）；
  - `aliyun-image` #29 03:18:27Z→03:23:11Z success（4m44s）；
  - `release` #30 03:18:27Z→03:23:47Z success（5m20s）；
  - `caddy-image` #31 03:18:27Z→03:39:46Z success（21m19s，本版最慢）。
- **产物级终检**：
  - `releases/latest` 的 302 落在 `/releases/tag/v0.27.0`（非草稿非预发布）；资产 7 个
    （六平台包 + `checksums.txt`）。
  - **资产校验（当日 / 补齐）**：发布当日仅 `darwin_arm64` 完成
    `shasum -a 256 -c`；其余 5 个被 CDN `SSL_ERROR_SYSCALL` 挡住。2026-12-08 v0.28.0
    发版时下载全部 6 个平台包复核，**六行全 OK**。
  - ghcr `pipewright:latest` = `0.27.0` = `sha256:9186d9b3bdede2014564bb49452abccd1fbea9b6a72db4a49945b0afe67bf28`，
    含 `linux/amd64` + `linux/arm64`。
  - ACR `pipewright:latest` = `0.27.0` = `sha256:938cf65deba663ba52f8106a53d94e13dd7ab0b9148860ac81f03c6ebd7acd35`，
    `latest-docker` = `0.27.0-docker` = `sha256:c11604b1869cf939c42ab78ce61f3abdb86b4467f92e3b84b1a5b40d65aca2f2`，
    两档均含 `linux/amd64` + `linux/arm64`。
  - 随车 `pipewright-caddy:latest` = `v0.27.0` = `sha256:1e1c4a204187fb96b65a93890781586560abfedbd3a77b8ed276827a74f605cd`。
  - 解包的 `darwin_arm64` 二进制自述 `pipewright 0.27.0 (commit 4eaa059 …)`，
    commit 与打了 tag 的那条一致；空目录跑 `reset-admin-password --generate` 退出码 2 且未留下 `.db`。
