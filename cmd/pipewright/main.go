// Command pipewright 是平台入口:加载配置 → 打开存储(应用迁移)→ 装配 HTTP → 启动。
// 整个平台为单静态二进制(前端经 go:embed 内嵌),无前后端分离部署。
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	root "github.com/fuuhoo/pipewright"
	"github.com/fuuhoo/pipewright/internal/access"
	"github.com/fuuhoo/pipewright/internal/ai"
	"github.com/fuuhoo/pipewright/internal/anomaly"
	"github.com/fuuhoo/pipewright/internal/apitoken"
	"github.com/fuuhoo/pipewright/internal/approval"
	"github.com/fuuhoo/pipewright/internal/artifactstore"
	"github.com/fuuhoo/pipewright/internal/audit"
	"github.com/fuuhoo/pipewright/internal/auth"
	"github.com/fuuhoo/pipewright/internal/build"
	"github.com/fuuhoo/pipewright/internal/buildcache"
	"github.com/fuuhoo/pipewright/internal/buildenv"
	"github.com/fuuhoo/pipewright/internal/buildsnap"
	"github.com/fuuhoo/pipewright/internal/cert"
	"github.com/fuuhoo/pipewright/internal/chain"
	"github.com/fuuhoo/pipewright/internal/config"
	"github.com/fuuhoo/pipewright/internal/configprofile"
	"github.com/fuuhoo/pipewright/internal/cron"
	"github.com/fuuhoo/pipewright/internal/dagrun"
	"github.com/fuuhoo/pipewright/internal/deploy"
	"github.com/fuuhoo/pipewright/internal/deployenv"
	"github.com/fuuhoo/pipewright/internal/dnsprovider"
	"github.com/fuuhoo/pipewright/internal/gitauth"
	"github.com/fuuhoo/pipewright/internal/group"
	"github.com/fuuhoo/pipewright/internal/httpapi"
	"github.com/fuuhoo/pipewright/internal/identity"
	"github.com/fuuhoo/pipewright/internal/kube"
	"github.com/fuuhoo/pipewright/internal/library"
	"github.com/fuuhoo/pipewright/internal/mask"
	"github.com/fuuhoo/pipewright/internal/metrics"
	"github.com/fuuhoo/pipewright/internal/notify"
	"github.com/fuuhoo/pipewright/internal/oauth"
	"github.com/fuuhoo/pipewright/internal/pacloader"
	"github.com/fuuhoo/pipewright/internal/pipeline"
	"github.com/fuuhoo/pipewright/internal/previewenv"
	"github.com/fuuhoo/pipewright/internal/project"
	"github.com/fuuhoo/pipewright/internal/projectcache"
	"github.com/fuuhoo/pipewright/internal/projectcopy"
	"github.com/fuuhoo/pipewright/internal/projectpref"
	"github.com/fuuhoo/pipewright/internal/promotion"
	"github.com/fuuhoo/pipewright/internal/proxy"
	"github.com/fuuhoo/pipewright/internal/prstatus"
	"github.com/fuuhoo/pipewright/internal/repocache"
	"github.com/fuuhoo/pipewright/internal/retention"
	"github.com/fuuhoo/pipewright/internal/role"
	"github.com/fuuhoo/pipewright/internal/run"
	"github.com/fuuhoo/pipewright/internal/runner"
	"github.com/fuuhoo/pipewright/internal/serverpref"
	"github.com/fuuhoo/pipewright/internal/servicecatalog"
	"github.com/fuuhoo/pipewright/internal/store"
	"github.com/fuuhoo/pipewright/internal/target"
	"github.com/fuuhoo/pipewright/internal/trigger"
	"github.com/fuuhoo/pipewright/internal/users"
	"github.com/fuuhoo/pipewright/internal/vault"
	"github.com/fuuhoo/pipewright/internal/version"
)

