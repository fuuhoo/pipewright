# v0.26.1 发布清单

> 发布日：2026-12-04
> **修复：局域网 http 访问下复制按钮点了没反应（MCP 端点页先行）**

## 功能与改动

### A: 复制按钮在非安全上下文（http 局域网地址）下生效（提交 a353c74）

- **问题**: 从 `http://172.16.0.54:8080` 这类局域网地址打开控制台时，浏览器处于**非安全上下文**，
  `navigator.clipboard` 是 `undefined`。MCP 端点页的复制按钮直接调用
  `navigator.clipboard.writeText(...)`，抛出的 TypeError 被一个静默 `catch` 吞掉 ——
  表现就是点了按钮既没复制，也没有「已复制」反馈。
- **改动**:
  - 新增 `web/src/lib/clipboard.ts`：安全上下文（https / localhost）走异步剪贴板；
  否则退回隐藏 `textarea` + `document.execCommand('copy')`，并在 `finally` 里移除元素、
  恢复原焦点、返回是否成功。
  - MCP 端点页 `copyText` 改用该助手，只有真正复制成功才切换「已复制」文案。
  - 补 `clipboard.test.ts`：异步成功 / 无 clipboard 走兜底 / writeText 被拒后兜底 /
    两条路都失败返回 false 四种情况。
- **验证**: 在 `0.0.0.0:18080` 一次性实例上以 `http://<内网IP>:18080`（实测 `isSecureContext=false`、
  `typeof navigator.clipboard === 'undefined'`）登录，签发一条测试令牌后真实点击复制按钮：
  捕获到 `execCommand('copy')` 返回 `true`，被复制的文本正是该端点地址，按钮文案切到「已复制」；
  脚本合成的点击因无用户手势返回 `false`，也按预期不显示反馈。

## 迁移

**零迁移**。本版只改前端复制实现，后端与表结构未动，老库直接升。

## 版本号

只修 bug（非安全上下文下按钮无效），接口与数据无变化 → **patch**：v0.26.0 → **v0.26.1**。

## 发版实况

- **推送与 tag**：tag `v0.26.1`（标注对象）指向 `b3d02c7`，先推 `master`（`93b3434..b3d02c7`）
  再推 tag，远程主干与 tag 均与本地一致，tag 未移动。本版提交：`a353c74`（复制兜底 + MCP 端点页
  接入）→ `b3d02c7`（重新生成 dist 入口，指向本次打包产物）。
- **本地门禁**：`make fmt-check` / `make vet` 干净；`make test` 全绿；前端 `vue-tsc` 通过、
  vitest 116 文件 / 1380 用例通过；`vite build` 产物入口为 `index-DKOjtCBS.js`。
- **workflow 结论**（sha `b3d02c7` 共 5 条，**一次全绿**）：
  - `ci` #77（master 推）02:23:58Z→02:27:26Z success（3m28s）；
  - `ci` #78（tag 推）02:24:05Z→02:28:44Z success（4m39s）；
  - `aliyun-image` #28 02:24:05Z→02:28:59Z success（4m54s）；
  - `release` #29 02:24:05Z→02:29:40Z success（5m35s）；
  - `caddy-image` #30 02:24:05Z→02:39:31Z success（15m26s，本版最慢）。
- **产物级终检**：
  - `releases/latest` 的 302 落在 `/releases/tag/v0.26.1`（非草稿非预发布）；资产 7 个
    （六平台包 + `checksums.txt`），逐个下载后 `shasum -a 256 -c checksums.txt` **六行全 OK**。
  - ghcr `pipewright:latest` = `0.26.1` = `sha256:46704336c80ca4960bc0ea1533b75ee9c7a709c2d3843f2bccc11a41fdacd9eb`，
    含 `linux/amd64` + `linux/arm64`。
  - ACR `pipewright:latest` = `0.26.1` = `sha256:156fc5b67d3f1dac8a48a6eeafe47b94702c4e0ba36424a067a1b7ee12573bfd`，
    `latest-docker` = `0.26.1-docker` = `sha256:9d006133707517040833853552700e4cabd38c9f80c78b3e76af1d338811d44e`，
    两档均含 `linux/amd64` + `linux/arm64`。
  - 随车 `pipewright-caddy:latest` = `v0.26.1` = `sha256:a7acb16b5c8c6f041a350b299b4f60677257e57740e2fae795442adc902e47cb`。
  - 解包的 `darwin_arm64` 二进制自述
    `pipewright 0.26.1 (commit b3d02c7, built 2026-12-04T02:23:43Z, go1.26.11, darwin/arm64)`，
    commit 与打了 tag 的那条一致；空目录跑 `reset-admin-password --generate` 退出码 2 且未留下 `.db`。
- **本地实例**：`:8080` 原生二进制已重编译重启，入口 `index-DKOjtCBS.js` 与 `web/dist/index.html` 一致。
