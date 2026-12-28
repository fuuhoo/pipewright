<script setup lang="ts">
/**
 * 复用库(Library)— FR-8-13:流水线模板 + 变量组。
 *
 * 两类跨项目可复用资产,合并在一个带分段切换的管理界面:
 *   - 模板(Templates):命名、可复用的流水线定义。「详情」弹窗改名称/说明;阶段内容不在这里拼
 *     画布 —— 在流水线编辑器里配好,用「另存为模板 → 覆盖已有」整份写回(PUT 是整份覆盖)。
 *   - 变量组(Variable Groups):命名、可复用的变量集合(key=value + secret 引用)。
 *
 * secret 变量绝无明文:仅存/回 credentialId + maskedValue。HttpError 形状 err.apiError?.code/.message/.status。
 */
import { ref, computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { useMessage } from 'naive-ui'
import { useSessionStore } from '../stores/session'
import { HttpError } from '../api/http'
import {
  listTemplates,
  getTemplate,
  updateTemplate,
  deleteTemplate,
  type TemplateSummary,
} from '../api/templates'
import type { PipelineStage } from '../api/pipeline'
import { toTemplateStages } from '../lib/templateStages'
import { localizeName } from '../lib/pipelineLabels'
import {
  listVariableGroups,
  createVariableGroup,
  updateVariableGroup,
  deleteVariableGroup,
  type VariableGroup,
  type VariableGroupVarInput,
  type SaveVariableGroupInput,
} from '../api/variableGroups'
import { listGroups, type Group } from '../api/groups'
import { groupNames } from '../lib/groupFilter'
import { listCredentials, usableCredentials, type Credential } from '../api/credentials'
import {
  listCustomNodes,
  updateCustomNode,
  deleteCustomNode,
  type CustomNode,
} from '../api/customNodes'
import {
  listLibraryCommands,
  createLibraryCommand,
  updateLibraryCommand,
  deleteLibraryCommand,
  type LibraryCommand,
} from '../api/libraryCommands'
import { jobTypeLabel } from '../components/pipeline/jobConfigSchema'
import { isStudioNode } from '../components/pipeline/studioCompile'
import { ENV_MAX_BYTES, parseEnvBodyVars, planEnvVarMerge } from '../lib/envFileImport'

type Tab = 'templates' | 'variableGroups' | 'customNodes' | 'commands'
type LoadState = 'idle' | 'loading' | 'error'

const { t } = useI18n()
const message = useMessage()
const route = useRoute()
const router = useRouter()
const TAB_KEYS: Tab[] = ['templates', 'variableGroups', 'customNodes', 'commands']
const initialTab = TAB_KEYS.find((k) => route.query.tab === k) ?? 'templates'
const tab = ref<Tab>(initialTab)

const session = useSessionStore()
// 三类资产的函数轴都看 library.edit;变量组自 0088 起还多一道数据轴(分组归属),由后端
// 按 access.KindVarGroup 判。这里只负责把按不动的按钮收起来。
const canEdit = computed(() => session.canPerm('library.edit'))
const isAdminUser = computed(() => session.user?.role === 'admin')

// ─── templates ────────────────────────────────────────────────────────────────
const tplState = ref<LoadState>('idle')
const tplError = ref('')
const templates = ref<TemplateSummary[]>([])

async function loadTemplates(): Promise<void> {
  tplState.value = 'loading'
  tplError.value = ''
  try {
    templates.value = await listTemplates()
    tplState.value = 'idle'
  } catch (err: unknown) {
    tplState.value = 'error'
    tplError.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.loadTemplatesFailedStatus', { status: err.status })
      : t('library.loadTemplatesFailed')
  }
}

async function removeTemplate(ts: TemplateSummary): Promise<void> {
  if (!window.confirm(t('library.confirmDeleteTemplate', { name: ts.name }))) return
  try {
    await deleteTemplate(ts.id)
    message.success(t('library.deletedTemplate', { name: ts.name }))
    await loadTemplates()
  } catch (err: unknown) {
    message.error(err instanceof HttpError ? err.apiError?.message ?? t('library.deleteFailed') : t('library.deleteFailed'))
  }
}

// ─── template detail modal ────────────────────────────────────────────────────
// 这里改名称/说明;阶段内容不在库页里拼画布(编辑流水线的能力都在流水线编辑器),
// 改完在那里用「另存为模板 → 覆盖已有」写回。PUT 是整份覆盖,所以保存必须把 stages 一并送回。
const tplDetailOpen = ref(false)
const tplDetailLoading = ref(false)
const tplDetailSaving = ref(false)
const tplDetailId = ref('')
const tplDetailName = ref('')
const tplDetailDesc = ref('')
const tplDetailStages = ref<PipelineStage[]>([])
const tplDetailBanner = ref('')

async function openTemplateDetail(ts: TemplateSummary): Promise<void> {
  tplDetailOpen.value = true
  tplDetailLoading.value = true
  tplDetailBanner.value = ''
  tplDetailId.value = ts.id
  tplDetailStages.value = []
  // 列表项已带名称/说明,先填上再等详情:弹窗不该空着一片等接口。
  tplDetailName.value = ts.name
  tplDetailDesc.value = ts.description
  try {
    const tpl = await getTemplate(ts.id)
    tplDetailName.value = tpl.name
    tplDetailDesc.value = tpl.description
    tplDetailStages.value = tpl.stages ?? []
  } catch (err: unknown) {
    tplDetailBanner.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.loadDetailFailedStatus', { status: err.status })
      : t('library.loadDetailFailed')
  } finally {
    tplDetailLoading.value = false
  }
}

function stageKindLabel(kind: PipelineStage['kind']): string {
  const map: Record<PipelineStage['kind'], string> = {
    source: t('pipelinePanels.wizKindSource'),
    build: t('pipelinePanels.wizKindBuild'),
    deploy: t('pipelinePanels.wizKindDeploy'),
    notify: t('pipelinePanels.wizKindNotify'),
    custom: t('pipelinePanels.wizKindCustom'),
  }
  return map[kind] ?? kind
}

async function saveTemplateDetail(): Promise<void> {
  tplDetailBanner.value = ''
  const name = tplDetailName.value.trim()
  if (!name) {
    tplDetailBanner.value = t('library.tplNameRequired')
    return
  }
  // 详情没读到就保存等于提交一份空 spec:后端会判 422,但这里的提示比那句错误码更贴近用户动作。
  if (tplDetailStages.value.length === 0) {
    tplDetailBanner.value = t('library.tplStagesMissing')
    return
  }
  tplDetailSaving.value = true
  try {
    await updateTemplate(tplDetailId.value, {
      name,
      description: tplDetailDesc.value.trim(),
      stages: toTemplateStages(tplDetailStages.value),
    })
    message.success(t('library.updatedTemplate', { name }))
    tplDetailOpen.value = false
    await loadTemplates()
  } catch (err: unknown) {
    tplDetailBanner.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.saveFailedStatus', { status: err.status })
      : t('library.saveFailed')
  } finally {
    tplDetailSaving.value = false
  }
}

// ─── variable groups ───────────────────────────────────────────────────────────
const vgState = ref<LoadState>('idle')
const vgError = ref('')
const variableGroups = ref<VariableGroup[]>([])
const credentials = ref<Credential[]>([])

async function loadVariableGroups(): Promise<void> {
  vgState.value = 'loading'
  vgError.value = ''
  try {
    const [list, creds] = await Promise.all([
      listVariableGroups(),
      loadCredentialsSafe(),
      loadGroupsSafe(),
    ])
    variableGroups.value = list
    credentials.value = creds
    vgState.value = 'idle'
  } catch (err: unknown) {
    vgState.value = 'error'
    vgError.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.loadGroupsFailedStatus', { status: err.status })
      : t('library.loadGroupsFailed')
  }
}

// ─── 分组(变量组归属)────────────────────────────────────────────────────────
// 候选与「能不能改归属」都来自 GET /api/groups 的 canManage;可见范围已由后端收敛,
// 列表里出现但管不着的组只会以「锁定」形态出现(比如自己只是私有组的成员)。
const groups = ref<Group[]>([])
const groupById = computed<Record<string, Group>>(() => {
  const out: Record<string, Group> = {}
  for (const g of groups.value) out[g.id] = g
  return out
})
const manageableGroups = computed(() => groups.value.filter((g) => g.canManage))
const groupLabels = computed(() => ({
  all: t('groups.filterAll'),
  ungrouped: t('groups.ungrouped'),
  missing: t('groups.groupMissing'),
  public: t('groups.visibilityPublic'),
  private: t('groups.visibilityPrivate'),
}))

/** 卡片上的组名标签(未归组的卡不渲染标签,靠「没有标签」表达)。 */
function vgGroupNames(g: VariableGroup): string[] {
  return g.groupIds.length === 0 ? [] : groupNames(g.groupIds, groups.value, groupLabels.value)
}

/** 分组名单只用于展示与候选;取不到不阻断变量组本身。 */
async function loadGroupsSafe(): Promise<void> {
  try {
    groups.value = await listGroups()
  } catch {
    groups.value = []
  }
}

/** 凭据列表用于 secret 变量挑选;保险库未配置不阻断变量组加载。 */
async function loadCredentialsSafe(): Promise<Credential[]> {
  try {
    return usableCredentials(await listCredentials())
  } catch {
    return []
  }
}

// ─── variable-group editor modal ────────────────────────────────────────────────
interface EditorVar {
  id?: string
  key: string
  secret: boolean
  value: string
  credentialId: string
  maskedValue: string
}

const editorOpen = ref(false)
const editorMode = ref<'create' | 'edit'>('create')
const editingId = ref<string | null>(null)
const editorName = ref('')
const editorDescription = ref('')
const editorVars = ref<EditorVar[]>([])
const editorGroupIds = ref<string[]>([])
const editorBanner = ref('')
const editorSaving = ref(false)

/** 正在编辑的那份(取自列表快照:分组候选与归属判定都按它算)。 */
const editingGroup = computed(
  () => (editingId.value ? variableGroups.value.find((g) => g.id === editingId.value) ?? null : null),
)

function openCreateGroup(): void {
  editorMode.value = 'create'
  editingId.value = null
  editorName.value = ''
  editorDescription.value = ''
  editorVars.value = [{ key: '', secret: false, value: '', credentialId: '', maskedValue: '' }]
  editorGroupIds.value = []
  editorBanner.value = ''
  resetVarImport()
  editorOpen.value = true
}

function openEditGroup(g: VariableGroup): void {
  editorMode.value = 'edit'
  editingId.value = g.id
  editorName.value = g.name
  editorDescription.value = g.description
  editorVars.value = g.vars.map((v) => ({
    id: v.id,
    key: v.key,
    secret: v.secret,
    value: v.value ?? '',
    credentialId: v.credentialId ?? '',
    maskedValue: v.maskedValue ?? '',
  }))
  if (editorVars.value.length === 0) {
    editorVars.value = [{ key: '', secret: false, value: '', credentialId: '', maskedValue: '' }]
  }
  editorGroupIds.value = [...g.groupIds]
  editorBanner.value = ''
  resetVarImport()
  editorOpen.value = true
}

/** 能改归属吗:改的是「每一个所在组」的旁路,所以每一组都要管得住;未归组只有管理员能动。 */
const groupFieldEditable = computed(() => {
  if (editorMode.value === 'create') return true
  const cur = editingGroup.value
  if (!cur) return false
  if (isAdminUser.value) return true
  if (cur.groupIds.length === 0) return false
  return cur.groupIds.every((id) => groupById.value[id]?.canManage === true)
})

/** 候选:我管得着的组 + 当前所在但管不着的组(必须显示,否则看不出它现在在哪)。 */
const editorGroupOptions = computed<Group[]>(() => {
  const seen = new Set<string>()
  const out: Group[] = []
  for (const id of editorGroupIds.value) {
    const g = groupById.value[id]
    if (g && !g.canManage && !seen.has(g.id)) {
      seen.add(g.id)
      out.push(g)
    }
  }
  for (const g of manageableGroups.value) {
    if (!seen.has(g.id)) {
      seen.add(g.id)
      out.push(g)
    }
  }
  return out
})

/** 当前所在、但分组已被删除(名单里取不到快照)的 ID:显示一行「分组已失效」。 */
const editorMissingGroupIDs = computed(() =>
  editorGroupIds.value.filter((id) => !groupById.value[id]),
)

function addEditorVar(): void {
  editorVars.value.push({ key: '', secret: false, value: '', credentialId: '', maskedValue: '' })
}

function removeEditorVar(idx: number): void {
  editorVars.value.splice(idx, 1)
}

function toggleSecret(v: EditorVar): void {
  v.secret = !v.secret
  // 切到 secret 时清明文;切回明文时清引用(避免泄漏/悬挂)。
  if (v.secret) v.value = ''
  else {
    v.credentialId = ''
    v.maskedValue = ''
  }
}

// ─── 变量文本导入(粘贴 / 上传)────────────────────────────────────────────────
// 纯前端解析后并入编辑器行:上传只在这台浏览器里读成正文,落库仍走原有保存接口;
// 同名 secret 行保持凭据引用 —— 明文不能悄悄把一个 secret 变量降级成明文。
const varImportOpen = ref(false)
const varImportText = ref('')
const varImportFileName = ref('')
const varImportError = ref('')

const varImportPreview = computed(() => {
  const parsed = parseEnvBodyVars(varImportText.value)
  if (parsed.vars.length === 0) return ''
  return parsed.skipped > 0
    ? t('library.importPreviewSkipped', { n: parsed.vars.length, m: parsed.skipped })
    : t('library.importPreview', { n: parsed.vars.length })
})

function resetVarImport(): void {
  varImportOpen.value = false
  varImportText.value = ''
  varImportFileName.value = ''
  varImportError.value = ''
}

async function onVarFilePicked(e: Event): Promise<void> {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  varImportError.value = ''
  if (!file) return
  if (file.size > ENV_MAX_BYTES) {
    varImportError.value = t('library.importFileTooLarge', { n: ENV_MAX_BYTES >> 10 })
    return
  }
  try {
    varImportText.value = await file.text()
    varImportFileName.value = file.name
  } catch {
    varImportError.value = t('library.importFileReadFailed')
  }
}

function applyVarImport(): void {
  varImportError.value = ''
  const parsed = parseEnvBodyVars(varImportText.value)
  if (parsed.vars.length === 0) {
    varImportError.value = t('library.importNothing')
    return
  }
  const plan = planEnvVarMerge(editorVars.value, parsed.vars)
  for (const u of plan.updates) editorVars.value[u.index].value = u.value
  for (const v of plan.appends) {
    editorVars.value.push({ key: v.key, secret: false, value: v.value, credentialId: '', maskedValue: '' })
  }
  message.success(t('library.importDone', { added: plan.appends.length, updated: plan.updates.length }))
  if (plan.secretSkipped.length) {
    message.warning(t('library.importSecretSkipped', { keys: plan.secretSkipped.join(', ') }))
  }
  resetVarImport()
}

const editorTitle = computed(() => (editorMode.value === 'create' ? t('library.createGroup') : t('library.editGroup')))

async function saveGroup(): Promise<void> {
  editorBanner.value = ''
  const name = editorName.value.trim()
  if (!name) {
    editorBanner.value = t('library.groupNameRequired')
    return
  }
  // 仅提交 key 非空的变量;secret 项只传 credentialId(不传明文)。
  const vars: VariableGroupVarInput[] = editorVars.value
    .filter((v) => v.key.trim() !== '')
    .map((v) =>
      v.secret
        ? { id: v.id, key: v.key.trim(), secret: true, credentialId: v.credentialId }
        : { id: v.id, key: v.key.trim(), secret: false, value: v.value },
    )

  editorSaving.value = true
  try {
    const payload: SaveVariableGroupInput = { name, description: editorDescription.value.trim(), vars }
    if (editorMode.value === 'create') {
      payload.groupIds = [...editorGroupIds.value]
      await createVariableGroup(payload)
      message.success(t('library.createdGroup', { name }))
    } else if (editingId.value) {
      // 只在归属真的变了才带上:后端用「字段缺省」区分「不改」,原样回传等于一次归组改写,
      // 而改写要管得住原组 —— 只能改名的成员会因此平白吃 403。
      const prev = [...(editingGroup.value?.groupIds ?? [])].sort()
      const next = [...editorGroupIds.value].sort()
      if (prev.join(',') !== next.join(',')) payload.groupIds = [...editorGroupIds.value]
      await updateVariableGroup(editingId.value, payload)
      message.success(t('library.updatedGroup', { name }))
    }
    editorOpen.value = false
    await loadVariableGroups()
  } catch (err: unknown) {
    editorBanner.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.saveFailedStatus', { status: err.status })
      : t('library.saveFailed')
  } finally {
    editorSaving.value = false
  }
}

async function removeGroup(g: VariableGroup): Promise<void> {
  if (!window.confirm(t('library.confirmDeleteGroup', { name: g.name }))) return
  try {
    await deleteVariableGroup(g.id)
    message.success(t('library.deletedGroup', { name: g.name }))
    await loadVariableGroups()
  } catch (err: unknown) {
    message.error(err instanceof HttpError ? err.apiError?.message ?? t('library.deleteFailed') : t('library.deleteFailed'))
  }
}

// ─── custom nodes(复用库 Tier 2) ──────────────────────────────────────────────
const cnState = ref<LoadState>('idle')
const cnError = ref('')
const customNodes = ref<CustomNode[]>([])

async function loadCustomNodes(): Promise<void> {
  cnState.value = 'loading'
  cnError.value = ''
  try {
    customNodes.value = await listCustomNodes()
    cnState.value = 'idle'
  } catch (err: unknown) {
    cnState.value = 'error'
    cnError.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.loadNodesFailedStatus', { status: err.status })
      : t('library.loadNodesFailed')
  }
}

async function removeCustomNode(n: CustomNode): Promise<void> {
  if (!window.confirm(t('library.confirmDeleteNode', { name: n.name }))) return
  try {
    await deleteCustomNode(n.id)
    message.success(t('library.deletedNode', { name: n.name }))
    await loadCustomNodes()
  } catch (err: unknown) {
    message.error(err instanceof HttpError ? err.apiError?.message ?? t('library.deleteFailed') : t('library.deleteFailed'))
  }
}

/** config 快照前若干键,供卡片预览(纯展示,不含 secret 明文)。 */
function configPreview(n: CustomNode): Array<{ k: string; v: string }> {
  return Object.entries(n.config ?? {})
    .slice(0, 4)
    .map(([k, v]) => ({ k, v: typeof v === 'string' ? v : JSON.stringify(v) }))
}

// ─── custom-node editor modal ────────────────────────────────────────────────
// config 是自由 KV(用户铁律:参数不限死);用普通 KV 行编辑,无 secret 概念。
// 值原样为字符串则原样回填/回存;原为非字符串(数字/对象等)则以 JSON 文本编辑,
// 保存时尝试 JSON 还原,无法解析则当字符串存。
interface CnEditorRow {
  key: string
  value: string
}

const cnEditorOpen = ref(false)
const cnEditingId = ref<string | null>(null)
const cnEditorName = ref('')
const cnEditorDescription = ref('')
const cnEditorSummary = ref('')
const cnEditorNodeType = ref('')
const cnEditorRows = ref<CnEditorRow[]>([])
const cnEditorBanner = ref('')
const cnEditorSaving = ref(false)

const cnEditorTypeLabel = computed(() => jobTypeLabel(cnEditorNodeType.value))

// ─── 自定义节点工作室(独立低代码页 → templated 节点)──────────────────────────────
function openCreateStudio(): void {
  router.push({ name: 'studio-create' })
}

/** 工作室节点(templated 或带 __studio)走独立工作室页;其余类型走原始 KV 编辑器。 */
function openEditCustomNode(n: CustomNode): void {
  if (isStudioNode(n.nodeType, n.config ?? {})) {
    router.push({ name: 'studio-edit', params: { id: n.id } })
    return
  }
  cnEditingId.value = n.id
  cnEditorName.value = n.name
  cnEditorDescription.value = n.description
  cnEditorSummary.value = n.summary
  cnEditorNodeType.value = n.nodeType
  cnEditorRows.value = Object.entries(n.config ?? {}).map(([k, v]) => ({
    key: k,
    value: typeof v === 'string' ? v : JSON.stringify(v),
  }))
  cnEditorBanner.value = ''
  cnEditorOpen.value = true
}

function addCnRow(): void {
  cnEditorRows.value.push({ key: '', value: '' })
}

function removeCnRow(idx: number): void {
  cnEditorRows.value.splice(idx, 1)
}

/** 把一行的字符串值尽量还原为原始 JSON 类型(数字/布尔/对象/数组),失败则按字符串存。 */
function parseCnValue(raw: string): unknown {
  const trimmed = raw.trim()
  if (trimmed === '') return raw
  if (
    trimmed === 'true' ||
    trimmed === 'false' ||
    trimmed === 'null' ||
    /^-?\d+(\.\d+)?$/.test(trimmed) ||
    trimmed.startsWith('{') ||
    trimmed.startsWith('[')
  ) {
    try {
      return JSON.parse(trimmed)
    } catch {
      return raw
    }
  }
  return raw
}

async function saveCustomNode(): Promise<void> {
  cnEditorBanner.value = ''
  const name = cnEditorName.value.trim()
  if (!name) {
    cnEditorBanner.value = t('library.nodeNameRequired')
    return
  }
  if (!cnEditingId.value) return

  // 仅提交 key 非空的参数;后写覆盖同名,保留用户填写顺序。
  const config: Record<string, unknown> = {}
  for (const row of cnEditorRows.value) {
    const k = row.key.trim()
    if (k === '') continue
    config[k] = parseCnValue(row.value)
  }

  cnEditorSaving.value = true
  try {
    await updateCustomNode(cnEditingId.value, {
      name,
      description: cnEditorDescription.value.trim(),
      nodeType: cnEditorNodeType.value,
      summary: cnEditorSummary.value.trim(),
      config,
    })
    message.success(t('library.updatedNode', { name }))
    cnEditorOpen.value = false
    await loadCustomNodes()
  } catch (err: unknown) {
    cnEditorBanner.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.saveFailedStatus', { status: err.status })
      : t('library.saveFailed')
  } finally {
    cnEditorSaving.value = false
  }
}

// ─── 命名指令(部署节点可引用)─────────────────────────────────────────────────
const cmdState = ref<LoadState>('idle')
const cmdError = ref('')
const commands = ref<LibraryCommand[]>([])

async function loadCommands(): Promise<void> {
  cmdState.value = 'loading'
  cmdError.value = ''
  try {
    commands.value = await listLibraryCommands()
    cmdState.value = 'idle'
  } catch (err: unknown) {
    cmdState.value = 'error'
    cmdError.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.loadCommandsFailedStatus', { status: err.status })
      : t('library.loadCommandsFailed')
  }
}

async function removeCommand(c: LibraryCommand): Promise<void> {
  if (!window.confirm(t('library.confirmDeleteCommand', { name: c.name }))) return
  try {
    await deleteLibraryCommand(c.id)
    message.success(t('library.deletedCommand', { name: c.name }))
    await loadCommands()
  } catch (err: unknown) {
    message.error(err instanceof HttpError ? err.apiError?.message ?? t('library.deleteFailed') : t('library.deleteFailed'))
  }
}

/** 卡片预览:正文首行(多行折成一行,免得一张卡被一条长命令撑开)。 */
function commandPreview(c: LibraryCommand): string {
  const first = c.body.split('\n').map((l) => l.trim()).find(Boolean) ?? ''
  return first.length > 120 ? `${first.slice(0, 120)}…` : first
}

const cmdEditorOpen = ref(false)
const cmdEditingId = ref<string | null>(null)
const cmdEditorName = ref('')
const cmdEditorDescription = ref('')
const cmdEditorBody = ref('')
const cmdEditorBanner = ref('')
const cmdEditorSaving = ref(false)

function openCreateCommand(): void {
  cmdEditingId.value = null
  cmdEditorName.value = ''
  cmdEditorDescription.value = ''
  cmdEditorBody.value = ''
  cmdEditorBanner.value = ''
  cmdEditorOpen.value = true
}

function openEditCommand(c: LibraryCommand): void {
  cmdEditingId.value = c.id
  cmdEditorName.value = c.name
  cmdEditorDescription.value = c.description
  cmdEditorBody.value = c.body
  cmdEditorBanner.value = ''
  cmdEditorOpen.value = true
}

async function saveCommand(): Promise<void> {
  cmdEditorBanner.value = ''
  const name = cmdEditorName.value.trim()
  if (!name) {
    cmdEditorBanner.value = t('library.commandNameRequired')
    return
  }
  if (!cmdEditorBody.value.trim()) {
    cmdEditorBanner.value = t('library.commandBodyRequired')
    return
  }
  cmdEditorSaving.value = true
  try {
    const input = {
      name,
      description: cmdEditorDescription.value.trim(),
      body: cmdEditorBody.value,
    }
    if (cmdEditingId.value) {
      await updateLibraryCommand(cmdEditingId.value, input)
    } else {
      await createLibraryCommand(input)
    }
    message.success(
      cmdEditingId.value
        ? t('library.updatedCommand', { name })
        : t('library.createdCommand', { name }),
    )
    cmdEditorOpen.value = false
    await loadCommands()
  } catch (err: unknown) {
    cmdEditorBanner.value = err instanceof HttpError
      ? err.apiError?.message ?? t('library.saveFailedStatus', { status: err.status })
      : t('library.saveFailed')
  } finally {
    cmdEditorSaving.value = false
  }
}

function switchTab(next: Tab): void {
  tab.value = next
  if (next === 'templates' && templates.value.length === 0 && tplState.value !== 'error') loadTemplates()
  if (next === 'variableGroups' && variableGroups.value.length === 0 && vgState.value !== 'error') loadVariableGroups()
  if (next === 'customNodes' && customNodes.value.length === 0 && cnState.value !== 'error') loadCustomNodes()
  if (next === 'commands' && commands.value.length === 0 && cmdState.value !== 'error') loadCommands()
}

onMounted(() => {
  loadTemplates()
  loadVariableGroups()
  loadCustomNodes()
  loadCommands()
})
</script>

<template>
  <section class="library">
    <header class="page-header">
      <div>
        <h1 class="page-title">{{ t('library.title') }}</h1>
        <p class="page-sub">{{ t('library.subtitle') }}</p>
      </div>
      <button
        v-if="tab === 'variableGroups'"
        class="btn-primary"
        :disabled="!canEdit"
        :title="canEdit ? '' : t('library.needEditTip')"
        @click="openCreateGroup"
      >
        {{ t('library.newGroup') }}
      </button>
      <button
        v-if="tab === 'customNodes'"
        class="btn-primary"
        :disabled="!canEdit"
        :title="canEdit ? '' : t('library.needEditTip')"
        @click="openCreateStudio"
      >
        {{ t('library.newStudioNode') }}
      </button>
      <button
        v-if="tab === 'commands'"
        class="btn-primary"
        :disabled="!canEdit"
        :title="canEdit ? '' : t('library.needEditTip')"
        @click="openCreateCommand"
      >
        {{ t('library.newCommand') }}
      </button>
    </header>

    <!-- Segmented tab switch -->
    <div class="seg" role="tablist" :aria-label="t('library.segAria')">
      <button
        class="seg-item"
        role="tab"
        :aria-selected="tab === 'templates'"
        :class="{ 'seg-item--active': tab === 'templates' }"
        @click="switchTab('templates')"
      >
        {{ t('library.tabTemplates') }}
        <span class="seg-count">{{ templates.length }}</span>
      </button>
      <button
        class="seg-item"
        role="tab"
        :aria-selected="tab === 'variableGroups'"
        :class="{ 'seg-item--active': tab === 'variableGroups' }"
        @click="switchTab('variableGroups')"
      >
        {{ t('library.tabVariableGroups') }}
        <span class="seg-count">{{ variableGroups.length }}</span>
      </button>
      <button
        class="seg-item"
        role="tab"
        :aria-selected="tab === 'customNodes'"
        :class="{ 'seg-item--active': tab === 'customNodes' }"
        @click="switchTab('customNodes')"
      >
        {{ t('library.tabCustomNodes') }}
        <span class="seg-count">{{ customNodes.length }}</span>
      </button>
      <button
        class="seg-item"
        role="tab"
        :aria-selected="tab === 'commands'"
        :class="{ 'seg-item--active': tab === 'commands' }"
        @click="switchTab('commands')"
      >
        {{ t('library.tabCommands') }}
        <span class="seg-count">{{ commands.length }}</span>
      </button>
    </div>

    <!-- ─── Templates ─── -->
    <div v-show="tab === 'templates'" class="panel">
      <div v-if="tplState === 'error'" class="banner banner--error">
        <span>{{ tplError }}</span>
        <button class="banner-retry" @click="loadTemplates">↻ {{ t('library.retry') }}</button>
      </div>

      <div v-if="tplState === 'loading'" class="skeleton-grid">
        <div v-for="i in 3" :key="i" class="skeleton-card" />
      </div>

      <div
        v-else-if="tplState === 'idle' && templates.length === 0"
        class="empty-state"
      >
        <div class="empty-icon">▦</div>
        <p class="empty-label">{{ t('library.emptyTemplatesTitle') }}</p>
        <p class="empty-hint">{{ t('library.emptyTemplatesHint') }}</p>
        <p v-if="!canEdit" class="empty-hint">{{ t('library.needEditTip') }}</p>
      </div>

      <ul v-else class="card-grid" role="list">
        <li v-for="tpl in templates" :key="tpl.id" class="tpl-card">
          <div class="tpl-card-head">
            <h3 class="tpl-name">{{ tpl.name }}</h3>
            <span class="tpl-stage-pill">{{ t('library.stageCount', { n: tpl.stageCount }) }}</span>
          </div>
          <p class="tpl-desc">{{ tpl.description || t('library.noDescription') }}</p>
          <div class="tpl-card-foot">
            <span class="tpl-time">{{ t('library.updatedAt', { time: new Date(tpl.updatedAt).toLocaleDateString() }) }}</span>
            <div class="tpl-card-actions">
              <button class="btn-secondary btn-sm" @click="openTemplateDetail(tpl)">{{ t('library.detail') }}</button>
              <button v-if="canEdit" class="link-danger" @click="removeTemplate(tpl)">{{ t('library.delete') }}</button>
            </div>
          </div>
        </li>
      </ul>
    </div>

    <!-- ─── Variable Groups ─── -->
    <div v-show="tab === 'variableGroups'" class="panel">
      <div v-if="vgState === 'error'" class="banner banner--error">
        <span>{{ vgError }}</span>
        <button class="banner-retry" @click="loadVariableGroups">↻ {{ t('library.retry') }}</button>
      </div>

      <div v-if="vgState === 'loading'" class="skeleton-grid">
        <div v-for="i in 3" :key="i" class="skeleton-card" />
      </div>

      <div
        v-else-if="vgState === 'idle' && variableGroups.length === 0"
        class="empty-state"
      >
        <div class="empty-icon">{ }</div>
        <p class="empty-label">{{ t('library.emptyGroupsTitle') }}</p>
        <p class="empty-hint">{{ t('library.emptyGroupsHint') }}</p>
        <button class="btn-primary" :disabled="!canEdit" :title="canEdit ? '' : t('library.needEditTip')" @click="openCreateGroup">{{ t('library.newGroup') }}</button>
      </div>

      <ul v-else class="card-grid" role="list">
        <li v-for="g in variableGroups" :key="g.id" class="vg-card">
          <div class="vg-card-head">
            <h3 class="vg-name">{{ g.name }}</h3>
            <span class="vg-count-pill">{{ t('library.varCount', { n: g.vars.length }) }}</span>
          </div>
          <div v-if="g.groupIds.length" class="vg-groups">
            <span v-for="(name, i) in vgGroupNames(g)" :key="i" class="vg-group-tag">{{ name }}</span>
          </div>
          <p class="vg-desc">{{ g.description || t('library.noDescription') }}</p>
          <ul class="vg-var-list" role="list">
            <li v-for="v in g.vars.slice(0, 5)" :key="v.id" class="vg-var">
              <code class="vg-var-key">{{ v.key }}</code>
              <span v-if="v.secret" class="vg-var-secret" :title="t('library.secretRefTitle')">
                🔒 {{ v.maskedValue || '••••' }}
              </span>
              <span v-else class="vg-var-value">{{ v.value || t('library.emptyValue') }}</span>
            </li>
            <li v-if="g.vars.length > 5" class="vg-var vg-var--more">
              {{ t('library.moreVars', { n: g.vars.length - 5 }) }}
            </li>
            <li v-if="g.vars.length === 0" class="vg-var vg-var--more">{{ t('library.noVars') }}</li>
          </ul>
          <div v-if="canEdit" class="vg-card-foot">
            <button class="btn-secondary btn-sm" @click="openEditGroup(g)">{{ t('library.edit') }}</button>
            <button class="link-danger" @click="removeGroup(g)">{{ t('library.delete') }}</button>
          </div>
        </li>
      </ul>
    </div>

    <!-- ─── Custom Nodes(复用库 Tier 2) ─── -->
    <div v-show="tab === 'customNodes'" class="panel">
      <div v-if="cnState === 'error'" class="banner banner--error">
        <span>{{ cnError }}</span>
        <button class="banner-retry" @click="loadCustomNodes">↻ {{ t('library.retry') }}</button>
      </div>

      <div v-if="cnState === 'loading'" class="skeleton-grid">
        <div v-for="i in 3" :key="i" class="skeleton-card" />
      </div>

      <div
        v-else-if="cnState === 'idle' && customNodes.length === 0"
        class="empty-state"
      >
        <div class="empty-icon">◇</div>
        <p class="empty-label">{{ t('library.emptyNodesTitle') }}</p>
        <p class="empty-hint">{{ t('library.emptyNodesHint') }}</p>
        <button class="btn-primary" :disabled="!canEdit" :title="canEdit ? '' : t('library.needEditTip')" @click="openCreateStudio">{{ t('library.newStudioNode') }}</button>
      </div>

      <ul v-else class="card-grid" role="list">
        <li v-for="n in customNodes" :key="n.id" class="cn-card">
          <div class="cn-card-head">
            <h3 class="cn-name">{{ n.name }}</h3>
            <span class="cn-type-pill">{{ jobTypeLabel(n.nodeType) }}</span>
          </div>
          <p class="cn-desc">{{ n.description || n.summary || t('library.noDescription') }}</p>
          <ul class="cn-cfg-list" role="list">
            <li v-for="item in configPreview(n)" :key="item.k" class="cn-cfg">
              <code class="cn-cfg-key">{{ item.k }}</code>
              <span class="cn-cfg-val">{{ item.v || t('library.emptyValue') }}</span>
            </li>
            <li v-if="Object.keys(n.config ?? {}).length > 4" class="cn-cfg cn-cfg--more">
              {{ t('library.moreParams', { n: Object.keys(n.config).length - 4 }) }}
            </li>
            <li v-if="Object.keys(n.config ?? {}).length === 0" class="cn-cfg cn-cfg--more">{{ t('library.noParams') }}</li>
          </ul>
          <div class="cn-card-foot">
            <span class="cn-time">{{ t('library.updatedAt', { time: new Date(n.updatedAt).toLocaleDateString() }) }}</span>
            <div v-if="canEdit" class="cn-card-actions">
              <button class="btn-secondary btn-sm" @click="openEditCustomNode(n)">{{ t('library.edit') }}</button>
              <button class="link-danger" @click="removeCustomNode(n)">{{ t('library.delete') }}</button>
            </div>
          </div>
        </li>
      </ul>
    </div>

    <!-- ─── 命名指令 ─── -->
    <div v-show="tab === 'commands'" class="panel">
      <div v-if="cmdState === 'error'" class="banner banner--error">
        <span>{{ cmdError }}</span>
        <button class="banner-retry" @click="loadCommands">↻ {{ t('library.retry') }}</button>
      </div>

      <div v-if="cmdState === 'loading'" class="skeleton-grid">
        <div v-for="i in 3" :key="i" class="skeleton-card" />
      </div>

      <div
        v-else-if="cmdState === 'idle' && commands.length === 0"
        class="empty-state"
      >
        <div class="empty-icon">$_</div>
        <p class="empty-label">{{ t('library.emptyCommandsTitle') }}</p>
        <p class="empty-hint">{{ t('library.emptyCommandsHint') }}</p>
        <button class="btn-primary" :disabled="!canEdit" :title="canEdit ? '' : t('library.needEditTip')" @click="openCreateCommand">{{ t('library.newCommand') }}</button>
      </div>

      <ul v-else class="card-grid" role="list">
        <li v-for="c in commands" :key="c.id" class="cn-card">
          <div class="cn-card-head">
            <h3 class="cn-name">{{ c.name }}</h3>
          </div>
          <p class="cn-desc">{{ c.description || t('library.noDescription') }}</p>
          <pre class="cmd-preview mono">{{ commandPreview(c) || t('library.commandEmptyBody') }}</pre>
          <div class="cn-card-foot">
            <span class="cn-time">{{ t('library.updatedAt', { time: new Date(c.updatedAt).toLocaleDateString() }) }}</span>
            <div v-if="canEdit" class="cn-card-actions">
              <button class="btn-secondary btn-sm" @click="openEditCommand(c)">{{ t('library.edit') }}</button>
              <button class="link-danger" @click="removeCommand(c)">{{ t('library.delete') }}</button>
            </div>
          </div>
        </li>
      </ul>
    </div>

    <!-- ─── Template detail modal ─── -->
    <div v-if="tplDetailOpen" class="modal-scrim" v-backdrop-close="() => (tplDetailOpen = false)">
      <div class="modal" role="dialog" aria-modal="true" :aria-label="t('library.templateDetail')">
        <header class="modal-head">
          <h2 class="modal-title">{{ t('library.templateDetail') }}</h2>
          <button class="modal-close" :aria-label="t('library.close')" @click="tplDetailOpen = false">✕</button>
        </header>

        <div v-if="tplDetailBanner" class="banner banner--error">{{ tplDetailBanner }}</div>

        <div class="field">
          <label class="field-label" for="tpl-detail-name">{{ t('library.fieldName') }}</label>
          <input
            id="tpl-detail-name"
            v-model="tplDetailName"
            class="input"
            :disabled="!canEdit"
            :placeholder="t('library.tplNamePlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="tpl-detail-desc">{{ t('library.fieldDescriptionOptional') }}</label>
          <input
            id="tpl-detail-desc"
            v-model="tplDetailDesc"
            class="input"
            :disabled="!canEdit"
            :placeholder="t('library.tplDescPlaceholder')"
            autocomplete="off"
          />
        </div>

        <div class="field">
          <div class="field-label-row">
            <span class="field-label">{{ t('library.tplStagesTitle') }}</span>
            <span class="tpl-stage-pill">{{ t('library.stageCount', { n: tplDetailStages.length }) }}</span>
          </div>
          <p v-if="tplDetailLoading" class="cn-rows-empty">{{ t('library.tplLoadingDetail') }}</p>
          <ul v-else-if="tplDetailStages.length > 0" class="td-stage-list" role="list">
            <li v-for="st in tplDetailStages" :key="st.id" class="td-stage">
              <div class="td-stage-head">
                <span class="td-stage-name">{{ localizeName(st.name) }}</span>
                <span class="td-stage-kind">{{ stageKindLabel(st.kind) }}</span>
                <span v-if="st.gate" class="td-stage-flag">{{ t('library.tplGateTag') }}</span>
                <span v-if="st.needs && st.needs.length > 0" class="td-stage-flag">
                  {{ t('library.tplNeedsTag', { n: st.needs.length }) }}
                </span>
              </div>
              <ul class="td-job-list" role="list">
                <li v-for="j in st.jobs" :key="j.id" class="td-job">
                  <span class="td-job-name">{{ localizeName(j.name) }}</span>
                  <span class="td-job-type">{{ jobTypeLabel(j.type) }}</span>
                </li>
              </ul>
            </li>
          </ul>
          <p v-else class="cn-rows-empty">{{ t('library.tplNoStages') }}</p>
          <p v-if="!tplDetailLoading && canEdit" class="td-hint">{{ t('library.tplStagesEditHint') }}</p>
          <p v-else-if="!tplDetailLoading" class="td-hint">{{ t('library.tplStagesViewOnlyHint') }}</p>
        </div>

        <footer class="modal-foot">
          <button class="btn-secondary" :disabled="tplDetailSaving" @click="tplDetailOpen = false">
            {{ canEdit ? t('library.cancel') : t('library.close') }}
          </button>
          <button
            v-if="canEdit"
            class="btn-primary"
            :disabled="tplDetailSaving || tplDetailLoading"
            @click="saveTemplateDetail"
          >
            {{ tplDetailSaving ? t('library.saving') : t('library.save') }}
          </button>
        </footer>
      </div>
    </div>

    <!-- ─── Variable-group editor modal ─── -->
    <div v-if="editorOpen" class="modal-scrim" v-backdrop-close="() => (editorOpen = false)">
      <div class="modal" role="dialog" aria-modal="true" :aria-label="editorTitle">
        <header class="modal-head">
          <h2 class="modal-title">{{ editorTitle }}</h2>
          <button class="modal-close" :aria-label="t('library.close')" @click="editorOpen = false">✕</button>
        </header>

        <div v-if="editorBanner" class="banner banner--error">{{ editorBanner }}</div>

        <div class="field">
          <label class="field-label" for="vg-name">{{ t('library.fieldName') }}</label>
          <input
            id="vg-name"
            v-model="editorName"
            class="input"
            :placeholder="t('library.groupNamePlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="vg-desc">{{ t('library.fieldDescriptionOptional') }}</label>
          <input
            id="vg-desc"
            v-model="editorDescription"
            class="input"
            :placeholder="t('library.groupDescPlaceholder')"
            autocomplete="off"
          />
        </div>

        <!-- 分组归属:决定谁能看见 / 谁能改这一份。可多选,权限取并集;改归属要求管得住每一组。 -->
        <div class="field">
          <span class="field-label">
            {{ t('groups.fieldGroup') }}
            <span class="field-hint-inline">{{ t('groups.fieldGroupsHint') }}</span>
          </span>
          <div class="group-picker" :class="{ 'group-picker--locked': editorSaving || !groupFieldEditable }">
            <label v-for="g in editorGroupOptions" :key="g.id" class="group-picker__item">
              <input
                v-model="editorGroupIds"
                type="checkbox"
                :value="g.id"
                :disabled="editorSaving || !groupFieldEditable || !g.canManage"
              />
              <span class="group-picker__name">{{ g.name }}</span>
              <span class="group-picker__vis">{{
                g.visibility === 'public' ? t('groups.visibilityPublic') : t('groups.visibilityPrivate')
              }}</span>
              <span v-if="!g.canManage" class="group-picker__note">{{ t('groups.multiGroupLocked') }}</span>
            </label>
            <label v-for="id in editorMissingGroupIDs" :key="id" class="group-picker__item">
              <input type="checkbox" checked disabled />
              <span class="group-picker__name">{{ t('groups.groupMissing') }}</span>
              <span class="group-picker__note">{{ t('groups.multiGroupLocked') }}</span>
            </label>
            <p v-if="groupFieldEditable" class="group-picker__hint">{{ t('groups.multiGroupUngroupedHint') }}</p>
          </div>
          <span v-if="groupFieldEditable && !editorGroupOptions.length && !editorMissingGroupIDs.length" class="field-hint">
            {{ t('groups.noGroupsHint') }}
          </span>
          <span v-else-if="!groupFieldEditable" class="field-hint">{{ t('groups.lockedHint') }}</span>
        </div>

        <div class="field">
          <div class="field-label-row">
            <span class="field-label">{{ t('library.fieldVariables') }}</span>
            <span class="var-tools">
              <button class="link-add" @click="varImportOpen ? resetVarImport() : (varImportOpen = true)">
                {{ varImportOpen ? t('library.importCollapse') : t('library.importVars') }}
              </button>
              <button class="link-add" @click="addEditorVar">{{ t('library.addVariable') }}</button>
            </span>
          </div>

          <!-- 粘贴或上传 .env 文本:本机解析后并入下面的变量行,保存仍走同一接口。 -->
          <div v-if="varImportOpen" class="var-import">
            <textarea
              v-model="varImportText"
              class="input var-import__text"
              rows="5"
              :placeholder="t('library.importPlaceholder')"
              :aria-label="t('library.importVars')"
              autocomplete="off"
              spellcheck="false"
            ></textarea>
            <div class="var-import__bar">
              <label class="btn-secondary btn-sm var-import__file">
                {{ t('library.importChooseFile') }}
                <input type="file" accept=".env,.txt,text/plain" hidden @change="onVarFilePicked" />
              </label>
              <span v-if="varImportFileName" class="var-import__file-name" :title="varImportFileName">
                {{ t('library.importFilePicked', { name: varImportFileName }) }}
              </span>
              <span class="var-import__preview">{{ varImportPreview }}</span>
              <button
                class="btn-primary btn-sm"
                :disabled="!varImportText.trim()"
                @click="applyVarImport"
              >{{ t('library.importApply') }}</button>
            </div>
            <p v-if="varImportError" class="var-import__error" role="alert">{{ varImportError }}</p>
            <p class="field-hint">{{ t('library.importVarsHint') }}</p>
          </div>

          <div class="var-rows">
            <div v-for="(v, idx) in editorVars" :key="idx" class="var-row">
              <input
                v-model="v.key"
                class="input input--key"
                placeholder="KEY"
                autocomplete="off"
              />
              <template v-if="v.secret">
                <select v-model="v.credentialId" class="input input--cred">
                  <option value="">{{ t('library.selectCredential') }}</option>
                  <option v-for="c in credentials" :key="c.id" :value="c.id">
                    {{ c.name }} ({{ c.maskedValue }})
                  </option>
                </select>
              </template>
              <template v-else>
                <input
                  v-model="v.value"
                  class="input input--val"
                  placeholder="value"
                  autocomplete="off"
                />
              </template>
              <button
                class="var-secret-toggle"
                :class="{ 'var-secret-toggle--on': v.secret }"
                :title="v.secret ? t('library.secretToggleOn') : t('library.secretToggleOff')"
                @click="toggleSecret(v)"
              >
                {{ v.secret ? '🔒' : '🔓' }}
              </button>
              <button class="var-remove" :title="t('library.remove')" @click="removeEditorVar(idx)">✕</button>
            </div>
          </div>
        </div>

        <footer class="modal-foot">
          <button class="btn-secondary" :disabled="editorSaving" @click="editorOpen = false">
            {{ t('library.cancel') }}
          </button>
          <button class="btn-primary" :disabled="editorSaving" @click="saveGroup">
            {{ editorSaving ? t('library.saving') : t('library.save') }}
          </button>
        </footer>
      </div>
    </div>

    <!-- ─── Custom-node editor modal ─── -->
    <div v-if="cnEditorOpen" class="modal-scrim" v-backdrop-close="() => (cnEditorOpen = false)">
      <div class="modal" role="dialog" aria-modal="true" :aria-label="t('library.editNode')">
        <header class="modal-head">
          <h2 class="modal-title">{{ t('library.editNode') }}</h2>
          <button class="modal-close" :aria-label="t('library.close')" @click="cnEditorOpen = false">✕</button>
        </header>

        <div v-if="cnEditorBanner" class="banner banner--error">{{ cnEditorBanner }}</div>

        <div class="field">
          <label class="field-label" for="cn-name">{{ t('library.fieldName') }}</label>
          <input
            id="cn-name"
            v-model="cnEditorName"
            class="input"
            :placeholder="t('library.nodeNamePlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="cn-desc">{{ t('library.fieldDescriptionOptional') }}</label>
          <input
            id="cn-desc"
            v-model="cnEditorDescription"
            class="input"
            :placeholder="t('library.nodeDescPlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="cn-summary">{{ t('library.fieldSummaryOptional') }}</label>
          <input
            id="cn-summary"
            v-model="cnEditorSummary"
            class="input"
            :placeholder="t('library.nodeSummaryPlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <span class="field-label">{{ t('library.fieldUnderlyingType') }}</span>
          <div class="cn-type-readonly">
            <span class="cn-type-pill">{{ cnEditorTypeLabel }}</span>
            <span class="cn-type-hint">{{ t('library.underlyingTypeHint') }}</span>
          </div>
        </div>

        <div class="field">
          <div class="field-label-row">
            <span class="field-label">{{ t('library.fieldParams') }}</span>
            <button class="link-add" @click="addCnRow">{{ t('library.addParam') }}</button>
          </div>
          <div class="var-rows">
            <div v-for="(row, idx) in cnEditorRows" :key="idx" class="var-row">
              <input
                v-model="row.key"
                class="input input--key"
                placeholder="KEY"
                autocomplete="off"
              />
              <input
                v-model="row.value"
                class="input input--val"
                placeholder="value"
                autocomplete="off"
              />
              <button class="var-remove" :title="t('library.remove')" @click="removeCnRow(idx)">✕</button>
            </div>
            <p v-if="cnEditorRows.length === 0" class="cn-rows-empty">
              {{ t('library.noParamsHint') }}
            </p>
          </div>
        </div>

        <footer class="modal-foot">
          <button class="btn-secondary" :disabled="cnEditorSaving" @click="cnEditorOpen = false">
            {{ t('library.cancel') }}
          </button>
          <button class="btn-primary" :disabled="cnEditorSaving" @click="saveCustomNode">
            {{ cnEditorSaving ? t('library.saving') : t('library.save') }}
          </button>
        </footer>
      </div>
    </div>
    <!-- ─── 指令编辑弹窗 ─── -->
    <div v-if="cmdEditorOpen" class="modal-scrim" v-backdrop-close="() => (cmdEditorOpen = false)">
      <div class="modal" role="dialog" aria-modal="true" :aria-label="t('library.editCommand')">
        <header class="modal-head">
          <h2 class="modal-title">{{ cmdEditingId ? t('library.editCommand') : t('library.newCommand') }}</h2>
          <button class="modal-close" :aria-label="t('library.close')" @click="cmdEditorOpen = false">✕</button>
        </header>

        <div v-if="cmdEditorBanner" class="banner banner--error">{{ cmdEditorBanner }}</div>

        <div class="field">
          <label class="field-label" for="cmd-name">{{ t('library.fieldName') }}</label>
          <input
            id="cmd-name"
            v-model="cmdEditorName"
            class="input"
            :placeholder="t('library.commandNamePlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="cmd-desc">{{ t('library.fieldDescriptionOptional') }}</label>
          <input
            id="cmd-desc"
            v-model="cmdEditorDescription"
            class="input"
            :placeholder="t('library.commandDescPlaceholder')"
            autocomplete="off"
          />
        </div>
        <div class="field">
          <label class="field-label" for="cmd-body">{{ t('library.fieldCommandBody') }}</label>
          <textarea
            id="cmd-body"
            v-model="cmdEditorBody"
            class="input cmd-body mono"
            rows="8"
            :placeholder="t('library.commandBodyPlaceholder')"
          />
          <p class="cmd-hint">{{ t('library.commandBodyHint') }}</p>
        </div>

        <footer class="modal-foot">
          <button class="btn-secondary" :disabled="cmdEditorSaving" @click="cmdEditorOpen = false">
            {{ t('library.cancel') }}
          </button>
          <button class="btn-primary" :disabled="cmdEditorSaving" @click="saveCommand">
            {{ cmdEditorSaving ? t('library.saving') : t('library.save') }}
          </button>
        </footer>
      </div>
    </div>
  </section>
</template>

<style scoped>
.library {
  max-width: 1120px;
  margin: 0 auto;
  padding: clamp(1.5rem, 1rem + 2vw, 3rem) clamp(1rem, 0.5rem + 2vw, 2.5rem);
}

.page-header {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 1rem;
  margin-bottom: 1.5rem;
}
.page-title {
  font-size: clamp(1.5rem, 1.2rem + 1.4vw, 2.1rem);
  font-weight: 680;
  letter-spacing: -0.02em;
  margin: 0;
  color: var(--color-text);
}
.page-sub {
  margin: 0.35rem 0 0;
  color: var(--color-dim);
  font-size: 0.92rem;
}

/* Segmented control — intentional active state with sliding underline feel */
.seg {
  display: inline-flex;
  gap: 0.25rem;
  padding: 0.25rem;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: 12px;
  margin-bottom: 1.75rem;
}
.seg-item {
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
  padding: 0.5rem 1rem;
  border: none;
  background: transparent;
  color: var(--color-dim);
  font-size: 0.9rem;
  font-weight: 560;
  border-radius: 9px;
  cursor: pointer;
  transition: color var(--duration-fast, 150ms), background var(--duration-fast, 150ms);
}
.seg-item:hover {
  color: var(--color-text);
}
.seg-item--active {
  background: var(--color-card);
  color: var(--color-text);
  box-shadow: var(--shadow);
}
.seg-count {
  display: inline-grid;
  place-items: center;
  min-width: 1.4rem;
  height: 1.4rem;
  padding: 0 0.4rem;
  font-size: 0.72rem;
  font-weight: 640;
  color: var(--color-faint);
  background: var(--color-border);
  border-radius: 999px;
}
.seg-item--active .seg-count {
  color: var(--color-primary);
  background: var(--color-primary-soft);
}

.panel { min-height: 240px; }

/* Card grid — bento-ish, depth via surface + shadow + hover lift */
.card-grid {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
  gap: 1rem;
}

.tpl-card,
.vg-card,
.cn-card {
  display: flex;
  flex-direction: column;
  gap: 0.7rem;
  padding: 1.15rem 1.25rem;
  background: var(--color-card);
  border: 1px solid var(--color-border);
  border-radius: 16px;
  box-shadow: var(--shadow);
  transition: transform var(--duration-fast, 150ms), border-color var(--duration-fast, 150ms);
}
.tpl-card:hover,
.vg-card:hover,
.cn-card:hover {
  transform: translateY(-2px);
  border-color: var(--color-border-strong);
}

.tpl-card-head,
.vg-card-head,
.cn-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
}
.tpl-name,
.vg-name,
.cn-name {
  margin: 0;
  font-size: 1.05rem;
  font-weight: 640;
  letter-spacing: -0.01em;
  color: var(--color-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.tpl-stage-pill,
.vg-count-pill,
.cn-type-pill {
  flex-shrink: 0;
  font-size: 0.72rem;
  font-weight: 600;
  padding: 0.18rem 0.55rem;
  border-radius: 999px;
  color: var(--color-primary);
  background: var(--color-primary-soft);
}
.tpl-desc,
.vg-desc,
.cn-desc {
  margin: 0;
  font-size: 0.86rem;
  color: var(--color-dim);
  line-height: 1.45;
  min-height: 1.2em;
}

/* 指令卡片:正文只露首行,长命令不把卡片撑开 */
.cmd-preview {
  margin: 0;
  padding: 0.5rem 0.65rem;
  font-size: 0.76rem;
  line-height: 1.5;
  color: var(--color-text);
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: 8px;
  white-space: pre-wrap;
  word-break: break-all;
  max-height: 3.2em;
  overflow: hidden;
}
.cmd-body {
  resize: vertical;
  min-height: 140px;
}
.cmd-hint {
  margin: 0.4rem 0 0;
  font-size: 0.75rem;
  line-height: 1.5;
  color: var(--color-faint);
}

/* 变量组卡片上的归属标签:多组并排,和服务器页的说法保持一致 */
.vg-groups {
  display: flex;
  flex-wrap: wrap;
  gap: 0.3rem;
}
.vg-group-tag {
  font-size: 0.72rem;
  font-weight: 560;
  padding: 0.1rem 0.45rem;
  border-radius: 999px;
  color: var(--color-dim);
  background: var(--color-inset);
  border: 1px solid var(--color-border);
}

/* Custom-node config preview — mirrors the variable-group var list */
.cn-cfg-list {
  list-style: none;
  margin: 0;
  padding: 0.6rem 0 0;
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  border-top: 1px solid var(--color-border);
}
.cn-cfg {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  font-size: 0.82rem;
  min-width: 0;
}
.cn-cfg-key {
  flex-shrink: 0;
  font-family: var(--font-mono, ui-monospace, monospace);
  color: var(--color-text);
  background: var(--color-inset);
  padding: 0.1rem 0.4rem;
  border-radius: 6px;
}
.cn-cfg-val {
  color: var(--color-dim);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cn-cfg--more {
  color: var(--color-faint);
  font-style: italic;
}
.cn-card-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  margin-top: auto;
  padding-top: 0.4rem;
}
.cn-time {
  font-size: 0.76rem;
  color: var(--color-faint);
}
.cn-card-actions,
.tpl-card-actions {
  display: flex;
  align-items: center;
  gap: 0.5rem;
}

/* Custom-node editor — read-only type display + empty-params hint */
.cn-type-readonly {
  display: flex;
  align-items: center;
  gap: 0.6rem;
}
.cn-type-hint {
  font-size: 0.78rem;
  color: var(--color-faint);
}
.cn-rows-empty {
  margin: 0;
  font-size: 0.82rem;
  color: var(--color-faint);
  font-style: italic;
}

/* Template detail modal — 只读阶段/任务预览 + 无权限时的只读输入框 */
.input:disabled { opacity: 0.6; cursor: not-allowed; }
.td-stage-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}
.td-stage {
  border: 1px solid var(--color-border);
  border-radius: 11px;
  padding: 0.6rem 0.75rem;
  background: var(--color-inset);
}
.td-stage-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 0.4rem;
}
.td-stage-name { font-size: 0.86rem; font-weight: 600; color: var(--color-text); }
.td-stage-kind,
.td-stage-flag {
  font-size: 0.7rem;
  font-weight: 560;
  padding: 0.12rem 0.45rem;
  border-radius: 999px;
  background: var(--color-card-2);
  border: 1px solid var(--color-border);
  color: var(--color-dim);
}
.td-job-list {
  list-style: none;
  margin: 0.45rem 0 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
}
.td-job { display: flex; align-items: center; gap: 0.5rem; font-size: 0.8rem; color: var(--color-dim); }
.td-job-name { color: var(--color-text); }
.td-job-type { font-size: 0.72rem; color: var(--color-faint); }
.td-hint { margin: 0.6rem 0 0; font-size: 0.8rem; color: var(--color-faint); line-height: 1.5; }