func main() {
	// --version / -v:在任何配置加载、存储打开等副作用之前处理,纯查询即打印退出。
	for _, a := range os.Args[1:] {
		if a == "--version" || a == "-version" || a == "-v" {
			fmt.Println(version.String()) // 走 stdout(惯例),便于脚本捕获
			return
		}
	}

	// 子命令在读配置、开库、绑端口之前分派:`pipewright mcp` 是给 AI 客户端用的 stdio 桥,
	// 它只该往外出连到某个平台;把本平台这套启动流程跟着跑一遍既慢又有害(白开一个库、
	// 白占 8080,还可能对着一份不相干的数据做迁移)。
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		os.Exit(runMCPCommand(os.Args[2:]))
	}

	cfg := config.Load()

	// `pipewright reset-admin-password` 需要同一份配置(库路径、驱动),所以分派点在
	// config.Load 之后、绑端口与装配平台之前:它只碰数据库,不该顺手把平台起起来。
	if len(os.Args) > 1 && os.Args[1] == "reset-admin-password" {
		os.Exit(runResetPasswordCommand(os.Args[2:], cfg))
	}

	// 监听地址允许用命令行覆盖环境变量,优先级 --addr/--port > PIPEWRIGHT_ADDR > :8080。
	// 解析逻辑与平台无关,所以 Windows 上 `pipewright.exe --port 9090` 和 Linux 的 `--port 9090` 行为一致。
	listenAddr, addrErr := listenAddrFromArgs(os.Args[1:], cfg.Addr)
	if addrErr != nil {
		log.Fatalf("启动参数: %v", addrErr)
	}
	cfg.Addr = listenAddr

	// git over SSH 主机密钥策略:默认不校验(内网自托管 Git 可用);
	// PIPEWRIGHT_GIT_SSH_KNOWN_HOSTS 指定 known_hosts 后收紧为未知主机拒绝。
	if err := gitauth.SetSSHHostKeyFile(cfg.GitSSHKnownHosts); err != nil {
		log.Fatalf("git ssh 主机密钥配置: %v", err)
	}

	dbDriver, dbDSN, err := cfg.StoreConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	st, err := store.OpenWithConfig(store.OpenConfig{Driver: dbDriver, DSN: dbDSN})
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 启动期 fail-fast:内嵌前端必须含 index.html,否则运行期白屏(空/错误 web/dist 也能编过)。
	webFS := root.WebFS()
	if _, err := fs.Stat(webFS, "index.html"); err != nil {
		log.Fatalf("embedded web/dist 缺少 index.html(前端未正确构建?): %v", err)
	}

	if dbDriver == "mysql" {
		log.Printf("data db: mysql (%s)", st.Dialect)
	} else if abs, err := filepath.Abs(dbDSN); err == nil {
		log.Printf("data db: %s", abs)
	}

	// 装配认证服务(nil clock → RealClock);userSyncer 注入 users 包,实现
	// Bootstrap/ChangePassword 时 admin_user 与 users 表双向同步。
	usersSvc := users.NewService(st.DB)

	// 装配 API 令牌(Bearer):MCP 客户端与脚本用它访问 /api。校验结果每次从 users 现查,
	// 所以改角色、禁用账号、撤销令牌都在下一次调用即刻生效,不需要任何缓存失效逻辑。
	apiTokenSvc := apitoken.NewService(st.DB)

	// 装配资源分组(v6.2 分组权限):group.Service 既是 /api/groups 的领域服务,
	// 也充当 access 判定的归属仓储;两者共用一个实例,避免同一份名册两处缓存。
	groupSvc := group.New(st.DB)
	accessSvc := access.NewService(groupSvc)

	// 装配归属服务(0090):项目上的纯展示 / 筛选属性,与分组正交、不参与权限判定。
	serviceCatalogSvc := servicecatalog.New(st.DB)

	// 装配可配置角色(P4):role.Service 既是 /api/admin/roles 的领域服务,也是 access
	// 判定侧读角色的仓储。装载失败只记警告不 fatal(平台还得留给管理员修),但要清楚代价:
	// 代码表里只剩 admin,四档预置连同自定义角色全在这一次读出来 —— 装载失败等于
	// 除管理员外所有账号的角色串认不出、每个请求 401,页面会整个空掉。
	roleSvc := role.New(st.DB)
	access.SetRoleStore(roleSvc)
	if err := access.ReloadRoles(context.Background()); err != nil {
		log.Printf("[access] 警告:自定义角色装载失败,本轮只用内置角色:%v", err)
	}
	authSvc := auth.NewService(st.DB, nil, usersSvc)
	if err := authSvc.Bootstrap(cfg.AdminUsername, cfg.AdminPassword); err != nil {
		log.Fatalf("auth bootstrap: %v", err)
	}
	// 启动时清理 DB 中遗留的过期会话(惰性删除可能遗漏)。
	if n, err := authSvc.PurgeExpiredSessions(); err != nil {
		log.Printf("[auth] 警告:启动清理过期会话失败:%v", err)
	} else if n > 0 {
		log.Printf("[auth] 启动清理过期会话:%d 条", n)
	}

	// 装配凭据保险库(Story 1.3)。master key 缺失 → 未配置态(不 panic,平台仍启动);
	// 解码/长度错误 → 视为配置错误,提示但仍以未配置态继续(/healthz 保持可用)。
	var masterKey *[config.MasterKeyLen]byte
	switch key, err := config.LoadMasterKey(); {
	case err == nil:
		masterKey = key
		log.Printf("[vault] master key 已加载,凭据保险库可用")
	case errors.Is(err, config.ErrNoMasterKey):
		log.Printf("[vault] 警告:未配置 master key(PIPEWRIGHT_MASTER_KEY 或 _FILE),凭据保险库不可用。")
	default:
		// 不打印 err 之外的任何内容;err 本身不含 key 值。
		log.Printf("[vault] 警告:master key 配置无效(%v),凭据保险库不可用。", err)
	}
	credVault := vault.New(st.DB, masterKey)

	// 审批链接签名器(「从通知直接审批」):用 master key 做 HMAC 签发/校验审批 token。
	// master key 缺失 → 禁用态(不签链接、公开页不可用),功能优雅关闭。
	var approvalSignerKey []byte
	if masterKey != nil {
		approvalSignerKey = masterKey[:]
	}
	approvalSigner := approval.NewSigner(approvalSignerKey)

	// 装配项目服务(Story 2.1):经 store 触库、经 vault 取凭据做 ls-remote 校验(进程内,用完即弃)。
	// prober 传 nil → 使用默认 go-git ListRemote 实现(纯 Go,无宿主 git 依赖,不驻留)。
	projectSvc := project.New(st.DB, credVault, nil)

	// 装配项目复制服务:只搬配置不搬历史,子表按 project_id 整套 INSERT ... SELECT(见 internal/projectcopy)。
	projectCopySvc := projectcopy.New(st.DB)

	// 装配触发配置服务(Story 2.3):复用 vault secretbox(master key)加密 webhook 签名密钥。
	// master key 未配置时,涉及密钥的读取/重置降级为明确错误(不 panic)。
	triggerSvc := trigger.New(st.DB, credVault)

	// 装配预置目录:构建环境(v6.2 §3.1)+ 配置资源(§3.2),并在空库时 seed 内置条目。
	// 位置在流水线服务之前 —— 流水线保存期的构建环境白名单(#8)要读这两个服务。
	buildEnvRepo := buildenv.NewSQLiteRepo(st.DB)
	buildEnvSvc := buildenv.NewService(buildEnvRepo)
	if n, err := buildenv.SeedIfEmpty(buildEnvSvc); err != nil {
		log.Printf("[seed] 警告:buildenv seed 失败: %v", err)
	} else if n > 0 {
		log.Printf("[seed] buildenv 新增 %d 条", n)
	}
	cpRepo := configprofile.NewSQLiteRepo(st.DB)
	cpSvc := configprofile.NewService(cpRepo, cfg.DataDir)
	if n, err := configprofile.SeedIfEmpty(cpRepo, cfg.DataDir); err != nil {
		log.Printf("[seed] 警告:configprofile seed 失败: %v", err)
	} else if n > 0 {
		log.Printf("[seed] configprofile 新增 %d 条", n)
	}
	// 容器形态下数据目录的宿主可见性自检:配置资源是读磁盘直挂进构建容器的,而源路径由**宿主的
	// daemon** 解析 —— 目录只在容器里可见时注入必然失败(判据与告警文案见 internal/config/datadir.go)。
	if warn := config.DataDirVisibilityWarning(cfg.DataDir); warn != "" {
		log.Printf("[configprofile] 警告:%s", warn)
	}

	// 装配流水线配置服务(Story 2.2):经 store 触库,惰性默认 + spec 校验 + YAML 渲染。
	// 同一个目录快照来源既给流水线保存期白名单(R4,见 internal/pipeline/buildenv_validate.go),
	// 也给执行期镜像/凭据/配置资源解析(#9/#10,见 internal/pipeline/buildenv_runtime.go)。
	buildEnvGate := httpapi.NewBuildEnvGate(buildEnvSvc, cpSvc)
	pipelineSvc := pipeline.New(st.DB, pipeline.WithBuildEnvGate(buildEnvGate))

	// 装配构建/部署配置服务(Story 2.4):独立于 2-2 spec;经 vault 校验 secret 引用存在性 +
	// 回算掩码。master key 未配置时,涉及 secret 引用的保存降级为明确错误(不 panic)。
	pipelineSettingsSvc := pipeline.NewSettingsService(st.DB, credVault)

	// 装配定时(cron)触发配置服务(Story 8-6):每项目一份 cron 表达式 + 分支 + 启用开关。
	// 调度器(下方,pool 后)按启用配置分钟粒度扫描、到点经 run.Service 创建「定时」触发的运行。
	cronSvc := cron.NewService(st.DB)

	// 装配流水线模板 + 变量组复用基座(FR-8-13 · 对标 Jenkins Shared Library / 云效模板与变量组)。
	// 模板:命名、可复用的流水线定义(与项目流水线同一套 stages 模型),跨项目共享;应用模板经
	// pipelineSvc.Save 把 stages 落到项目流水线(复用同一套规范化/校验/渲染)。变量组:命名、可复用的
	// 变量集合,镜像每流水线变量模型;secret 经 credVault 校验存在性、只存引用,明文绝不入库。
	templateSvc := library.NewTemplateService(st.DB, pipelineSvc)
	varGroupSvc := library.NewVarGroupService(st.DB, credVault)
	// 自定义节点(复用库 Tier 2):命名、可复用的「单节点」(nodeType + config 快照),供选择器复用。
	customNodeSvc := library.NewCustomNodeService(st.DB)
	// 命名指令(复用库):部署节点的前 / 重启 / 探测命令可直接引用,正文运行时取。
	commandSvc := library.NewCommandService(st.DB)

	// 装配项目级并发上限配置服务(FR-8-10 并发/队列控制):每项目一份 max_concurrent。
	// 注入 worker pool 做准入(下方);经 /api/projects/{id}/concurrency 读写。
	concurrencySvc := run.NewConcurrencyService(st.DB)
	parameterSvc := run.NewParameterService(st.DB)

	// 装配流水线串联配置服务(FR-8-11):每项目一份「成功后触发的下游目标」列表。
	// 串联终态钩子(下方,与通知钩子同槽组合)在 run 落 success 时据此创建下游运行;
	// 经 /api/projects/{id}/chain 读写。环路安全在 chain.NewHook(深度门 + 路径门)。
	chainSvc := chain.NewService(st.DB)

	// 装配运行服务(Story 3.1):本期桩 runner 跑占位步骤打通状态机;真实构建/部署=3-3/4-x。
	// worker pool 在 aiSvc 装配后创建(以便注入 best-effort 自动诊断钩子,Story 7.2)。
	// 注入分支→环境解析器(#56):手动/定时/串联触发未显式带环境时,据项目分支映射补解析
	// 环境 + 目标服务器,与 webhook 接收路径一致(否则 build_image 不知推哪个 registry、
	// 部署节点 pull 不到镜像)。复用 trigger 包同一套 matchBranch glob。
	runSvc := run.New(st.DB, run.WithEnvResolver(trigger.NewEnvironmentResolver(st.DB)))
	// DORA 指标只读聚合(FR-8-15):同一 *service 实现暴露为 MetricsService,无新连接/新表。
	doraMetricsSvc := run.NewMetricsService(runSvc)

	// 装配人工审批门协调器 + 持久层(Story 8-4):DAG 调度到 Gate 阶段时阻塞等待批准/拒绝。
	// 协调器为进程内(零持久状态);记录落 run_approvals 供 UI/审计/重启清理。
	approvalCoord := approval.New()
	approvalStore := approval.NewStore(st.DB)

	// 装配环境晋级流持久层(Story 8-7 / FR-8-7):环境链 + 逐环境变量/密钥 + 晋级记录。
	// 晋级审批门复用上面的 approvalCoord/approvalStore(不另起协调器)。
	promotionStore := promotion.NewStore(st.DB)

	// 装配「环境一等公民」只读聚合服务(对标 GitLab environments):按环境聚合部署历史 +
	// 一键回滚定位。纯查询既有表(pipeline_runs + deploy_targets + run_artifacts),零迁移、无副作用。
	environmentsSvc := deployenv.NewService(st.DB)

	// 重启清理:进程重启会丢失内存等待者,把残留 waiting_approval 运行清为 failed(孤儿不可恢复)。
	if n, err := runSvc.FailOrphanedRuns(context.Background()); err != nil {
		log.Printf("[run] 警告:清理孤儿运行失败:%v", err)
	} else if n > 0 {
		log.Printf("[run] 启动清理孤儿运行(waiting_approval/running):%d 条 → failed", n)
	}

	// 装配诊断反馈服务(Story 7.5;FR-26):诊断 👍/👎(👎 可附正确根因)持久化 + 准确率统计(知识库种子)。
	// 复用同一 *sql.DB(参数化 SQL);correctRootCause 脱敏在 httpapi 层(过 mask)+ 领域层长度上限兜底。
	// upsert by run_id(同 run 改判覆盖)。无 init 副作用、不抬高空载内存。
	feedbackSvc := run.NewFeedbackService(st.DB)

	// 装配 webhook 接收器(Story 3.2):按 token 定位项目触发配置、解密密钥验签、
	// 解析 Gitee 投递、按 events+分支映射匹配、去重后经 RunService 创建运行(入 pool 调度)。
	webhookReceiver := trigger.NewReceiver(st.DB, credVault, httpapi.NewRunCreator(runSvc))

	// 装配审计地基(Story 1.4):敏感操作成功后写 append-only 审计表(SQLite trigger 硬拦
	// UPDATE/DELETE)。Masker 在 detail 落库前脱敏(绝不写明文 secret);可选远端 sink
	// (PIPEWRIGHT_AUDIT_SINK)使本地被删后远端仍完整。sink 失败降级不阻断主操作。
	auditMasker := mask.NewMasker()
	var auditSink audit.Sink
	if sink, err := audit.SinkFromEnv(); err != nil {
		log.Printf("[audit] 警告:远端 sink 配置无效(%v),仅启用本地审计。", err)
	} else if sink != nil {
		auditSink = sink
		log.Printf("[audit] 远端审计 sink 已启用(PIPEWRIGHT_AUDIT_SINK)")
	}
	auditRec := audit.New(st.DB, auditMasker, auditSink)

	// 装配可配置 AI 提供商服务(Story 7.1):复用 vault secretbox 加密 apiKey(密文入库)。
	// Test 探测用带超时的 HTTP 客户端(~8s);master key 未配置时涉及密钥的操作降级为明确错误。
	// 未配置/未启用 → 下游优雅禁用,核心 CI/CD 不依赖此服务(NFR-10)。
	aiSvc := ai.New(st.DB, credVault, &http.Client{Timeout: 8 * time.Second})

	// 装配仓库分析器(Story 2.5):go-git 浅克隆(内存 storer + memfs,Depth:1)读 manifest
	// 检测技术栈;严格 SSRF 收口;克隆失败优雅降级(不致命)。无 init 副作用/不驻留。
	repoAnalyzer := ai.NewRepoAnalyzer()

	// 装配成功/失败差异计算器(Story 7.3;FR-25):go-git 克隆 + 两 commit tree diff;严格 SSRF 收口;
	// 克隆失败/commit 不可达优雅降级(不致命)。无 init 副作用/不驻留。
	runDiffer := ai.NewRunDiffer()

	// 装配进程内 worker pool(Story 3.1)+ best-effort 自动诊断钩子(Story 7.2)。
	// 钩子在 run→failed 后「取失败日志→脱敏→ai.Diagnose→保存」,经 Option 注入使 run 包不 import ai。
	// AI 未配/失败仅降级(status=unavailable),绝不阻断 run 终态(NFR-10)。pool 调度多 run 并行、结果独立。
	// 日志/诊断/反馈/通知出网脱敏器(Story 3.6/7-2/7-5/5-3;AC-SEC-04)——**红线修**:
	// 不再只登记桩假 secret,而是 per-run 解析该 run 真实用到的全部凭据(项目主凭据 + 流水线
	// settings 的 secret 构建/环境变量 + 镜像仓库凭据),从 vault Reveal 明文登记进 Masker。
	// 这样 3-3 真实构建落地后,真实日志/诊断/反馈/通知里的真凭据也一律 [MASKED],绝不明文外发。
	secretSrc := httpapi.NewRunSecretSource(runSvc, projectSvc, pipelineSettingsSvc, varGroupSvc, credVault)

	// 装配通知渠道服务(Story 5.1;FR-19):复用 vault secretbox 加密敏感字段(如 SMTP 密码,密文入库)。
	// webhook 投递用带超时的注入 HTTP 客户端(~8s);webhook URL 经 SSRF 收口(拒云元数据/链路本地)。
	// master key 未配置时,涉及敏感字段的保存/读取降级为明确错误(不 panic)。未启用渠道发送时优雅跳过。
	// 提前装配(先于 pool)以便把通知钩子注入 pool(Story 5.2;FR-20)。
	notifySvc := notify.New(st.DB, credVault, &http.Client{Timeout: 8 * time.Second})

	// 选择运行执行器(Story 3-3/3-5):按 PIPEWRIGHT_BUILDER 开关装配真实隔离构建器或桩。
	//   - real :强制真实 Builder(探测不到容器 CLI 即启动失败,诚实不假装)。
	//   - stub :强制桩 runner(合成日志,不碰容器;dev/CI 无 Docker 时用)。
	//   - 缺省 auto:探测到 docker/nerdctl/podman 用 real,否则回退桩(优雅降级,NFR-10)。
	// 真实 Builder 经构造函数注入 projectSvc/pipelineSettingsSvc/credVault;真实日志/产物/失败日志
	// 经同一 run.StepSink 喂出,复用既有持久化/SSE/脱敏(下方 WithLogMaskerFunc 对真实日志同样生效)。
	// 运行执行器默认 DAG 调度执行器(Epic 8 · 8-1↔8-3):按阶段 needs 构 DAG 调度
	// (无依赖阶段并行、失败阻断下游),真按 UI 可视化流水线 stages/script job/deploy_ssh/notify
	// 执行,阶段编排经既有 StepSink 持久化。**默认启用**(下方据 PIPEWRIGHT_RUNNER 选择):
	// 仅 PIPEWRIGHT_RUNNER=legacy 才回退 PIPEWRIGHT_BUILDER 选出的旧版固定流程 Builder / 桩 runner。
	// 目标服务器(SSH 执行层)+ 远程构建 runner 配置(FR-8-14 续):项目可指定一台 server 作远程构建机,
	// 配置后该项目构建下沉到远程执行(控制机本地克隆 → 经 SSH 传工作区 → 远程容器跑;token 只在控制机)。
	targetSvc := target.New(st.DB, credVault, nil)
	// 集群目标(K8s 发布那条腿):与 targetSvc 并列,凭据同样经 credVault 即用即弃。
	kubeSvc := kube.New(st.DB, credVault)
	runnerSvc := runner.New(st.DB, targetExister{targetSvc})

	// 制品库(Story 8-16 / FR-8-16):构建后把 jar/dist 真字节归档,部署时取真字节上传目标机
	// (否则只有占位 reference,jar/dist 无法真正部署)。默认落 DB 同级 artifacts/,可经
	// PIPEWRIGHT_ARTIFACT_DIR 改。构造失败 → 降级 nil(保持旧占位行为,不中断启动)。
	var artStore *artifactstore.Store
	{
		artDir := strings.TrimSpace(os.Getenv("PIPEWRIGHT_ARTIFACT_DIR"))
		if artDir == "" {
			artDir = filepath.Join(filepath.Dir(cfg.DBPath), "artifacts")
		}
		if as, aerr := artifactstore.New(artDir); aerr == nil {
			artStore = as
			log.Printf("[artifact] 制品库已启用(归档 jar/dist 真字节供部署):%s", artDir)
		} else {
			log.Printf("[artifact] 警告:制品库不可用(%v),jar/dist 部署退回占位引用", aerr)
		}
	}

	// 代码管理区(Story 8-18 / FR-8-18):中控机维护持久 bare 镜像,每次构建增量 fetch 后从本地镜像
	// 秒级出工作区(大仓库/高频构建省时省网),并给「列分支/commit」提供数据(下方 refs 端点)。
	// 默认 DB 同级 repos/(PIPEWRIGHT_REPO_CACHE_DIR 可改);PIPEWRIGHT_NO_REPO_CACHE=1 关。
	// 任何缓存问题都回退直连网络克隆(永不让构建挂)。
	var repoCache *repocache.Cache
	if os.Getenv("PIPEWRIGHT_NO_REPO_CACHE") != "1" {
		repoDir := strings.TrimSpace(os.Getenv("PIPEWRIGHT_REPO_CACHE_DIR"))
		if repoDir == "" {
			repoDir = filepath.Join(filepath.Dir(cfg.DBPath), "repos")
		}
		if rc, rerr := repocache.New(repoDir, build.NewCloner()); rerr == nil {
			repoCache = rc
			log.Printf("[repocache] 代码管理区已启用(本地镜像+增量 fetch):%s", repoDir)
		} else {
			log.Printf("[repocache] 警告:代码管理区不可用(%v),构建退回每次直连克隆", rerr)
		}
	}

	// 构建依赖缓存(build cache · P0):script 类节点配了 cachePaths 时,执行前恢复依赖目录
	// (node_modules/.m2/.gradle 等)到工作区、执行后保存回缓存库,按 key(分支 + lockfile hash)
	// 寻址,跨 run 持久化提速。默认 DB 同级 cache/(PIPEWRIGHT_CACHE_DIR 可改);
	// PIPEWRIGHT_NO_BUILD_CACHE=1 关。缓存问题绝不让构建失败(恢复失败=冷构建,保存失败=记日志)。
	var cacheStore *buildcache.Store
	if os.Getenv("PIPEWRIGHT_NO_BUILD_CACHE") != "1" {
		cacheDir := strings.TrimSpace(os.Getenv("PIPEWRIGHT_CACHE_DIR"))
		if cacheDir == "" {
			cacheDir = filepath.Join(filepath.Dir(cfg.DBPath), "cache")
		}
		if cs, cerr := buildcache.New(cacheDir); cerr == nil {
			cacheStore = cs
			log.Printf("[buildcache] 构建依赖缓存已启用(配 cachePaths 的脚本节点跨 run 复用依赖):%s", cacheDir)
		} else {
			log.Printf("[buildcache] 警告:构建依赖缓存不可用(%v),脚本节点每次冷构建", cerr)
		}
	}

	// 项目依赖缓存(project cache · 全局零配置):本地每次容器执行都为该项目挂上固定的依赖目录
	// (Maven / npm / Go module / pip / Gradle / cargo 的家目录),跨 run 复用,流水线里不配任何东西
	// 就能避免每次重下依赖。根目录按启动形态推导:进程形态 = DB 同级 project-cache;容器(compose)
	// 形态 = TMPDIR 下的 pipewright-project-cache —— 容器形态必须让该路径在宿主与容器里**同名同路径**
	// (见 docker-compose.yml 的 ②③),否则宿主 daemon 按宿主路径解析挂载点,缓存落不到持久盘。
	// PIPEWRIGHT_PROJECT_CACHE_DIR 可显式指定,PIPEWRIGHT_NO_PROJECT_CACHE=1 关。
	// 远程 runner 不走这条(设计上不在远端机器留残);任何缓存问题绝不让构建失败。
	var projectCacheLayout *projectcache.Layout
	if os.Getenv("PIPEWRIGHT_NO_PROJECT_CACHE") != "1" {
		dir, warn := projectcache.DefaultRoot(cfg.DBPath,
			strings.TrimSpace(os.Getenv("PIPEWRIGHT_PROJECT_CACHE_DIR")),
			strings.TrimSpace(os.Getenv("TMPDIR")),
			projectcache.LikelyInContainer())
		if warn != "" {
			log.Printf("[projectcache] 警告:%s", warn)
		}
		if l, lerr := projectcache.New(dir); lerr == nil {
			projectCacheLayout = l
			log.Printf("[projectcache] 项目依赖缓存已启用(每项目一个固定目录,零配置):%s", dir)
		} else {
			log.Printf("[projectcache] 警告:项目依赖缓存不可用(%v),依赖每次重新下载", lerr)
		}
	}

	// 把代码缓存(若启用)做成 Builder 选项;未启用 → 无操作选项(保持默认直连克隆器)。
	clonerOpt := func(*build.Builder) {}
	repoFilesOpt := func(*build.Builder) {}
	var refsLister httpapi.RefsLister
	if repoCache != nil {
		clonerOpt = build.WithCloner(repoCache)
		repoFilesOpt = build.WithRepoFiles(repoCache)
		refsLister = repoCache
	}

	// 构建依赖缓存(若启用)做成 Builder 选项;未启用 → 无操作(避免 typed-nil 接口陷阱)。
	buildCacheOpt := func(*build.Builder) {}
	if cacheStore != nil {
		buildCacheOpt = build.WithBuildCache(cacheStore)
	}

	// 项目依赖缓存布局(若可用)做成 Builder 选项;未启用 → 无操作(执行侧见 nil 自动跳过,零开销)。
	projectCacheOpt := func(*build.Builder) {}
	if projectCacheLayout != nil {
		projectCacheOpt = build.WithProjectCache(projectCacheLayout)
	}

	// 工作区目录快照(buildsnap):script 构建节点执行完都采一份目录清单落库(成功也采),镜像节点只在
	// 失败时采(成功那份与同阶段 script 节点重复)。供运行详情「构建目录」面板回看 —— 既解决"产物目录
	// 配错了,却看不出到底生成在哪",也让任何一次成功运行都回得到当时的目录。
	// 采集上限深度 6 / 总计 3000 条 / 单目录 200 条,撞满上限的一份约 156KB;远程 runner 模式不采集。
	// 保留**没有独立窗口**:表带 ON DELETE CASCADE,快照跟着那条运行记录一起活、一起被
	// 设置页「运行数据保留」裁掉(默认保留最近 1000 条或一年内,满足其一即留)。
	// PIPEWRIGHT_SNAPSHOT=0 整体关闭(不采集、面板查询返回 503)。
	var snapStore *buildsnap.Store
	if os.Getenv("PIPEWRIGHT_SNAPSHOT") != "0" {
		snapStore = buildsnap.New(st.DB, buildsnap.Limits{})
	}

	// 部署服务(提前到 dag 装配前构造,供 deploy_ssh 流水线节点注入)。Story 4.6 诊断钩子复用 7-2。
	deploySvc := deploy.New(targetSvc, runSvc, deploy.WithDiagnoseHook(httpapi.NewDiagnoseHook(runSvc, aiSvc, secretSrc)), deploy.WithArtifactStore(artStore), deploy.WithKube(kubeSvc))

	// 运行执行器选择(Epic 8):**默认走 DAG 调度执行器**——它是唯一真正按 UI 配置的
	// stages/script job/deploy_ssh/notify 编排执行的运行器。只有显式 PIPEWRIGHT_RUNNER=legacy
	// 才回退旧版固定流程(clone→对仓库根 docker build→deploy,无视可视化流水线)。
	// PIPEWRIGHT_RUNNER=dag 仍受支持(向后兼容);未设或任意非 legacy 值一律 = dag。
	// DAG 模式探测不到容器 CLI(docker)时优雅回退 stub(现有逻辑,NFR-10)。
	var runnerOpts []run.PoolOption
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PIPEWRIGHT_RUNNER")), "legacy") {
		runnerOpts = buildRunnerOption(projectSvc, pipelineSettingsSvc, credVault, artStore, repoCache, buildEnvGate, projectCacheOpt, varGroupSvc, commandSvc)
		log.Printf("[run] PIPEWRIGHT_RUNNER=legacy:旧版固定流程运行器已启用(clone→对仓库根 docker build→deploy,⚠ 不执行 UI 可视化流水线 stages;如需真按流水线跑请去掉该 env)")
	} else {
		// 阶段执行体(Story 8-2):探测到容器 CLI → 注入真实阶段执行器(script 类型 job 在隔离
		// 容器内真实跑命令,复用 Builder 的 cloner+driver);否则回退 stub(优雅降级,NFR-10)。
		var dagOpts []dagrun.Option
		// 审批门 hook(Story 8-4):Gate 阶段阻塞等待人工批准/拒绝。进入等待态后 best-effort 发
		// 「需要审批」通知 + 签名审批链接(signer/PUBLIC_URL 未配则跳过通知,门行为不变)。
		approvalNotifier := httpapi.NewApprovalNotifier(notifySvc, approvalSigner, strings.TrimSpace(os.Getenv("PIPEWRIGHT_PUBLIC_URL")), runSvc)
		dagOpts = append(dagOpts, dagrun.WithGate(httpapi.NewApprovalGate(runSvc, approvalCoord, approvalStore, approvalNotifier)))
		// 「首批后暂停」确认 hook(strategy=interactive):部署节点发完首批后置 run 为等待审批,
		// 由同一个 approve/reject 端点(或签名链接)决定续发其余主机还是让它们保留旧版本。
		deployGate := httpapi.NewDeployGate(runSvc, approvalCoord, approvalStore, approvalNotifier)
		if b, berr := build.NewBuilder(projectSvc, pipelineSettingsSvc, credVault, build.WithArtifactStore(artStore), build.WithArtifactLister(runSvc.ListArtifacts), build.WithImageGC(os.Getenv("PIPEWRIGHT_NO_IMAGE_GC") != "1"), build.WithCommitRecorder(func(ctx context.Context, runID, commit string) { _ = runSvc.SetCommit(ctx, runID, commit) }), build.WithStageDeployer(deploySvc), build.WithStageNotifier(notifySvc), build.WithBuildEnvGate(buildEnvGate), build.WithDeployGate(deployGate), build.WithSnapshots(snapStore), build.WithVarGroups(varGroupSvc), build.WithLibraryCommands(commandSvc), clonerOpt, buildCacheOpt, projectCacheOpt, repoFilesOpt); berr == nil {
			// runSvc 作测试报告持久层注入(Story 8-6 / FR-8-6):script 步骤产报告 → 解析 →
			// 落库 → 质量门禁裁决(不过则阶段失败,阻断下游部署)。
			dagOpts = append(dagOpts, dagrun.WithStageExecutor(build.NewStageExecutorWithRunner(b, runSvc, runnerSvc, targetSvc)))
			log.Printf("[run] DAG 调度执行器已启用(默认;阶段按 needs 编排,真按 UI 可视化流水线 stages 执行;script 类型 job 在隔离容器真实执行,CLI=%s;PIPEWRIGHT_RUNNER=legacy 可回退旧版固定流程)", b.DriverBinary())
		} else {
			log.Printf("[run] DAG 调度执行器已启用(默认;阶段按 needs 编排,真按 UI 可视化流水线 stages 执行;⚠ 未探测到容器 CLI,阶段执行体回退 stub:%v;PIPEWRIGHT_RUNNER=legacy 可回退旧版固定流程)", berr)
		}
		// 「流水线即代码」运行时覆盖(FR-8-12):装饰器包住库内 loader——运行时若项目**开启了
		// 流水线即代码**(每项目开关 projects.pac_enabled)且仓库根含合法 `.pipewright.yml`,即用它
		// 驱动本次运行,否则一律回退库内配置(任何 YAML/拉取问题都不中断运行)。SpecLoader 现已带运行
		// 分支,故按**本次运行分支**拉取(空分支退化默认分支);库内 pipeline.Service(分支无关)经
		// dagrun.SpecLoaderFunc 适配进 branch 感知契约,其 2 参公有签名不变(其它调用方不受影响)。
		//
		// 装饰器始终挂载(每项目开关默认关 → 老项目行为不变,无需服务端 env)。历史全局开关
		// PIPEWRIGHT_PAC_RUNTIME=1 保留为**全局强开**:无视每项目开关,对所有项目尝试覆盖。
		pacGlobalOverride := strings.EqualFold(strings.TrimSpace(os.Getenv("PIPEWRIGHT_PAC_RUNTIME")), "1")
		var specLoader dagrun.SpecLoader = pacSpecLoader{pacloader.New(
			pipelineSvc,
			pacProjectLookup{projectSvc},
			pacGitAuthResolver{vault: credVault},
			pacBlobFetcher{httpapi.NewSourceReader()},
			pacGlobalOverride,
		)}
		if pacGlobalOverride {
			log.Printf("[pac] 全局强开:.pipewright.yml 覆盖对所有项目生效(PIPEWRIGHT_PAC_RUNTIME=1;无视每项目开关)")
		}
		runnerOpts = []run.PoolOption{run.WithRunner(dagrun.New(specLoader, dagOpts...))}
	}

	// 自动 HTTPS + 域名反向代理(R1):路由 CRUD + 在目标主机上经 targetSvc(SSH + docker)编排
	// Caddy(渲染 Caddyfile + reload),Caddy 自动经 Let's Encrypt(HTTP-01)签发/续期证书。
	// 复用已装配的 targetSvc(SSH 执行/上传)+ st.DB(参数化 SQL),无新顶层依赖、无 init 副作用。
	// (提前到终态钩子装配前构造:R4 预览环境终态钩子需 proxySvc + dnsSvc + previewSvc 三者就绪。)
	proxySvc := proxy.New(st.DB, targetSvc)

	// DNS 提供商集成层(R3 E3.1–E3.4):Cloudflare / DNSPod / 阿里云 DNS 接入(凭据走 vault)。
	// dnsSvc 的「创建 DNS-01 反代路由」复用 proxySvc.Create(经 proxyRouteCreator 适配,避免 import 环);
	// proxySvc 的「apply 时解析 DNS token / 校验提供商引用」复用 dnsSvc(经 dnsResolverAdapter)。
	// 两者互引经适配器在装配后晚绑,无 init 副作用、无新顶层依赖。
	dnsSvc := dnsprovider.New(st.DB, credVault, &proxyRouteCreator{proxy: proxySvc})
	if cfg, ok := proxySvc.(proxy.DNSConfigurable); ok {
		cfg.SetDNSResolver(&dnsResolverAdapter{dns: dnsSvc})
	}

	// Per-PR 预览环境(R4 E4.1 · 差异化王牌):某 PR 运行成功部署 → 在项目预览配置的根域下分配
	// pr-<n>-<proj> 预览域名(复用 R3 DNS-01 + 反代路由)。allocator 复用 dnsSvc.AllocateFQDN;
	// 回收路由复用 proxySvc.Delete。两者经适配器晚绑(避免 previewenv import dnsprovider/proxy 形成环)。
	// 根域校验复用 dnsprovider.ValidBaseDomain。优雅降级:未配 allocator / 项目未开启 → provision no-op。
	previewSvc := previewenv.New(st.DB)
	previewSvc.SetAllocator(&previewAllocator{dns: dnsSvc})
	previewSvc.SetRouteDeleter(&previewRouteDeleter{proxy: proxySvc})
	previewSvc.SetRecordDeleter(&previewRecordDeleter{dns: dnsSvc})
	previewSvc.SetBaseDomainValidator(dnsprovider.ValidBaseDomain)

	// 证书仓库(internal/cert):申请(DNS-01 自签)/ 导入 / 监控 / 发布(SSH 落点)。
	// 三条能力全部复用已装配的东西,不起新顶层依赖:私钥密封用 credVault(即用即弃,绝不进
	// 响应/审计/日志),写 TXT 用 dnsSvc(三家提供商的 _acme-challenge 记录),铺到目标机用
	// targetSvc(上传 + 跑用户逐字填的生效指令,平台不发明命令)。
	// 未接上任何一项时对应端点回人读错误(503 dns_writer_unconfigured / vault_unconfigured),
	// 而不是等一个网络超时。
	certSvc := cert.New(st.DB, credVault,
		cert.WithTXTWriter(dnsSvc),
		cert.WithPublisher(targetSvc),
		cert.WithACMEHTTPClient(&http.Client{Timeout: 30 * time.Second}))

	// 终态钩子:通知(Story 5.2)+「PR 状态回写」(Story 8-9 / FR-8-9):run 终态 → 据项目仓库
	// 识别 GitHub/Gitee → 经项目凭据回写该 commit 的提交状态(PR 检查)。
	//
	// PR 回写钩子**始终挂载**,但仅对**开启了 PR 状态检查**的项目(每项目开关 projects.pr_status_enabled)
	// 生效——老项目默认关 → 行为不变(不会意外往真实仓库回写),且无需服务端 env 即可逐项目启用。
	// 历史全局开关 PIPEWRIGHT_PR_STATUS=1 保留为**全局强开**:无视每项目开关,对所有项目回写(向后兼容)。
	// API base 可经 env 覆盖(GitHub/Gitee 企业版自托管;空则用公有云默认),无论是否全局强开均生效。
	// best-effort:失败仅记日志,不阻断 run 终态。
	terminalHook := httpapi.NewNotifyHook(runSvc, notifySvc, secretSrc)
	prStatusGlobalOverride := strings.EqualFold(strings.TrimSpace(os.Getenv("PIPEWRIGHT_PR_STATUS")), "1")
	reporter := prstatus.NewReporter(&http.Client{Timeout: 10 * time.Second}).WithBaseURLs(
		strings.TrimSpace(os.Getenv("PIPEWRIGHT_PR_STATUS_GITHUB_BASE")),
		strings.TrimSpace(os.Getenv("PIPEWRIGHT_PR_STATUS_GITEE_BASE")))
	prHook := httpapi.NewPRStatusHook(runSvc, projectSvc, credVault, reporter,
		strings.TrimSpace(os.Getenv("PIPEWRIGHT_PUBLIC_URL")), prStatusGlobalOverride)
	notify := terminalHook
	terminalHook = func(ctx context.Context, runID, finalStatus string) {
		notify(ctx, runID, finalStatus)
		prHook(ctx, runID, finalStatus)
	}
	if prStatusGlobalOverride {
		log.Printf("[prstatus] 全局强开:PR 状态回写对所有项目生效(PIPEWRIGHT_PR_STATUS=1;无视每项目开关)")
	}

	// 流水线串联终态钩子(FR-8-11):复用同一终态槽,叠加到 terminalHook 之上。
	// run 落 success → 据上游项目串联配置创建下游运行(TriggerChain);环路安全(深度门 + 路径门)
	// 在 chain.NewHook 内。深度上限经 PIPEWRIGHT_CHAIN_MAX_DEPTH 覆盖(默认 5);best-effort,
	// 失败仅记日志,绝不阻断 run 终态。
	chainMaxDepth := chain.DefaultMaxDepth
	if v := strings.TrimSpace(os.Getenv("PIPEWRIGHT_CHAIN_MAX_DEPTH")); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
			chainMaxDepth = n
		} else {
			log.Printf("[chain] 警告:PIPEWRIGHT_CHAIN_MAX_DEPTH=%q 非法(须为正整数),用默认 %d", v, chain.DefaultMaxDepth)
		}
	}
	chainHook := chain.NewHook(chainSvc, runSvc, chainMaxDepth)
	priorTerminal := terminalHook
	terminalHook = func(ctx context.Context, runID, finalStatus string) {
		priorTerminal(ctx, runID, finalStatus)
		chainHook(ctx, runID, finalStatus)
	}

	// Per-PR 预览环境分配钩子(R4 E4.1):run 落 success 且属于某 PR、其项目开启预览 → 分配预览域名。
	// best-effort + recover-safe:任何前置不满足 / 分配失败一律静默或仅记日志,绝不阻断 run 终态。
	previewHook := httpapi.NewPreviewProvisionHook(runSvc, previewSvc, proxySvc, targetSvc)
	beforePreview := terminalHook
	terminalHook = func(ctx context.Context, runID, finalStatus string) {
		beforePreview(ctx, runID, finalStatus)
		previewHook(ctx, runID, finalStatus)
	}

	// 并发/队列控制(FR-8-10):全局上限经 PIPEWRIGHT_MAX_CONCURRENT 设置(默认 = worker 数);
	// 项目级上限经 concurrencySvc(/api/projects/{id}/concurrency 配置)。突发超限的运行保持 queued
	// 排队,待槽位释放再调度(FIFO)。非法/未设 env → 0,pool 回落到默认行为(仅受全局上限)。
	maxConcurrent := 0
	if v := strings.TrimSpace(os.Getenv("PIPEWRIGHT_MAX_CONCURRENT")); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
			maxConcurrent = n
		} else {
			log.Printf("[run] 警告:PIPEWRIGHT_MAX_CONCURRENT=%q 非法(须为正整数),忽略", v)
		}
	}

	pool := run.NewWorkerPool(runSvc,
		append(runnerOpts,
			run.WithDiagnoseHook(httpapi.NewDiagnoseHook(runSvc, aiSvc, secretSrc)),
			// per-run 日志脱敏:每个 run 构建登记了该 run 真实凭据的 Masker(红线修)。
			run.WithLogMaskerFunc(secretSrc.MaskerForRun),
			// best-effort 终态钩子(通知 + 可选 PR 状态回写)。未配路由的事件不发送;绝不阻断 run 终态。
			run.WithNotifyHook(terminalHook),
			// 并发/队列控制(FR-8-10):全局上限 + 项目级上限准入。
			run.WithMaxConcurrent(maxConcurrent),
			run.WithConcurrencyLimits(concurrencySvc),
		)...,
	)
	pool.Start()
	log.Printf("[run] worker pool started")

	// 装配并启动定时(cron)调度器(Story 8-6):分钟粒度扫描启用的项目 cron,到点经 run.Service
	// 创建「定时」触发的运行(入 pool 调度)。同一项目同一分钟去重;表达式非法的项目跳过。
	// 无启用配置时空转无副作用。优雅停机随 worker pool 停。
	cronScheduler := cron.NewScheduler(cronSvc, httpapi.NewScheduledRunCreator(runSvc))
	cronScheduler.Start(context.Background())
	log.Printf("[cron] 定时调度器已启动")

	// 运行数据保留清理器:按 retention_config 策略定期裁剪过期终态运行(连带其日志/步骤/产物/
	// 构建目录快照),防止无限增长撑爆磁盘。0082 起对全新实例默认开启(全局最近 1000 条 + 365 天,
	// 满足其一即保留);手工调过的旧实例保持原状,不会被升级翻开。
	// 每轮裁剪后顺带回收制品库的孤儿字节:裁掉的运行带走了 run_artifacts 行,而产物字节在
	// <artifacts>/<hash 前缀>/ 下没人动(内容寻址库只去重、不失效),不扫就永远占着盘。
	retentionSvc := retention.NewService(st.DB)
	retentionSweeper := retention.NewSweeper(retentionSvc, time.Hour)
	if artStore != nil {
		retentionSweeper.WithOrphans(retention.NewArtifactGC(st.DB, artStore, retention.DefaultArtifactGrace))
	}
	retentionSweeper.Start(context.Background())

	// 容器页主机卡片的「置顶 + 手动顺序」:每人一份,存在 server_view_prefs(迁移 0093)。
	// 不进 servers 表是因为这是看的人的习惯,不是主机的属性 —— 谁也不能把自己的排序偏好强加给别人。
	serverPrefSvc := serverpref.NewService(st.DB)
	// 项目页卡片的「手动顺序」:同样每人一份,存在 project_view_prefs(迁移 0094)。
	projectPrefSvc := projectpref.NewService(st.DB)
	log.Printf("[retention] 保留清理器已启动(每小时一扫;口径见设置页「运行数据保留」)")
	if artStore != nil {
		log.Printf("[retention] 制品库孤儿字节回收已挂上(每轮清理后扫一次;无 run_artifacts 引用且落盘超过 %s 才删)", retention.DefaultArtifactGrace)
	}

	// 工作区快照没有独立清理器:随运行记录保留,由上方保留清理器级联删表(见 workspace_snapshot.go)。
	if snapStore != nil {
		log.Printf("[buildsnap] 工作区目录快照已启用(每个构建节点执行完各采一份;随运行记录保留,PIPEWRIGHT_SNAPSHOT=0 关闭)")
	} else {
		log.Printf("[buildsnap] 工作区目录快照已按 PIPEWRIGHT_SNAPSHOT=0 关闭(构建不再采集目录清单)")
	}

	// Per-PR 预览环境自动回收器(R4 E4.1 收尾):按固定间隔遍历 active 预览环境,查其 PR 是否
	// 已 closed/merged,**确证已终结**才回收(删路由 + 标记 reclaimed)。安全铁律:一切不确定不回收
	// (API 错误 / 缺凭据 / 未知平台 → unknown → 跳过)。间隔经 PIPEWRIGHT_PREVIEW_SWEEP_INTERVAL
	// 覆盖(Go duration,如 "10m";默认 5m);PR 状态读取的 API base 复用 PR 回写的同名 env 覆盖。
	// checker 复用项目凭据(vault)+ 仓库地址识别 GitHub/Gitee;无凭据/未知平台时自动降级为不回收。
	previewSweepInterval := 5 * time.Minute
	if v := strings.TrimSpace(os.Getenv("PIPEWRIGHT_PREVIEW_SWEEP_INTERVAL")); v != "" {
		if d, perr := time.ParseDuration(v); perr == nil && d > 0 {
			previewSweepInterval = d
		} else {
			log.Printf("[previewenv] 警告:PIPEWRIGHT_PREVIEW_SWEEP_INTERVAL=%q 非法(须为正 Go duration),用默认 %s", v, previewSweepInterval)
		}
	}
	previewChecker := previewenv.NewPRStateChecker(
		&previewRepoResolver{projects: projectSvc, vault: credVault},
		&http.Client{Timeout: 10 * time.Second},
	).WithBaseURLs(
		strings.TrimSpace(os.Getenv("PIPEWRIGHT_PR_STATUS_GITHUB_BASE")),
		strings.TrimSpace(os.Getenv("PIPEWRIGHT_PR_STATUS_GITEE_BASE")))
	previewSweeper := previewenv.NewSweeper(previewSvc, previewChecker, previewSweepInterval)
	previewSweeper.Start(context.Background())
	log.Printf("[previewenv] 预览环境自动回收器已启动(每 %s 一扫;仅回收确证 PR 已关闭/合并的环境)", previewSweepInterval)

	// 证书到期监控器:每轮扫全部证书,把落在续期窗口(30 天)内且开了自动续期的 acme 证书就地
	// 续期、按落点配置自动铺发,并通过通知事件说出去(cert_expiring / cert_renewed /
	// cert_renew_failed,7 天节流,见 internal/cert/monitor.go)。
	// 后台**只续不首签**:登记了但还没签出正文的证书一律不动,首次签发必须是用户明确点的。
	// 默认每天按页面设置的检查时间(默认 09:00,服务器本地时间)扫一轮;env
	// PIPEWRIGHT_CERT_MONITOR_INTERVAL(整数秒)可改回固定间隔模式,置 0 关闭定时
	// (页面「立即检查」与每张证书自己的「签发」按钮都仍可手动触发)。
	var certMonitor *cert.Monitor
	certMonitorDisabled := false
	if raw := strings.TrimSpace(os.Getenv("PIPEWRIGHT_CERT_MONITOR_INTERVAL")); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil {
			log.Printf("[config] PIPEWRIGHT_CERT_MONITOR_INTERVAL=%q 非法(应为整数秒),用默认每日定时", raw)
		} else if n <= 0 {
			certMonitorDisabled = true
		} else {
			certMonitorInterval := time.Duration(n) * time.Second
			certMonitor = cert.NewIntervalMonitor(certSvc, httpapi.NewCertNotifier(notifySvc), certMonitorInterval)
			log.Printf("[cert] 到期监控已启动(按 env 固定间隔每 %s 一扫;续期窗口 %s,提醒节流 %s)",
				certMonitorInterval, cert.IssuanceWindow, cert.ReminderInterval)
		}
	}
	if certMonitor == nil && !certMonitorDisabled {
		certMonitor = cert.NewMonitor(certSvc, httpapi.NewCertNotifier(notifySvc))
		certMonitor.Start(context.Background())
		log.Printf("[cert] 到期监控已启动(每天按设置时间巡检,默认 %s;续期窗口 %s,提醒节流 %s)",
			cert.DefaultCheckTime, cert.IssuanceWindow, cert.ReminderInterval)
	} else if certMonitor != nil {
		certMonitor.Start(context.Background())
	} else {
		log.Printf("[cert] 到期监控已按 PIPEWRIGHT_CERT_MONITOR_INTERVAL=0 关闭(仍可手动签发/发布/立即检查)")
	}

	// 装配只读源码读取器(Story 3.6;FR-4 预埋):go-git 浅克隆读 tree/blob;严格 SSRF 收口;
	// 克隆失败优雅降级(不致命)。无 init 副作用/不驻留。
	sourceReader := httpapi.NewSourceReader()

	// 装配目标服务器服务(Story 4.1;internal/target,FR-14):通用 SSH exec/session 基座,
	// 供 Epic 4 部署 + Epic 6 运维共享。SSH 私钥/口令经 vault 即用即弃,绝不入库/日志/响应/错误。
	// dialer 传 nil → 使用默认 x/crypto/ssh 实现(无宿主依赖,不驻留)。master key 未配置时
	// Exec/Test 降级为明确错误(不 panic)。

	// 装配部署执行服务(Story 4.2;internal/deploy,FR-10):把成功运行的产物经 SSH 部署到目标机。
	// 部署命令 array 化经 targetSvc.Exec 执行(AC-SEC-02,不拼 shell);每机结果落 deploy_targets,
	// 据结果更新 run 终态(success/partial_failed/failed)。复用已装配的 targetSvc + runSvc,无新顶层依赖。
	// (notifySvc 已在 pool 装配前声明〔Story 5.2 注入 NotifyHook〕,此处不重复。)
	// Story 4.6(FR-22 种子):注入诊断钩子 → 部署失败(failed/partial_failed)合成失败日志 +
	// best-effort 触发 7-2 AI 诊断,让诊断飞轮覆盖部署失败(而非只覆盖构建失败)。复用 7-2 NewDiagnoseHook。
	// (deploySvc 已提前在 dag 装配前构造,供 deploy_ssh 流水线节点注入;此处不重复。)

	// 装配可配置异常检测服务(Story 6.5;FR-23):按阈值规则对服务器指标做检测,命中产告警入库。
	// 检测复用 6-1 指标采集(NewAnomalyCollector 适配 collectServerMetrics);不可达/指标 null 的
	// 服务器跳过(不误报)。复用已装配的 targetSvc(采集),无新顶层依赖;无 init 副作用/不起轮询。
	// 告警去重窗口(同「服务器×规则条件」最小间隔):env PIPEWRIGHT_ANOMALY_COOLDOWN(秒)覆盖,默认 600s。
	anomalyCooldown := envDurationSeconds("PIPEWRIGHT_ANOMALY_COOLDOWN", 600*time.Second)
	// 定时检测间隔:env PIPEWRIGHT_ANOMALY_INTERVAL(秒)覆盖,默认 60s;置 0 关闭定时(仅手动)。
	// 在此提前算出(httpapi 经 WithAnomalyConfig 暴露给前端显示节奏 + 下方定时器复用)。
	anomalyInterval := envDurationSeconds("PIPEWRIGHT_ANOMALY_INTERVAL", 60*time.Second)
	anomalySvc := anomaly.New(st.DB, httpapi.NewAnomalyCollector(targetSvc),
		anomaly.WithNotifier(httpapi.NewAnomalyNotifier(notifySvc)),
		anomaly.WithCooldown(anomalyCooldown),
	)

	// 服务器指标时序历史(异常检测「看趋势」折线图数据源):后台采样器复用 6-1 采集周期性写样本,
	// 按保留窗口清理。采样间隔 env PIPEWRIGHT_METRICS_SAMPLE_INTERVAL(秒,默认 60;0 关闭采样),
	// 保留天数 env PIPEWRIGHT_METRICS_RETENTION_DAYS(默认 7)。
	metricsHist := metrics.New(st.DB)
	metricsSampleInterval := envDurationSeconds("PIPEWRIGHT_METRICS_SAMPLE_INTERVAL", 60*time.Second)
	metricsRetentionDays := 7
	if v := strings.TrimSpace(os.Getenv("PIPEWRIGHT_METRICS_RETENTION_DAYS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			metricsRetentionDays = n
		}
	}
	metricsSampleCollector := httpapi.NewAnomalyCollector(targetSvc)

	// 状态页指标快照缓存:后台按 PIPEWRIGHT_SERVER_METRICS_INTERVAL(默认 60s)统一采一轮,
	// /api/servers[/{id}]/metrics 只读缓存 —— 开几个前端都是同一份采集,采集时刻也由后端定。
	// 置 0 关闭后台采集(端点回退为按请求采集,仅调试用)。
	serverMetricsInterval := envDurationSeconds("PIPEWRIGHT_SERVER_METRICS_INTERVAL", 60*time.Second)
	var serverMetricsCache *httpapi.MetricsCache
	if serverMetricsInterval > 0 {
		serverMetricsCache = httpapi.NewMetricsCache(targetSvc)
	}

	// 装配多 provider OAuth 凭据接入服务(连接 Gitee/GitHub/GitLab/自建):复用 vault secretbox 加密
	// OAuth 应用 client_secret(密文入库);OAuth 拿到的 access_token 经 vault.Create 存成 git_token 凭据,
	// 之后克隆/构建直接复用(无需改克隆逻辑)。Exchange 兑换用带超时的注入 HTTP 客户端(~10s);
	// state CSRF 短期内存绑会话。master key 未配置时涉及密钥的操作降级为明确错误(不 panic)。
	oauthSvc := oauth.New(st.DB, credVault, &http.Client{Timeout: 10 * time.Second})
	// OAuth 登录(「用 git 平台账号登录本平台」):把外部稳定身份 (provider, external_id) 映射到
	// 本地 users 行,并按域名白名单决定是否自动建号(JIT,角色 viewer)。与上面那条「取 git token
	// 凭据」的流刻意分开:两张配置表、两个回调地址,一个 OAuth 应用只登记一个回调,互不牵制。
	//
	// 第 4 个参数是「登录即同步凭据」的落点:master key 没配时传 nil 而不是一个注定报错的保险库,
	// 因为同步凭据要加密 —— 没有密钥就没有这条能力,登录退回「只登进来、不产出凭据」的原样。
	var gitCredStore identity.GitCredentialStore
	if masterKey != nil {
		gitCredStore = credVault
	}
	identitySvc := identity.NewService(st.DB, usersSvc, oauthSvc, gitCredStore)

	// v6.2 阶段 15:镜像检查器(构建环境服务本身在上方与预置目录一起装配)。
	// credRef 让 Checker 在 ManualPull 时按 credential_id 取凭据做 docker login。
	credRef := buildenv.NewVaultCredentialRefetch(credVault)
	bin := strings.TrimSpace(strings.ToLower(os.Getenv("PIPEWRIGHT_BUILDER")))
	if bin == "" || bin == "auto" {
		bin = "docker" // 默认 docker;auto 由 build 包检测,checker 不知道,固定 docker
	}
	checker := buildenv.NewChecker(buildEnvRepo, credRef, bin, cfg.CheckConcurrency, cfg.CheckTimeout)
	// 导入要把文件里的「启用意图」落成可用状态:先真检查一次镜像,可用才过三态门。
	buildEnvSvc.WithChecker(checker)
	// v6.2 阶段 15:启动后自动检查所有 build_env 镜像(默认 true;可由 PIPEWRIGHT_AUTO_CHECK_ON_START=false 关闭)。
	// StartAutoCheck 内部异步且自管超时:这里必须传长期有效的 ctx,
	// 不能带 defer cancel —— 之前 30s ctx 在调用返回即被取消,启动检查全部失败。
	if cfg.AutoCheckOnStart {
		checker.StartAutoCheck(context.Background())
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           httpapi.New(webFS, authSvc, httpapi.WithVault(credVault), httpapi.WithProjects(projectSvc), httpapi.WithProjectCopy(projectCopySvc), httpapi.WithTriggers(triggerSvc), httpapi.WithPipelines(pipelineSvc), httpapi.WithPipelineSettings(pipelineSettingsSvc), httpapi.WithRuns(runSvc, pool), httpapi.WithWebhooks(webhookReceiver), httpapi.WithAudit(auditRec), httpapi.WithAccount(authSvc), httpapi.WithAISettings(aiSvc), httpapi.WithAIGenerate(repoAnalyzer), httpapi.WithRunDiff(runDiffer), httpapi.WithSource(sourceReader), httpapi.WithRefs(refsLister), httpapi.WithProjectCache(repoCache, projectCacheLayout), httpapi.WithArtifactStore(artStore), httpapi.WithSnapshots(snapStore), httpapi.WithServers(targetSvc), httpapi.WithKubeClusters(kubeSvc), httpapi.WithRunnerConfig(runnerSvc), httpapi.WithDeploy(deploySvc), httpapi.WithNotifications(notifySvc), httpapi.WithRetention(retentionSvc), httpapi.WithServerPrefs(serverPrefSvc), httpapi.WithProjectPrefs(projectPrefSvc), httpapi.WithProxy(proxySvc), httpapi.WithDNSProviders(dnsSvc), httpapi.WithCerts(certSvc), httpapi.WithPreviewEnvs(previewSvc), httpapi.WithDiagnosisFeedback(feedbackSvc), httpapi.WithAnomaly(anomalySvc), httpapi.WithAnomalyConfig(int(anomalyInterval.Seconds()), int(anomalyCooldown.Seconds())), httpapi.WithMetricsHistory(metricsHist), httpapi.WithServerMetricsCache(serverMetricsCache), httpapi.WithSecretSource(secretSrc), httpapi.WithOAuth(oauthSvc), httpapi.WithOAuthLogin(identitySvc, authSvc), httpapi.WithCron(cronSvc), httpapi.WithChain(chainSvc), httpapi.WithApprovals(approvalCoord, approvalStore), httpapi.WithApprovalLinks(approvalSigner), httpapi.WithConcurrency(concurrencySvc), httpapi.WithParameters(parameterSvc), httpapi.WithPromotion(promotionStore), httpapi.WithEnvironments(environmentsSvc), httpapi.WithDoraMetrics(doraMetricsSvc), httpapi.WithTemplates(templateSvc), httpapi.WithVariableGroups(varGroupSvc), httpapi.WithCustomNodes(customNodeSvc), httpapi.WithLibraryCommands(commandSvc), httpapi.WithBuildEnvs(buildEnvSvc, checker), httpapi.WithConfigProfiles(cpSvc), httpapi.WithUsers(usersSvc), httpapi.WithAPITokens(apiTokenSvc), httpapi.WithGroups(groupSvc), httpapi.WithServiceCatalog(serviceCatalogSvc), httpapi.WithRoles(roleSvc), httpapi.WithAccess(accessSvc)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// WriteTimeout 置 0:SSE 长连接(/api/runs/{id}/events)不可被写超时切断;
		// 各非流式 handler 自身在合理时间内完成,慢响应风险由 ReadTimeout/IdleTimeout 兜底。
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}

	// 优雅停机:SIGINT/SIGTERM 后 Shutdown,放行在途请求并让 defer st.Close() 生效。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 异常检测定时器(Story 6.5 增强):周期性 Check → 命中产告警 + best-effort 通知(去重已在服务内)。
	// 间隔 env PIPEWRIGHT_ANOMALY_INTERVAL(秒)覆盖,默认 60s;置 "0" 关闭定时(仍可手动「立即检测」)。
	// 无 enabled 规则时 Check 提前返回(不采集),故空载零开销。随 ctx 取消(停机)退出。
	if anomalyInterval > 0 {
		go func() {
			ticker := time.NewTicker(anomalyInterval)
			defer ticker.Stop()
			log.Printf("[anomaly] 定时检测已启用,间隔 %s", anomalyInterval)
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if _, err := anomalySvc.Check(ctx); err != nil && ctx.Err() == nil {
						log.Printf("[anomaly] 定时检测失败(已跳过本轮):%v", err)
					}
				}
			}
		}()
	}

	// 指标时序采样器(异常检测「看趋势」数据源):每 metricsSampleInterval 采集一次写时序历史,
	// 并按保留窗口清理旧样本。独立于异常检测(无规则也采样),随 ctx 停机退出。置 0 关闭采样。
	if metricsSampleInterval > 0 {
		go func() {
			ticker := time.NewTicker(metricsSampleInterval)
			defer ticker.Stop()
			log.Printf("[metrics] 指标采样已启用,间隔 %s,保留 %d 天", metricsSampleInterval, metricsRetentionDays)
			for {
				select {
				case <-ctx.Done():
					return
				case t := <-ticker.C:
					snaps, err := metricsSampleCollector.Collect(ctx, nil)
					if err != nil {
						if ctx.Err() == nil {
							log.Printf("[metrics] 采样失败(已跳过本轮):%v", err)
						}
						continue
					}
					if err := metricsHist.Record(ctx, httpapi.SamplesFromSnapshots(snaps, t.UTC())); err != nil && ctx.Err() == nil {
						log.Printf("[metrics] 写采样失败:%v", err)
					}
					// 顺手清理过期样本(保留窗口外)。
					if n, err := metricsHist.Sweep(ctx, t.UTC().AddDate(0, 0, -metricsRetentionDays)); err != nil && ctx.Err() == nil {
						log.Printf("[metrics] 清理过期样本失败:%v", err)
					} else if n > 0 {
						log.Printf("[metrics] 清理过期样本 %d 行", n)
					}
				}
			}
		}()
	}

	// 状态页指标缓存:启动即先采一轮(首屏不等一个周期),之后按 serverMetricsInterval 刷新。
	// 采集失败只标记该台 stale,不覆盖上一次成功快照(见 MetricsCache)。
	if serverMetricsCache != nil {
		go func() {
			log.Printf("[metrics] 状态页指标缓存已启用,间隔 %s", serverMetricsInterval)
			serverMetricsCache.Run(ctx, serverMetricsInterval)
		}()
	}

	// 「登录即同步凭据」的续期扫描:OAuth 换来的 git 令牌大多有时效,到期那天流水线会
	// 突然克隆失败。这里按 RefreshLead(30 分钟)提前用 refresh_token 续上,续不动的
	// 把凭据备注成人读原因(见 internal/identity/gitcred.go)。
	// 间隔 env PIPEWRIGHT_GIT_CRED_REFRESH_INTERVAL(整数秒)覆盖,默认 30 分钟;置 0 关闭定时
	// (下次登录本身就会轮换凭据,关掉只是「不再自动续」)。
	// 没配 master key(gitCredStore 为 nil)时压根不启动:那条路上没有任何东西可续。
	gitCredRefreshInterval := envDurationSeconds("PIPEWRIGHT_GIT_CRED_REFRESH_INTERVAL", 30*time.Minute)
	if gitCredRefreshInterval > 0 && gitCredStore != nil {
		go func() {
			ticker := time.NewTicker(gitCredRefreshInterval)
			defer ticker.Stop()
			// 启动后先扫一轮:重启之前就已经到期的令牌,不该等到下一个整点才有人管。
			// 触发后置 nil —— select 里的 nil 通道永久阻塞,正好表示「这一轮已经过去」。
			var first <-chan time.Time = time.After(10 * time.Second)
			log.Printf("[identity] git 凭据续期扫描已启用,间隔 %s(到期前 %s 开始续)",
				gitCredRefreshInterval, identity.RefreshLead)
			for {
				select {
				case <-ctx.Done():
					return
				case <-first:
					first = nil
				case <-ticker.C:
				}
				if _, _, err := identitySvc.RefreshGrants(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[identity] git 凭据续期扫描失败(已跳过本轮):%v", err)
				}
			}
		}()
	}

	go func() {
		log.Printf("pipewright listening on %s", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}()

	<-ctx.Done()
	stop()
	log.Printf("shutting down…")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown failed: %v", err)
	}
	// HTTP 停机后停 worker pool:取消在途运行执行,等 worker 退出(随 shutdownCtx 超时)。
	cronScheduler.Stop()
	retentionSweeper.Stop()
	previewSweeper.Stop()
	if certMonitor != nil {
		certMonitor.Stop()
	}
	pool.Stop(shutdownCtx)
	log.Printf("[run] worker pool stopped")
}

