// Package httpapi is the single outward-facing surface of the platform.
// Domain packages never touch HTTP directly; they are wired in here.
package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/fuuhoo/pipewright/internal/access"
	"github.com/fuuhoo/pipewright/internal/ai"
	"github.com/fuuhoo/pipewright/internal/anomaly"
	"github.com/fuuhoo/pipewright/internal/apitoken"
	"github.com/fuuhoo/pipewright/internal/approval"
	"github.com/fuuhoo/pipewright/internal/artifactstore"
	"github.com/fuuhoo/pipewright/internal/audit"
	"github.com/fuuhoo/pipewright/internal/auth"
	"github.com/fuuhoo/pipewright/internal/buildenv"
	"github.com/fuuhoo/pipewright/internal/buildsnap"
	"github.com/fuuhoo/pipewright/internal/cert"
	"github.com/fuuhoo/pipewright/internal/chain"
	"github.com/fuuhoo/pipewright/internal/configprofile"
	"github.com/fuuhoo/pipewright/internal/cron"
	"github.com/fuuhoo/pipewright/internal/deploy"
	"github.com/fuuhoo/pipewright/internal/deployenv"
	"github.com/fuuhoo/pipewright/internal/dnsprovider"
	"github.com/fuuhoo/pipewright/internal/group"
	"github.com/fuuhoo/pipewright/internal/i18n"
	"github.com/fuuhoo/pipewright/internal/kube"
	"github.com/fuuhoo/pipewright/internal/library"
	"github.com/fuuhoo/pipewright/internal/mcpsrv"
	"github.com/fuuhoo/pipewright/internal/metrics"
	"github.com/fuuhoo/pipewright/internal/notify"
	"github.com/fuuhoo/pipewright/internal/oauth"
	"github.com/fuuhoo/pipewright/internal/pipeline"
	"github.com/fuuhoo/pipewright/internal/project"
	"github.com/fuuhoo/pipewright/internal/projectcache"
	"github.com/fuuhoo/pipewright/internal/projectcopy"
	"github.com/fuuhoo/pipewright/internal/projectpref"
	"github.com/fuuhoo/pipewright/internal/promotion"
	"github.com/fuuhoo/pipewright/internal/proxy"
	"github.com/fuuhoo/pipewright/internal/repocache"
	"github.com/fuuhoo/pipewright/internal/retention"
	"github.com/fuuhoo/pipewright/internal/role"
	"github.com/fuuhoo/pipewright/internal/run"
	"github.com/fuuhoo/pipewright/internal/runner"
	"github.com/fuuhoo/pipewright/internal/serverpref"
	"github.com/fuuhoo/pipewright/internal/servicecatalog"
	"github.com/fuuhoo/pipewright/internal/target"
	"github.com/fuuhoo/pipewright/internal/trigger"
	"github.com/fuuhoo/pipewright/internal/users"
	"github.com/fuuhoo/pipewright/internal/vault"
	"github.com/fuuhoo/pipewright/internal/version"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

const (
	cookieSession = "pipewright_session"
	cookieCsrf    = "pipewright_csrf"
	headerCsrf    = "X-CSRF-Token"
)

// contextKey 用于 context 值键,避免冲突。
type contextKey int

const (
	contextKeySession contextKey = 1
	// contextKeyAPIToken 存本次请求所用 API 令牌的行 id(string 类型)。
	// 只在 requireAuth 走 Bearer 分支时注入:CSRF 豁免与「需要浏览器会话」的门都看它。
	contextKeyAPIToken contextKey = 2
	// contextKeyTokenGroups 存这把 API 令牌端点的分组范围([]string)。
	// 只在 requireAuth 的 Bearer 分支且范围非空时注入;access 判定据此再收一刀
	// (见 access_guard.go 的 accessActorFromRequest)。
	contextKeyTokenGroups contextKey = 3
)

// Option 配置 New 构建的路由(如注入凭据保险库)。
type Option func(*options)

type options struct {
	vault    vault.Vault
	projects project.Service
	// projectCopy 把「配置整套搬给一个新项目」这条动作接进来(见 project_copy.go)。
	projectCopy      *projectcopy.Service
	triggers         trigger.Service
	cron             cron.Service
	chain            chain.Service
	concurrency      run.ConcurrencyService
	parameters       run.ParameterService
	pipelines        pipeline.Service
	pipelineSettings pipeline.SettingsService
	runs             run.Service
	runSub           runSubscriber
	feedback         run.FeedbackService
	secretSource     *RunSecretSource
	receiver         *trigger.Receiver
	audit            audit.Recorder
	account          accountService
	aiSettings       ai.Service
	aiAnalyzer       ai.RepoAnalyzer
	runDiffer        ai.RunDiffer
	sourceReader     SourceReader
	refsLister       RefsLister
	// projectCache 是「清除项目本地缓存」端点看得到的两处磁盘底盘(代码镜像 + 项目依赖缓存)。
	projectCache cacheStoreSet
	runnerConfig runner.Service
	servers      target.Service
	// kubeClusters 是「集群目标」这一条腿(K8s 发布直连 API server,不经目标机 SSH)。
	kubeClusters    kube.Service
	notifications   notify.Service
	deployer        deploy.Service
	anomaly         anomaly.Service
	anomalyInterval int // 后台定时检测间隔(秒);0=已关闭。供前端显示节奏。
	anomalyCooldown int // 同条件告警去重冷却窗口(秒)。
	metricsHistory  metrics.Service
	// serverMetricsCache 是状态页指标的后台快照缓存(默认 60s 采一轮,端点只读)。
	// nil → 端点回退为按请求采集(未接后台采集的装配/调试)。
	serverMetricsCache *MetricsCache
	oauth              oauth.Service
	approvalCoord      *approval.Coordinator
	approvalStore      *approval.Store
	approvalSigner     *approval.Signer
	promotionStore     *promotion.Store
	environments       *deployenv.Service
	doraMetrics        run.MetricsService
	templates          library.TemplateService
	varGroups          library.VarGroupService
	customNodes        library.CustomNodeService
	commands           library.CommandService
	artifactStore      *artifactstore.Store
	retention          *retention.Service
	// serverPrefs 是容器页主机卡片的每用户偏好(置顶 + 手动顺序,internal/serverpref)。
	// nil → /api/account/server-view 返回 503;它只按会话 user_id 读写,不参与权限判定。
	serverPrefs *serverpref.Service
	// projectPrefs 是项目卡片的每用户手动顺序(internal/projectpref)。
	// nil → /api/account/project-view 返回 503;同 serverPrefs,只按会话 user_id 读写。
	projectPrefs *projectpref.Service
	// snapshots 是工作区目录快照仓储(运行详情「构建目录」面板数据源);nil → 端点 503。
	// 快照跟着运行记录一起保留,没有独立窗口,所以这里不需要 TTL。
	snapshots    *buildsnap.Store
	proxy        proxy.Service
	dnsProviders dnsprovider.Service
	// certs 是证书申请/导入/发布这条腿(internal/cert)。私钥经 vault,响应只有一处能拿到。
	certs       cert.Service
	previewEnvs PreviewService
	// v6.2 阶段 9:新增领域服务。
	buildEnvSvc   *buildenv.Service
	buildEnvCheck *buildenv.Checker
	cpSvc         *configprofile.Service
	usersSvc      *users.Service
	// apiTokens 是机器客户端(MCP、脚本)用的 Bearer 凭据领域服务。
	// nil → 带 Authorization: Bearer 的请求一律 401,/api/admin/api-tokens* 回 503。
	apiTokens *apitoken.Service
	// P4 可配置角色:自定义角色的领域服务。nil → /api/admin/roles* 端点 503。
	roleSvc *role.Service
	// v6.2 分组权限:分组领域服务 + 判定服务。access 为 nil 时中间件直通(见 access_guard.go)。
	groupSvc *group.Service
	access   *access.Service
	// serviceCatalog 是「归属服务」的领域服务(0090):纯展示 / 筛选属性,不参与权限判定。
	// nil → /api/services 回 503;项目侧的 serviceId 校验退化为「不校验」(仍能落库,
	// 只在装配缺失的调试实例上出现)。
	serviceCatalog *servicecatalog.Catalog
	// identitySvc 是「外部 git 身份 ↔ 本地账号」的判定服务(OAuth 登录 / 绑定);
	// sessionIssuer 为验证过的账号签发会话。两者缺一 → 登录回调回人读错误,不 panic。
	identitySvc   identityLoginer
	sessionIssuer sessionIssuer
}

// WithGroups 注入资源分组领域服务(挂载 /api/groups CRUD 与名册端点)。nil → 端点 503。
func WithGroups(gs *group.Service) Option {
	return func(o *options) { o.groupSvc = gs }
}

// WithServiceCatalog 注入归属服务领域服务,挂载 /api/services 路由。nil → 端点 503。
func WithServiceCatalog(sc *servicecatalog.Catalog) Option {
	return func(o *options) { o.serviceCatalog = sc }
}

// WithRoles 注入角色领域服务(P4 可配置角色),挂载 /api/admin/roles* 路由。nil → 端点 503。
// 判定侧不依赖它:access 读的是 role.Service 实现的 access.RoleStore(见 access.SetRoleStore)。
func WithRoles(svc *role.Service) Option {
	return func(o *options) { o.roleSvc = svc }
}

// WithAccess 注入分组权限判定服务:它同时是 /api/projects/{id}*、/api/runs/{id}*
// 的收口中间件。nil → 中间件直通(仅用于未接权限的演示装配)。
func WithAccess(as *access.Service) Option {
	return func(o *options) { o.access = as }
}

// WithArtifactStore 注入制品库(Story 8-16):挂载产物下载端点
// GET /api/runs/{id}/artifacts/{artifactId}/download(按 reference 句柄取真字节)。nil → 端点 503。
func WithArtifactStore(s *artifactstore.Store) Option {
	return func(o *options) { o.artifactStore = s }
}

// WithSnapshots 注入工作区目录快照仓储(buildsnap),挂载只读端点
// GET /api/runs/{id}/snapshots。传 nil(PIPEWRIGHT_SNAPSHOT=0)→ 端点回 503,面板显示「未启用」。
func WithSnapshots(s *buildsnap.Store) Option {
	return func(o *options) { o.snapshots = s }
}

// WithApprovals 注入审批门协调器 + 持久层(Story 8-4),挂载 /api/runs/{id}/{approve,reject,approvals} 路由。
// 不传则审批端点返回 503。
func WithApprovals(coord *approval.Coordinator, store *approval.Store) Option {
	return func(o *options) {
		o.approvalCoord = coord
		o.approvalStore = store
	}
}

// WithApprovalLinks 注入审批链接签名器(「从通知直接审批」),挂载**公开**端点(豁免 requireAuth +
// CSRF,token 即认证):GET /approvals(确认页,无副作用)+ POST /approvals/act(解析门)。
// signer 为 nil / 禁用(无 master key)时,公开页提示「链接不可用」、不解析任何门。
func WithApprovalLinks(signer *approval.Signer) Option {
	return func(o *options) { o.approvalSigner = signer }
}

// WithPromotion 注入环境晋级流持久层(Story 8-7),挂载环境链配置 / 晋级触发 / 晋级历史路由。
// 晋级审批门复用既有 WithApprovals 装配的协调器 + 持久层(approve/reject 端点共用)。
// 不传则晋级端点返回 503。
func WithPromotion(store *promotion.Store) Option {
	return func(o *options) { o.promotionStore = store }
}

// WithEnvironments 注入「环境一等公民」只读聚合服务(对标 GitLab environments),挂载
// 按环境部署历史时间线 + 单环境历史 + 一键回滚路由。聚合纯查询既有表(零迁移);回滚执行复用
// 既有 deploy.Service(经 WithDeploy 注入)。GET 过 auth;rollback 为写方法,过 auth + CSRF + 审计。
// 不传则相关端点返回 503(服务未初始化);未注入 deploy 时回滚端点 503。
func WithEnvironments(s *deployenv.Service) Option {
	return func(o *options) { o.environments = s }
}

// WithDoraMetrics 注入 DORA 指标只读聚合服务(FR-8-15),挂载 GET /api/metrics/dora 路由
// (认证 + 只读;projectId 可选过滤 + window 时间窗口)。对既有运行数据做纯聚合,无新表、无副作用。
// 不传则该端点返回 503(服务未初始化)。
func WithDoraMetrics(s run.MetricsService) Option {
	return func(o *options) { o.doraMetrics = s }
}

// WithTemplates 注入流水线模板服务(FR-8-13 复用基座),挂载 /api/templates* 与
// POST /api/projects/{id}/pipeline/apply-template 路由。GET 过 auth;写方法过 auth + CSRF + 审计。
// 不传则相关端点返回 503(服务未初始化)。
func WithTemplates(s library.TemplateService) Option {
	return func(o *options) { o.templates = s }
}

// WithVariableGroups 注入变量组服务(FR-8-13 复用基座),挂载 /api/variable-groups* 路由。
// GET 过 auth;POST/PUT/DELETE 过 auth + CSRF + 审计。secret 变量只存/回 credentialId + 掩码,绝无明文。
// 不传则相关端点返回 503(服务未初始化)。
func WithVariableGroups(s library.VarGroupService) Option {
	return func(o *options) { o.varGroups = s }
}

// WithCustomNodes 注入自定义节点服务(复用库 Tier 2),挂载 /api/custom-nodes* 路由。
// GET 过 auth;POST/PUT/DELETE 过 auth + CSRF + 审计。config 为自由 KV 快照,不含明文 secret。
// 不传则相关端点返回 503(服务未初始化)。
func WithCustomNodes(s library.CustomNodeService) Option {
	return func(o *options) { o.customNodes = s }
}

// WithLibraryCommands 注入复用库命名指令服务,挂载 /api/library-commands* 路由。
// GET 过 auth;POST/PUT/DELETE 过 auth + CSRF + 审计。正文是 shell 片段,不含 secret。
// 不传则相关端点返回 503(服务未初始化)。
func WithLibraryCommands(s library.CommandService) Option {
	return func(o *options) { o.commands = s }
}

