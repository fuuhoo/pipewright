<script setup lang="ts">
import { ref, computed, watch, nextTick, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { projectCodeHref } from '../../router'
import { localizeName } from '../../lib/pipelineLabels'
import { copyToClipboard } from '../../lib/clipboard'
import type { PipelineJob, PipelineStage } from '../../api/pipeline'
import type { Credential } from '../../api/credentials'
import type { Server } from '../../api/servers'
import type { KubeCluster } from '../../api/kubeClusters'
import type { NotificationChannel } from '../../api/notifications'
import type { Environment } from '../../api/pipelineSettings'
import { listEnabledBuildEnvs, type PresetBuildEnv } from '../../api/buildEnvs'
import { listEnabledConfigProfiles, type ConfigProfile } from '../../api/configProfiles'
import { OTHER_LANGUAGE } from '../../lib/languageOptions'
import { ENV_MAX_BYTES, previewEnvBody } from '../../lib/envFileImport'
import {
  getJobTypeSpec,
  splitConfig,
  droppedKeys,
  managedKeys,
  jobTypeLabel,
  isScriptClassType,
  effectiveJobType,
  normalizeArtifactTier,
  normalizeDeployArtifactPref,
  normalizeDeployStrategy,
  usesBuildTierField,
  usesDeployPrefField,
  usesDeployStrategyField,
  type JobField,
} from './jobConfigSchema'
import { configUsesTemplate } from './stepCompile'
import { mergeCommands, type CommandTemplate } from './commandTemplates'
import { mergeIntoTextarea, presetChipLabel } from './fieldPresets'
import { artifactSourceGroups, producesArtifact } from './artifactSources'
import { artifactPathHints, containerWorkDir, WORKSPACE_ROOT } from './workspaceHints'
import {
  isStudioNode,
  parsePromotedParams,
  promotedValues,
  applyPromotedValues,
  type PromotedParam,
} from './studioCompile'
import { createCustomNode } from '../../api/customNodes'
import { listLibraryCommands, type LibraryCommand } from '../../api/libraryCommands'
import { useSessionStore } from '../../stores/session'
import JobTypeIcon from './JobTypeIcon.vue'
import StepBuilder from './StepBuilder.vue'
import CommandTemplateChips from './CommandTemplateChips.vue'
import StudioInstanceParams from './StudioInstanceParams.vue'

const props = defineProps<{
  job: PipelineJob
  stage: PipelineStage
  credentials?: Credential[]
  servers?: Server[]
  /** 落点 = 集群时的候选(K8s 发布节点)。与 servers 分列:一个集群没有 host/user 可言。 */
  clusters?: KubeCluster[]
  channels?: NotificationChannel[]
  /** 项目的部署环境(含各自绑定的镜像仓)—— push_image 只读回显推送目标用。 */
  environments?: Environment[]
  /** 整条流水线的阶段(含本阶段)—— 部署节点的「产物来源任务」按依赖关系算候选,故需要全图。 */
  allStages?: PipelineStage[]
  /** 当前项目 ID —— 源节点的「看源码」出口要拼 /projects/{id}/code。缺省即不出这个出口。 */
  projectId?: string
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'update', patch: Partial<PipelineJob>): void
  (e: 'change-type'): void
}>()

const { t } = useI18n()
const session = useSessionStore()
// 「存为自定义节点」写的是复用库,判点和后端一致(POST /api/custom-nodes 要 library.edit):
// 没有该点的角色点了只会拿 403,所以整段收起。
const canEditLibrary = computed(() => session.canPerm('library.edit'))

// ─── Local editable copy ──────────────────────────────────────────────────────

interface KVRow {
  _key: number
  k: string
  v: string
}

let _kvSeq = 0

const localName    = ref(props.job.name)
const localType    = ref(props.job.type)
const localSummary = ref(props.job.summary)
/** Schema-owned keys for the current type (the typed form binds here) */
const typedConfig  = ref<Record<string, string>>({})
/** Keys NOT covered by the type schema — editable in the advanced section */
const extraRows    = ref<KVRow[]>([])

const showAdvanced = ref(false)

// 仅当「选了不同 job」或「改了 job 类型」时才重置视图模式(steps/raw);纯内容编辑不重置。
// 否则:在「原始参数」视图编辑某字段 → blur 提交 → 父回写 props.job → 本 watch 再跑 →
// 会把视图无端切回「可视化步骤」(用户实测的 bug)。
let lastModeKey = ''

function hydrate(job: PipelineJob): void {
  localName.value    = job.name
  localType.value    = job.type
  localSummary.value = job.summary
  const modeKey = `${job.id} ${job.type}`
  const repickView = modeKey !== lastModeKey
  lastModeKey = modeKey
  splitOnType(job.type, job.config ?? {}, repickView)
}

/** Recompute typed config + raw extras for a given type, preserving all values. */
function splitOnType(type: string, config: Record<string, string>, repickView = true): void {
  const { extras } = splitConfig(type, config)
  const drop = droppedKeys(type)
  const typed: Record<string, string> = {}
  let dropped = 0
  for (const [k, v] of Object.entries(config)) {
    if (drop.has(k)) {
      dropped++
      continue
    }
    if (!extras.some(([ek]) => ek === k)) typed[k] = v
  }
  // 产物档位收敛为「镜像 / 产物」两档:存量的 jar / dist 在读入时归到「产物」
  // (仅内存,下次 flush 才落库),否则下拉框会显示成一个既不选也认不出的值。
  if (typed.artifactType && usesBuildTierField(type)) {
    typed.artifactType = normalizeArtifactTier(typed.artifactType)
  }
  // 部署节点的产物偏好同理:历史 dist/jar/archive 读成「产物」(与构建档位同一套词)。
  if (typed.artifactType && usesDeployPrefField(type)) {
    typed.artifactType = normalizeDeployArtifactPref(typed.artifactType)
  }
  // 策略同理:recreate 后端从来没实现过(选它实际就是滚动),选项撤掉后存量值读进来归成滚动。
  if (typed.strategy && usesDeployStrategyField(type)) {
    typed.strategy = normalizeDeployStrategy(typed.strategy)
  }
  // 旧配置收敛:有镜像/toolchain 但无 buildEnvId 时,按预置目录反查预填(仅内存,
  // 下次 flush 才落库)。查不到就留给 buildenv 控件显示「未匹配」告警项。
  const typeSpec = getJobTypeSpec(type)
  if (!typed.buildEnvId && typeSpec?.fields.some((f) => f.kind === 'buildenv')) {
    const hit =
      (config.image && presetByImage(config.image)) ||
      ((config.toolchainLanguage || config.toolchainVersion) &&
        presetByToolchain(config.toolchainLanguage ?? '', config.toolchainVersion ?? ''))
    if (hit) typed.buildEnvId = hit.id
  }
  // 落点从「一台」并成「一批」:存量的 serverId 读进 serverIds,旧键在 droppedKeys 里,
  // 下面的 flush 会把它从 config 抹掉。不迁的话老节点一打开就是「未选目标主机」。
  if (!typed.serverIds && config.serverId && typeSpec?.fields.some((f) => f.kind === 'servers')) {
    typed.serverIds = String(config.serverId).trim()
  }
  typedConfig.value = typed
  extraRows.value = extras.map(([k, v]) => ({ _key: ++_kvSeq, k, v }))
  showAdvanced.value = extras.length > 0
  // 假字段只抹内存副本还不够:回写一次,让它从 config 里真正消失(nextTick 避开 setup 期 emit)。
  if (dropped > 0) void nextTick(flush)
  if (repickView) pickViewMode(config)
}

// Resync when the selected job changes (initial hydrate runs after the
// step-builder computeds below are declared, to avoid a temporal dead zone).
watch(() => props.job, (next) => hydrate(next))

// ─── Field schema for the current type ────────────────────────────────────────

const spec = computed(() => getJobTypeSpec(localType.value))

/** 推送目标的唯一来源:各环境绑定的镜像仓(push_image 只读回显,节点不再手填 registry)。 */
const pushTargets = computed<Array<{ env: string; registry: string }>>(() =>
  (props.environments ?? []).map((env) => ({
    env: env.name,
    registry: env.imageRegistry?.url?.trim() ?? '',
  })),
)

/** 步骤构建器拥有的 config 键:只有 commands 多行(产物目录 artifactPath 是节点固定属性)。 */
const STEP_OWNED_KEYS = new Set(['commands'])