// listenAddrFromArgs 用 --addr / --port 覆盖基础监听地址(base 通常来自 PIPEWRIGHT_ADDR)。
// `--addr :9090` 与 `--addr=:9090` 都收,单横线同样有效(照顾 Windows 的 `-port 9090` 写法);
// --port 只替换端口、保留主机部分,因此与 --addr 同时出现时结果也与书写顺序无关。
func listenAddrFromArgs(args []string, base string) (string, error) {
	addr, port := base, ""
	for i := 0; i < len(args); i++ {
		name, value, isFlag := splitArgFlag(args[i])
		if !isFlag {
			continue
		}
		switch name {
		case "addr":
			v, err := argValue(args, &i, value, name)
			if err != nil {
				return "", err
			}
			if _, _, err := net.SplitHostPort(v); err != nil {
				return "", fmt.Errorf("--addr 要写成 主机:端口(监听所有网卡把主机留空,如 :9090):%q", v)
			}
			addr = v
		case "port":
			v, err := argValue(args, &i, value, name)
			if err != nil {
				return "", err
			}
			if _, err := strconv.Atoi(v); err != nil {
				return "", fmt.Errorf("--port 要是一个数字端口:%q", v)
			}
			port = v
		}
	}
	if port == "" {
		return addr, nil
	}
	host := ""
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	} else if addr != "" {
		host = addr // 地址里没带端口(如 PIPEWRIGHT_ADDR=localhost)时整体当主机看待
	}
	return net.JoinHostPort(host, port), nil
}