.vg-var-list {
  list-style: none;
  margin: 0;
  padding: 0.6rem 0 0;
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  border-top: 1px solid var(--color-border);
}
.vg-var {
  display: flex;
  align-items: center;
  gap: 0.6rem;
  font-size: 0.82rem;
}
.vg-var-key {
  font-family: var(--font-mono, ui-monospace, monospace);
  color: var(--color-text);
  background: var(--color-inset);
  padding: 0.1rem 0.4rem;
  border-radius: 6px;
}
.vg-var-value {
  color: var(--color-dim);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vg-var-secret {
  color: var(--color-amber);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.78rem;
}
.vg-var--more {
  color: var(--color-faint);
  font-style: italic;
}

.tpl-card-foot,
.vg-card-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  margin-top: auto;
  padding-top: 0.4rem;
}
.tpl-time {
  font-size: 0.76rem;
  color: var(--color-faint);
}

/* Buttons */
.btn-primary {
  padding: 0.55rem 1.1rem;
  background: var(--color-primary);
  color: oklch(100% 0 0);
  border: none;
  border-radius: 10px;
  font-weight: 600;
  font-size: 0.9rem;
  cursor: pointer;
  transition: background var(--duration-fast, 150ms), transform var(--duration-fast, 150ms);
}
.btn-primary:hover:not(:disabled) { background: var(--color-primary-press); transform: translateY(-1px); }
.btn-primary:focus-visible { outline: 2px solid var(--color-primary); outline-offset: 2px; }
.btn-primary:disabled { opacity: 0.55; cursor: not-allowed; }