// 「自定义脚本」节点(script/custom)天然就是写命令文本,可视化步骤构建器对它是冗余:
// 这些类型不提供 steps/raw 切换、默认就用原始参数(命令文本框)。可视化步骤仅保留给
// 前端构建/后端构建/模板等带预置语义的脚本类节点。
const RAW_ONLY_SCRIPT_TYPES = new Set(['script', 'custom'])

// 执行/缓存类高级字段:能力保留,但默认收进可折叠「高级」分区,主表单只留镜像/命令/工作目录。
const ADVANCED_FIELD_KEYS = new Set(['timeoutSeconds', 'retries', 'cpu', 'memory', 'cachePaths', 'cacheKey'])

/** 该类型能用可视化步骤构建器吗(脚本类 + 有 commands 字段;但 script/custom 除外)。 */
const canUseStepBuilder = computed<boolean>(() => {
  // 构建任务按产物档位折算:只有「产物」档走脚本路径,才有步骤可编;镜像档是 docker 构建。
  if (!isScriptClassType(localType.value, liveConfig.value)) return false
  if (RAW_ONLY_SCRIPT_TYPES.has(localType.value)) return false
  if (!spec.value) return false
  return spec.value.fields.some((f) => STEP_OWNED_KEYS.has(f.key))
})

/**
 * 视图模式:'steps' 走可视化步骤构建器,'raw' 走原始 typed 表单。
 * 默认对脚本类显示步骤视图;但若 config 用了模板渲染(commandTemplate/params,
 * 步骤构建器不覆盖那套语义)则回退到原始视图,避免误编译丢数据。
 */
const viewMode = ref<'steps' | 'raw'>('raw')

function pickViewMode(config: Record<string, string>): void {
  if (canUseStepBuilder.value && !configUsesTemplate(config)) {
    viewMode.value = 'steps'
  } else {
    viewMode.value = 'raw'
  }
}

/** 步骤模式下,typed 表单只渲染「非步骤拥有」的字段(image/workDir/产物目录/模板字段等)。 */
const visibleFields = computed<JobField[]>(() => {
  if (!spec.value) return []
  return spec.value.fields.filter((f) => {
    if (f.when && !f.when(typedConfig.value)) return false
    // 配了复用库指令引用时,同组的手填正文收起(值仍留在 config 里,切回「直接填写」即恢复)。
    if (f.hiddenBy && (typedConfig.value[f.hiddenBy] ?? '').trim()) return false
    if (viewMode.value === 'steps' && STEP_OWNED_KEYS.has(f.key)) return false
    return true
  })
})

/**
 * 字段级校验(只渲染当前可见字段的错误):返回非空 = 错误文案,显示在控件下方。
 * 与后端保存校验同一判据 —— 在抽屉里就指出哪一项不对,而不是等一个 422 再回头猜。
 */
function fieldError(field: JobField): string {
  return field.validate?.(typedConfig.value) ?? ''
}

// 高级(执行/缓存)字段折叠:主表单只显示非高级字段;高级字段收进默认折叠分区。
const showExecAdvanced = ref(false)
/** 当前可见字段里第一个高级字段的 key —— 用于在它前面插入「高级」折叠开关。 */
const firstAdvancedKey = computed<string>(
  () => visibleFields.value.find((f) => ADVANCED_FIELD_KEYS.has(f.key))?.key ?? '',
)

// 「环境变量导入」整组:编译等指令之下、工作目录之上才是它的阅读顺序 —— 先写怎么构建,
// 再说构建时能读到哪些变量。视图切到步骤构建器时,commands 那格被步骤接管并移出表单,
// 所以这一组必须跟着往下挪,否则它会跑到指令上面(见 stepBuilderSlot)。
const ENV_IMPORT_KEYS = new Set<string>([
  'envSource',
  'envFile',
  'envFileName',
  'envText',
  'nacosBaseUrl',
  'nacosDataId',
  'nacosGroup',
  'nacosNamespaceId',
  'nacosCredentialId',
])

/**
 * 步骤构建器插在字段序列里的哪一格:before=true 表示「在这格之前」,即紧接环境变量组上面;
 * 这一组整组不可见时(档位收成镜像)没有锚点,退回最后一格之后 = 原位置。
 */
const stepBuilderSlot = computed<{ key: string; before: boolean }>(() => {
  const anchor = visibleFields.value.find((f) => ENV_IMPORT_KEYS.has(f.key))?.key
  if (anchor) return { key: anchor, before: true }
  return { key: visibleFields.value[visibleFields.value.length - 1]?.key ?? '', before: false }
})

function showStepsHere(field: JobField, index: number): boolean {
  if (!canUseStepBuilder.value || viewMode.value !== 'steps') return false
  const slot = stepBuilderSlot.value
  if (field.key !== slot.key) return false
  return slot.before || index === visibleFields.value.length - 1
}

/** 步骤构建器回传的编译片段并入 typedConfig 落库(只接管 commands;产物目录由字段直接编辑)。 */
function onStepsUpdate(patch: { commands: string }): void {
  typedConfig.value = {
    ...typedConfig.value,
    commands: patch.commands,
  }
  flush()
}

// ─── 工作室节点「实例参数短清单」 ─────────────────────────────────────────────
// 把工作室(templated / 带 __studio)节点拖进流水线后,实例编辑默认只面对作者「提升」
// 出来的少数参数(类型化控件),而非整段 commandTemplate/params 原始文本。提升参数的
// 定义(label/type/options)来自 __studio 元信息,只读消费;短清单只编辑各参数的「值」,
// 经 applyPromotedValues 写回 config.params 文本。原始视图收进可折叠「高级」入口兜底。

/** 当前完整 config(typed + extras 合并),供 studio 解析提升参数定义/值。 */
const liveConfig = computed<Record<string, string>>(() => currentConfig())

/** 是否工作室节点(templated 或带 __studio)。 */
const isStudio = computed<boolean>(() => isStudioNode(localType.value, liveConfig.value))

/** 提升参数定义(只读):key/label/type/options + 当前值(default 字段)。 */
const promotedParams = computed<PromotedParam[]>(() =>
  isStudio.value ? parsePromotedParams(liveConfig.value) : [],
)

/** 该节点是否值得显示短清单(工作室节点且至少有一个提升参数)。 */
const showShortlist = computed<boolean>(() => promotedParams.value.length > 0)

/** 短清单当前值表(key → value),由 params 文本解析而来。 */
const shortlistValues = computed<Record<string, string>>(() => promotedValues(liveConfig.value))

/** 工作室实例:原始参数视图(image/params/commandTemplate 等)默认收起。 */
const showStudioRaw = ref(false)

/** 短清单改值 → 写回 params 文本(只动 value,不碰 __studio 定义)→ flush。 */
function onShortlistUpdate(values: Record<string, string>): void {
  const params = applyPromotedValues(promotedParams.value, values)
  typedConfig.value = { ...typedConfig.value, params }
  flush()
}

// ─── 预置目录(构建环境 / 配置资源)───────────────────────────────────────────
// 流水线编辑器的镜像只来自预置目录(R4):buildenv 控件列出已启用环境,选中即把目录里的
// image / language:version 一并写回 config,但**没有手填地址的入口** —— 保存校验(#8)与
// 运行时解析(#9)都只认目录里的条目,目录外的镜像一律报错、要求重新选择(旧配置不迁移)。
// 配置资源(configprofiles 多选)按所选环境的语言过滤,存逗号分隔 ID,运行时只读注入容器(#10)。
// 注:state 声明须在下方 hydrate 之前 —— splitOnType 会按旧镜像反查预置。
const presetEnvs = ref<PresetBuildEnv[]>([])
const presetProfiles = ref<ConfigProfile[]>([])
const presetsReady = ref(false)

// 复用库指令(部署前 / 重启 / 探测命令可引用)。与预置目录分开取:名单拿不到不该拖垮整张表单,
// 只是 commandref 下拉里没有可选项 —— 用户仍可直接填写正文。
const libraryCommands = ref<LibraryCommand[]>([])
const libraryCommandsReady = ref(false)

/** 引用的指令已不在名单里(被删 / 无查看权限):照原样列出来让人看见,而不是静默清空引用。 */
function staleCommandRef(field: JobField): string {
  const v = (typedConfig.value[field.key] ?? '').trim()
  if (!v || !libraryCommandsReady.value) return ''
  return libraryCommands.value.some((c) => c.id === v) ? '' : v
}

// Initial hydrate (after the computeds above are declared, see watch comment).
hydrate(props.job)

function credentialOptions(field: JobField): Credential[] {
  const all = props.credentials ?? []
  if (!field.credentialType) return all
  return all.filter((c) => c.type === field.credentialType)
}