// splitArgFlag 拆出参数名和 `=` 形式的值;不带前导横线的 token 不是参数。
func splitArgFlag(a string) (name, value string, isFlag bool) {
	if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
		return "", "", false
	}
	trimmed := strings.TrimLeft(a, "-")
	if eq := strings.IndexByte(trimmed, '='); eq >= 0 {
		return trimmed[:eq], trimmed[eq+1:], true
	}
	return trimmed, "", true
}

// argValue 取值:`--x=v` 直接用 v,否则消费后一个 token(`--x v`)。
func argValue(args []string, i *int, value, name string) (string, error) {
	if value != "" {
		return value, nil
	}
	if *i+1 >= len(args) || strings.HasPrefix(args[*i+1], "-") {
		return "", fmt.Errorf("--%s 缺值,例:pipewright --%s :9090", name, name)
	}
	*i++
	return args[*i], nil
}

// envDurationSeconds 读取 name 环境变量(整数秒)为 time.Duration;未设/非法 → def。
// 显式 "0"(或负)→ 0(调用方据此关闭对应定时任务)。
func envDurationSeconds(name string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		log.Printf("[config] %s=%q 非法(应为整数秒),用默认 %s", name, v, def)
		return def
	}
	if n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// ── 「流水线即代码」运行时覆盖适配器(FR-8-12)──────────────────────────────────