.btn-secondary {
  padding: 0.55rem 1.1rem;
  background: var(--color-card-2);
  color: var(--color-text);
  border: 1px solid var(--color-border-strong);
  border-radius: 10px;
  font-weight: 560;
  font-size: 0.9rem;
  cursor: pointer;
  transition: border-color var(--duration-fast, 150ms), background var(--duration-fast, 150ms);
}
.btn-secondary:hover:not(:disabled) { border-color: var(--color-primary); }
.btn-secondary:focus-visible { outline: 2px solid var(--color-primary); outline-offset: 2px; }
.btn-secondary:disabled { opacity: 0.55; cursor: not-allowed; }
.btn-sm { padding: 0.4rem 0.85rem; font-size: 0.84rem; }

.link-danger {
  border: none;
  background: none;
  color: var(--color-red);
  font-size: 0.82rem;
  font-weight: 560;
  cursor: pointer;
  padding: 0.2rem 0.3rem;
  border-radius: 6px;
}
.link-danger:hover { background: var(--color-red-soft); }
.link-danger:focus-visible { outline: 2px solid var(--color-red); outline-offset: 1px; }

.link-add {
  border: none;
  background: none;
  color: var(--color-primary);
  font-size: 0.82rem;
  font-weight: 580;
  cursor: pointer;
}
.link-add:hover { text-decoration: underline; }