// ─── 部署节点「产物来源任务」候选(按流水线依赖关系算,见 artifactSources.ts) ───────────
// 只认整条流水线:同阶段的并行任务与本阶段之外的上游阶段都可能被本部署节点取产物。

const artifactSources = computed(() =>
  artifactSourceGroups(props.allStages ?? [], props.stage.id, props.job.id),
)

/** 当前值已不在候选里(来源任务被删/改名/改到下游):显式列出而不是静默变成「自动」。 */
const staleArtifactSource = computed(() => {
  const v = typedConfig.value.artifactFrom ?? ''
  if (!v) return ''
  for (const g of artifactSources.value) if (g.jobs.some((j) => j.id === v)) return ''
  return v
})

// 集群被删掉或归了管不到的分组时,把原值挂回选项(与上面「产物来源失配」同一动机):
// 否则下拉会静默清空,用户改别的一项就把落点悄悄弄丢了。
const staleCluster = computed(() => {
  const f = visibleFields.value.find((x) => x.kind === 'cluster')
  if (!f) return ''
  const v = typedConfig.value[f.key] ?? ''
  if (!v) return ''
  return (props.clusters ?? []).some((c) => c.id === v) ? '' : v
})

// ─── 部署节点「目标主机」多选 ───────────────────────────────────────────────────
// 落点是一批机器而不是一个下拉值:分批/蓝绿都是「多台之间怎么排」的编排,
// 只选一台时它们不会改变任何行为 —— 所以这里必须能多选,且勾选顺序就是发布顺序。

/** 已勾选的主机 ID(逗号分隔,保序去空,与后端 DeployServerIDs 同一读法)。 */
function selectedServerIds(): string[] {
  return (typedConfig.value.serverIds ?? '').split(',').map((s) => s.trim()).filter(Boolean)
}

/** 勾了但当前不可见的主机(被删掉或归进了管不到的分组):照原样列出来让人手动去掉。
 *  静默丢落点比显示一个失效项危险得多 —— 节点会悄悄发往更少的机器。 */
function staleServerIds(): string[] {
  const known = new Set((props.servers ?? []).map((s) => s.id))
  return selectedServerIds().filter((id) => !known.has(id))
}

function toggleServer(id: string): void {
  const cur = selectedServerIds()
  const next = cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]
  typedConfig.value = { ...typedConfig.value, serverIds: next.join(',') }
  flush()
}

// ─── 工作区路径提示 ───────────────────────────────────────────────────────────
// 手写脚本最常踩空的一处:任务各自跑在新克隆的工作区里,容器里挂在 /workspace,
// 而 workDir 只是仓库根下的相对子目录。提示直接给出绝对路径,抄就行,不必猜。
const workspaceHints = computed(() =>
  artifactPathHints(props.allStages ?? [], props.stage.id, props.job.id),
)
/** 只有会在容器工作区里跑东西的节点才有意义(源 / 通知 / 部署节点没有工作区)。 */
const showWorkspaceHints = computed(() => producesArtifact(props.job))
const hintWorkDir = computed(() => containerWorkDir(typedConfig.value.workDir))

const copiedHintKey = ref<string | null>(null)
let hintCopyTimer: ReturnType<typeof setTimeout> | null = null

async function copyHintPath(key: string, path: string): Promise<void> {
  // 共享复制工具自带 execCommand 兜底:普通 http(局域网访问)下也能复制。
  if (!(await copyToClipboard(path))) {
    // 真的复制不了:静默,路径本来就明文显示,可手动选抄。
    return
  }
  copiedHintKey.value = key
  if (hintCopyTimer) clearTimeout(hintCopyTimer)
  hintCopyTimer = setTimeout(() => { copiedHintKey.value = null }, 1600)
}

onMounted(async () => {
  const [envs, profiles, commands] = await Promise.allSettled([
    listEnabledBuildEnvs(),
    listEnabledConfigProfiles(''),
    listLibraryCommands(),
  ])
  if (envs.status === 'fulfilled' && profiles.status === 'fulfilled') {
    presetEnvs.value = envs.value
    presetProfiles.value = profiles.value
    presetsReady.value = true
    // 预置到达前 hydrate 过的旧配置,这里补一次反查预填。
    splitOnType(localType.value, currentConfig(), false)
  } else {
    presetsReady.value = false
  }
  if (commands.status === 'fulfilled') {
    libraryCommands.value = commands.value
    libraryCommandsReady.value = true
  }
})

function presetById(id: string): PresetBuildEnv | undefined {
  return presetEnvs.value.find((e) => e.id === id)
}

/** 旧镜像串 → 预置(精确匹配 image 字段)。 */
function presetByImage(image: string): PresetBuildEnv | undefined {
  const needle = image.trim()
  if (!needle) return undefined
  return presetEnvs.value.find((e) => e.image === needle)
}

/** 旧 toolchainLanguage/Version → 预置(语言精确 + 版本前缀匹配,如 "20" 命中 "20-alpine")。 */
function presetByToolchain(language: string, version: string): PresetBuildEnv | undefined {
  const lang = language.trim()
  if (!lang) return undefined
  const ver = version.trim()
  return presetEnvs.value.find(
    (e) => e.language === lang && (ver === '' || e.version === ver || e.image.endsWith(`:${ver}`)),
  )
}

/** 控件当前应显示的环境 ID:显式 buildEnvId 优先,其次旧键反查。
 * 旧镜像键(image / toolchain*)由本控件托管 —— 不进「原始参数」,但值仍留在 config 里,
 * 所以这里读完整 config 而不是只看 typed 字段。 */
function buildEnvFieldValue(): string {
  const cfg = currentConfig()
  const explicit = cfg.buildEnvId
  if (explicit) return explicit
  const byImage = cfg.image ? presetByImage(cfg.image) : undefined
  if (byImage) return byImage.id
  const byTc = presetByToolchain(cfg.toolchainLanguage ?? '', cfg.toolchainVersion ?? '')
  return byTc?.id ?? ''
}

/** 节点跑在哪个镜像上(目录里的条目说了算,回填的旧 image 键只是影子)。
 *  步骤构建器要用它判断「复制文件」的排除项生不生效 —— 那份判定只认镜像串。 */
const stepBuilderImage = computed<string>(() => {
  const env = presetById(buildEnvFieldValue())
  return env?.image ?? currentConfig().image ?? ''
})

/** 旧值完全不在目录里时需展示告警占位(值为 '' 时下拉显示未选中,无法区分)。 */
function hasUnmatchedLegacyImage(): boolean {
  const cfg = currentConfig()
  if (cfg.buildEnvId) return false
  const legacy =
    (cfg.image ?? '') !== '' ||
    (cfg.toolchainLanguage ?? '') !== '' ||
    (cfg.toolchainVersion ?? '') !== ''
  return legacy && buildEnvFieldValue() === ''
}

/** 选中预置环境:写 buildEnvId + 旧键镜像(image 或 toolchain 拆分),随后 flush。 */
function onBuildEnvSelect(id: string): void {
  const preset = presetById(id)
  const patch: Record<string, string> = { buildEnvId: id }
  if (preset) {
    const isToolchainNode = effectiveJobType(localType.value, currentConfig()) === 'build_image'
    if (isToolchainNode) {
      // 目录里的 image 形如 language:version —— 按最后一个冒号拆,拼回与原镜像一致。
      const idx = preset.image.lastIndexOf(':')
      if (idx > 0) {
        patch.toolchainLanguage = preset.image.slice(0, idx)
        patch.toolchainVersion = preset.image.slice(idx + 1)
      } else {
        patch.toolchainLanguage = preset.image
        patch.toolchainVersion = 'latest'
      }
      delete patch.image
    } else {
      patch.image = preset.image
    }
  }
  typedConfig.value = { ...typedConfig.value, ...patch }
  flush()
}

// ─── 「执行命令」的语言模板芯片 ───────────────────────────────────────────────

/** 只有「执行命令」多行框挂芯片:模板给的是命令写法,别的 textarea(产物路径/缓存)不适用。 */
function isCommandsField(field: JobField): boolean {
  return field.kind === 'textarea' && field.key === 'commands'
}

/** 芯片顺序的判据:当前所选构建环境的语言(旧镜像反查出来的也算)前置。 */
const commandTemplateLang = computed<string>(
  () => presetById(buildEnvFieldValue())?.language ?? '',
)

/** 点芯片 = 只改命令文本,环境/产物路径/缓存等字段一概不动。 */
function applyCommandTemplate(tpl: CommandTemplate): void {
  updateLocal('commands', mergeCommands(typedConfig.value.commands ?? '', tpl.commands))
  flush()
}