// 把既有领域服务桥接到 pacloader 的小接口,使 pacloader 不反向 import project/vault/httpapi。

// pacProjectLookup 把 project.Service 适配为 pacloader.ProjectLookup(取仓库/凭据/默认分支)。
type pacProjectLookup struct{ svc project.Service }

func (p pacProjectLookup) Lookup(ctx context.Context, projectID string) (pacloader.ProjectInfo, error) {
	proj, err := p.svc.Get(ctx, projectID)
	if err != nil {
		return pacloader.ProjectInfo{}, err
	}
	return pacloader.ProjectInfo{
		RepoURL:       proj.RepoURL,
		CredentialID:  proj.CredentialID,
		DefaultBranch: proj.DefaultBranch,
		PacEnabled:    proj.PacEnabled,
	}, nil
}

type pacGitAuthResolver struct{ vault vault.Vault }

func (r pacGitAuthResolver) GetGitAuth(credentialID string) (string, string, error) {
	auth, err := r.vault.GetGitAuth(credentialID)
	if err != nil {
		return "", "", err
	}
	return auth.Username, auth.Token, nil
}

// pacBlobFetcher adapts SourceReader for pacloader without exposing credentials.
type pacBlobFetcher struct{ reader httpapi.SourceReader }

func (b pacBlobFetcher) FetchBlob(ctx context.Context, repoURL, username, token, ref, file string) (string, bool, error) {
	blob, err := b.reader.Blob(ctx, repoURL, username, token, ref, file)
	if err != nil {
		return "", false, err
	}
	return blob.Content, blob.Degraded, nil
}