/* Banner */
.banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  padding: 0.75rem 1rem;
  border-radius: 10px;
  font-size: 0.88rem;
  margin-bottom: 1rem;
}
.banner--error {
  color: var(--color-red);
  background: var(--color-red-soft);
  border: 1px solid var(--color-red-line);
}
.banner-retry {
  border: none;
  background: none;
  color: var(--color-red);
  font-weight: 600;
  cursor: pointer;
}

/* Empty state */
.empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 0.5rem;
  padding: 3.5rem 1rem;
}
.empty-icon {
  font-size: 2rem;
  color: var(--color-faint);
  opacity: 0.6;
}
.empty-label { margin: 0.3rem 0 0; font-size: 1.1rem; font-weight: 600; color: var(--color-text); }
.empty-hint { margin: 0; max-width: 30rem; color: var(--color-dim); font-size: 0.88rem; line-height: 1.55; }
.empty-state .btn-primary { margin-top: 0.8rem; }

/* Skeleton */
.skeleton-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
  gap: 1rem;
}
.skeleton-card {
  height: 150px;
  border-radius: 16px;
  background: linear-gradient(100deg, var(--color-card) 30%, var(--color-card-2) 50%, var(--color-card) 70%);
  background-size: 200% 100%;
  animation: shimmer 1.4s ease-in-out infinite;
}
@keyframes shimmer {
  0% { background-position: 200% 0; }
  100% { background-position: -200% 0; }
}