// ─── 字段示例值芯片(把 placeholder 里那个「能直接用的值」抬成可点选) ─────────────

/** 该格有没有可点选填入的值。「执行命令」走上面那套语言模板,不重复挂。 */
function fieldPresets(field: JobField): string[] {
  if (isCommandsField(field)) return []
  if (field.kind !== 'text' && field.kind !== 'textarea' && field.kind !== 'number') return []
  return field.presets ?? []
}

/** 单行格是标量 → 换成该值;多行格永不覆盖 → 空框直填、有内容往末尾并、重复点不累积。 */
function applyFieldPreset(field: JobField, preset: string): void {
  const cur = typedConfig.value[field.key] ?? ''
  const next = field.kind === 'textarea' ? mergeIntoTextarea(cur, preset) : preset
  updateLocal(field.key, next)
  flush()
}

/** 配置资源多选:逗号分隔 ID 存 configProfileIds。 */
function selectedProfileIds(): string[] {
  return (typedConfig.value.configProfileIds ?? '').split(',').map((s) => s.trim()).filter(Boolean)
}

/** 候选项 = 与所选环境同语言的 + 不绑定语言的;一个同语言命中都没有时退回全量(环境语言是自定义词时不误伤)。 */
function profileOptions(): ConfigProfile[] {
  const all = presetProfiles.value
  const env = presetById(buildEnvFieldValue())
  if (!env || env.language === OTHER_LANGUAGE) return all
  const matched = all.filter((p) => p.language === env.language)
  if (!matched.length) return all
  return [...matched, ...all.filter((p) => p.language === OTHER_LANGUAGE)]
}

function toggleProfile(id: string): void {
  const cur = selectedProfileIds()
  const next = cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]
  typedConfig.value = { ...typedConfig.value, configProfileIds: next.join(',') }
  flush()
}

/** 工作室提升参数里的 image 参数:选项限定预置目录(值仍是镜像串,渲染后后端二次校验)。 */
const studioImageOptions = computed(() =>
  presetEnvs.value.map((e) => ({ value: e.image, label: `${e.displayName} · ${e.image}` })),
)

const CHANNEL_TYPE_LABELS: Record<string, string> = {
  webhook: 'Webhook',
  email: t('pipelineJob.channelTypeEmail'),
  feishu: t('pipelineJob.channelTypeFeishu'),
  wecom: t('pipelineJob.channelTypeWecom'),
  dingtalk: t('pipelineJob.channelTypeDingtalk'),
}

function channelTypeLabel(type: string): string {
  return CHANNEL_TYPE_LABELS[type] ?? type
}

// ─── Value get/set ────────────────────────────────────────────────────────────

function fieldValue(key: string): string {
  return typedConfig.value[key] ?? ''
}

/**
 * 只读档取值:config 里躺着的只是别处(项目配置)的镜像,节点既改不动、改了也不生效。
 * credentialId 存的是 ID,直接摊出来没人看得懂,所以映射成凭据名;凭据被删或归别人管时
 * 名字查不到,退回 ID 至少还能对上是哪一条。
 */
function readonlyValue(field: JobField): string {
  const raw = (typedConfig.value[field.key] ?? '').trim()
  if (!raw) return ''
  if (field.readonlyRef === 'credential') {
    return (props.credentials ?? []).find((c) => c.id === raw)?.name || raw
  }
  return raw
}

// 源节点「看源码」出口的目标地址:走 router.resolve 派生(见 router 里的 projectCodeHref),
// 不在组件里手拼路径。项目 ID 拿不到时给空串,模板据此不渲染出口。
const sourceCodeHref = computed(() => (props.projectId ? projectCodeHref(props.projectId) : ''))

/** Default-display value for selects so the first option shows before any edit. */
function selectValue(field: JobField): string {
  const v = typedConfig.value[field.key]
  if (v) return v
  return field.options?.[0]?.value ?? ''
}

function updateLocal(key: string, value: string): void {
  typedConfig.value = { ...typedConfig.value, [key]: value }
}

function setField(key: string, value: string): void {
  updateLocal(key, value)
  flush()
}

// ─── 环境变量导入 ─────────────────────────────────────────────────────────────
// 「上传」只在你这台浏览器里把本地文件读成正文填进 envText,没有任何服务端暂存:
// 落库形状与「粘贴」逐字相同,后端因此只有一条读取路径,不会两条实现各自漂移。
const envPickError = ref('')

async function onEnvFilePicked(e: Event): Promise<void> {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  envPickError.value = ''
  if (!file) return
  if (file.size > ENV_MAX_BYTES) {
    envPickError.value = t('pipelineJob.fieldEnvPickTooLarge', { n: ENV_MAX_BYTES >> 10 })
    return
  }
  try {
    const text = await file.text()
    updateLocal('envText', text)
    setField('envFileName', file.name)
  } catch {
    envPickError.value = t('pipelineJob.fieldEnvPickReadFailed')
  }
}

/** 正文框的识别结果:注入前先说清「几个变量、几行看不懂」。改名打错字会静默少一个变量,那要在构建日志里查半天。 */
const envTextPreview = computed(() => {
  const text = typedConfig.value.envText ?? ''
  if (!text.trim()) return ''
  const { keys, skipped } = previewEnvBody(text)
  return skipped > 0
    ? t('pipelineJob.fieldEnvPreviewSkipped', { n: keys.length, m: skipped })
    : t('pipelineJob.fieldEnvPreviewCount', { n: keys.length })
})

// ─── Raw extras (advanced) ─────────────────────────────────────────────────────

function addExtra(): void {
  extraRows.value.push({ _key: ++_kvSeq, k: '', v: '' })
}

function removeExtra(key: number): void {
  extraRows.value = extraRows.value.filter((r) => r._key !== key)
  flush()
}

function extrasToObject(rows: KVRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const row of rows) {
    const key = row.k.trim()
    if (key) out[key] = row.v
  }
  return out
}

/** 受管键(image / toolchain*)与已删假字段(registry 等)不许在「原始参数」里手填 ——
 *  那正是预置目录(R4/R5)要堵死的后门;输入即撤销该行,与表单里消失的镜像控件同一口径。 */
function onExtraBlur(row: KVRow): void {
  const k = row.k.trim()
  if (k && (managedKeys(localType.value).has(k) || droppedKeys(localType.value).has(k))) {
    removeExtra(row._key)
    return
  }
  flush()
}

// ─── Flush ─────────────────────────────────────────────────────────────────────

/** Build the full config object from typed form + advanced extras (typed wins on conflict). */
function currentConfig(): Record<string, string> {
  const config = { ...extrasToObject(extraRows.value), ...typedConfig.value }
  // 「看不见就不该存在」的格:整项收起时把旧值一并抹掉。这类格的值在当前档位下会**改变行为**
  // (如 k8s 的命名空间:按清单发布时它是默认命名空间,而后端要求该档下它为空),
  // 留着就是一颗界面上清不掉的雷 —— 保存只会吃到一个指向隐形字段的 422。
  for (const f of spec.value?.fields ?? []) {
    if (f.dropWhenHidden && f.when && !f.when(config)) delete config[f.key]
  }
  return config
}

function flush(): void {
  emit('update', {
    name:    localName.value.trim() || props.job.name,
    type:    localType.value.trim() || props.job.type,
    summary: localSummary.value,
    config:  currentConfig(),
  })
}

// ─── Save as custom node (复用库 Tier 2) ──────────────────────────────────────
// Snapshot this node's type + summary + config into the reuse library so it can be
// picked into any pipeline later, pre-filled. Free-form config (no schema enforced).

const savePanelOpen = ref(false)
const saveName      = ref('')
const saveDesc      = ref('')
const saving        = ref(false)
const saveError     = ref('')
const saveOk        = ref(false)

function openSavePanel(): void {
  saveName.value = localName.value.trim()
  saveDesc.value = ''
  saveError.value = ''
  saveOk.value = false
  savePanelOpen.value = true
}

function cancelSave(): void {
  savePanelOpen.value = false
  saveError.value = ''
}