// WithVault 注入凭据保险库,挂载 /api/credentials* 路由。
// 不传则保险库相关端点不可用(返回 vault_unconfigured)。
func WithVault(v vault.Vault) Option {
	return func(o *options) { o.vault = v }
}

// WithProjects 注入项目服务,挂载 /api/projects* 路由。
// 不传则项目相关端点返回 503(服务未初始化)。
func WithProjects(s project.Service) Option {
	return func(o *options) { o.projects = s }
}

// WithProjectCopy 注入项目复制服务,挂载 /api/projects/{id}/copy(单个)与
// /api/project-copies(一批)两条路由。nil → 两条端点 503。
func WithProjectCopy(s *projectcopy.Service) Option {
	return func(o *options) { o.projectCopy = s }
}

// WithCron 注入定时触发配置服务,挂载 /api/projects/{id}/cron 路由(Story 8-6)。
func WithCron(s cron.Service) Option {
	return func(o *options) { o.cron = s }
}

// WithChain 注入流水线串联配置服务,挂载 /api/projects/{id}/chain 路由(FR-8-11)。
// 不传则该端点返回 503(服务未初始化)。GET 过 auth;PUT 过 auth + CSRF。
func WithChain(s chain.Service) Option {
	return func(o *options) { o.chain = s }
}

// WithConcurrency 注入项目级并发上限配置服务,挂载 /api/projects/{id}/concurrency 路由(FR-8-10)。
// 不传则该端点返回 503(服务未初始化)。GET 过 auth;PUT 过 auth + CSRF。
func WithConcurrency(s run.ConcurrencyService) Option {
	return func(o *options) { o.concurrency = s }
}

// WithParameters 注入项目级类型化运行参数定义服务,挂载 /api/projects/{id}/parameters 路由(P0 typed params)。
// 不传则该端点返回 503;手动触发亦据此校验提供的参数(无定义则透传,向后兼容)。
func WithParameters(s run.ParameterService) Option {
	return func(o *options) { o.parameters = s }
}

// WithTriggers 注入触发配置服务,挂载 /api/projects/{id}/trigger* 路由。
// 不传则触发相关端点返回 503(服务未初始化)。
func WithTriggers(s trigger.Service) Option {
	return func(o *options) { o.triggers = s }
}

// WithPipelines 注入流水线配置服务,挂载 /api/projects/{id}/pipeline 路由(Story 2.2)。
// 不传则流水线相关端点返回 503(服务未初始化)。
func WithPipelines(s pipeline.Service) Option {
	return func(o *options) { o.pipelines = s }
}

// WithPipelineSettings 注入构建/部署配置服务,挂载 /api/projects/{id}/pipeline/settings 路由(Story 2.4)。
// 独立于 2-2 的 pipeline spec;不传则该端点返回 503(服务未初始化)。
func WithPipelineSettings(s pipeline.SettingsService) Option {
	return func(o *options) { o.pipelineSettings = s }
}

// WithRuns 注入运行服务与事件订阅源(worker pool),挂载 /api/runs* 路由(含 SSE)。
// sub 用于 SSE 订阅运行状态/步骤事件(不轮询 DB);为 nil 时 events 端点返回 503。
// 不传则运行相关端点返回 503(服务未初始化)。
func WithRuns(s run.Service, sub runSubscriber) Option {
	return func(o *options) {
		o.runs = s
		o.runSub = sub
	}
}

// WithDiagnosisFeedback 注入诊断反馈服务(Story 7.5;FR-26),挂载
// POST /api/runs/{id}/diagnosis/feedback(认证 + CSRF)+ GET /api/settings/diagnosis-stats(认证)。
// 对 ready 诊断 👍/👎(👎 可附正确根因,脱敏 + 长度上限);反馈 upsert by runID、汇入统计(知识库种子)。
// run 无诊断 → 422 no_diagnosis;不传则相关端点返回 503(服务未初始化)。
func WithDiagnosisFeedback(s run.FeedbackService) Option {
	return func(o *options) { o.feedback = s }
}

// WithSecretSource 注入 run 凭据解析器(红线修):诊断/反馈端点据此构建登记了该 run 真实凭据的
// Masker,出网/落库前脱敏(项目/registry/secret 变量明文 → [MASKED])。不传则降级为只登记桩 secret。
func WithSecretSource(s *RunSecretSource) Option {
	return func(o *options) { o.secretSource = s }
}

// WithWebhooks 注入 webhook 接收器(Story 3.2),挂载**公开**端点 POST /api/webhooks/{token}
// (在 requireAuth/CSRF 白名单外;靠签名校验)。不传则该端点返回 503。
func WithWebhooks(rc *trigger.Receiver) Option {
	return func(o *options) { o.receiver = rc }
}

// WithAudit 注入审计 Recorder(Story 1.4),挂载 GET /api/audit 查询端点,并令既有
// 敏感操作 handler 在业务成功后追加审计行。不传则 /api/audit 返回 503,且写操作不审计。
func WithAudit(rec audit.Recorder) Option {
	return func(o *options) { o.audit = rec }
}

// WithAccount 注入账户设置服务(Story 1.7),挂载 /api/account/* 路由
// (改口令 / 会话列表 / 撤销会话)。不传则相关端点返回 503。
func WithAccount(s accountService) Option {
	return func(o *options) { o.account = s }
}

// WithBuildEnvs 注入构建环境服务 + 镜像检查器(阶段 9),挂载 /api/admin/build-envs*
// 与 /api/build-envs/languages(普通用户可访问)路由。
// 不传则相关端点返回 503;checker 为 nil 时 check/pull 端点 503,list/create/update/delete 仍可用。
func WithBuildEnvs(svc *buildenv.Service, checker *buildenv.Checker) Option {
	return func(o *options) {
		o.buildEnvSvc = svc
		o.buildEnvCheck = checker
	}
}

// WithConfigProfiles 注入配置资源服务(阶段 9),挂载 /api/admin/config-profiles* 路由。
// 不传则相关端点返回 503。
func WithConfigProfiles(svc *configprofile.Service) Option {
	return func(o *options) { o.cpSvc = svc }
}

// WithUsers 注入用户服务(阶段 9 最小骨架),挂载 /api/admin/users* 路由。
// 完整用户管理(邀请/注册)留到后续 story。
func WithUsers(svc *users.Service) Option {
	return func(o *options) { o.usersSvc = svc }
}

// WithAPITokens 注入 API 令牌领域服务:既挂 /api/admin/api-tokens*(发放与撤销),
// 又让 requireAuth 认 `Authorization: Bearer`。nil → 令牌请求一律 401,管理端点 503。
func WithAPITokens(svc *apitoken.Service) Option {
	return func(o *options) { o.apiTokens = svc }
}

// WithAISettings 注入可配置 AI 提供商服务(Story 7.1),挂载 /api/settings/ai* 路由
// (GET auth;PUT/test auth + CSRF)。不传则相关端点返回 503;AI 未配置/未启用时
// 下游优雅禁用,核心 CI/CD 完全不依赖此服务(NFR-10)。
func WithAISettings(s ai.Service) Option {
	return func(o *options) { o.aiSettings = s }
}

// WithAIGenerate 注入仓库分析器(go-git 浅克隆),挂载 /api/projects/{id}/pipeline/ai-generate
// 与 ai-apply 路由(Story 2.5)。generate 复用已注入的 ai.Service + projects + vault;
// apply 复用 pipelines + pipelineSettings + triggers。analyzer 为 nil 时 generate 返回 503。
func WithAIGenerate(a ai.RepoAnalyzer) Option {
	return func(o *options) { o.aiAnalyzer = a }
}

// WithRunDiff 注入成功/失败差异计算器(go-git 克隆 + tree diff),挂载 GET /api/runs/{id}/diff
// 路由(Story 7.3;FR-25)。复用已注入的 runs(取本次 run + LastSuccessfulRun)+ projects + vault
// (取 repoURL/凭据)。不传则 diff 端点返回 503(服务未初始化)。
func WithRunDiff(d ai.RunDiffer) Option {
	return func(o *options) { o.runDiffer = d }
}

// WithSource 注入只读源码读取器(go-git 浅克隆),挂载 /api/projects/{id}/source/{tree,blob}
// 路由(Story 3.6;FR-4 预埋,7-4 前端消费)。复用已注入的 projects + vault 取仓库凭据。
// 不传则 source 端点返回 503(服务未初始化)。
func WithSource(reader SourceReader) Option {
	return func(o *options) { o.sourceReader = reader }
}

// WithRefs 注入「列仓库分支/tag」能力(代码管理区 repocache;Story 8-18)。nil → 端点 503。
func WithRefs(lister RefsLister) Option {
	return func(o *options) { o.refsLister = lister }
}

// WithProjectCache 注入项目本地缓存的两处底盘:代码管理区的仓库镜像与每项目依赖缓存。
// 任一为 nil = 本实例没启用那一处(该类别不进清单、点名清除它 → 400);两处都 nil → 503。
//
// 参数收具体类型而不是接口,是为了让调用方(main)能直接把自己那两个可能为 nil 的变量传进来:
// 传进接口参数会得到「非 nil 接口 + nil 指针」,端点就会把根本没启用的那处也列出来。
// 为什么要显式注入而不是在 httpapi 里自己构造:缓存根目录的推导(容器形态要宿主同路径)只在
// cmd/pipewright 做过一次,执行链路和清除链路必须看到同一个根,否则清的不是构建在用的那份。
func WithProjectCache(mirrors *repocache.Cache, deps *projectcache.Layout) Option {
	set := cacheStoreSet{}
	if mirrors != nil {
		set.mirrors = mirrors
	}
	if deps != nil {
		set.deps = deps
	}
	return func(o *options) { o.projectCache = set }
}

// WithRunnerConfig 注入项目「远程构建 runner」配置服务(FR-8-14 续)。nil → 端点 503。
func WithRunnerConfig(svc runner.Service) Option {
	return func(o *options) { o.runnerConfig = svc }
}

// WithServers 注入目标服务器服务(Story 4.1;internal/target 通用 SSH 层),挂载
// /api/servers* 路由(GET auth;写方法 + test auth + CSRF)。SSH 私钥/口令仅经 vault
// 密文,响应/错误绝无明文。不传则相关端点返回 503(服务未初始化)。
func WithServers(s target.Service) Option {
	return func(o *options) { o.servers = s }
}

// WithKubeClusters 注入集群目标服务(internal/kube),挂载 /api/kube-clusters* 路由
// (GET auth;写方法 + test auth + CSRF)。kubeconfig 仅经 vault 密文,响应/错误绝无明文。
// 不传则相关端点返回 503(服务未初始化)。
func WithKubeClusters(s kube.Service) Option {
	return func(o *options) { o.kubeClusters = s }
}

// WithCerts 注入证书领域服务(internal/cert),挂载 /api/certs* 路由:登记 / 导入 / 签发 /
// 发布 / 落点 / 证书包 / ACME 账号。读要 cert.view、写要 cert.manage,往目标机写东西的动作
// 还要那台机器的 ActOperate;私钥只在 GET /certs/{id}/bundle 出站,且每次留审计。
// 不传则相关端点返回 503(服务未初始化)。
func WithCerts(s cert.Service) Option {
	return func(o *options) { o.certs = s }
}

// WithDeploy 注入部署执行服务(Story 4.2;internal/deploy,FR-10),挂载
// POST /api/runs/{id}/deploy 路由(认证 + CSRF;本期同步执行返回最终 targets)。
// 经 target.Exec 把产物按 type 部署到目标机(命令 array 化,AC-SEC-02);输出/message 绝无明文密钥。
// 不传则该端点返回 503(服务未初始化)。
func WithDeploy(s deploy.Service) Option {
	return func(o *options) { o.deployer = s }
}

// WithNotifications 注入通知渠道服务(Story 5.1;FR-19),挂载 /api/notifications/channels* 路由
// (GET auth;POST/PUT/DELETE/test auth + CSRF)。敏感字段(SMTP 密码)经 vault 加密入库、响应仅
// hasPassword。不传则相关端点返回 503(服务未初始化)。
func WithNotifications(s notify.Service) Option {
	return func(o *options) { o.notifications = s }
}

// WithRetention 注入运行数据保留服务,挂载 /api/retention/config 路由(GET auth;PUT auth + CSRF)。
// 不传则相关端点返回 503。
func WithRetention(s *retention.Service) Option {
	return func(o *options) { o.retention = s }
}

// WithServerPrefs 注入容器页主机卡片的每用户偏好服务,挂载 /api/account/server-view 路由
// (GET auth;PUT auth + CSRF)。只作用于本人:读写都按会话里的 user_id 定位,没有别人的视图
// 可看,也没有可越权的资产,因此不写审计(界面习惯不是资产变更)。不传则端点返回 503。
func WithServerPrefs(s *serverpref.Service) Option {
	return func(o *options) { o.serverPrefs = s }
}

// WithProjectPrefs 注入项目卡片的每用户手动顺序服务,挂载 /api/account/project-view
// (GET auth;PUT auth + CSRF)。与 WithServerPrefs 同一口径:只作用于本人,不写审计。
func WithProjectPrefs(s *projectpref.Service) Option {
	return func(o *options) { o.projectPrefs = s }
}

// WithProxy 注入自动 HTTPS + 域名反向代理服务(R1),挂载 /api/proxy/routes* 路由
// (GET auth;POST/DELETE auth + CSRF + 审计)。经已注入的 target.Service 在目标主机上编排 Caddy。
// 不传则相关端点返回 503(服务未初始化)。
func WithProxy(s proxy.Service) Option {
	return func(o *options) { o.proxy = s }
}

// WithDNSProviders 注入 DNS 提供商集成层服务(R3 E3.1–E3.4),挂载 /api/dns/providers* 与
// POST /api/proxy/subdomains 路由(GET auth;POST/DELETE/verify auth + CSRF + 审计)。
// DNS token 经已注入的 vault 加密入库、apply 时即用即弃,响应/审计/日志绝无明文 token。
// 不传则相关端点返回 503(服务未初始化)。
func WithDNSProviders(s dnsprovider.Service) Option {
	return func(o *options) { o.dnsProviders = s }
}