// pacSpecLoader 把 *pacloader.Loader 适配为 dagrun.SpecLoader:转换其同形的 SpecSource
// (配置来源可见性 · Slice 2)。pacloader 不反向 import dagrun(避免环),故来源结构在 main 处转换。
type pacSpecLoader struct{ inner *pacloader.Loader }

func (l pacSpecLoader) Get(ctx context.Context, projectID, branch string) (*pipeline.Config, dagrun.SpecSource, error) {
	cfg, src, err := l.inner.Get(ctx, projectID, branch)
	return cfg, dagrun.SpecSource{
		FromRepo:       src.FromRepo,
		Ref:            src.Ref,
		File:           src.File,
		FallbackReason: src.FallbackReason,
	}, err
}

// buildRunnerOption 按 PIPEWRIGHT_BUILDER 开关返回注入 pool 的运行执行器选项(Story 3-3/3-5)。
//
//   - real :强制真实 Builder;构造失败(无容器 CLI)直接 fail-fast(用户显式要真实却没环境,应明确报错)。
//   - stub :不注入 WithRunner(pool 默认 StubRunner),返回空选项。
//   - 其它/缺省 auto:尝试构造真实 Builder,探测不到容器 CLI 时回退桩(优雅降级,NFR-10)。
//
// 返回 []run.PoolOption(可能为空):空 ⇒ 用 pool 默认 StubRunner。
func buildRunnerOption(projectSvc project.Service, settingsSvc pipeline.SettingsService, v vault.Vault, artStore *artifactstore.Store, repoCache *repocache.Cache, envGate pipeline.BuildEnvGate, projectCacheOpt build.BuilderOption, varGroups library.VarGroupService, cmds library.CommandService) []run.PoolOption {
	clonerOpt := func(*build.Builder) {}
	if repoCache != nil {
		clonerOpt = build.WithCloner(repoCache)
	}
	libraryOpts := []build.BuilderOption{build.WithVarGroups(varGroups), build.WithLibraryCommands(cmds)}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("PIPEWRIGHT_BUILDER")))
	switch mode {
	case "stub":
		log.Printf("[build] PIPEWRIGHT_BUILDER=stub:使用桩 runner(合成日志,不碰容器)")
		return nil
	case "real":
		opts := append([]build.BuilderOption{build.WithArtifactStore(artStore), build.WithImageGC(os.Getenv("PIPEWRIGHT_NO_IMAGE_GC") != "1"), build.WithBuildEnvGate(envGate), clonerOpt, projectCacheOpt}, libraryOpts...)
		b, err := build.NewBuilder(projectSvc, settingsSvc, v, opts...)
		if err != nil {
			log.Fatalf("[build] PIPEWRIGHT_BUILDER=real 但构建器不可用:%v", err)
		}
		log.Printf("[build] 真实隔离构建器已启用(容器 CLI=%s)", b.DriverBinary())
		return []run.PoolOption{run.WithRunner(b)}
	default:
		opts := append([]build.BuilderOption{build.WithArtifactStore(artStore), build.WithImageGC(os.Getenv("PIPEWRIGHT_NO_IMAGE_GC") != "1"), build.WithBuildEnvGate(envGate), clonerOpt, projectCacheOpt}, libraryOpts...)
		b, err := build.NewBuilder(projectSvc, settingsSvc, v, opts...)
		if err != nil {
			log.Printf("[build] 未探测到容器 CLI(docker/nerdctl/podman),回退桩 runner(PIPEWRIGHT_BUILDER=real 可强制要求真实):%v", err)
			return nil
		}
		log.Printf("[build] auto:真实隔离构建器已启用(容器 CLI=%s)", b.DriverBinary())
		return []run.PoolOption{run.WithRunner(b)}
	}
}