async function confirmSave(): Promise<void> {
  const name = saveName.value.trim()
  if (!name) {
    saveError.value = t('pipelineJob.saveErrEmptyName')
    return
  }
  saving.value = true
  saveError.value = ''
  try {
    await createCustomNode({
      name,
      description: saveDesc.value.trim(),
      nodeType: localType.value.trim() || props.job.type,
      summary: localSummary.value,
      config: currentConfig(),
    })
    saveOk.value = true
    savePanelOpen.value = false
  } catch (err) {
    saveError.value =
      err instanceof Error && err.message ? err.message : t('pipelineJob.saveErrFailed')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <aside class="job-drawer" :aria-label="t('pipelineJob.drawerAria')">
    <!-- Head -->
    <div class="drawer-head">
      <span class="drawer-icon" aria-hidden="true">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9">
          <rect x="3" y="4" width="18" height="6" rx="1.6"/>
          <rect x="3" y="14" width="18" height="6" rx="1.6"/>
        </svg>
      </span>
      <div class="drawer-title">
        {{ localName || t('pipelineJob.unnamedJob') }}
        <small class="drawer-subtitle">{{ localizeName(stage.name) }} · {{ t('pipelineJob.thisPipeline') }}</small>
      </div>
      <button
        class="drawer-close"
        :aria-label="t('pipelineJob.closeDrawer')"
        @click="emit('close')"
      >
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
          <path d="M18 6 6 18M6 6l12 12"/>
        </svg>
      </button>
    </div>

    <!-- Basic info section -->
    <div class="drawer-section">
      <div class="drawer-section-label">{{ t('pipelineJob.basicInfo') }}</div>

      <div class="drawer-field">
        <div class="drawer-field-label">{{ t('pipelineJob.jobNameLabel') }}</div>
        <input
          v-model="localName"
          class="drawer-input"
          type="text"
          :placeholder="t('pipelineJob.jobNamePlaceholder')"
          :aria-label="t('pipelineJob.jobNameLabel')"
          @blur="flush"
        />
      </div>

      <div class="drawer-field">
        <div class="drawer-field-label">{{ t('pipelineJob.jobTypeLabel') }}</div>
        <button
          type="button"
          class="type-trigger"
          :aria-label="t('pipelineJob.changeType')"
          @click="emit('change-type')"
        >
          <JobTypeIcon :type="localType" :size="32" />
          <span class="type-trigger-body">
            <span class="type-trigger-name">{{ jobTypeLabel(localType) }}</span>
            <span class="type-trigger-desc">{{ spec ? spec.description : localType }}</span>
          </span>
          <span class="type-trigger-action">{{ t('pipelineJob.change') }}</span>
        </button>
      </div>

      <!-- 摘要:源节点不给手写 —— 那一行是后端按项目仓库/分支推导出来的展示文字
           (见 internal/pipeline/pipeline.go 的 syncSourceMirror),在这里写了也会在下次读取时被覆盖。 -->
      <div v-if="localType !== 'git_source'" class="drawer-field">
        <div class="drawer-field-label">{{ t('pipelineJob.summaryLabel') }}</div>
        <input
          v-model="localSummary"
          class="drawer-input"
          type="text"
          :placeholder="t('pipelineJob.summaryPlaceholder')"
          :aria-label="t('pipelineJob.summaryLabel')"
          @blur="flush"
        />
      </div>
    </div>

    <!-- 工作室节点「实例参数短清单」:只展示作者提升的参数,类型化控件,default 预填。 -->
    <div v-if="showShortlist" class="drawer-section">
      <div class="drawer-section-label">{{ t('pipelineJob.instanceParams') }}</div>
      <p class="shortlist-hint">
        {{ t('pipelineJob.instanceParamsHint') }}
      </p>
      <StudioInstanceParams
        :params="promotedParams"
        :model-value="shortlistValues"
        :image-options="studioImageOptions"
        @update:model-value="onShortlistUpdate"
      />
    </div>

    <!-- 工作室实例:原始命令模板/参数视图收进可折叠「高级」入口(默认收起)。 -->
    <div v-if="showShortlist && spec" class="drawer-section drawer-studio-raw-toggle">
      <button
        class="advanced-toggle"
        :class="{ 'advanced-toggle--open': showStudioRaw }"
        :aria-expanded="showStudioRaw"
        @click="showStudioRaw = !showStudioRaw"
      >
        <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
          <path d="M9 18l6-6-6-6"/>
        </svg>
        {{ t('pipelineJob.advancedRawToggle') }}
      </button>
    </div>

    <!-- Typed config section (per-type form) -->
    <div v-if="spec && (!showShortlist || showStudioRaw)" class="drawer-section">
      <div class="drawer-section-head">
        <div class="drawer-section-label">{{ spec.label }}{{ t('pipelineJob.configSuffix') }}</div>
        <div v-if="canUseStepBuilder && !showShortlist" class="view-switch" role="tablist" :aria-label="t('pipelineJob.configView')">
          <button
            class="view-tab"
            :class="{ 'view-tab--active': viewMode === 'steps' }"
            role="tab"
            :aria-selected="viewMode === 'steps'"
            @click="viewMode = 'steps'"
          >
            {{ t('pipelineJob.visualSteps') }}
          </button>
          <button
            class="view-tab"
            :class="{ 'view-tab--active': viewMode === 'raw' }"
            role="tab"
            :aria-selected="viewMode === 'raw'"
            @click="viewMode = 'raw'"
          >
            {{ t('pipelineJob.rawParams') }}
          </button>
        </div>
      </div>

      <!-- 工作区路径提示:在页面手写脚本时,「该写哪个路径」不该靠猜。 -->
      <div v-if="showWorkspaceHints" class="workspace-hints">
        <div class="workspace-hints-paths">
          <span class="workspace-hints-key">{{ t('pipelineJob.workspaceRoot') }}</span>
          <code>{{ WORKSPACE_ROOT }}</code>
          <span class="workspace-hints-sep">·</span>
          <span class="workspace-hints-key">{{ t('pipelineJob.workspaceJobDir') }}</span>
          <code>{{ hintWorkDir }}</code>
        </div>

        <template v-if="workspaceHints.length">
          <div class="workspace-hints-title">{{ t('pipelineJob.workspaceUpstreamTitle') }}</div>
          <button
            v-for="h in workspaceHints"
            :key="h.sourceJobId + ':' + h.declared"
            type="button"
            class="workspace-hint"
            :title="t('pipelineJob.workspaceHintCopy')"
            @click="copyHintPath(h.sourceJobId + ':' + h.declared, h.path)"
          >
            <code>{{ copiedHintKey === h.sourceJobId + ':' + h.declared ? t('pipelineJob.workspaceHintCopied') : h.path }}</code>
            <span class="workspace-hint-from">
              {{ t('pipelineJob.workspaceHintFrom', { from: h.sourceJobName }) }}
              <template v-if="h.wildcard">· {{ t('pipelineJob.workspaceHintWildcard') }}</template>
            </span>
          </button>
          <p class="workspace-hints-note">{{ t('pipelineJob.workspaceUpstreamNote') }}</p>
        </template>
      </div>

      <template v-for="(field, fieldIndex) in visibleFields" :key="field.key">
        <!-- 可视化步骤构建器(脚本类节点;编译进 commands,经 update 落库;产物目录仍是下面的固定字段)。
             插在这里 = 「编译等指令」在环境变量导入之上,与原始参数视图里 commands 格的位置一致。 -->
        <div v-if="showStepsHere(field, fieldIndex)" class="drawer-field step-builder-field">
          <StepBuilder
            :config="typedConfig"
            :language="commandTemplateLang"
            :image="stepBuilderImage"
            @update="onStepsUpdate"
          />
          <p class="field-hint">
            {{ t('pipelineJob.stepBuilderHint') }}
          </p>
        </div>

        <!-- 高级折叠开关:插在第一个高级(执行/缓存)字段前 -->
        <button
          v-if="field.key === firstAdvancedKey"
          type="button"
          class="advanced-toggle exec-advanced-toggle"
          :class="{ 'advanced-toggle--open': showExecAdvanced }"
          :aria-expanded="showExecAdvanced"
          @click="showExecAdvanced = !showExecAdvanced"
        >
          <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
            <path d="M9 18l6-6-6-6"/>
          </svg>
          {{ t('pipelineJob.execAdvancedToggle') }}
        </button>
      <div
        v-show="!ADVANCED_FIELD_KEYS.has(field.key) || showExecAdvanced"
        class="drawer-field"
      >
        <div class="drawer-field-label">{{ field.label }}</div>

        <!-- 常用语言模板:点一下把该语言的构建命令并进下面的框(悬停可预览正文)。
             环境已选时该语言的模板排在最前,所以「选 Node 20 → 先看见 npm/pnpm/yarn」。 -->
        <CommandTemplateChips
          v-if="isCommandsField(field)"
          :language="commandTemplateLang"
          @pick="applyCommandTemplate"
        />

        <!-- 字段示例值:placeholder 里那个「拿来就能用」的值抬成芯片。单行格点一下就换值,
             多行格只往末尾并(绝不覆盖已写的),重复点同一颗不累积。 -->
        <div v-if="fieldPresets(field).length" class="tpl-chips">
          <button
            v-for="p in fieldPresets(field)"
            :key="p"
            type="button"
            class="tpl-chip"
            :title="p"
            :aria-label="t('pipelineJob.presetChipTitle')"
            @click="applyFieldPreset(field, p)"
          >{{ presetChipLabel(p) }}</button>
        </div>

        <!-- textarea -->
        <textarea
          v-if="field.kind === 'textarea'"
          :value="fieldValue(field.key)"
          class="drawer-input drawer-textarea"
          :class="{ 'is-mono': field.monospace }"
          :rows="field.rows ?? 4"
          :placeholder="field.placeholder"
          :aria-label="field.label"
          @input="updateLocal(field.key, ($event.target as HTMLTextAreaElement).value)"
          @blur="flush"
        ></textarea>

        <!-- select -->
        <select
          v-else-if="field.kind === 'select'"
          :value="selectValue(field)"
          class="drawer-select"
          :aria-label="field.label"
          @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
        >
          <option v-for="opt in field.options" :key="opt.value" :value="opt.value">
            {{ opt.label }}
          </option>
        </select>

        <!-- 复用库指令选择:选中即以该指令正文为准(同组手填正文收起);清空即回到手填。
             提示必须和 select 留在同一分支里:独立成 v-if 会把下面的 v-else-if 链截断,
             末尾的 v-else 输入框就变成「总是渲染」,textarea 字段会多出一个单行框。 -->
        <template v-else-if="field.kind === 'commandref'">
          <select
            :value="fieldValue(field.key)"
            class="drawer-select"
            :aria-label="field.label"
            @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
          >
            <option value="">{{ t('pipelineJob.fieldCommandRefInline') }}</option>
            <option v-if="staleCommandRef(field)" :value="staleCommandRef(field)">
              {{ t('pipelineJob.fieldCommandRefMissing') }}
            </option>
            <option v-for="c in libraryCommands" :key="c.id" :value="c.id">
              {{ c.name }}<template v-if="c.description"> · {{ c.description }}</template>
            </option>
          </select>
          <p v-if="libraryCommandsReady && !libraryCommands.length" class="field-hint">
            {{ t('pipelineJob.fieldCommandRefNone') }}
          </p>
        </template>

        <!-- credential picker -->
        <select
          v-else-if="field.kind === 'credential'"
          :value="fieldValue(field.key)"
          class="drawer-select"
          :aria-label="field.label"
          @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('pipelineJob.credUnselected') }}</option>
          <option v-for="c in credentialOptions(field)" :key="c.id" :value="c.id">
            {{ c.name }} ({{ c.maskedValue }})
          </option>
        </select>

        <!-- 目标主机多选:勾选顺序 = 分批发布的先发顺序(单机时策略档根本没有意义,见字段的校验)。
             不可见的主机(删除/换组)仍列出并可去掉 —— 藏掉就等于悄悄改小了落点。 -->
        <div v-else-if="field.kind === 'servers'" class="profile-multi" :aria-label="field.label">
          <label v-for="srv in (servers ?? [])" :key="srv.id" class="profile-option">
            <input
              type="checkbox"
              :checked="selectedServerIds().includes(srv.id)"
              :aria-label="srv.name"
              @change="toggleServer(srv.id)"
            />
            <span class="profile-option-name">{{ srv.name }}</span>
            <code class="profile-option-path">{{ srv.user }}@{{ srv.host }}:{{ srv.port }}</code>
          </label>
          <label v-for="id in staleServerIds()" :key="id" class="profile-option">
            <input type="checkbox" checked :aria-label="id" @change="toggleServer(id)" />
            <span class="profile-option-name">{{ id }}</span>
            <span class="profile-option-path">{{ t('pipelineJob.serverStale') }}</span>
          </label>
          <p v-if="(servers ?? []).length === 0 && staleServerIds().length === 0" class="field-hint">
            {{ t('pipelineJob.serverNone') }}
          </p>
        </div>

        <!-- cluster picker(K8s 发布):展示地址与默认命名空间,选完就知道发去哪。
             地址读自凭据,取不到时明确写「地址未知」而不是留空 —— 空白会被当成渲染坏了。 -->
        <select
          v-else-if="field.kind === 'cluster'"
          :value="fieldValue(field.key)"
          class="drawer-select"
          :aria-label="field.label"
          @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ (clusters ?? []).length ? t('pipelineJob.clusterUnselected') : t('pipelineJob.clusterNone') }}</option>
          <option v-if="staleCluster" :value="staleCluster">{{ t('pipelineJob.clusterMissing') }}</option>
          <option v-for="c in (clusters ?? [])" :key="c.id" :value="c.id">
            {{ c.name }} · {{ c.endpoint || t('pipelineJob.clusterEndpointUnknown') }}<template v-if="c.namespaceDefault"> · {{ c.namespaceDefault }}</template>
          </option>
        </select>

        <!-- 产物来源任务(部署节点):按流水线依赖关系列出「此刻一定已产出产物」的构建任务。
             并行构建出多件同类型产物时,这是唯一能指明「发哪一件」的入口。 -->
        <select
          v-else-if="field.kind === 'artifactsource'"
          :value="fieldValue(field.key)"
          class="drawer-select"
          :aria-label="field.label"
          @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('pipelineJob.fieldArtifactFromAuto') }}</option>
          <option v-if="staleArtifactSource" :value="staleArtifactSource">
            {{ t('pipelineJob.fieldArtifactFromMissing') }}
          </option>
          <optgroup
            v-for="g in artifactSources"
            :key="g.stageId"
            :label="localizeName(g.stageName)"
          >
            <option v-for="j in g.jobs" :key="j.id" :value="j.id">
              {{ localizeName(j.name) }}
            </option>
          </optgroup>
        </select>

        <!-- notification channel picker -->
        <select
          v-else-if="field.kind === 'channel'"
          :value="fieldValue(field.key)"
          class="drawer-select"
          :aria-label="field.label"
          @change="setField(field.key, ($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('pipelineJob.channelUnselected') }}</option>
          <option v-for="ch in (channels ?? [])" :key="ch.id" :value="ch.id">
            {{ ch.name }} · {{ channelTypeLabel(ch.type) }}{{ ch.enabled ? '' : t('pipelineJob.channelDisabled') }}
          </option>
        </select>

        <!-- 预置构建环境选择器(镜像唯一来源,R4) -->
        <select
          v-else-if="field.kind === 'buildenv'"
          class="drawer-select"
          :value="buildEnvFieldValue()"
          :aria-label="field.label"
          @change="onBuildEnvSelect(($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{
            hasUnmatchedLegacyImage()
              ? t('pipelineJob.fieldBuildEnvLegacy')
              : t('pipelineJob.fieldBuildEnvUnselected')
          }}</option>
          <!-- 镜像已判定不可用的条目仍列出(便于看出「为什么这个环境不见了」),但选不中:
               选中它只会在构建时拉不到镜像。disabled 的 option 在当前已选时仍能正常回显。 -->
          <option
            v-for="env in presetEnvs"
            :key="env.id"
            :value="env.id"
            :disabled="env.imageCheckStatus === 'unavailable'"
          >
            {{ env.displayName }} · {{ env.image }}{{ env.imageCheckStatus === 'unavailable' ? ' · ' + t('pipelineJob.fieldBuildEnvUnavailable') : '' }}
          </option>
        </select>

        <!-- 配置资源多选(按所选环境语言过滤,不绑定语言的资源恒在候选里) -->
        <div v-else-if="field.kind === 'configprofiles'" class="profile-multi">
          <label v-for="p in profileOptions()" :key="p.id" class="profile-option">
            <input
              type="checkbox"
              :checked="selectedProfileIds().includes(p.id)"
              :aria-label="p.name"
              @change="toggleProfile(p.id)"
            />
            <span class="profile-option-name">{{ p.name }}</span>
            <code class="profile-option-path">{{ p.targetPath }}</code>
          </label>
          <p v-if="profileOptions().length === 0" class="field-hint">
            {{ t('pipelineJob.fieldConfigProfilesEmpty') }}
          </p>
        </div>

        <!-- toggle -->
        <label v-else-if="field.kind === 'toggle'" class="drawer-toggle">
          <input
            type="checkbox"
            :checked="fieldValue(field.key) === 'true'"
            :aria-label="field.label"
            @change="setField(field.key, ($event.target as HTMLInputElement).checked ? 'true' : 'false')"
          />
          <span>{{ field.hint || t('pipelineJob.toggleEnable') }}</span>
        </label>

        <!-- 推送目标只读回显:registry 来自「环境」绑定,tag 由服务端按 commit 生成 -->
        <div v-else-if="field.kind === 'pushTarget'" class="push-target">
          <ul v-if="pushTargets.length" class="push-target-list">
            <li v-for="pt in pushTargets" :key="pt.env" class="push-target-row">
              <span class="push-target-env">{{ pt.env }}</span>
              <code class="push-target-url">{{ pt.registry || t('pipelineJob.fieldPushTargetUnbound') }}</code>
            </li>
          </ul>
          <p v-else class="field-hint">{{ t('pipelineJob.fieldPushTargetNone') }}</p>
        </div>

        <!-- env 文件选取:正文在你这台浏览器里读进下面的 envText 框,不发服务端 -->
        <div v-else-if="field.kind === 'envpick'" class="env-pick">
          <input
            type="file"
            class="env-pick-input"
            :aria-label="field.label"
            @change="onEnvFilePicked"
          />
          <p v-if="fieldValue('envFileName')" class="env-pick-picked">
            {{ t('pipelineJob.fieldEnvPickPicked', { name: fieldValue('envFileName') }) }}
          </p>
          <p v-if="envPickError" class="field-error">{{ envPickError }}</p>
        </div>

        <!-- 只读回显:这三格(源节点的仓库/分支/凭据)的值来自项目配置,后端读和存都无条件
             覆盖成镜像,克隆时也只认项目配置 —— 摆输入框等于摆一个改了什么都不发生的旋钮。
             改动入口在项目 · 仓库设置,提示文案里指路。
             仓库那一格另给一个「看源码」出口:改不了值,但「这次拉的是哪份代码」得能就地查证。 -->
        <div v-else-if="field.kind === 'readonly'" class="readonly-value">
          <code v-if="readonlyValue(field)" :class="{ 'is-mono': field.monospace }">{{ readonlyValue(field) }}</code>
          <span v-else class="readonly-empty">{{ field.emptyLabel || t('pipelineJob.readonlyEmpty') }}</span>
          <a
            v-if="field.readonlyLink === 'source-code' && sourceCodeHref && readonlyValue(field)"
            class="readonly-action"
            :href="sourceCodeHref"
            target="_blank"
            rel="noopener noreferrer"
            :title="field.linkTitle"
          >{{ field.linkLabel }}</a>
        </div>

        <!-- number / text -->
        <input
          v-else
          :value="fieldValue(field.key)"
          class="drawer-input"
          :class="{ 'is-mono': field.monospace }"
          :type="field.kind === 'number' ? 'number' : 'text'"
          :placeholder="field.placeholder"
          :aria-label="field.label"
          @input="updateLocal(field.key, ($event.target as HTMLInputElement).value)"
          @blur="flush"
        />

        <p v-if="field.hint && field.kind !== 'toggle'" class="field-hint">{{ field.hint }}</p>
        <p v-if="field.key === 'envText' && envTextPreview" class="field-hint">{{ envTextPreview }}</p>
        <p v-if="fieldError(field)" class="field-error">{{ fieldError(field) }}</p>
      </div>
      </template>
    </div>

    <!-- Advanced raw KV (extras not covered by the schema) -->
    <div class="drawer-section">
      <button
        class="advanced-toggle"
        :class="{ 'advanced-toggle--open': showAdvanced }"
        :aria-expanded="showAdvanced"
        @click="showAdvanced = !showAdvanced"
      >
        <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
          <path d="M9 18l6-6-6-6"/>
        </svg>
        {{ t('pipelineJob.advancedRawParams') }}<span v-if="extraRows.length" class="advanced-count">{{ extraRows.length }}</span>
      </button>

      <div v-if="showAdvanced" class="advanced-body">
        <div v-if="extraRows.length === 0" class="kv-empty">
          {{ spec ? t('pipelineJob.kvEmptyWithSpec') : t('pipelineJob.kvEmptyNoSpec') }}
        </div>

        <div
          v-for="row in extraRows"
          :key="row._key"
          class="kv-row"
        >
          <input
            v-model="row.k"
            class="kv-input"
            type="text"
            :placeholder="t('pipelineJob.kvKeyPlaceholder')"
            :aria-label="t('pipelineJob.kvKeyAria', { n: row._key })"
            @blur="onExtraBlur(row)"
          />
          <input
            v-model="row.v"
            class="kv-input"
            type="text"
            :placeholder="t('pipelineJob.kvValuePlaceholder')"
            :aria-label="t('pipelineJob.kvValueAria', { n: row._key })"
            @blur="flush"
          />
          <button
            class="kv-del"
            :aria-label="t('pipelineJob.kvDelAria', { label: row.k || row._key })"
            @click="removeExtra(row._key)"
          >
            <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
              <path d="M18 6 6 18M6 6l12 12"/>
            </svg>
          </button>
        </div>

        <button class="kv-add-btn" @click="addExtra">
          <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" aria-hidden="true">
            <path d="M12 5v14M5 12h14"/>
          </svg>
          {{ t('pipelineJob.addParam') }}
        </button>
      </div>
    </div>

    <!-- Save as custom node (复用库 Tier 2) -->
    <div v-if="canEditLibrary" class="drawer-section drawer-reuse">
      <div v-if="!savePanelOpen" class="reuse-row">
        <button class="reuse-btn" @click="openSavePanel">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
            <path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/>
            <path d="M17 21v-8H7v8M7 3v5h8"/>
          </svg>
          {{ t('pipelineJob.saveAsCustomNode') }}
        </button>
        <span v-if="saveOk" class="reuse-ok" role="status">{{ t('pipelineJob.savedToLibrary') }}</span>
      </div>

      <div v-else class="reuse-panel">
        <div class="reuse-panel-title">{{ t('pipelineJob.saveAsCustomNode') }}</div>
        <p class="reuse-panel-hint">{{ t('pipelineJob.savePanelHint') }}</p>
        <input
          v-model="saveName"
          class="drawer-input"
          type="text"
          :placeholder="t('pipelineJob.saveNamePlaceholder')"
          :aria-label="t('pipelineJob.saveNameAria')"
          @keydown.enter.prevent="confirmSave"
        />
        <input
          v-model="saveDesc"
          class="drawer-input"
          type="text"
          :placeholder="t('pipelineJob.saveDescPlaceholder')"
          :aria-label="t('pipelineJob.saveDescAria')"
        />
        <p v-if="saveError" class="reuse-error" role="alert">{{ saveError }}</p>
        <div class="reuse-actions">
          <button class="reuse-cancel" :disabled="saving" @click="cancelSave">{{ t('pipelineJob.cancel') }}</button>
          <button class="reuse-confirm" :disabled="saving" @click="confirmSave">
            {{ saving ? t('pipelineJob.saving') : t('pipelineJob.save') }}
          </button>
        </div>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.drawer-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 9px;
}

