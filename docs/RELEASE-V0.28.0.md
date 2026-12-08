# v0.28.0 发布清单

> 发布日：2026-12-08
> **修复：手工部署链路补运行级日志 + 镜像部署回读容器启动时间（部署可观测性）**

## 功能与改动

### A: 运行详情里的手工部署 / 重试 / 续发 / 中止写进 run 日志（提交 9971af7）

- **问题**: 流水线的部署节点本来就把 `$ 命令 + stdout/stderr + 逐台结果` 实时写进步骤日志，
  但运行详情页的**手工部署**（`POST /runs/{id}/deploy`）与**重试 / 续发 / 中止**走的是独立
  handler，一条日志都不写 —— 出问题只能 SSH 上机翻，`get_run_logs` 里整个部署步骤一行都没有。
- **改动**:
  - 四条 handler 统一挂运行级日志（`step_ordinal = -1`），写入目标机真实执行的命令、输出
    与逐台结果（`· 主机:success/failed — 原因`），与流水线部署节点同口径。
  - 脱敏复用该 run 的 `Masker`（`RunSecretSource.MaskerForRun`），与步骤 sink 同一道，
    不因手工链路另开一条脱敏口子。
  - 写日志使用 `context.WithoutCancel`：客户端断开后部署结果仍要落库，
    否则最需要的那几行反而丢了。
  - 中止动作先执行、成功后才记「已中止」，失败记 stderr，不再先报成功。

### B: 镜像部署成功后回读容器 `StartedAt`（提交 9971af7）

- **问题**: `docker run` 退出码 0 不代表容器活着；部署「成功」与「容器确实重启并跑起来」
  之间缺一条直观证据。
- **改动**: 单容器 image 部署在健康门控通过后追加一次
  `docker inspect --format '{{.State.StartedAt}}'`，部署日志打印
  `· 容器 <name> 启动于 <StartedAt>`；读取失败静默跳过，不改变部署结果。
  compose / 文件直铺没有通用容器名，不做假装探测。
- **没有采纳的**: 部署后自动 `curl /api/version` 打印 —— 现成能力已经覆盖：健康检查选
  http 时探针本身就是 `curl <url>`，响应体会回显进部署日志；把 URL 设为
  `http://127.0.0.1:<端口>/api/version` 即可在步骤日志里直接看到版本 JSON。

### C: MCP 描述与 README 对齐 commit 回填语义（提交 84dbc2d）

- `trigger_run` / `get_run` 的描述补一句：触发返回的 commit 是请求值，构建克隆成功后
  平台会把 run 的 commit **回填为实际检出的提交**（分支触发回填 HEAD 短 sha）；
  排队阶段或从未克隆时才看得到请求值或空，判断「是否含最新代码」以 `get_run` 最新值为准。
- README 的 MCP 工具表同步补上 `trigger_run` 已支持分支 / commit（完整或短 sha）/ tag / 候选主机。

## 迁移

**零迁移**。本版只改手工部署 handler 与镜像部署日志、MCP 描述与 README，表结构未动，老库直接升。

## 版本号

新增部署可观测能力（手工链路日志、容器启动时间回读），接口与数据向后兼容 → **minor**：
v0.27.0 → **v0.28.0**。

## 发版实况

- **推送与 tag**：tag `v0.28.0`（标注对象）指向 `84dbc2d`，先推 `master`（`4eaa059..84dbc2d`）
  再推 tag，远端主干与 tag 均与本地一致，tag 未移动。本版提交：`9971af7`（部署日志 + 容器
  启动时间）→ `84dbc2d`（MCP / README 语义对齐）。
- **本地门禁**：`make fmt-check` / `make vet` 干净；`make test` 全绿（新增手工部署日志断言：
  run 日志里出现「手工部署开始」「web-prod-1:success」且无凭据明文）；前端
  `vue-tsc` 通过、vitest 117 文件 / 1383 用例通过、`vite build` 入口仍为 `index-CTHEypra.js`
  （本版未改 `web/src`，hash 未变）。
- **workflow 结论**（sha `84dbc2d` 共 5 条，**一次全绿**）：
  - `ci` #82（master 推）04:01:36Z→04:04:59Z success（3m23s）；
  - `ci` #83（tag 推）04:01:42Z→04:06:33Z success（4m51s）；
  - `aliyun-image` #30 04:01:42Z→04:05:54Z success（4m12s）；
  - `release` #31 04:01:42Z→04:06:12Z success（4m30s）；
  - `caddy-image` #32 04:01:42Z→04:16:29Z success（14m47s，本版最慢）。
- **产物级终检**：
  - `releases/latest` 的 302 落在 `/releases/tag/v0.28.0`（非草稿非预发布）；资产 7 个
    （六平台包 + `checksums.txt`），逐个下载后 `shasum -a 256 -c checksums.txt` **六行全 OK**。
  - ghcr `pipewright:latest` = `0.28.0` = `sha256:d7fe45970516cf1203b4a2a2c7f2d5752ae46b1120737e4ddecfb58a05d1b506`，
    含 `linux/amd64` + `linux/arm64`。
  - ACR `pipewright:latest` = `0.28.0` = `sha256:4f867dc43fe4655cdbb5a511f264481b1f0958a93351322babe932fc792a70f4`，
    `latest-docker` = `0.28.0-docker` = `sha256:68f3d550450572dca5dbab03446c3f4948d66771459b684f53f08b6624fdb68c`，
    两档均含 `linux/amd64` + `linux/arm64`。
  - 随车 `pipewright-caddy:latest` = `v0.28.0` = `sha256:8610cc6f993ad0c64df5788fdc55ac150dbe438302bf6956d18cbfd899ddc1fb`，
    含 `linux/amd64` + `linux/arm64`。终检脚本按不带 `v` 的 tag 查 caddy 报过一次
    「ver=读不到」，是本仓库 caddy 标签带 `v` 的已知写法差异，手工复核两者 digest 相同。
  - ghcr 镜像里的二进制自述
    `pipewright 0.28.0 (commit 84dbc2d, built 2026-12-08T04:01:23Z, go1.26.11, linux/arm64)`；
    解包的 `darwin_arm64` 二进制自述
    `pipewright 0.28.0 (commit 84dbc2d, built 2026-12-08T04:01:23Z, go1.26.11, darwin/arm64)`，
    commit 与打了 tag 的那条一致；空目录跑 `reset-admin-password --generate` 退出码 2 且未留下 `.db`。
- **网络备注**: v0.27.0 发版当日 `release-assets.githubusercontent.com` 持续
  `SSL_ERROR_SYSCALL`，六个资产只验到 `darwin_arm64`；本版发版时已恢复，顺带把 v0.27.0
  六个资产逐行复核全 OK（见 `RELEASE-V0.27.0.md`）。
- **本地实例**：`:8080` 原生二进制已按 tag 重新编译重启（`v0.28.0`，commit `84dbc2d`），
  入口 `index-CTHEypra.js` 与 `web/dist/index.html` 一致。