// targetExister 把 target.Service 适配为 runner.ServerExister(Get 无错即存在),供 runner 配置校验。
type targetExister struct{ svc target.Service }

func (t targetExister) Exists(ctx context.Context, id string) bool {
	_, err := t.svc.Get(ctx, id)
	return err == nil
}

// proxyRouteCreator 适配 dnsprovider.RouteCreator:把「创建 DNS-01 反代路由」下沉到 proxy.Service.Create
// (带 DNS 提供商引用)。避免 dnsprovider import proxy 形成环 —— 适配器在 main 装配层桥接。
type proxyRouteCreator struct{ proxy proxy.Service }

func (c *proxyRouteCreator) CreateDNS01Route(ctx context.Context, in dnsprovider.CreateDNS01RouteInput) (string, error) {
	route, err := c.proxy.Create(ctx, proxy.CreateInput{
		ServerID:          in.ServerID,
		Domain:            in.Domain,
		UpstreamContainer: in.UpstreamContainer,
		UpstreamPort:      in.UpstreamPort,
		UpstreamKind:      in.UpstreamKind,
		DNSProviderID:     in.DNSProviderID,
	})
	if err != nil {
		return "", err
	}
	return route.ID, nil
}

// dnsResolverAdapter 适配 proxy.DNSResolver:把「按提供商 id 取 (类型, token) / 取类型」下沉到
// dnsprovider.Service。token 仅在 proxy apply 渲染时取一次,即用即弃。
type dnsResolverAdapter struct{ dns dnsprovider.Service }