/* Modal */
.modal-scrim {
  position: fixed;
  inset: 0;
  background: oklch(0% 0 0 / 0.55);
  display: grid;
  place-items: center;
  padding: 1rem;
  z-index: 50;
}
.modal {
  width: min(620px, 100%);
  max-height: 88vh;
  overflow-y: auto;
  background: var(--color-card);
  border: 1px solid var(--color-border-strong);
  border-radius: 18px;
  box-shadow: var(--shadow-modal);
  padding: 1.5rem;
}
.modal-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 1rem;
}
.modal-title { margin: 0; font-size: 1.2rem; font-weight: 640; color: var(--color-text); }
.modal-close {
  border: none;
  background: none;
  color: var(--color-dim);
  font-size: 1rem;
  cursor: pointer;
  width: 2rem;
  height: 2rem;
  border-radius: 8px;
}
.modal-close:hover { background: var(--color-inset); color: var(--color-text); }
.modal-foot {
  display: flex;
  justify-content: flex-end;
  gap: 0.6rem;
  margin-top: 1.25rem;
}

/* Fields */
.field { margin-bottom: 1rem; }
.field-label-row { display: flex; align-items: center; justify-content: space-between; margin-bottom: 0.4rem; }
.field-label { display: block; margin-bottom: 0.4rem; font-size: 0.84rem; font-weight: 560; color: var(--color-dim); }
.input {
  width: 100%;
  padding: 0.55rem 0.75rem;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: 9px;
  color: var(--color-text);
  font-size: 0.9rem;
  transition: border-color var(--duration-fast, 150ms);
}
.input:focus { outline: none; border-color: var(--color-primary); }
.field-hint-inline { font-weight: 400; color: var(--color-faint); }
.field-hint {
  display: block;
  margin-top: 0.35rem;
  font-size: 0.78rem;
  color: var(--color-faint);
  line-height: 1.45;
}