// WithPreviewEnvs 注入 Per-PR 预览环境服务(R4 E4.1),挂载 /api/preview-envs* 与
// /api/projects/{id}/preview-config 路由(GET auth;reclaim/config-PUT auth + CSRF + 审计)。
// 不传则相关端点返回 503(服务未初始化)。
func WithPreviewEnvs(s PreviewService) Option {
	return func(o *options) { o.previewEnvs = s }
}

// WithAnomaly 注入可配置异常检测服务(Story 6.5;FR-23),挂载 /api/anomaly/* 路由
// (GET rules/alerts auth;POST rules/check + DELETE rules/{id} auth + CSRF)。检测复用 6-1
// 指标采集(metricsCollector 适配 collectServerMetrics);不可达/指标 null 的服务器跳过(不误报)。
// 不传则相关端点返回 503(服务未初始化)。
func WithAnomaly(s anomaly.Service) Option {
	return func(o *options) { o.anomaly = s }
}

// WithAnomalyConfig 注入后台定时检测的节奏参数(秒),经 GET /api/anomaly/config 暴露给前端显示
// 「每 N 秒自动检测一次」。intervalSec=0 表示定时检测已关闭(仅手动)。
func WithAnomalyConfig(intervalSec, cooldownSec int) Option {
	return func(o *options) {
		o.anomalyInterval = intervalSec
		o.anomalyCooldown = cooldownSec
	}
}

// WithMetricsHistory 注入服务器指标时序历史服务,挂载 GET /api/metrics/history(auth):
// 供异常检测页画 CPU/内存/磁盘随时间走势折线。不传则该端点返回 503。
func WithMetricsHistory(s metrics.Service) Option {
	return func(o *options) { o.metricsHistory = s }
}

// WithServerMetricsCache 注入状态页指标的后台快照缓存,/api/servers[/{id}]/metrics 只读它。
// 不传(或传 nil)→ 端点回退为按请求采集:仅用于未接后台采集的装配与调试。
func WithServerMetricsCache(c *MetricsCache) Option {
	return func(o *options) { o.serverMetricsCache = c }
}

// WithOAuth 注入多 provider OAuth 凭据接入服务,挂载 /api/oauth/* 路由:
//   - GET  /api/oauth/apps(auth):列已配 OAuth 应用(secret 掩码)。
//   - PUT  /api/oauth/apps/{provider}(auth+CSRF):upsert 应用配置(clientSecret 只写)。
//   - GET  /api/oauth/{provider}/authorize(auth):生成 state → 302 跳 provider 授权页。
//   - GET  /api/oauth/{provider}/callback(auth;豁免 CSRF——GET 回跳,靠 state 校验):
//     验 state → Exchange → 把 access_token 经 vault.Create 存成 git_token 凭据 → 302 跳回。
//
// 复用已注入的 vault(o.vault)存 token 凭据。client_secret/access_token 经 vault 密文,
// 响应/错误/日志绝无明文。不传则相关端点返回 503。
func WithOAuth(s oauth.Service) Option {
	return func(o *options) { o.oauth = s }
}

// WithOAuthLogin 注入「用 git 平台账号登录本平台」那条流的两块拼图:
//   - idsvc:外部身份 → 本地账号的判定与自动建号策略(internal/identity);
//   - iss  :为已判定账号签发会话(*auth.Service 的 IssueSessionForUser)。
//
// 挂载:
//   - 公开 GET /api/auth/oauth/{providers,{provider}/authorize,{provider}/callback}
//     (匿名可访问;靠 state + 浏览器 nonce 双提交防 CSRF,不要求会话)
//   - 认证 GET /api/oauth/{provider}/bind(把 git 身份绑到自己;回调按 state 意图分流)
//   - 认证 GET/DELETE /api/account/identities[/{bindingId}](本人查/解绑)
//   - 管理员 GET/PUT /api/admin/oauth/login-apps[/{provider}](配登录应用 + 域名白名单)
//
// 不传(idsvc / iss 任一为 nil)→ 登录流一律回人读错误,不影响既有「连接凭据」那条流。
// 装配入口**必须同时传**两者:应用配了、登录页出了按钮,用户授权回来却被拒,比压根不出按钮更难排查;
// handler 的 nil 兜底只是防误装配/测试用,不是一种可接受的运行形态。
func WithOAuthLogin(idsvc identityLoginer, iss sessionIssuer) Option {
	return func(o *options) {
		o.identitySvc = idsvc
		o.sessionIssuer = iss
	}
}