.drawer-section-head .drawer-section-label {
  margin-bottom: 0;
}

.view-switch {
  display: inline-flex;
  padding: 2px;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-full);
}

.view-tab {
  padding: 3px 10px;
  background: none;
  border: none;
  border-radius: var(--rounded-full);
  color: var(--color-faint);
  font: inherit;
  font-size: 0.72rem;
  font-weight: 600;
  cursor: pointer;
  transition: color var(--duration-fast), background-color var(--duration-fast);
}

.view-tab:hover {
  color: var(--color-text);
}

.view-tab--active {
  background: var(--color-primary);
  color: #fff;
}

.view-tab:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

.step-builder-field {
  margin-top: 4px;
}

.shortlist-hint {
  margin: 0 0 12px;
  font-size: 0.73rem;
  line-height: 1.45;
  color: var(--color-faint);
}

.drawer-studio-raw-toggle {
  padding-top: 0;
  margin-top: -4px;
}

.kv-empty {
  font-size: 0.78rem;
  color: var(--color-faint);
  font-style: italic;
  margin-bottom: 8px;
}

.field-desc {
  margin: 6px 0 0;
  font-size: 0.74rem;
  color: var(--color-faint);
}

.type-trigger {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 8px 10px;
  background: var(--color-inset);
  border: 1px solid var(--color-border-strong);
  border-radius: var(--rounded);
  cursor: pointer;
  text-align: left;
  transition: border-color var(--duration-fast), box-shadow var(--duration-fast);
}