/* 分组多选:与设置页的归组弹窗同一形态 */
.group-picker {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 6px;
  border: 1px solid var(--color-border);
  border-radius: 9px;
  background: var(--color-inset);
  max-height: 220px;
  overflow-y: auto;
}
.group-picker--locked { opacity: 0.75; }
.group-picker__item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 6px;
  border-radius: 7px;
  font-size: 0.86rem;
  cursor: pointer;
}
.group-picker__item:hover { background: color-mix(in oklch, var(--color-text) 5%, transparent); }
.group-picker__item input:disabled { cursor: not-allowed; }
.group-picker__name { color: var(--color-text); }
.group-picker__vis { font-size: 0.78rem; color: var(--color-faint); }
.group-picker__note { margin-left: auto; font-size: 0.78rem; color: var(--color-faint); }
.group-picker__hint {
  margin: 4px 6px 2px;
  font-size: 0.78rem;
  color: var(--color-faint);
  line-height: 1.45;
}

.var-rows { display: flex; flex-direction: column; gap: 0.5rem; }
.var-row { display: flex; align-items: center; gap: 0.5rem; }
.var-tools { display: flex; align-items: center; gap: 0.9rem; }

/* 变量文本导入:粘贴框 + 选文件 + 识别结果 */
.var-import {
  display: flex;
  flex-direction: column;
  gap: 0.45rem;
  margin-bottom: 0.6rem;
  padding: 0.65rem;
  border: 1px solid var(--color-border);
  border-radius: 10px;
  background: var(--color-card-2);
}
.var-import__text {
  min-height: 6.5rem;
  resize: vertical;
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 0.82rem;
  line-height: 1.5;
}
.var-import__bar { display: flex; align-items: center; flex-wrap: wrap; gap: 0.6rem; }
.var-import__file { cursor: pointer; }
.var-import__file-name,
.var-import__preview {
  font-size: 0.78rem;
  color: var(--color-faint);
}
.var-import__file-name {
  max-width: 14rem;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.var-import__preview { margin-left: auto; }
.var-import__error { font-size: 0.8rem; color: var(--color-red); line-height: 1.45; }
.input--key { flex: 0 0 32%; font-family: var(--font-mono, ui-monospace, monospace); }
.input--val,
.input--cred { flex: 1 1 auto; }
.var-secret-toggle {
  flex-shrink: 0;
  width: 2.2rem;
  height: 2.2rem;
  border: 1px solid var(--color-border);
  background: var(--color-inset);
  border-radius: 9px;
  cursor: pointer;
  font-size: 0.95rem;
}
.var-secret-toggle--on { border-color: var(--color-amber-line); background: var(--color-amber-soft); }
.var-remove {
  flex-shrink: 0;
  width: 2.2rem;
  height: 2.2rem;
  border: 1px solid var(--color-border);
  background: transparent;
  border-radius: 9px;
  color: var(--color-faint);
  cursor: pointer;
}
.var-remove:hover { color: var(--color-red); border-color: var(--color-red-line); }
</style>