func (a *dnsResolverAdapter) Resolve(ctx context.Context, providerID string) (string, string, bool, error) {
	return a.dns.ResolveToken(ctx, providerID)
}

func (a *dnsResolverAdapter) ProviderType(ctx context.Context, providerID string) (string, bool, error) {
	return a.dns.ProviderType(ctx, providerID)
}

// previewAllocator 适配 previewenv.Allocator:把「为指定 FQDN 分配 DNS-01 反代路由」下沉到
// dnsprovider.AllocateFQDN(R4 E4.1 预览域名 pr-<n>-<proj>.base)。避免 previewenv import dnsprovider 形成环。
type previewAllocator struct{ dns dnsprovider.Service }

func (a *previewAllocator) Allocate(ctx context.Context, in previewenv.AllocateInput) (string, error) {
	ref, err := a.dns.AllocateFQDN(ctx, dnsprovider.AllocateInput{
		ProviderID:        in.ProviderID,
		ServerID:          in.ServerID,
		UpstreamContainer: in.UpstreamContainer,
		UpstreamPort:      in.UpstreamPort,
		HostIP:            in.HostIP,
		Subdomain:         in.Subdomain,
	})
	if err != nil {
		return "", err
	}
	return ref.RouteID, nil
}

// previewRouteDeleter 适配 previewenv.RouteDeleter:回收预览环境时把「删反代路由」下沉到
// proxy.Service.Delete(摘除 Caddyfile 路由 + reload)。避免 previewenv import proxy 形成环。
type previewRouteDeleter struct{ proxy proxy.Service }

func (d *previewRouteDeleter) DeleteRoute(ctx context.Context, routeID string) error {
	return d.proxy.Delete(ctx, routeID)
}

// previewRecordDeleter 适配 previewenv.RecordDeleter:回收预览环境时删该子域名的 DNS A 记录。
type previewRecordDeleter struct{ dns dnsprovider.Service }

func (d *previewRecordDeleter) DeleteRecord(ctx context.Context, providerID, fqdn string) error {
	return d.dns.DeleteSubdomainRecord(ctx, providerID, fqdn)
}

// previewRepoResolver 适配 previewenv.ProjectRepoResolver:把项目 id 解析为「仓库地址 + 平台令牌」,
// 供自动回收 sweeper 据此查 PR 状态。token 经 vault 即取即用,绝不进 URL/日志。
// 避免 previewenv import project/vault 形成环。
type previewRepoResolver struct {
	projects project.Service
	vault    vault.Vault
}

func (r *previewRepoResolver) Resolve(ctx context.Context, projectID string) (string, string, error) {
	proj, err := r.projects.Get(ctx, projectID)
	if err != nil {
		return "", "", err
	}
	token := ""
	if r.vault != nil && strings.TrimSpace(proj.CredentialID) != "" {
		if tok, terr := r.vault.Reveal(proj.CredentialID); terr == nil {
			token = tok
		}
	}
	return proj.RepoURL, token, nil
}