.type-trigger:hover {
  border-color: var(--color-primary);
}

.type-trigger:focus-visible {
  outline: none;
  border-color: var(--color-primary);
  box-shadow: 0 0 0 3px var(--color-primary-soft);
}

.type-trigger-body {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
  flex: 1;
}

.type-trigger-name {
  font-size: 0.86rem;
  font-weight: 600;
  color: var(--color-text);
}

.type-trigger-desc {
  font-size: 0.73rem;
  color: var(--color-faint);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.type-trigger-action {
  flex-shrink: 0;
  font-size: 0.74rem;
  font-weight: 600;
  color: var(--color-primary);
}

.field-hint {
  margin: 5px 0 0;
  font-size: 0.72rem;
  color: var(--color-faint);
  line-height: 1.4;
}

/* 字段级校验错误:比 hint 显眼,但不抢表单的视觉重心(仍是行内提示)。 */
.field-error {
  margin: 5px 0 0;
  font-size: 0.72rem;
  line-height: 1.4;
  color: var(--color-red);
}

/* 推送目标只读回显:环境 → 该环境绑定的镜像仓 */
.push-target {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.push-target-list {
  margin: 0;
  padding: 8px 10px;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 6px;
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-md, 6px);
  background: var(--color-inset);
}
.push-target-row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 10px;
  font-size: 0.82rem;
}
.push-target-env { font-weight: 500; color: var(--color-text); }
.push-target-url {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.72rem;
  color: var(--color-faint);
  overflow-wrap: anywhere;
}