// New 构建 HTTP 处理器:健康端点 + Auth API + (可选)凭据 API + 内嵌 SPA 静态托管。
// webFS 是已嵌入的前端构建产物(根为 web/dist)。
// authn 可选;为 nil 时认证中间件一律返回 401(仅便于测试静态服务)。
// 额外配置(如凭据保险库)经 Option 注入,见 WithVault。
func New(webFS fs.FS, authn auth.Authenticator, opts ...Option) http.Handler {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	// 更新检查器:进程级单例,内含 TTL 缓存(跨请求复用,避免反复点击打爆 GitHub 限流)。
	updateChecker := version.NewChecker()
	// 自更新串行闸:同一时刻仅允许一个更新进行。
	updateInflight := newUpdateGate()

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	// 解析请求 locale 并包装 writer,使 writeError 能按 UI 语言本地化错误消息
	// (包装器转发 Flush/Hijack/Unwrap,不影响 SSE 日志流与 WS 终端)。
	r.Use(localeMiddleware)

	r.Get("/healthz", handleHealthz)
	// /version 公开只读:暴露构建版本元数据,供升级检查与运维探针使用(非敏感)。
	r.Get("/version", handleVersion)

	svc := authn
	// 令牌校验器走这一层转换才有 nil 语义(见 bearerForOption);两处鉴权入口共用同一个值。
	tokens := bearerForOption(o.apiTokens)

	// Auth 端点:登录/登出/会话探测(见冻结契约)。
	r.Route("/api/auth", func(ar chi.Router) {
		ar.Post("/login", makeLoginHandler(svc, o.usersSvc))
		ar.Get("/session", makeSessionHandler(svc, o.usersSvc))
		// 登出属写操作:先认证后 CSRF。
		ar.Post("/logout", func(w http.ResponseWriter, r *http.Request) {
			requireAuth(svc, tokens, requireCSRF(makeLogoutHandler(svc))).ServeHTTP(w, r)
		})
		// OAuth 登录(匿名可访问,本组在 requireAuth 之外;GET 免 CSRF)。
		// 与「已登录用户连接 git 凭据」那条流刻意分开:回调地址不同、应用配置表不同,
		// 一个 OAuth 应用只登记一个回调地址,两种用途互不牵制。
		// 未注入 identity 服务/会话签发器(nil)→ handler 回人读错误,不 panic。
		loginDeps := oauthLoginDeps{
			oauth:    o.oauth,
			ident:    o.identitySvc,
			sessions: o.sessionIssuer,
			aud:      o.audit,
		}
		ar.Get("/oauth/providers", makePublicOAuthProvidersHandler(o.oauth))
		ar.Get("/oauth/{provider}/authorize", makeOAuthLoginStartHandler(loginDeps))
		ar.Get("/oauth/{provider}/callback", makeOAuthLoginCallbackHandler(loginDeps))
	})

	// Webhook 接收(公开入口,Story 3.2):豁免 requireAuth + CSRF,靠签名校验。
	// 必须在受保护 /api 组之外注册;限请求体大小在 handler 内(MaxBytesReader)。
	r.Post("/api/webhooks/{token}", makeWebhookHandler(o.receiver))

	// 从通知直接审批(公开入口,SECURITY-SENSITIVE):豁免 requireAuth + CSRF——token(HMAC+过期+
	// 常量时间比较)即认证。GET 仅渲染确认页(无副作用,防 IM 预取自动放行);POST 才解析门。
	// signer 为 nil/禁用时页面提示不可用、不解析任何门。
	r.Get("/approvals", makeApprovalPageHandler(o.approvalSigner, o.approvalCoord))
	r.Post("/approvals/act", makeApprovalActHandler(o.approvalSigner, o.approvalCoord, o.audit))

	// 受保护 API 端点(除 /api/auth 与 /api/webhooks 外):requireAuth + 写方法 requireCSRF。
	r.Route("/api", func(ar chi.Router) {
		ar.Use(func(next http.Handler) http.Handler {
			return requireAuth(svc, tokens, next)
		})
		ar.Use(func(next http.Handler) http.Handler {
			return requireCSRF(next)
		})
		// 分组权限收口:按 URL 形态识别 projects/{id}、runs/{id} 并判定 View/Operate。
		ar.Use(accessGuardMiddleware(o.access))

		// 审计 Recorder(Story 1.4):传给既有敏感操作 handler,业务成功后追加审计行。
		// 为 nil 时 handler 跳过审计(不阻断业务)。
		aud := o.audit

		// 检查更新:鉴权只读,查 GitHub 最新发布并与当前版本比对(GET 免 CSRF)。
		ar.Get("/version/check", makeCheckUpdateHandler(updateChecker))
		// 一键自动更新:鉴权 + CSRF(写操作);binary 自替换+重启,docker 返回升级命令。
		ar.Post("/version/update", makeSelfUpdateHandler(updateChecker, updateInflight))

		// 审计查询(Story 1.4):只读 + 分页 + 过滤。v6.2 阶段 9:仅管理员可查——
		// 审计里是全站行为流水(含他人凭据的 reveal 记录),不是普通用户的自查工具。
		ar.With(RequireAdmin).Get("/audit", makeListAuditHandler(aud))

		// 凭据保险库(Story 1.3)。v 为 nil 时 handler 返回 vault_unconfigured。
		// 可见范围按会话收敛:admin 全量,user 仅自己的 personal(见 ListWithActor)。
		v := o.vault
		ar.Get("/credentials", makeListCredentialsHandler(v))
		ar.Post("/credentials", makeCreateCredentialHandler(v, aud, authn))
		ar.Patch("/credentials/{id}", makeUpdateCredentialHandler(v, aud, authn))
		ar.Delete("/credentials/{id}", makeDeleteCredentialHandler(v, aud, authn))
		// 查看明文(POST + auth + CSRF;每次留 credential_reveal 审计)。
		// 仅管理员:这是全平台唯一回传明文的端点,普通用户可用自己的凭据,但不该读出明文。
		ar.With(RequireAdmin).Post("/credentials/{id}/reveal", makeRevealCredentialHandler(v, aud, authn))

		// v6.2 阶段 9:admin 子组 + 普通用户可见端点。
		//   /api/admin/*  → RequireAdmin(非 admin → 403)
		//   /api/build-envs, /api/build-envs/languages, /api/config-profiles → RequireUser(admin/user 都可)
		ar.Route("/admin", func(adminR chi.Router) {
			adminR.Use(RequireAdmin)

			// build_envs CRUD + 镜像检查/拉取
			bSvc := o.buildEnvSvc
			bChk := o.buildEnvCheck
			adminR.Get("/build-envs", makeListBuildEnvsHandler(bSvc))
			adminR.Post("/build-envs", makeCreateBuildEnvHandler(bSvc, aud, authn))
			adminR.Get("/build-envs/{id}", makeGetBuildEnvHandler(bSvc))
			adminR.Put("/build-envs/{id}", makeUpdateBuildEnvHandler(bSvc, aud, authn))
			adminR.Delete("/build-envs/{id}", makeDeleteBuildEnvHandler(bSvc, aud, authn))
			adminR.Post("/build-envs/{id}/toggle", makeToggleBuildEnvHandler(bSvc, aud, authn))
			adminR.Post("/build-envs/{id}/check", makeCheckBuildEnvHandler(bSvc, bChk, aud, authn))
			adminR.Post("/build-envs/{id}/pull", makePullBuildEnvHandler(bChk, aud, authn))
			adminR.Post("/build-envs/check-all", makeCheckAllBuildEnvsHandler(bChk, aud, authn))
			adminR.Post("/build-envs/check-batch", makeCheckBatchBuildEnvsHandler(bChk, aud, authn))
			// 批量写:一次录一批环境 / 一次删掉勾选的几行(逐行结果,坏行不挡好行)
			adminR.Post("/build-envs/batch-create", makeBatchCreateBuildEnvsHandler(bSvc, aud, authn))
			adminR.Post("/build-envs/batch-delete", makeBatchDeleteBuildEnvsHandler(bSvc, aud, authn))
			// 整表导入/导出(静态段,chi 优先于 /{id};导出是读操作不含 CSRF)
			adminR.Get("/build-envs/export", makeExportBuildEnvsHandler(bSvc))
			adminR.Post("/build-envs/import", makeImportBuildEnvsHandler(bSvc, aud, authn))

			// config_profiles CRUD + multipart 上传
			cpSvc := o.cpSvc
			adminR.Get("/config-profiles", makeListConfigProfilesHandler(cpSvc))
			adminR.Post("/config-profiles", makeCreateConfigProfileHandler(cpSvc, aud, authn))
			adminR.Get("/config-profiles/{id}", makeGetConfigProfileHandler(cpSvc))
			adminR.Put("/config-profiles/{id}", makeUpdateConfigProfileHandler(cpSvc, aud, authn))
			adminR.Delete("/config-profiles/{id}", makeDeleteConfigProfileHandler(cpSvc, aud, authn))
			adminR.Post("/config-profiles/upload", makeUploadConfigProfileHandler(cpSvc, aud, authn))
			// 给已有配置重新上传文件(覆盖磁盘权威副本)
			adminR.Post("/config-profiles/{id}/upload", makeReplaceConfigProfileFileHandler(cpSvc, aud, authn))

			// users 管理(建号 / 重置口令 / 改描述、档案与启停 / 删号;完整邀请注册留到后续 story)
			adminR.Get("/users", makeListUsersHandler(o.usersSvc))
			adminR.Get("/users/{id}", makeGetUserHandler(o.usersSvc))
			adminR.Post("/users", makeCreateUserHandler(o.usersSvc, aud, authn))
			adminR.Post("/users/{id}/password", makeResetUserPasswordHandler(o.usersSvc, aud, authn))
			adminR.Patch("/users/{id}", makePatchUserHandler(o.usersSvc, aud, authn))
			adminR.Delete("/users/{id}", makeDeleteUserHandler(o.usersSvc, aud, authn))

			// API 令牌(Bearer):给 MCP 客户端与脚本发凭据。明文只在创建响应里出现一次,
			// 之后任何端点都读不回来 —— 所以这里没有「查看」,只有列元数据与撤销。
			// 签发时可带两把尺:allowedTools(工具面)与 groupScope(数据面),口径见 apitokens.go。
			adminR.Get("/api-tokens", makeListAPITokensHandler(o.apiTokens))
			adminR.Post("/api-tokens", makeCreateAPITokenHandler(o.apiTokens, o.groupSvc, aud, authn))
			// 改两把尺(端点范围)不必撤销重发:撤销会让客户端当场断连,而调范围往往是
			// 「先收紧看看有没有人受影响」这种渐进动作。
			adminR.Patch("/api-tokens/{id}", makeUpdateAPITokenScopesHandler(o.apiTokens, o.groupSvc, aud, authn))
			adminR.Delete("/api-tokens/{id}", makeRevokeAPITokenHandler(o.apiTokens, aud, authn))
			// 工具名册:设置页勾工具时读它,后端校验工具名时读同一份。
			adminR.Get("/mcp-tools", makeListMCPToolsHandler())

			// 角色(P4 可配置角色):内置只剩 admin 一档当模板只读;四档预置(0063 起在库里)
			// 与自建角色同样可增删改。
			// points 是静态段,chi 优先于 /{id};它是代码字典不是库数据,所以放在读角色前面一起注册。
			rSvc := o.roleSvc
			adminR.Get("/roles", makeListRolesHandler(rSvc))
			adminR.Get("/roles/points", makeRolePointsHandler())
			adminR.Post("/roles", makeCreateRoleHandler(rSvc, aud, authn))
			adminR.Get("/roles/{id}", makeGetRoleHandler(rSvc))
			adminR.Patch("/roles/{id}", makePatchRoleHandler(rSvc, aud, authn))
			adminR.Delete("/roles/{id}", makeDeleteRoleHandler(rSvc, aud, authn))
			adminR.Post("/roles/{id}/copy", makeCopyRoleHandler(rSvc, aud, authn))

			// admin 切换 personal 凭据可用性(v6.2 §3.4 矩阵);禁用只改元数据,可逆
			adminR.Post("/credentials/{id}/disable", makeSetCredentialEnabledHandler(v, aud, authn, true))
			adminR.Post("/credentials/{id}/enable", makeSetCredentialEnabledHandler(v, aud, authn, false))
		})

		// 普通用户可访问的端点(挂在 /api/ 平级,RequireUser)
		ar.Route("/", func(userR chi.Router) {
			userR.Use(RequireUser)
			// 注:已经在 ar.Post("/credentials", ...) 等处定义;此处只放新增的「普通用户可见」端点。
			userR.Get("/build-envs", makeListEnabledBuildEnvsHandler(o.buildEnvSvc))
			userR.Get("/build-envs/languages", makeListBuildEnvLanguagesHandler(o.buildEnvSvc))
			userR.Get("/config-profiles", makeListEnabledConfigProfilesHandler(o.cpSvc))

			// 资源分组(v6.2 分组权限)。列表/详情/改名册走 handler 内的 access.Decide;
			// 建组是 group.create 功能点(handler 里判点),删组仍是管理员动作。
			// assignable 是静态段,chi 优先于 /groups/{id},注册顺序无所谓但放在一起更好读。
			gs := o.groupSvc
			userR.Get("/groups", makeListGroupsHandler(gs, o.usersSvc))
			userR.Get("/groups/assignable", makeGroupAssignableUsersHandler(o.usersSvc))
			userR.Get("/groups/{id}", makeGetGroupHandler(gs, o.usersSvc))
			userR.Patch("/groups/{id}", makeUpdateGroupHandler(gs, aud, authn))
			userR.Post("/groups", makeCreateGroupHandler(gs, aud, authn))
			userR.Post("/groups/{id}/members", makeGroupMemberHandler(gs, aud, authn, true))
			userR.Delete("/groups/{id}/members/{userId}", makeGroupMemberHandler(gs, aud, authn, false))
			ar.With(RequireAdmin).Delete("/groups/{id}", makeDeleteGroupHandler(gs, aud, authn))

			// 归属服务(0090):项目上的分类标签,与分组正交、不参与权限判定。
			// 读对所有登录用户开放;写是管理员动作 —— 改名会改所有人看到的标签,建/删是全局变更。
			sc := o.serviceCatalog
			userR.Get("/services", makeListServicesHandler(sc))
			ar.With(RequireAdmin).Post("/services", makeCreateServiceHandler(sc, aud, authn))
			ar.With(RequireAdmin).Patch("/services/{id}", makeUpdateServiceHandler(sc, aud, authn))
			ar.With(RequireAdmin).Delete("/services/{id}", makeDeleteServiceHandler(sc, aud, authn))
		})

		// 项目接入与列表(Story 2.1)。p 为 nil 时 handler 返回 503。
		// test-clone 须在 {id} 路由之前注册,否则被 /projects/{id} 吞掉。
		p := o.projects
		// 卡片摘要里的「目标服务器」要把落点 id 换成机器名,所以借 o.servers(同 /servers 那份)。
		ar.Get("/projects", makeListProjectsHandler(p, o.servers, o.access))
		ar.Post("/projects", makeCreateProjectHandler(p, o.access, aud, authn))
		ar.Post("/projects/test-clone", makeTestCloneHandler(p))
		ar.Patch("/projects/{id}", makeUpdateProjectHandler(p, o.servers, o.access, aud, authn))
		ar.Delete("/projects/{id}", makeDeleteProjectHandler(p, aud, authn))
		// 复制单个项目:配置整套搬走、历史一条不带(internal/projectcopy)。
		// 挂在 /projects/{id}/ 下是为了让 accessGuard 认出源项目并按写方法判 ActOperate。
		ar.Post("/projects/{id}/copy", makeCopyProjectHandler(o.projectCopy, o.access, aud, authn))
		// 一次复制 N 个(分组视图里「复制整组」勾的那批)。前缀与 /projects 不同,accessGuard
		// 认不出来,所以源项目的 ActOperate 由 handler 逐条判 —— 见 project_copy.go。
		ar.Post("/project-copies", makeCopyProjectsHandler(o.projectCopy, o.access, aud, authn))

		// 触发设置与分支映射(Story 2.3)。t 为 nil 时 handler 返回 503。
		// secret/reset 须在通用 trigger 路由之外单独注册;均过 auth + 写方法 CSRF。
		t := o.triggers
		ar.Get("/projects/{id}/trigger", makeGetTriggerHandler(t))
		ar.Put("/projects/{id}/trigger", makeSaveTriggerHandler(t))
		ar.Post("/projects/{id}/trigger/secret/reset", makeResetTriggerSecretHandler(t, aud))

		// 定时(cron)触发配置(Story 8-6)。o.cron 为 nil 时 handler 返回 503。GET 过 auth;PUT 过 auth + CSRF。
		ar.Get("/projects/{id}/cron", makeGetCronHandler(o.cron))
		ar.Put("/projects/{id}/cron", makeSaveCronHandler(o.cron))

		// 项目级并发上限(FR-8-10)。o.concurrency 为 nil 时 handler 返回 503。GET 过 auth;PUT 过 auth + CSRF。
		ar.Get("/projects/{id}/concurrency", makeGetConcurrencyHandler(o.concurrency))
		ar.Put("/projects/{id}/concurrency", makeSaveConcurrencyHandler(o.concurrency))

		// 项目级类型化运行参数定义(P0 typed params)。o.parameters 为 nil → handler 返回 503。GET 过 auth;PUT 过 auth + CSRF。
		ar.Get("/projects/{id}/parameters", makeGetParametersHandler(o.parameters))
		ar.Put("/projects/{id}/parameters", makeSaveParametersHandler(o.parameters))

		// 流水线串联(FR-8-11):上游成功后触发下游流水线。o.chain 为 nil → handler 返回 503。
		// GET 过 auth;PUT 为写方法,过 auth + CSRF。
		ar.Get("/projects/{id}/chain", makeGetChainHandler(o.chain))
		ar.Put("/projects/{id}/chain", makeSaveChainHandler(o.chain))

		// 环境晋级流配置(Story 8-7 / FR-8-7):有序环境链 + 逐环境作用域变量/密钥。
		// /environments、/promotions 比 /projects/{id} 多一段,不会被吞。
		// GET 过 auth;PUT 为写方法,过 auth + CSRF。o.promotionStore 为 nil → 503。
		ar.Get("/projects/{id}/environments", makeGetEnvironmentsHandler(o.promotionStore))
		ar.Put("/projects/{id}/environments", makeSaveEnvironmentsHandler(o.promotionStore, aud))
		ar.Get("/projects/{id}/promotions", makeListProjectPromotionsHandler(o.promotionStore))

		// 环境一等公民(对标 GitLab environments):按环境聚合部署历史 + 一键回滚到上一次成功部署。
		// 比 /projects/{id}/environments 多一段(/deployments、/{env}/...),chi 精确匹配不会被吞。
		// 纯查询既有表(零迁移);回滚执行复用 o.deployer(经 WithDeploy 注入)。
		// GET 过 auth;rollback 为写方法,过 auth + CSRF + 审计。o.environments 为 nil → 503。
		ar.Get("/projects/{id}/environments/deployments", makeListEnvironmentDeploymentsHandler(o.environments))
		ar.Get("/projects/{id}/environments/{env}/history", makeEnvironmentHistoryHandler(o.environments))
		ar.Post("/projects/{id}/environments/{env}/rollback", makeRollbackEnvironmentHandler(o.environments, o.deployer, o.runs, aud))

		// 流水线编排配置(Story 2.2)。pl 为 nil 时 handler 返回 503。
		// 与 /projects/{id}/trigger 同在 {id} 路由组内并存(不会被 /projects/{id} 吞)。
		// GET 过 auth;PUT 为写方法,过 auth + CSRF。
		pl := o.pipelines
		ar.Get("/projects/{id}/pipeline", makeGetPipelineHandler(pl))
		ar.Put("/projects/{id}/pipeline", makeSavePipelineHandler(pl))

		// 流水线即代码导入/预览(FR-8-12):POST 收 .pipewright.yml 文档,解析+校验为同一套 spec。
		// /pipeline/import 比 /pipeline 多一段,不会被吞;写方法,过 auth + CSRF。
		ar.Post("/projects/{id}/pipeline/import", makeImportPipelineHandler(pl))

		// 构建/部署配置(Story 2.4):独立表/端点,与 /pipeline(2-2 spec)各自路由;
		// /pipeline/settings 比 /pipeline 多一段,不会被吞。GET 过 auth;PUT 写方法过 auth + CSRF。
		ps := o.pipelineSettings
		ar.Get("/projects/{id}/pipeline/settings", makeGetPipelineSettingsHandler(ps))
		ar.Put("/projects/{id}/pipeline/settings", makeSavePipelineSettingsHandler(ps, o.varGroups))

		// 流水线配置合法性校验(Story 2.6):只读聚合视图 + 认证。
		// 聚合 spec(2-2)+ settings(2-4)+ trigger(2-3)+ 项目凭据,跑跨 tab 校验。
		// 复用已注入的 o.pipelines/o.pipelineSettings/o.triggers/o.projects/o.vault,无需新 Option。
		// /pipeline/validation 比 /pipeline 多一段,不会被吞;GET 过 auth。
		ar.Get("/projects/{id}/pipeline/validation",
			makeGetPipelineValidationHandler(pl, ps, t, p, v))

		// 运行模型 + 列表 + 详情 + 取消 + SSE 状态流(Story 3.1)。rs 为 nil 时返回 503。
		// SSE events 为 GET,豁免 CSRF;cancel 为写方法,过 CSRF。均过 requireAuth。
		rs := o.runs
		ar.Get("/runs", makeListRunsHandler(rs, o.access))
		ar.Get("/runs/{id}", makeGetRunHandler(rs))
		ar.Get("/runs/{id}/events", makeRunEventsHandler(rs, o.runSub))
		// 历史日志拉取 / 分页(Story 3.6):只读 + 认证;sinceSeq 分页;complete=终态。
		// ?tail=<n> 走尾部窗口模式(详情页默认只取最近一屏)。
		ar.Get("/runs/{id}/logs", makeRunLogsHandler(rs))
		// 全部日志下载:逐行流式落成 .txt,不进内存堆聚全量。
		// 权限照 /runs/{id}/… 的既有口径来:resolveGuardTarget 只认「api / runs / {id}」前三段,
		// 深一段的 GET 自动落 act_view —— 与产物下载 /runs/{id}/artifacts/{aid}/download 同理,
		// 不需要额外接线。
		ar.Get("/runs/{id}/logs/download", makeRunLogsDownloadHandler(rs))
		// 构建产物契约(Story 3.4 / FR-6):只读 + 认证;按 (type, reference) 供 Epic 4 消费。
		ar.Get("/runs/{id}/artifacts", makeRunArtifactsHandler(rs))
		// 工作区目录快照(每个构建节点执行完时的现场目录清单):只读 + 认证。快照未启用 → 503。
		ar.Get("/runs/{id}/snapshots", makeRunSnapshotsHandler(rs, o.snapshots))
		// 产物下载(Story 8-16 续):按 reference 句柄从制品库取真字节流下载。o.artifactStore 为 nil → 503。
		ar.Get("/runs/{id}/artifacts/{artifactId}/download", makeArtifactDownloadHandler(rs, o.artifactStore))
		// 测试报告 + 质量门禁(Story 8-6 / FR-8-6):只读 + 认证;通过/失败/跳过 + 覆盖率 + 门禁裁决。
		ar.Get("/runs/{id}/test-report", makeRunTestReportHandler(rs))
		ar.Post("/runs/{id}/cancel", makeCancelRunHandler(rs))
		// 人工审批门(Story 8-4):批准/拒绝某运行的审批门阶段 + 列审批记录。
		// approve/reject 为写方法,过 auth + CSRF + 分组权限(runs/{id} → ActOperate);
		// actor 来自会话(谁点的地落到审计与 decided_by),coord/store 为 nil → 503。
		ar.Post("/runs/{id}/approve", makeApprovalDecisionHandler(o.approvalCoord, o.approvalStore, aud, authn, true))
		ar.Post("/runs/{id}/reject", makeApprovalDecisionHandler(o.approvalCoord, o.approvalStore, aud, authn, false))
		ar.Get("/runs/{id}/approvals", makeListApprovalsHandler(o.approvalStore))
		// 环境晋级流(Story 8-7 / FR-8-7):把成功运行晋级到下一环境(gated 复用审批门内核)+ 列晋级历史。
		// promote 为写方法,过 auth + CSRF;o.promotionStore 为 nil → 503。
		ar.Post("/runs/{id}/promote", makePromoteRunHandler(o.promotionStore, rs, o.approvalCoord, o.approvalStore, o.vault, aud))
		ar.Get("/runs/{id}/promotions", makeListRunPromotionsHandler(o.promotionStore))
		// SSH 部署执行(Story 4.2 / FR-10):认证 + CSRF(写方法)。dep 为 nil → 503。
		// 取 run + 产物 + 服务器 → deploy.Deploy(逐机经 SSH 执行部署命令,array 不拼 shell)
		// → 据结果更新 run 终态 → 返回填好的 targets。部署执行失败不 500(每机 status=failed)。
		ar.Post("/runs/{id}/deploy", makeDeployRunHandler(o.deployer, rs, o.secretSource))
		// 仅重试失败目标(Story 4.5 / FR-13):认证 + CSRF(写方法)。dep 为 nil → 503。
		// 取 run 当前 failed/rolled_back 目标 → 复用产物 + 配置并行重跑 → 逐目标 upsert(成功机不动)
		// → 重算 run 终态 → 返回全量最新 targets。run 非失败 / 无失败目标 → 422;不存在 → 404。
		// 重试执行失败不 500(被重试目标 status=failed)。比 /deploy 多一段,不会被吞。
		ar.Post("/runs/{id}/deploy/retry", makeRetryDeployHandler(o.deployer, rs, o.secretSource))
		// 交互式分批部署(P0 · 对标云效 firstBatchPause):续发暂停中的其余 pending / 中止保留旧版本。
		// 认证 + CSRF。比 /deploy 多一段,不会被吞。dep 为 nil → 503。
		ar.Post("/runs/{id}/deploy/continue", makeContinueDeployHandler(o.deployer, rs, o.secretSource))
		ar.Post("/runs/{id}/deploy/abort", makeAbortDeployHandler(o.deployer, rs, o.secretSource))
		// 部署前备份的列表与恢复:列表只读;恢复是写操作(认证 + CSRF + 审计)。
		// 部署目录 / 重启命令取自该次部署记录,恢复请求体不带任何命令(见 deploy/backup.go)。
		ar.Get("/runs/{id}/targets/{serverId}/backups", makeListDeployBackupsHandler(o.deployer))
		ar.Post("/runs/{id}/targets/{serverId}/backups/{backupId}/restore",
			makeRestoreDeployBackupHandler(o.deployer, aud, authn))

		// AI 失败诊断(Story 7.2):显式(重)诊断。认证 + CSRF(写方法)。
		// 取 run 失败日志 → 脱敏 → ai.Diagnose → 持久化 → 返回 diagnosis 子 DTO。
		// 非失败 → 422 run_not_failed;不存在 → 404;任何 LLM 失败 → 200 + status=unavailable
		// (绝不 500、绝无密钥)。复用已注入 rs + aiSettings(o.aiSettings),无新顶层依赖。
		ar.Post("/runs/{id}/diagnose", makeDiagnoseRunHandler(rs, o.aiSettings, o.secretSource))

		// 成功/失败差异对比(Story 7.3;FR-25):只读 + 认证。取本次 run(commit)+ LastSuccessfulRun
		// (同项目+同分支+更早+最近成功)+ 项目 repoURL/凭据 → RunDiffer(go-git 克隆 + tree diff)→ DTO。
		// 无 baseline / 无 commit / 克隆失败 / commit 不可达 → 200 available:false degraded(绝不 500);
		// run 不存在 → 404。复用已注入 rs + p + v + 注入的 RunDiffer。differ 为 nil → 503。
		ar.Get("/runs/{id}/diff", makeRunDiffHandler(runDiffDeps{
			runs:     rs,
			projects: p,
			vault:    v,
			differ:   o.runDiffer,
		}))

		// 诊断反馈闭环(Story 7.5;FR-26):对 ready 诊断 👍/👎(👎 可附正确根因)。认证 + CSRF(写方法)。
		// run 不存在 → 404;无诊断 → 422 no_diagnosis;同 run 重复提交 = upsert 覆盖最新。
		// correctRootCause 脱敏(过 mask)+ 长度上限。复用已注入 rs + o.feedback(WithDiagnosisFeedback)。
		// fb 为 nil → 503。GET diagnosis-stats 在 /settings 组内(只读 + 认证)。
		ar.Post("/runs/{id}/diagnosis/feedback", makeSubmitDiagnosisFeedbackHandler(rs, o.feedback, o.secretSource))

		// 手动触发创建运行(Story 3.2):认证 + CSRF;actor=admin;返 201 run-detail DTO。
		// o.parameters 非 nil 时,据项目参数定义校验 + 强转 + 填默认(typed params,P0);无定义则透传。
		// 可选 serverId:只接受该项目流水线部署节点配置过且本次可见的主机(仅记录,不改落点)。
		ar.Post("/projects/{id}/runs", makeManualRunHandler(rs, o.parameters, aud, o.vault, p, o.servers, o.access, o.refsLister))
		// 手动触发弹窗的候选主机:该流水线部署节点配置过 ∩ 本次可见,按配置顺序。
		ar.Get("/projects/{id}/run-hosts", makeRunHostsHandler(p, o.servers, o.access))

		// 账户设置(Story 1.7):改口令 / 会话列表 / 撤销会话。ac 为 nil 时 handler 返回 503。
		// 改口令、撤销会话为写方法,过 auth + CSRF;列表为 GET,过 auth。
		// 改口令 / 撤销会话为敏感操作,业务成功后接 audit(detail 绝无明文口令)。
		ac := o.account
		ar.Post("/account/password", makeChangePasswordHandler(ac, aud))
		// 首次设置本地口令(OAuth/OIDC 自动建号没有本人知道的口令,不能走「输入当前口令」)。
		// 仅在账号尚无本地口令时放行,已有口令 → 409(见 auth.SetInitialPassword)。
		ar.Post("/account/password/initial", makeSetInitialPasswordHandler(ac, aud))
		// 本地档案(显示名 + 邮箱)本人可改;写 users 两列,审计记新值供事后认出冒充。
		ar.Post("/account/profile", makeUpdateProfileHandler(o.usersSvc, aud))
		ar.Get("/account/sessions", makeListSessionsHandler(ac))
		ar.Delete("/account/sessions/{id}", makeRevokeSessionHandler(ac, aud))

		// 容器页主机卡片的每用户视图偏好(置顶 + 手动顺序)。GET 过 auth;PUT 为写方法,过 auth + CSRF。
		// 按会话 user_id 定位,天然只作用于本人;没设置过的人读到空偏好,不是 404。
		ar.Get("/account/server-view", makeGetServerViewPrefsHandler(o.serverPrefs))
		ar.Put("/account/server-view", makePutServerViewPrefsHandler(o.serverPrefs))

		// 项目页卡片的每用户手动顺序。同样按会话 user_id 定位,没设置过的人读到空顺序。
		ar.Get("/account/project-view", makeGetProjectViewPrefsHandler(o.projectPrefs))
		ar.Put("/account/project-view", makePutProjectViewPrefsHandler(o.projectPrefs))

		// 可配置 AI 提供商(Story 7.1)。aiSvc 为 nil 时 handler 返回 503。
		// GET 过 auth;PUT/test 为写方法,过 auth + CSRF。apiKey 加密入库、响应仅掩码。
		aiSvc := o.aiSettings
		ar.Get("/settings/ai", makeGetAISettingsHandler(aiSvc))
		ar.Put("/settings/ai", makeSaveAISettingsHandler(aiSvc))
		ar.Post("/settings/ai/test", makeTestAISettingsHandler(aiSvc))

		// 诊断反馈闭环统计(Story 7.5;FR-26):准确率/计数/最近趋势/最近 corrections(知识库种子可视化)。
		// 只读 + 认证;无反馈 → 全 0 / 空数组 / accuracy:null(不报错)。fb 为 nil → 503。
		ar.Get("/settings/diagnosis-stats", makeDiagnosisStatsHandler(o.feedback))

		// AI 生成流水线配置(Story 2.5):浅克隆分析 + LLM 生成提案 + 全/部分接受应用。
		// generate 复用 aiSvc + projects(p)+ vault(v);apply 复用 pipelines(pl)+ settings(ps)+ triggers(t)。
		// /pipeline/ai-generate、/pipeline/ai-apply 比 /pipeline 多一段,不会被吞;均为写方法,过 auth + CSRF。
		// 两路优雅降级(AI 未配 / clone 失败 / LLM 失败)均 HTTP 200,绝不 500、绝无明文密钥。
		aiGenDeps := aiGenerateDeps{
			analyzer:    o.aiAnalyzer,
			aiSvc:       aiSvc,
			projects:    p,
			pipes:       pl,
			settings:    ps,
			triggers:    t,
			vault:       v,
			customNodes: o.customNodes,
			buildEnvs:   o.buildEnvSvc,
		}
		ar.Post("/projects/{id}/pipeline/ai-generate", makeAIGenerateHandler(aiGenDeps))
		ar.Post("/projects/{id}/pipeline/ai-apply", makeAIApplyHandler(aiGenDeps))

		// AI 脚本风险标注(护城河 · AI moat):对流水线脚本步骤(Epic 8 script step)做风险标注 —
		// 确定性正则预扫(rm -rf /、curl|sh、chmod 777、明文密钥、latest 镜像)+ 可选 LLM 语义增强。
		// 复用 aiSvc + projects(p)+ settings(ps)+ secretSource(出网前脱敏)。写方法,过 auth + CSRF。
		// AI 未配/失败均 200 + 确定性结果 + aiEnhanced=false,绝不 500、绝无明文密钥。
		aiRisk := aiRiskDeps{aiSvc: aiSvc, projects: p, settings: ps, secretSource: o.secretSource}
		ar.Post("/projects/{id}/pipeline/analyze-risks", makeAnalyzeRisksHandler(aiRisk))

		// AI 运维终端助手(运维终端 P1 · 护城河):中文 → 命令卡 / 命令解释。复用 aiSvc。
		// 写方法,过 auth + CSRF。未配 AI → 200 + available=false(前端提示去设置配);命令最终
		// risk 由领域层确定性复核(rm -rf/mkfs/dd/关机等无条件 danger),前端据此拦截直接执行。
		ar.Post("/ai/command", makeAICommandHandler(aiSvc))
		ar.Post("/ai/explain", makeAIExplainHandler(aiSvc))
		ar.Post("/ai/complete", makeAICompleteHandler(aiSvc)) // P2 智能补全(前缀→完整命令)
		ar.Post("/ai/compose", makeAIComposeHandler(aiSvc))   // 中文 → docker-compose.yml

		// 只读源码读取(Story 3.6;FR-4 预埋,7-4 消费):go-git 浅克隆读 tree/blob。
		// 复用已注入 projects(p)+ vault(v)取凭据 + 注入的 SourceReader。reader 为 nil → 503。
		// /source/tree、/source/blob 比 /projects/{id} 多两段,不会被吞;GET 过 auth。
		srcDeps := sourceDeps{projects: p, vault: v, reader: o.sourceReader}
		ar.Get("/projects/{id}/source/tree", makeSourceTreeHandler(srcDeps))
		ar.Get("/projects/{id}/source/blob", makeSourceBlobHandler(srcDeps))

		// 「流水线即代码」预览/校验(GitOps Slice 3):按 ref 拉取仓库 .pipewright.yml 并校验,
		// 让用户在依赖它驱动运行之前看清运行时会用到的配置摘要、显式捕获 YAML 错误(运行时静默回退)。
		// 复用 srcDeps(projects + vault + SourceReader);/pac/preview 比 /projects/{id} 多两段,不会被吞;GET 过 auth。
		ar.Get("/projects/{id}/pac/preview", makePacPreviewHandler(srcDeps))

		// 列仓库分支/tag(代码管理区 · Story 8-18):供前端触发时分支/commit 下拉。o.refsLister 为 nil → 503。
		ar.Get("/projects/{id}/refs", makeListRefsHandler(p, v, o.refsLister))
		ar.Get("/projects/{id}/commits", makeListCommitsHandler(p, v, o.refsLister))

		// 项目本地缓存:列体积 + 一键清除(代码镜像 / 项目依赖缓存)。GET 只读;POST 是写方法 →
		// 过 auth + CSRF,并被 accessGuardMiddleware 按 URL 认成项目资源判 ActOperate。
		// 两处底盘都没注入 → 503。清除逐类记一条审计(project_cache_clear)。
		ar.Get("/projects/{id}/cache", makeGetProjectCacheHandler(p, o.projectCache))
		ar.Post("/projects/{id}/cache/clear", makeClearProjectCacheHandler(p, o.projectCache, aud, authn))
		// 显式同步仓库(refs sync):用户在前端点「⟳ 同步远程」时调用,触发 repocache 增量 fetch + 回读,
		// 让远程刚 push 的新分支/新 tag 立刻出现在下拉里。POST 命中写方法 → 过 auth + CSRF(上层 middleware 已统一罩住);
		// handler 内部按结果记 audit(NFR-8:写操作的任何尝试均留痕)。o.refsLister 为 nil → 503。
		// ar.Post("/projects/{id}/refs/sync", makeSyncRefsHandler(p, v, o.refsLister, aud)) // TODO(restore after refs_sync handler is re-added)
		ar.Get("/projects/{id}/runner", makeGetRunnerHandler(o.runnerConfig))
		ar.Put("/projects/{id}/runner", makeSaveRunnerHandler(o.runnerConfig, aud))

		// 目标服务器登记 + 通用 SSH 执行层(Story 4.1;internal/target,FR-14)。
		// sv 为 nil 时 handler 返回 503。GET/List/Get 过 auth;create/update/delete/test 为写方法,
		// 过 auth + CSRF。/servers/{id}/test 比 /servers/{id} 多一段,不会被吞。
		// SSH 私钥/口令经 vault 即用即弃,响应/错误绝无明文(AC-SEC-01/02)。
		sv := o.servers
		ar.Get("/servers", makeListServersHandler(sv, o.access))
		ar.Post("/servers", makeCreateServerHandler(sv, o.access, aud, authn))
		ar.Get("/servers/{id}", makeGetServerHandler(sv))
		ar.Put("/servers/{id}", makeUpdateServerHandler(sv, o.access, aud, authn))
		ar.Delete("/servers/{id}", makeDeleteServerHandler(sv, o.access, aud, authn))
		ar.Post("/servers/{id}/test", makeTestServerHandler(sv))
		// 集群目标(K8s 发布那条腿;internal/kube)。kc 为 nil 时 handler 返回 503。
		// kubeconfig 经 vault 即用即弃,响应/错误/审计绝无明文(AC-SEC-01)。
		kc := o.kubeClusters
		ar.Get("/kube-clusters", makeListKubeClustersHandler(kc, o.access))
		ar.Post("/kube-clusters", makeCreateKubeClusterHandler(kc, o.access, aud, authn))
		ar.Get("/kube-clusters/{id}", makeGetKubeClusterHandler(kc))
		ar.Put("/kube-clusters/{id}", makeUpdateKubeClusterHandler(kc, o.access, aud, authn))
		ar.Delete("/kube-clusters/{id}", makeDeleteKubeClusterHandler(kc, o.access, aud, authn))
		ar.Post("/kube-clusters/{id}/test", makeTestKubeClusterHandler(kc, aud, authn))
		// 证书申请与发布(internal/cert)。cs 为 nil 时 handler 返回 503。
		// 读要 cert.view、写要 cert.manage;往目标机写东西的四个动作(落点增删改、发布)还要
		// 那台机器的 ActOperate —— 两道轴各挡一件事,见 certs.go 头注释。
		// 私钥只有一个出口:GET /certs/{id}/bundle(要 cert.manage + 每次留审计 + no-store)。
		// 字面段 cas / accounts / import / check 由 chi 优先于 /{id} 匹配,不会被详情吞掉。
		// POST /certs/check 不是只读:它会当场续期落在窗口里的证书,所以吃 cert.manage 且留审计。
		cs := o.certs
		ar.Get("/certs", makeListCertsHandler(cs))
		ar.Post("/certs", makeCreateCertHandler(cs, aud, authn))
		ar.Get("/certs/cas", makeListCAsHandler())
		ar.Get("/certs/accounts", makeListCertAccountsHandler(cs))
		ar.Post("/certs/accounts", makeRegisterCertAccountHandler(cs, aud, authn))
		ar.Post("/certs/import", makeImportCertHandler(cs, aud, authn))
		ar.Post("/certs/check", makeCheckCertsHandler(cs, aud, authn))
		ar.Get("/certs/settings", makeGetCertSettingsHandler(cs))
		ar.Put("/certs/settings", makeSetCertSettingsHandler(cs, aud, authn))
		ar.Get("/certs/{id}", makeGetCertHandler(cs))
		ar.Delete("/certs/{id}", makeDeleteCertHandler(cs, aud, authn))
		ar.Post("/certs/{id}/replace", makeReplaceCertHandler(cs, aud, authn))
		ar.Post("/certs/{id}/issue", makeIssueCertHandler(cs, aud, authn))
		ar.Post("/certs/{id}/auto-renew", makeSetAutoRenewHandler(cs, aud, authn))
		ar.Post("/certs/{id}/renew-window", makeSetRenewWindowHandler(cs, aud, authn))
		ar.Get("/certs/{id}/bundle", makeCertBundleHandler(cs, aud, authn))
		ar.Get("/certs/{id}/targets", makeListCertTargetsHandler(cs))
		ar.Get("/certs/{id}/events", makeListCertEventsHandler(cs))
		ar.Post("/certs/{id}/targets", makeAddCertTargetHandler(cs, o.access, aud, authn))
		ar.Put("/certs/{id}/targets/{targetId}", makeUpdateCertTargetHandler(cs, o.access, aud, authn))
		ar.Delete("/certs/{id}/targets/{targetId}", makeDeleteCertTargetHandler(cs, o.access, aud, authn))
		ar.Post("/certs/{id}/deploy", makeDeployCertHandler(cs, o.access, aud, authn))
		// 服务日志查看(Story 6.2;FR-16,经 SSH 取目标服务器日志)。复用 sv(4-1 装配,无新服务)。
		// 均为 GET 只读 → 过 auth、豁免 CSRF。source/target 严格白名单校验(AC-SEC-02);
		// SSH/命令失败人读不 500;实时 /logs/stream 为 SSE,客户端断开即关 SSH session。
		// 比 /servers/{id} 多一段,不会被吞。
		ar.Get("/servers/{id}/logs", makeServerLogsHandler(sv))
		ar.Get("/servers/{id}/logs/stream", makeServerLogsStreamHandler(sv))
		// 多机状态总览 —— 服务器层指标(Story 6.1;FR-15,经 SSH 跑固定白名单只读命令采集
		// CPU/内存/磁盘)。复用 sv(4-1 装配,无新服务)。均为 GET 只读 → 过 auth、豁免 CSRF。
		// 采集命令纯静态 array、不接受任何用户输入(AC-SEC-02);某台不可达/某指标缺失 →
		// reachable:false / 该指标 null,不 500。批量端点逐台并行有界、各自独立。
		// chi 字面段优先于 {id},/servers/metrics 不会被 /servers/{id} 吞。
		ar.Get("/servers/metrics", makeAllServerMetricsHandler(sv, o.serverMetricsCache, o.access))
		ar.Get("/servers/{id}/metrics", makeServerMetricsHandler(sv, o.serverMetricsCache))
		// 容器管理列表/聚合(Portainer 式总览)——经 SSH 跑 `docker ps -a --format {{json .}}`
		// 采集容器清单。复用 sv(4-1 装配,无新服务)。GET 只读 → 过 auth、豁免 CSRF。命令纯静态
		// array、不接受任何用户输入(AC-SEC-02);某台不可达/无运行时 → reachable:false / runtime:""
		// ,不 500。批量端点逐台并行有界、各自独立。容器**生命周期**写操作复用上面的 /service/action
		// (type=docker)。chi 字面段 /servers/containers 优先于 {id},不会被吞。
		ar.Get("/servers/containers", makeAllServerContainersHandler(sv, o.access))
		ar.Get("/servers/{id}/containers", makeServerContainersHandler(sv))
		// 容器实时资源 stats(docker stats --no-stream)。字面段 stats 不与 {id}/containers 冲突。
		ar.Get("/servers/{id}/containers/stats", makeServerContainerStatsHandler(sv))
		// 容器详情 inspect(docker inspect → 精选字段)。
		ar.Get("/servers/{id}/containers/{containerId}/inspect", makeContainerInspectHandler(sv))
		// 一键清理:磁盘占用(docker system df)+ prune(写,过 CSRF + 审计)。
		ar.Get("/servers/{id}/system/df", makeSystemDfHandler(sv))
		ar.Post("/servers/{id}/system/prune", makeSystemPruneHandler(sv, aud))
		// 新增容器(docker run) —— 写操作,过 auth + CSRF。参数严格白名单 + array 化,
		// 非法 400 invalid_create_spec;SSH/命令失败人读不 500;成功后写审计(detail 仅 image/name)。
		ar.Post("/servers/{id}/containers", makeCreateContainerHandler(sv, aud))
		// 镜像管理 —— 列表(只读)+ 拉取/删除(写,过 CSRF + 审计)。镜像引用严格白名单 + array 化。
		ar.Get("/servers/{id}/images", makeServerImagesHandler(sv))
		ar.Post("/servers/{id}/images/pull", makeImagePullHandler(sv, aud))
		ar.Post("/servers/{id}/images/remove", makeImageRemoveHandler(sv, aud))
		// Compose/Stacks —— 列表(只读)+ 部署(贴 yaml → up)+ start/stop/restart/down。
		// 项目名严格白名单 + array 化;compose 内容经 Upload 落文件(非 shell 注入面)。写过 CSRF + 审计。
		ar.Get("/servers/{id}/stacks", makeServerStacksHandler(sv))
		ar.Get("/servers/{id}/stacks/{name}", makeServerStackDetailHandler(sv))
		ar.Post("/servers/{id}/stacks/deploy", makeStackDeployHandler(sv, aud))
		ar.Post("/servers/{id}/stacks/action", makeStackActionHandler(sv, aud))
		ar.Post("/servers/{id}/stacks/save", makeStackSaveHandler(sv, aud))
		// 容器 AI 诊断 / 看日志(AI moat):取容器日志 → ai.Diagnose 出根因+修复。复用 sv +
		// o.aiSettings。出网前脱敏;AI 未配/失败 → 200 unavailable,绝不 500。比 {id} 多两段不被吞。
		ar.Post("/servers/{id}/containers/{containerId}/diagnose", makeContainerDiagnoseHandler(sv, o.aiSettings))
		// 数据卷 + 网络 —— 列表(只读)+ 创建/删除(写,过 CSRF + 审计)。名称白名单 + array 化。
		ar.Get("/servers/{id}/volumes", makeServerVolumesHandler(sv))
		ar.Post("/servers/{id}/volumes/create", makeVolumeCreateHandler(sv, aud))
		ar.Post("/servers/{id}/volumes/remove", makeVolumeRemoveHandler(sv, aud))
		ar.Get("/servers/{id}/networks", makeServerNetworksHandler(sv))
		ar.Post("/servers/{id}/networks/create", makeNetworkCreateHandler(sv, aud))
		ar.Post("/servers/{id}/networks/remove", makeNetworkRemoveHandler(sv, aud))
		// 网络详情:某网络上连着哪些容器 + 连接/断开。network 段白名单 + array 化。
		ar.Get("/servers/{id}/networks/{network}/containers", makeNetworkContainersHandler(sv))
		ar.Post("/servers/{id}/networks/{network}/connect", makeNetworkConnectHandler(sv, aud))
		ar.Post("/servers/{id}/networks/{network}/disconnect", makeNetworkDisconnectHandler(sv, aud))
		// 服务操作 —— 重启/停止/启动(Story 6.3;FR-17,经 SSH 跑 systemctl/docker)。
		// 复用 sv(4-1 装配)+ aud(1-4 装配),无需新服务。写操作 → 过 auth + CSRF。
		// type/target/action 严格白名单(AC-SEC-02:首字符非 `-` 防 flag 注入、无 shell 元字符
		// 防命令注入、action 枚举);命令 array 化经 target.Exec 不拼 shell。非法 → 400
		// invalid_service_target;SSH/命令失败人读不 500;成功投递后写审计(detail 脱敏)。
		// 比 /servers/{id} 多两段,不会被吞。
		ar.Post("/servers/{id}/service/action", makeServiceActionHandler(sv, aud))
		// 容器内交互终端(Story 6.4;FR-18,WS ↔ SSH → docker exec -it)。复用 sv(4-1 装配)
		// + aud(1-4 装配),无需新服务。**平台唯一 WS 升级点**(其余实时流走 SSE)。GET 升级
		// → 过 auth(未登录 401 不升级);CSRF 对 GET 豁免,改以同源(Origin)校验防跨站劫持。
		// containerId 严格白名单(首字符非 `-` 防 flag 注入、无 shell 元字符)+ shell 枚举白名单;
		// 命令 array 化经 target.ExecInteractive 不拼 shell。握手成功(PTY 建立)后写审计(detail 脱敏)。
		// 比 /servers/{id} 多两段,不会被吞。
		ar.Get("/servers/{id}/containers/{containerId}/terminal", makeContainerTerminalHandler(sv, aud, o.access, authn))
		// 主机 shell 终端(「连服务器终端」的目标:SSH 直起交互 shell)。进容器留给用户在 shell 里
		// 自己 docker exec 自由探索(不绑死容器;很多服务器没 docker)。WS 升级,同源校验 + shell
		// 白名单;审计 server_terminal。比 /servers/{id} 多一段,不会被吞。
		ar.Get("/servers/{id}/terminal", makeServerTerminalHandler(sv, aud, o.access, authn))
		// 远程文件面板(「远程」弹窗的下半屏:列目录 / 读正文 / 存正文 / 下载(文件或整个目录)/ 上传 / 改名)。
		// 每条路由**含 GET**都按 ActOperate 把关 —— 读主机上任意文件不是平台语义的「查看」,
		// 它与开终端等价(实现见 server_fs.go 头注释)。写与下载留审计,detail 只有路径与体积。
		// 比 /servers/{id} 多一段,不会被吞。
		//
		// 上传是一条会话式分块的路(fs_upload.go):begin 开批次并拨好一条连接,chunk 逐块追加
		// (裸请求体,不落平台磁盘),status 问远端实测偏移,complete 改名落地,abort 清半成品。
		// 这样大文件既不吃平台盘,断线也能接着传而不是从头再来。
		fsUploads := newFSUploadStore()
		ar.Get("/servers/{id}/fs", makeFSListHandler(sv, o.access))
		ar.Get("/servers/{id}/fs/content", makeFSContentHandler(sv, o.access))
		ar.Post("/servers/{id}/fs/content", makeFSWriteHandler(sv, o.access, aud, authn))
		ar.Get("/servers/{id}/fs/download", makeFSDownloadHandler(sv, o.access, aud, authn))
		ar.Post("/servers/{id}/fs/op", makeFSOpHandler(sv, o.access, aud, authn))
		ar.Post("/servers/{id}/fs/upload/begin", makeFSUploadBeginHandler(sv, o.access, fsUploads))
		ar.Put("/servers/{id}/fs/upload/chunk", makeFSUploadChunkHandler(sv, o.access, fsUploads))
		ar.Get("/servers/{id}/fs/upload/status", makeFSUploadStatusHandler(sv, o.access, fsUploads))
		ar.Post("/servers/{id}/fs/upload/complete", makeFSUploadCompleteHandler(sv, o.access, fsUploads, aud, authn))
		ar.Post("/servers/{id}/fs/upload/abort", makeFSUploadAbortHandler(sv, o.access, fsUploads, aud, authn))
		// 通知渠道(Story 5.1;FR-19)。nf 为 nil 时 handler 返回 503。
		// GET(列表/详情)过 auth;POST/PUT/DELETE/test 为写方法,过 auth + CSRF。
		// 敏感字段(SMTP 密码)加密入库、响应仅 hasPassword。test 须在 {id} 路由内单独注册。
		nf := o.notifications
		// 通知全局配置(外发通知默认文案语言)。
		ar.Get("/notifications/config", makeGetNotifyConfigHandler(nf))
		ar.Put("/notifications/config", makeSetNotifyConfigHandler(nf))

		// 运行数据保留策略(全局)。GET 过 auth;PUT 写方法过 auth + CSRF。
		ar.Get("/retention/config", makeGetRetentionConfigHandler(o.retention))
		ar.Put("/retention/config", makeSetRetentionConfigHandler(o.retention))

		// 自动 HTTPS + 域名反向代理(R1):路由 CRUD;经已装配的 target.Service 在目标主机上编排
		// Caddy(渲染 Caddyfile + reload),Caddy 自动经 Let's Encrypt(HTTP-01)签发/续期证书。
		// px 为 nil → handler 返回 503。GET(列表)过 auth;POST/DELETE/enabled/refresh 为写方法,
		// 过 auth + CSRF;写操作记审计(detail 仅域名/容器/端口,无敏感信息)。enabled/refresh 比
		// /proxy/routes/{id} 多一段,不会被吞。
		px := o.proxy
		ar.Get("/proxy/routes", makeListProxyRoutesHandler(px))
		ar.Post("/proxy/routes", makeCreateProxyRouteHandler(px, aud))
		// 跨主机证书总览大盘(R2 E2.4):聚合全部路由 + 主机展示名 + 证书状态(只读,无审计)。
		// 字面段 /proxy/overview 与 /proxy/routes 不同首段,不会被吞。
		ar.Get("/proxy/overview", makeProxyOverviewHandler(px))
		// 更新高级配置(R2:多域名 / 访问控制 / 安全头 / 压缩 / 重定向)。写方法,过 auth + CSRF + 审计。
		ar.Put("/proxy/routes/{id}", makeUpdateProxyRouteHandler(px, aud))
		ar.Post("/proxy/routes/{id}/enabled", makeSetProxyRouteEnabledHandler(px, aud))
		ar.Post("/proxy/routes/{id}/refresh", makeRefreshProxyRouteHandler(px))
		ar.Delete("/proxy/routes/{id}", makeDeleteProxyRouteHandler(px, aud))
		// 反代环境(pipewright-caddy 容器)知情同意 + 移除:GET 探测状态(auth);DELETE 移除容器
		// (auth + CSRF + 审计;保留证书卷)。字面段 /proxy/caddy 与 /proxy/routes 不同尾段,不会被吞。
		ar.Get("/proxy/caddy", makeProxyCaddyStatusHandler(px))
		// POST 显式部署反代环境(ensureCaddy,无需先绑域名;写方法,过 auth + CSRF + 审计)。
		ar.Post("/proxy/caddy", makeProxyCaddyPrepareHandler(px, aud))
		// POST 重新下发:把库里该主机所有 enabled 路由整体重推一遍(容器被删/重建、配置丢失后恢复)。
		// 比 /proxy/caddy 多一段,不会被吞。写方法,过 auth + CSRF + 审计。
		ar.Post("/proxy/caddy/reapply", makeReapplyProxyCaddyHandler(px, aud))
		ar.Delete("/proxy/caddy", makeRemoveProxyCaddyHandler(px, aud))
		// 反代镜像(Caddy)全局配置:目标主机连不上 ghcr.io 时换一个可达镜像。
		// GET 只读(auth);PUT 写方法(auth + CSRF + 审计)。字面段 /proxy/settings 不与既有段冲突。
		// 生效优先级:显式配置 > PIPEWRIGHT_CADDY_IMAGE > 内置自构建镜像;空串 = 清除显式配置。
		ar.Get("/proxy/settings", makeGetProxySettingsHandler(px))
		ar.Put("/proxy/settings", makeSaveProxySettingsHandler(px, aud))

		// DNS 提供商集成层(R3 E3.1–E3.4):Cloudflare / DNSPod / 阿里云 DNS 接入(凭据走 vault)。
		// dp 为 nil → handler 返回 503。GET(列表)过 auth;POST/DELETE/verify 为写方法,过 auth + CSRF + 审计。
		// DNS token 经 vault 密文、apply 时即用即弃,响应/审计/日志绝无明文 token。
		// 字面段 /proxy/subdomains 与 /proxy/routes 不同尾段,不会被吞。
		dp := o.dnsProviders
		ar.Get("/dns/providers", makeListDNSProvidersHandler(dp))
		ar.Post("/dns/providers", makeCreateDNSProviderHandler(dp, o.vault, aud))
		ar.Post("/dns/providers/{id}/verify", makeVerifyDNSProviderHandler(dp, aud))
		// 该凭据账号托管的根域清单(只读):供「一键瞬时子域名」选根域,以及查看这个账号能签哪些域。
		// 根域不再是 dns_providers 表的字段,由服务商账号侧域名动态推导。
		ar.Get("/dns/providers/{id}/zones", makeListProviderZonesHandler(dp))
		ar.Delete("/dns/providers/{id}", makeDeleteDNSProviderHandler(dp, aud))
		// 瞬时子域名分配(R3 E3.3 + E3.4):建 A 记录 + 建 DNS-01 反代路由 → 普通 Route DTO。
		ar.Post("/proxy/subdomains", makeAllocateSubdomainHandler(subdomainDeps{dns: dp, servers: sv, proxy: px}, aud))

		// Per-PR 预览环境(R4 E4.1 · 差异化王牌):列预览环境 / 手动回收 / 项目级预览配置。
		// pv 为 nil → handler 返回 503。GET 过 auth;reclaim + config-PUT 为写方法,过 auth + CSRF + 审计。
		// /preview-envs/{id}/reclaim 比 /preview-envs 多两段、/projects/{id}/preview-config 比 /projects/{id}
		// 多一段,均不会被吞。DNS token 全程走 R3 vault,DTO/审计/日志绝无密钥。
		pv := o.previewEnvs
		ar.Get("/preview-envs", makeListPreviewEnvsHandler(pv))
		ar.Post("/preview-envs/{id}/reclaim", makeReclaimPreviewEnvHandler(pv, aud))
		ar.Get("/projects/{id}/preview-config", makeGetPreviewConfigHandler(pv))
		ar.Put("/projects/{id}/preview-config", makeSetPreviewConfigHandler(pv, aud))

		ar.Get("/notifications/channels", makeListChannelsHandler(nf))
		ar.Post("/notifications/channels", makeCreateChannelHandler(nf))
		ar.Get("/notifications/channels/{id}", makeGetChannelHandler(nf))
		ar.Put("/notifications/channels/{id}", makeUpdateChannelHandler(nf))
		ar.Delete("/notifications/channels/{id}", makeDeleteChannelHandler(nf))
		ar.Post("/notifications/channels/{id}/test", makeTestChannelHandler(nf))

		// 通知事件路由(Story 5.2;FR-20)。复用同一 notify.Service。「事件 → 渠道」映射:
		// GET(列表)过 auth;POST/DELETE 为写方法,过 auth + CSRF。未配置路由的事件不发送。
		ar.Get("/notifications/routes", makeListRoutesHandler(nf))
		ar.Post("/notifications/routes", makeCreateRouteHandler(nf))
		ar.Delete("/notifications/routes/{id}", makeDeleteRouteHandler(nf))

		// 通知模板(Story 5.3;FR-21)。复用同一 notify.Service。「事件(可选按渠道)→ 标题/正文
		// 模板」:渲染纯文本替换占位(无 RCE);未配模板的事件 → 平台默认文案(5-2 行为不变)。
		// GET(列表)过 auth;POST/PUT/DELETE 为写方法,过 auth + CSRF。
		ar.Get("/notifications/templates", makeListTemplatesHandler(nf))
		ar.Post("/notifications/templates", makeCreateTemplateHandler(nf))
		ar.Put("/notifications/templates/{id}", makeUpdateTemplateHandler(nf))
		ar.Delete("/notifications/templates/{id}", makeDeleteTemplateHandler(nf))

		// 通知投递台账(只读)。上面那些是「怎么发」的配置,这里回答「发出去了什么」:
		// 逐渠道的 ok/failed/skipped 记录。可见范围随项目分组收敛(同 GET /api/runs)。
		ar.Get("/notifications/deliveries", makeListDeliveriesHandler(nf, o.access))

		// 可配置异常检测与告警(Story 6.5;FR-23)。an 为 nil 时 handler 返回 503。
		// 规则 CRUD + 立即检测 + 告警列表;检测复用 6-1 指标采集(metricsCollector 适配
		// collectServerMetrics)逐服务器逐 enabled 规则求值,命中产告警入库(指标 null /
		// 不可达跳过,不误报)。GET(rules/alerts)过 auth;POST(rules/check)+ DELETE 为
		// 写方法,过 auth + CSRF。metric/operator 枚举校验;无规则 → 空检测不报错。
		// /anomaly/rules 字面段优先于 {id},/anomaly/check、/anomaly/alerts 不会被吞。
		an := o.anomaly
		ar.Get("/anomaly/config", makeAnomalyConfigHandler(o.anomalyInterval, o.anomalyCooldown))
		ar.Get("/anomaly/rules", makeListAnomalyRulesHandler(an))
		ar.Post("/anomaly/rules", makeCreateAnomalyRuleHandler(an))
		ar.Patch("/anomaly/rules/{id}", makeUpdateAnomalyRuleHandler(an))
		ar.Delete("/anomaly/rules/{id}", makeDeleteAnomalyRuleHandler(an))
		ar.Post("/anomaly/check", makeAnomalyCheckHandler(an))
		ar.Get("/anomaly/alerts", makeListAnomalyAlertsHandler(an))
		ar.Get("/metrics/history", makeMetricsHistoryHandler(o.metricsHistory))

		// 多 provider OAuth 凭据接入(连接 Gitee/GitHub/GitLab/自建)。oa 为 nil → handler 503。
		// apps 列表/upsert:GET 过 auth;PUT 写方法过 auth + CSRF(clientSecret 只写、加密入库、响应仅掩码)。
		// authorize/callback 均为 GET(过 auth、豁免 CSRF):authorize 生成绑会话 state → 302 跳授权页;
		// callback 验 state(CSRF 防护)→ Exchange → 经已注入 vault(v)把 access_token 存成 git_token
		// 凭据 → 302 跳回 /settings/vault。token/client_secret 经 vault 密文,响应/错误绝无明文。
		// 字面段 apps 优先于 {provider},/oauth/{provider}/authorize 不会被 /oauth/apps 吞。
		oa := o.oauth
		ar.Get("/oauth/apps", makeListOAuthAppsHandler(oa))
		ar.Put("/oauth/apps/{provider}", makeSaveOAuthAppHandler(oa))
		ar.Get("/oauth/{provider}/authorize", makeOAuthAuthorizeHandler(oa))
		// 回调按 state 里记录的「意图」分流:IntentVault → 存 git_token 凭据;
		// IntentBind → 把外部身份绑到当前账号。意图不符即拒绝(见 oauth.go)。
		ar.Get("/oauth/{provider}/callback", makeOAuthCallbackHandler(oauthCallbackDeps{
			svc: oa, vault: v, ident: o.identitySvc, aud: aud,
		}))
		// 绑定自己的 git 身份:authorize 签发 IntentBind state(bindKey = 会话 token)→ 302。
		// 身份列表/解绑:本人可见,DELETE 为写方法(过 CSRF)+ 审计。
		ar.Get("/oauth/{provider}/bind", makeOAuthBindStartHandler(oa))
		ar.Get("/account/identities", makeListIdentitiesHandler(o.identitySvc))
		ar.Delete("/account/identities/{bindingId}", makeUnbindIdentityHandler(o.identitySvc, aud))

		// 「登录用」OAuth 应用(admin 配置,与上面取 token 的 oauth_apps 分开两张表):
		// GET 过 auth;PUT 为写方法(过 auth + CSRF)。clientSecret 只写、密文入库、响应仅掩码。
		ar.With(RequireAdmin).Get("/admin/oauth/login-apps", makeListLoginAppsHandler(oa))
		ar.With(RequireAdmin).Put("/admin/oauth/login-apps/{provider}", makeSaveLoginAppHandler(oa))

		// DORA 四指标只读聚合(FR-8-15):部署频率 / 变更前置时长 / 变更失败率 / MTTR。
		// 对既有运行数据做纯聚合(无新表、无副作用)。GET 只读 → 过 auth、豁免 CSRF。
		// projectId 可选过滤;window 形如 30d(默认)。o.doraMetrics 为 nil → handler 返回 503。
		ar.Get("/metrics/dora", makeDoraMetricsHandler(o.doraMetrics))

		// 流水线模板(FR-8-13 复用基座):命名、可复用的流水线定义,跨项目共享。
		// tpl 为 nil → handler 返回 503。GET(列表/详情)过 auth;POST/PUT/DELETE/apply 为写方法,
		// 过 auth + CSRF + 审计,并在 handler 里按 library.edit 判点。模板 spec 不含明文 secret。
		// apply-template 比 /pipeline 多一段,不会被吞。
		tpl := o.templates
		ar.Get("/templates", makeListPipelineTemplatesHandler(tpl))
		ar.Post("/templates", makeCreatePipelineTemplateHandler(tpl, aud))
		ar.Get("/templates/{id}", makeGetPipelineTemplateHandler(tpl))
		ar.Put("/templates/{id}", makeUpdatePipelineTemplateHandler(tpl, aud))
		ar.Delete("/templates/{id}", makeDeletePipelineTemplateHandler(tpl, aud))
		ar.Post("/projects/{id}/pipeline/apply-template", makeApplyTemplateHandler(tpl, aud))

		// 变量组(FR-8-13 复用基座):命名、可复用的变量集合(key=value + secret 引用)。
		// vg 为 nil → handler 返回 503。GET 过 auth;POST/PUT/DELETE 为写方法,过 auth + CSRF + 审计。
		// secret 变量只存/回 credentialId + 掩码,绝无明文。
		// 变量组可归多个资源分组(0088):列表按可见范围收敛,单条由 accessGuardMiddleware 判,
		// 归组本身还要求 ActManage(见 handler)。
		vg := o.varGroups
		ar.Get("/variable-groups", makeListVarGroupsHandler(vg, o.access))
		ar.Post("/variable-groups", makeCreateVarGroupHandler(vg, o.access, aud))
		ar.Get("/variable-groups/{id}", makeGetVarGroupHandler(vg))
		ar.Put("/variable-groups/{id}", makeUpdateVarGroupHandler(vg, o.access, aud))
		ar.Delete("/variable-groups/{id}", makeDeleteVarGroupHandler(vg, aud))

		// 自定义节点(复用库 Tier 2):命名、可复用的「单节点」(nodeType + config 快照)。
		// cn 为 nil → handler 返回 503。GET 过 auth;POST/PUT/DELETE 为写方法,过 auth + CSRF + 审计。
		// config 为自由 KV 快照,不含明文 secret。
		cn := o.customNodes
		ar.Get("/custom-nodes", makeListCustomNodesHandler(cn))
		ar.Post("/custom-nodes", makeCreateCustomNodeHandler(cn, aud))
		ar.Get("/custom-nodes/{id}", makeGetCustomNodeHandler(cn))
		ar.Put("/custom-nodes/{id}", makeUpdateCustomNodeHandler(cn, aud))
		ar.Delete("/custom-nodes/{id}", makeDeleteCustomNodeHandler(cn, aud))

		// 命名指令(复用库):部署节点的前 / 重启 / 探测命令可直接引用,正文运行时取。
		// cmd 为 nil → handler 返回 503。GET 过 auth;POST/PUT/DELETE 为写方法,过 auth + CSRF + 审计。
		cmd := o.commands
		ar.Get("/library-commands", makeListCommandsHandler(cmd))
		ar.Post("/library-commands", makeCreateCommandHandler(cmd, aud))
		ar.Get("/library-commands/{id}", makeGetCommandHandler(cmd))
		ar.Put("/library-commands/{id}", makeUpdateCommandHandler(cmd, aud))
		ar.Delete("/library-commands/{id}", makeDeleteCommandHandler(cmd, aud))

		// 后续 story 在此挂载其他 API 路由。
	})

	// MCP 工具面(挂在 /mcp):让 AI 客户端用同一把 API 令牌建项目、配流水线、跑构建。
	// 这里传给自己的是正在构造的 r —— 回环调用只在请求发生时发生,不存在自引用问题。
	// 未装配令牌服务时干脆不挂:那套实例连「谁能进来」都答不了,挂上去只会多一个 401 面。
	// /mcp 与 /mcp/* 都注册:客户端配置的就是 /mcp 这个精确地址,而 Mount 会把 /mcp
	// 301 到 /mcp/,POST 正文在重定向后就丢了。
	if o.apiTokens != nil {
		mcpHandler := mcpsrv.New(o.apiTokens, r).Handler()
		r.Handle("/mcp", mcpHandler)
		r.Handle("/mcp/*", mcpHandler)
	}

	// 其余路径交给 SPA:存在的静态文件直接返回,否则回退 index.html。
	r.Handle("/*", spaHandler(webFS))

	return r
}

// ---- 认证中间件 --------------------------------------------------------
//
// requireAuth / sessionFromContext / requireCSRF / RequireAdmin / RequireUser 已
// 抽出到 internal/httpapi/middleware.go(v6.2 阶段 8)。

// ---- 认证 Handler --------------------------------------------------------

// makeLoginHandler 返回 POST /api/auth/login handler。
// 登录端点豁免 CSRF(此时尚无会话);但受锁定限制。
func makeLoginHandler(svc auth.Authenticator, us *users.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			writeError(w, http.StatusServiceUnavailable, "no_auth", "认证服务未初始化")
			return
		}
		// 限制匿名请求体大小,防超大 body。
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
			return
		}

		sess, err := svc.Login(req.Username, req.Password)
		if err != nil {
			var lockedErr *auth.ErrLockedOut
			if errors.As(err, &lockedErr) {
				mins := int(lockedErr.RetryAfter.Minutes()) + 1
				msg := fmt.Sprintf("登录失败次数过多,请 %d 分钟后重试", mins)
				writeError(w, http.StatusTooManyRequests, "locked_out", msg)
				return
			}
			if errors.Is(err, auth.ErrInvalidCredentials) {
				writeError(w, http.StatusUnauthorized, "invalid_credentials", "用户名或口令错误")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
			return
		}

		// 下发会话 + CSRF cookie(与 OAuth 登录共用一份,避免两条登录路径的 cookie 属性飘)。
		setSessionCookies(w, r, sess)
		// 回显真实登录名(v6.2:Session 带 Username,普通用户不再被误显为 admin)。
		// 兜底:旧会话未解析出 Username 时,admin 角色仍走 admin_user 表读规范名。
		username := sess.Username
		if username == "" {
			if u, err := svc.AdminUsername(); err == nil {
				username = u
			} else {
				username = req.Username
			}
		}
		writeJSON(w, http.StatusOK, buildSessionPayload(us, sess, username, sessionRoleOf(sess)))
	}
}