/* 只读回显:用输入框的壳(同宽同高同边线)但明显不可输入,值本身仍是可选中复制的正文。 */
.readonly-value {
  display: flex;
  align-items: center;
  min-height: 32px;
  padding: 6px 10px;
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-md, 6px);
  background: var(--color-inset);
  color: var(--color-text);
  font-size: 0.8rem;
}
.readonly-value code {
  font-family: var(--font-mono);
  font-size: 0.78rem;
  overflow-wrap: anywhere;
}
.readonly-empty {
  color: var(--color-faint);
  font-style: italic;
}
/* 只读格右侧出口:贴着壳的右端,不跟值抢位置;值很长时靠 flex-shrink 保住自己不被挤没。
   边框用 border-strong、字号比旁注大一档 —— 这一格坐在浅色壳里,淡边框 + 小字在浅色主题下
   几乎与背景糊成一片,而它是个要点下去的东西。 */
.readonly-action {
  margin-left: auto;
  flex-shrink: 0;
  padding: 3px 9px;
  border: 1px solid var(--color-border-strong);
  border-radius: var(--rounded-md, 6px);
  background: var(--color-surface, transparent);
  color: var(--color-primary);
  font-size: 0.78rem;
  text-decoration: none;
  white-space: nowrap;
}
.readonly-action:hover {
  border-color: var(--color-primary);
  background: var(--color-primary-soft);
  text-decoration: underline;
}

/* 配置资源多选:语言过滤后的复选清单 */
.profile-multi {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-md, 6px);
  background: var(--color-inset);
  max-height: 180px;
  overflow-y: auto;
}
.profile-option {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 0.82rem;
  color: var(--color-text);
  cursor: pointer;
}
.profile-option input { flex: none; }
.profile-option-name { font-weight: 500; }
.profile-option-path {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.72rem;
  color: var(--color-faint);
}

.drawer-textarea {
  height: auto;
  min-height: 84px;
  padding: 9px 11px;
  line-height: 1.5;
  resize: vertical;
}

/* env 文件选取:保留原生控件(能选文件、能看文件名),只把按钮染成主题色。 */
.env-pick-input {
  width: 100%;
  font-size: 0.78rem;
  color: var(--color-dim);
}
.env-pick-input::file-selector-button {
  margin-right: 8px;
  padding: 5px 10px;
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-md);
  background: var(--color-inset);
  color: var(--color-primary);
  font: inherit;
  font-size: 0.76rem;
  font-weight: 500;
  cursor: pointer;
}
.env-pick-picked {
  margin: 6px 0 0;
  font-size: 0.74rem;
  color: var(--color-dim);
}

.is-mono {
  font-family: var(--font-mono);
  font-size: 0.8rem;
}

.drawer-toggle {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 0.8rem;
  color: var(--color-dim);
  cursor: pointer;
}

.drawer-toggle input {
  width: 15px;
  height: 15px;
  accent-color: var(--color-primary);
  cursor: pointer;
}

.advanced-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  background: none;
  border: none;
  padding: 0;
  color: var(--color-dim);
  font: inherit;
  font-size: 0.76rem;
  font-weight: 600;
  cursor: pointer;
  text-transform: uppercase;
  letter-spacing: 0.02em;
}

.advanced-toggle svg {
  transition: transform var(--duration-fast);
}

.advanced-toggle--open svg {
  transform: rotate(90deg);
}

.advanced-toggle:hover {
  color: var(--color-text);
}

.advanced-count {
  display: inline-grid;
  place-items: center;
  min-width: 16px;
  height: 16px;
  padding: 0 4px;
  border-radius: 8px;
  background: var(--color-primary-soft);
  color: var(--color-primary);
  font-size: 0.66rem;
  font-weight: 700;
}

.advanced-body {
  margin-top: 11px;
}

/* ——— Save as custom node ——— */
.drawer-reuse {
  border-top: 1px dashed var(--color-border);
  padding-top: 14px;
}

.reuse-row {
  display: flex;
  align-items: center;
  gap: 10px;
}

.reuse-btn {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 7px 12px;
  background: var(--color-inset);
  border: 1px solid var(--color-border-strong);
  border-radius: var(--rounded);
  color: var(--color-text);
  font: inherit;
  font-size: 0.8rem;
  font-weight: 600;
  cursor: pointer;
  transition: border-color var(--duration-fast), color var(--duration-fast);
}

.reuse-btn:hover {
  border-color: var(--color-primary);
  color: var(--color-primary);
}

.reuse-ok {
  font-size: 0.76rem;
  font-weight: 600;
  color: var(--color-green, var(--color-primary));
}

.reuse-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  background: var(--color-inset);
  border: 1px solid var(--color-border-strong);
  border-radius: var(--rounded);
}

.reuse-panel-title {
  font-size: 0.84rem;
  font-weight: 650;
  color: var(--color-text);
}

.reuse-panel-hint {
  margin: 0;
  font-size: 0.73rem;
  line-height: 1.45;
  color: var(--color-faint);
}

.reuse-error {
  margin: 0;
  font-size: 0.74rem;
  color: var(--color-red, #d33);
}

.reuse-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 2px;
}

.reuse-cancel,
.reuse-confirm {
  padding: 6px 14px;
  border-radius: var(--rounded);
  font: inherit;
  font-size: 0.8rem;
  font-weight: 600;
  cursor: pointer;
  transition: opacity var(--duration-fast), background-color var(--duration-fast);
}

.reuse-cancel {
  background: none;
  border: 1px solid var(--color-border-strong);
  color: var(--color-dim);
}

.reuse-cancel:hover:not(:disabled) {
  color: var(--color-text);
}

.reuse-confirm {
  background: var(--color-primary);
  border: 1px solid var(--color-primary);
  color: #fff;
}

.reuse-confirm:hover:not(:disabled) {
  opacity: 0.9;
}

.reuse-cancel:disabled,
.reuse-confirm:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

/* ─── 工作区路径提示 ────────────────────────────────────────────────────── */
.workspace-hints {
  margin: 0 0 11px;
  padding: 8px 10px;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-md, 6px);
}

.workspace-hints-paths {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 5px;
  font-size: 0.74rem;
  color: var(--color-dim);
}

.workspace-hints-paths code,
.workspace-hint code {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.74rem;
  color: var(--color-text);
  word-break: break-all;
}

.workspace-hints-sep {
  color: var(--color-border);
}

.workspace-hints-title {
  margin-top: 7px;
  font-size: 0.7rem;
  font-weight: 600;
  letter-spacing: 0.02em;
  color: var(--color-dim);
  text-transform: uppercase;
}

.workspace-hint {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  margin-top: 4px;
  padding: 4px 6px;
  background: none;
  border: 1px dashed transparent;
  border-radius: 4px;
  font: inherit;
  text-align: left;
  cursor: pointer;
}

.workspace-hint:hover {
  border-color: var(--color-border);
}

.workspace-hint-from {
  flex: none;
  font-size: 0.7rem;
  color: var(--color-dim);
}

.workspace-hints-note {
  margin: 7px 0 0;
  font-size: 0.7rem;
  line-height: 1.5;
  color: var(--color-dim);
}
</style>