// setSessionCookies 下发会话 cookie(HttpOnly)+ CSRF cookie(非 HttpOnly,前端 JS 读)。
//
// SameSite=Lax:会话 cookie 需要在「跨站顶级导航」上带上(OAuth 回调就是 provider
// 302 回我们的一次顶级 GET),Strict 会让回调拿不到会话,而 None 又要求 Secure
// —— 直连 HTTP 部署下等于把登录打挂。Secure 仅在 TLS 在场时加。
func setSessionCookies(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	secure := r.TLS != nil
	http.SetCookie(w, &http.Cookie{
		Name:     cookieSession,
		Value:    sess.Token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		Expires:  sess.ExpiresAt,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     cookieCsrf,
		Value:    sess.CSRFToken,
		Path:     "/",
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		Expires:  sess.ExpiresAt,
	})
}

// sessionRoleOf 归一化会话角色。旧部署会话 role 为空字符串(0053 迁移前的行),
// 按 admin 放行(Session.IsAdmin 语义),避免升级后管理员被锁出前端入口。
func sessionRoleOf(sess *auth.Session) string {
	if sess == nil || sess.Role == "" {
		return "admin"
	}
	return sess.Role
}

// sessionPayload 是 POST /api/auth/login 与 GET /api/auth/session 的响应体。
//
// capabilities 是从 internal/access 的角色档位表(roles.go)算出的展示副本:前端据此决定
// 菜单、路由与控件是否出现。它不是授权凭证——服务端每个请求都重新查表判定,
// 前端篡改这个对象不会多拿到一个字节的服务端权限。
//
// displayName / email 是 users 表里的**本地档案**(0069):显示名给顶栏与账户页用,
// 为空时前端回退到 username。两者都刻意不做进会话快照 —— 见 buildSessionPayload。
type sessionPayload struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	// Role 是主角色/选择器串(兼容旧前端展示);多角色以 roles 为准。
	Role string `json:"role"`
	// Roles 是会话持有的全部角色(选择器拆分结果,主角色在首位)。
	Roles        []string            `json:"roles"`
	Capabilities access.Capabilities `json:"capabilities"`
	// HasLocalPassword 为 false 表示这个账号没有本人知道的本地口令(OAuth/OIDC 首登自动建号,
	// 库里是随机占位哈希)。账户页据此给「首次设置口令」,而不是要求输入当前口令。
	// 解析不出 users 行(旧会话 / 服务未装配)时按 true 回:宁可不给入口,也不给错入口。
	HasLocalPassword bool `json:"hasLocalPassword"`
}

// newSessionPayload 组装会话响应。role 需先过 sessionRoleOf(旧会话空串按 admin)。
func newSessionPayload(username, role string) sessionPayload {
	return sessionPayload{
		Username: username, Role: role, Roles: access.SplitRoles(role),
		Capabilities: access.CapabilitiesFor(role),
	}
}

// buildSessionPayload 在 newSessionPayload 之上补本地档案两项。
//
// 为什么现查而不是登录时快照进会话行:显示名是「本地可编辑」的,快照会让人改完名字
// 后要等下次登录才看到。这是一次 users 主键查询,与会话校验本身同一量级,而
// GET /api/auth/session 每个页面加载最多一次(前端 store 有缓存)。
//
// us 未装配、旧会话没有 user_id、或那一行查不到 —— 一律只回用户名,绝不影响登录本身:
// 拿不到昵称不是把人挡在门外的理由。
func buildSessionPayload(us *users.Service, sess *auth.Session, username, role string) sessionPayload {
	p := newSessionPayload(username, role)
	p.HasLocalPassword = true
	if us == nil || sess == nil || sess.UserID == "" {
		return p
	}
	if u, err := us.GetByID(sess.UserID); err == nil {
		p.DisplayName = u.DisplayName
		p.Email = u.Email
		p.HasLocalPassword = u.HasLocalPassword
	}
	return p
}

// makeSessionHandler 返回 GET /api/auth/session handler。
// 此端点本身不要求登录(用于前端探测会话状态)。
func makeSessionHandler(svc auth.Authenticator, us *users.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
			return
		}
		cookie, err := r.Cookie(cookieSession)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
			return
		}
		sess, err := svc.Verify(cookie.Value)
		if err != nil {
			if errors.Is(err, auth.ErrSessionNotFound) {
				writeError(w, http.StatusUnauthorized, "unauthorized", "会话已过期,请重新登录")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
			return
		}
		// 续期 CSRF cookie。
		secure := r.TLS != nil
		http.SetCookie(w, &http.Cookie{
			Name:     cookieCsrf,
			Value:    sess.CSRFToken,
			Path:     "/",
			HttpOnly: false,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
			Expires:  sess.ExpiresAt,
		})
		// 回显真实登录名(v6.2:Session 带 Username)。兜底逻辑同 login handler。
		username := sess.Username
		if username == "" {
			if u, err := svc.AdminUsername(); err == nil {
				username = u
			}
		}
		if username == "" {
			username = "admin"
		}
		// v6.2:role 从会话读(§5.2 要求 login/session 均返回 role)。
		writeJSON(w, http.StatusOK, buildSessionPayload(us, sess, username, sessionRoleOf(sess)))
	}
}

// makeLogoutHandler 返回 POST /api/auth/logout handler。
// 已由调用方套了 requireAuth + requireCSRF。
func makeLogoutHandler(svc auth.Authenticator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(cookieSession); err == nil && svc != nil {
			_ = svc.Logout(cookie.Value)
		}
		// 清除两个 cookie(Max-Age=-1)。
		http.SetCookie(w, &http.Cookie{
			Name:    cookieSession,
			Value:   "",
			Path:    "/",
			MaxAge:  -1,
			Expires: time.Unix(0, 0),
		})
		http.SetCookie(w, &http.Cookie{
			Name:    cookieCsrf,
			Value:   "",
			Path:    "/",
			MaxAge:  -1,
			Expires: time.Unix(0, 0),
		})
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- Static / SPA --------------------------------------------------------

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleVersion 返回构建期注入的版本元数据(version/commit/date/goVersion/platform)。
func handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, version.Get())
}

// spaHandler 服务嵌入文件系统中的静态资源;无扩展名的路径(前端路由)回退 index.html,
// 但带扩展名却不存在的请求返回 404,避免把 SPA HTML 当成脚本/资源返回 200。
func spaHandler(webFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(webFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if info, err := fs.Stat(webFS, name); err == nil && !info.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			fileServer.ServeHTTP(w, r)
			return
		}

		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}

		serveIndex(w, webFS)
	})
}

func serveIndex(w http.ResponseWriter, webFS fs.FS) {
	index, err := fs.ReadFile(webFS, "index.html")
	if err != nil {
		http.Error(w, "index.html not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(index)
}

// ---- JSON helpers --------------------------------------------------------

// writeJSON 统一以 camelCase JSON 输出。
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type errBody struct {
	Error errDetail `json:"error"`
}

type errDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError 输出统一错误响应:{ "error": { "code": "...", "message": "..." } }
// msg 以 zh-CN 源串写在调用点;此处按请求 locale(localeMiddleware 解析)本地化。
func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	msg = i18n.T(localeOf(w), msg)
	writeJSON(w, code, errBody{Error: errDetail{Code: errCode, Message: msg}})
}
