<script setup lang="ts">
import { ref, computed, onMounted, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { listRuns, triggerManual, listRunHosts, type RunListItem, type RunStatus, type RunDetail, type RunHost, type ListRunsParams, type TriggerManualInput } from '../api/runs'
import RunParamsEditor from '../components/RunParamsEditor.vue'
import TypedRunParams from '../components/TypedRunParams.vue'
import { getParameters, validateParamValues, type ParamDef } from '../api/parameters'
import { listProjects, type Project } from '../api/projects'
import { listRefs } from '../api/refs'
import { listGroups, type Group } from '../api/groups'
import { listServices, type Service } from '../api/services'
import { HttpError } from '../api/http'
import ProjectPicker from '../components/projects/ProjectPicker.vue'
import RefPicker from '../components/projects/RefPicker.vue'
import AppSelect from '../components/ui/AppSelect.vue'
import { GROUP_ALL, groupOptions } from '../lib/groupFilter'
import { SERVICE_ALL, SERVICE_NONE, serviceOptions } from '../lib/serviceFilter'
import { resolveProjectFilter, withProjectFilter } from '../lib/runProjectFilter'

const { t } = useI18n()

// ─── router ───────────────────────────────────────────────────────────────────

const router = useRouter()
const route = useRoute()

function goToDetail(id: string): void {
  void router.push({ name: 'run-detail', params: { id } })
}

// ─── load state ──────────────────────────────────────────────────────────────

type LoadState = 'idle' | 'loading' | 'error'

const loadState = ref<LoadState>('idle')
const loadError = ref('')
const runs = ref<RunListItem[]>([])
const totalRuns = ref(0)

// ─── filters ─────────────────────────────────────────────────────────────────

const statusFilter = ref<RunStatus | 'all'>('all')

// 项目清单:筛选下拉的候选,同时也是手动触发弹窗的目标项目候选 —— 一份数据两处用。
const projects        = ref<Project[]>([])
const projectsLoading = ref(false)

// 分组下拉只是把「项目下拉里能挑哪些」收窄一下:列表仍按后端给的项目可见范围出,
// 也不写进地址栏 —— 组筛换了不该让 URL 变,那会让「收藏/回退」回到一份临时口径。
const groups       = ref<Group[]>([])
const groupsLoaded = ref(false)
const groupFilter  = ref<string>(GROUP_ALL)

// 归属服务筛选:与分组正交的第二个维度,由服务端按「项目的 service_id」筛 ——
// 运行列表是分页取回的,本地筛只能筛到这一屏,那不算筛选。
const services      = ref<Service[]>([])
const serviceFilter = ref<string>(SERVICE_ALL)

const SERVICE_OPTIONS = computed(() =>
  serviceOptions(services.value, {
    all: t('services.filterAll'),
    unassigned: t('services.unassigned'),
  }),
)

const groupLabels = computed(() => ({
  all: t('groups.filterAll'),
  ungrouped: t('groups.ungrouped'),
  missing: t('groups.groupMissing'),
  public: t('groups.visibilityPublic'),
  private: t('groups.visibilityPrivate'),
}))
const GROUP_OPTIONS = computed(() => groupOptions(groups.value, groupLabels.value))

/** 项目下拉行尾的组名。「未归组」那档也要有名字,否则那一行看着像缺了字段。 */
const groupNames = computed<Record<string, string>>(() => {
  const out: Record<string, string> = { '': groupLabels.value.ungrouped }
  for (const g of groups.value) out[g.id] = g.name
  return out
})

const STATUS_FILTER_OPTIONS: Array<RunStatus | 'all'> = [
  'all',
  'running',
  'success',
  'failed',
  'partial_failed',
  'rolled_back',
  'queued',
]

// 筛选标签:'all' 用本页 key;其余复用全局 runStatus.* 状态文案。
function filterLabel(value: RunStatus | 'all'): string {
  return value === 'all' ? t('runs.filterAll') : t(`runStatus.${value}`)
}

// 项目筛选走地址栏(?projectId=),和「环境」「预览环境」「DORA」三页同一套写法:
// 状态放在 URL 里,刷新/收藏/回退都还能回到同一份筛选,项目卡片上的「运行记录」按钮
// 也只是往这个 query 里塞一个 id —— 不必为它另造一套页内状态。
const projectId = computed<string>(() => resolveProjectFilter(route.query.projectId))

function setProject(id: string): void {
  void router.replace({ query: withProjectFilter(route.query as Record<string, string>, id) })
}

// ─── data loading ─────────────────────────────────────────────────────────────

// 一次取满后端上界(100):这页没有分页控件,只拿默认 20 条却把「共 M 条」写在头里,
// 等于告诉用户屏上这一屏就是全部。取满后文案才敢照实说「最新 N 条 / 共 M 条」。
const RUNS_PAGE_SIZE = 100

async function loadRuns(): Promise<void> {
  loadState.value = 'loading'
  loadError.value = ''
  try {
    const params: ListRunsParams = { pageSize: RUNS_PAGE_SIZE }
    if (statusFilter.value !== 'all') params.status = statusFilter.value
    if (projectId.value) params.projectId = projectId.value
    if (serviceFilter.value !== SERVICE_ALL) {
      if (serviceFilter.value === SERVICE_NONE) params.serviceUnassigned = true
      else params.serviceId = serviceFilter.value
    }
    const res = await listRuns(params)
    runs.value = res.items
    totalRuns.value = res.total
    loadState.value = 'idle'
  } catch (err) {
    if (err instanceof HttpError) {
      loadError.value = err.status === 0
        ? t('runs.errNoServer')
        : (err.apiError?.message ?? t('runs.errLoadFailedCode', { n: err.status }))
    } else {
      loadError.value = t('runs.errLoadFailedRetry')
    }
    loadState.value = 'error'
  }
}

onMounted(() => {
  void loadRuns()
  // 下拉候选和触发弹窗用的是同一份清单:一次 GET,两处都有得选。
  void loadProjects()
  void loadGroups()
  void loadServices()
})

function onFilterChange(): void {
  void loadRuns()
}

// 地址栏改了(卡片上的「运行记录」按钮、下拉换项目、浏览器前进后退)都从这一条路重载。
watch(projectId, () => { void loadRuns() })

/** 空态那颗「清除筛选」:筛选条件一起归位,别让清除完还剩着条件。 */
function clearFilters(): void {
  statusFilter.value = 'all'
  serviceFilter.value = SERVICE_ALL
  if (projectId.value) setProject('')
  else void loadRuns()
}

// ─── manual trigger modal ─────────────────────────────────────────────────────

const triggerModalOpen    = ref(false)
const triggerForm         = ref({ projectId: '', branch: '', commit: '', tag: '', serverId: '' })
const triggerParams       = ref<Record<string, string>>({})
const triggerDefs         = ref<ParamDef[]>([])
const triggerBranches     = ref<string[]>([])
const triggerTags         = ref<string[]>([])
// 手动触发可选主机:该项目流水线部署节点配置过且可见的机器(空 → 不渲染该项)。
const triggerHosts        = ref<RunHost[]>([])
const triggerBranchError  = ref('')
const triggerProjectError = ref('')
const triggerBanner       = ref('')
const triggerSubmitting   = ref(false)

const triggerHostOptions = computed(() => [
  { value: '', label: t('runs.fieldHostNone') },
  ...triggerHosts.value.map((h) => ({ value: h.id, label: h.name })),
])

const selectedProject = computed<Project | undefined>(() =>
  projects.value.find((p) => p.id === triggerForm.value.projectId),
)

async function loadProjects(): Promise<void> {
  if (projects.value.length > 0) return
  projectsLoading.value = true
  try {
    projects.value = await listProjects()
  } catch {
    // 筛不了也别挡页:下拉只剩「全部项目」,列表照旧出。
  } finally {
    projectsLoading.value = false
  }
}

// 分组名单取不到时整个控件不出现:没有名单就没法收窄候选,硬摆一个只有「全部分组」的下拉是摆设。
async function loadGroups(): Promise<void> {
  try {
    groups.value = await listGroups()
    groupsLoaded.value = true
  } catch {
    // 列表照旧出,项目下拉退回「不分分组,全给」。
  }
}

// 没有服务时整个控件不出现:只有「全部 / 未归属」的下拉是摆设。
async function loadServices(): Promise<void> {
  try {
    services.value = await listServices()
  } catch {
    // 列表照旧出,服务筛选隐藏。
  }
}

function openTriggerModal(): void {
  triggerForm.value        = { projectId: '', branch: '', commit: '', tag: '', serverId: '' }
  triggerParams.value       = {}
  triggerDefs.value         = []
  triggerBranches.value     = []
  triggerTags.value         = []
  triggerHosts.value        = []
  triggerBranchError.value  = ''
  triggerProjectError.value = ''
  triggerBanner.value       = ''
  triggerSubmitting.value   = false
  triggerModalOpen.value    = true
  void loadProjects()
}

function closeTriggerModal(): void {
  if (triggerSubmitting.value) return
  triggerModalOpen.value = false
}

function onProjectSelect(): void {
  triggerProjectError.value = ''
  // 切项目 → 主机候选重拉并清空已选(候选只属于当前项目)。
  triggerForm.value.serverId = ''
  triggerHosts.value = []
  triggerForm.value.branch = ''
  triggerForm.value.commit = ''
  triggerForm.value.tag = ''
  triggerBranches.value = []
  triggerTags.value = []
  triggerBranchError.value = ''
  const proj = selectedProject.value
  if (proj) triggerForm.value.branch = proj.defaultBranch || ''
  // 切项目 → 重载类型化参数定义(P0);清空已填值。失败静默回退自由 KV。
  triggerParams.value = {}
  triggerDefs.value = []
  const pid = triggerForm.value.projectId
  if (pid) {
    if (selectedProject.value?.repoUrl) {
      void listRefs(pid)
        .then((refs) => {
          if (triggerForm.value.projectId !== pid) return
          triggerBranches.value = refs.branches.map((r) => r.name)
          triggerTags.value = refs.tags.map((r) => r.name)
        })
        .catch(() => {})
    }
    void getParameters(pid)
      .then((defs) => {
        if (triggerForm.value.projectId === pid) triggerDefs.value = defs
      })
      .catch(() => {})
    void listRunHosts(pid)
      .then((res) => {
        if (triggerForm.value.projectId === pid) triggerHosts.value = res.hosts
      })
      .catch(() => {})
  }
}

function onTriggerTagInput(): void {
  triggerForm.value.commit = ''
}

async function handleTriggerSubmit(): Promise<void> {
  triggerBranchError.value  = ''
  triggerProjectError.value = ''
  triggerBanner.value       = ''

  let ok = true
  if (!triggerForm.value.projectId) {
    triggerProjectError.value = t('runs.errSelectProject')
    ok = false
  }
  const branch = triggerForm.value.branch.trim()
  if (!branch) {
    triggerBranchError.value = t('runs.errEnterBranch')
    ok = false
  }
  if (!ok) return

  if (triggerDefs.value.length) {
    const verr = validateParamValues(triggerDefs.value, triggerParams.value)
    if (verr) {
      triggerBanner.value = verr
      return
    }
  }

  triggerSubmitting.value = true
  try {
    const input: TriggerManualInput = { branch }
    const tag = triggerForm.value.tag.trim()
    if (tag) {
      input.tag = tag
    } else {
      const commit = triggerForm.value.commit.trim()
      if (commit) input.commit = commit
    }
    if (triggerForm.value.serverId) input.serverId = triggerForm.value.serverId
    if (Object.keys(triggerParams.value).length) input.params = triggerParams.value

    const run: RunDetail = await triggerManual(triggerForm.value.projectId, input)
    triggerModalOpen.value = false
    void router.push(`/runs/${run.id}`)
  } catch (err) {
    if (err instanceof HttpError) {
      if (err.status === 0) {
        triggerBanner.value = t('runs.errNoServerDot')
      } else if (err.status === 404) {
        triggerBanner.value = t('runs.errProjectNotFound')
      } else {
        triggerBanner.value = err.apiError?.message ?? t('runs.errTriggerFailedCode', { n: err.status })
      }
    } else {
      triggerBanner.value = t('runs.errTriggerFailedRetry')
    }
  } finally {
    triggerSubmitting.value = false
  }
}

// ─── group runs by date ───────────────────────────────────────────────────────

interface RunGroup {
  label: string
  items: RunListItem[]
}

const groupedRuns = computed<RunGroup[]>(() => {
  const groups: Map<string, RunListItem[]> = new Map()
  for (const run of runs.value) {
    const d = new Date(run.createdAt)
    const label = formatDateGroup(d)
    if (!groups.has(label)) groups.set(label, [])
    groups.get(label)!.push(run)
  }
  return Array.from(groups.entries()).map(([label, items]) => ({ label, items }))
})

function formatDateGroup(d: Date): string {
  const today = new Date()
  const yesterday = new Date(today)
  yesterday.setDate(today.getDate() - 1)

  const sameDay = (a: Date, b: Date): boolean =>
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()

  if (sameDay(d, today)) return t('runs.today')
  if (sameDay(d, yesterday)) return t('runs.yesterday')

  return d.toLocaleDateString('zh-CN', { year: 'numeric', month: 'long', day: 'numeric' })
}

// ─── Status pill config (fixed six-word set) ──────────────────────────────────

interface StatusConfig {
  dot: string
  bg: string
  border: string
  text: string
  pulse: boolean
}

// 文案统一走全局 runStatus.*;此处只配语义色调与脉冲。
const STATUS_CONFIG: Record<RunStatus, StatusConfig> = {
  queued:        { dot: 'var(--color-faint)',  bg: 'var(--color-card-2)',     border: 'var(--color-border-strong)', text: 'var(--color-dim)',   pulse: false },
  running:       { dot: 'var(--color-amber)',  bg: 'var(--color-amber-soft)', border: 'transparent',               text: 'var(--color-amber)', pulse: true  },
  waiting_approval:{ dot: 'var(--color-amber)', bg: 'var(--color-amber-soft)', border: 'var(--color-amber-line)',   text: 'var(--color-amber)', pulse: true  },
  success:       { dot: 'var(--color-green)',  bg: 'var(--color-green-soft)', border: 'transparent',               text: 'var(--color-green)', pulse: false },
  failed:        { dot: 'var(--color-red)',    bg: 'var(--color-red-soft)',   border: 'var(--color-red-line)',     text: 'var(--color-red)',   pulse: false },
  partial_failed:{ dot: 'var(--color-red)',    bg: 'var(--color-red-soft)',   border: 'var(--color-red-line)',     text: 'var(--color-red)',   pulse: false },
  rolled_back:   { dot: 'var(--color-amber)',  bg: 'var(--color-amber-soft)', border: 'var(--color-amber-line)',   text: 'var(--color-amber)', pulse: false },
}

// ─── helpers ──────────────────────────────────────────────────────────────────

function shortId(id: string): string {
  return id.slice(0, 8)
}

function shortCommit(commit: string): string {
  return commit.length > 7 ? commit.slice(0, 7) : commit
}

function formatDuration(ms: number | null): string {
  if (ms === null) return '—'
  if (ms < 1000) return `${ms}ms`
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  const rem = s % 60
  return rem > 0 ? `${m}m ${rem}s` : `${m}m`
}

function formatTime(iso: string): string {
  const d = new Date(iso)
  return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

function triggerTypeLabel(type: 'webhook' | 'manual' | 'mcp'): string {
  if (type === 'webhook') return 'Webhook'
  if (type === 'mcp') return 'MCP'
  return t('runs.triggerManual')
}

function isFailedStatus(status: RunStatus): boolean {
  return status === 'failed' || status === 'partial_failed'
}
</script>

<template>
  <div class="runs-root">
    <!-- ─── Page header ─────────────────────────────────────────────────── -->
    <header class="page-header">
      <div class="page-header-text">
        <h1 class="page-title">{{ t('runs.title') }}</h1>
        <p class="page-sub">{{ t('runs.subtitle') }}</p>
      </div>
      <button
        class="btn-run"
        :disabled="loadState === 'loading'"
        @click="openTriggerModal"
      >
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <polygon points="5 3 19 12 5 21 5 3" fill="currentColor"/>
        </svg>
        {{ t('runs.manualTrigger') }}
      </button>
    </header>

    <!-- ─── Error banner ────────────────────────────────────────────────── -->
    <div
      v-if="loadState === 'error'"
      class="banner banner--error"
      role="alert"
    >
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
        <circle cx="12" cy="12" r="9"/><path d="M12 8v4M12 16h.01"/>
      </svg>
      <span>{{ loadError }}</span>
      <button class="banner-retry" @click="loadRuns">↻ {{ t('runs.retry') }}</button>
    </div>

    <!-- ─── Filter bar ───────────────────────────────────────────────────── -->
    <div class="filters-row">
      <div class="filter-bar" role="group" :aria-label="t('runs.filterAriaLabel')">
        <button
          v-for="opt in STATUS_FILTER_OPTIONS"
          :key="opt"
          type="button"
          class="filter-tab"
          :class="{ 'filter-tab--active': statusFilter === opt }"
          @click="statusFilter = opt; onFilterChange()"
        >{{ filterLabel(opt) }}</button>
      </div>

      <!-- 项目筛选:从项目卡片上的「运行记录」按钮带参进来,也能在这里打字找项目或换项目 -->
      <div class="project-filter">
        <!-- 分组下拉只收窄下面的项目候选,不改列表、不进地址栏(见 groupFilter)。 -->
        <div v-if="groupsLoaded" class="select-wrap project-filter-select">
          <select
            v-model="groupFilter"
            class="field-select"
            :aria-label="t('groups.filterAria')"
          >
            <option v-for="opt in GROUP_OPTIONS" :key="opt.value" :value="opt.value">
              {{ opt.label }}
            </option>
          </select>
          <svg class="select-arrow" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
            <path d="M6 9l6 6 6-6"/>
          </svg>
        </div>
        <span class="project-filter-label">{{ t('runs.projectFilterLabel') }}</span>
        <div class="project-filter-select">
          <ProjectPicker
            input-id="runs-project"
            :model-value="projectId"
            :projects="projects"
            :group-filter="groupFilter"
            :group-names="groupNames"
            :loading="projectsLoading"
            :placeholder="t('runs.projectSearchPlaceholder')"
            :ariaLabel="t('runs.projectFilterAriaLabel')"
            :all-label="t('runs.projectFilterAll')"
            :loading-label="t('runs.loadingProjects')"
            :empty-label="t('runs.projectSearchEmpty')"
            @update:model-value="setProject"
          />
        </div>
        <button
          v-if="projectId"
          type="button"
          class="project-filter-clear"
          @click="setProject('')"
        >{{ t('runs.projectFilterClear') }}</button>
      </div>

      <!-- 归属服务筛选:服务端筛(列表分页取回,本地筛只能筛到一屏) -->
      <div v-if="services.length" class="service-filter">
        <span class="project-filter-label">{{ t('services.filterLabel') }}</span>
        <div class="select-wrap project-filter-select">
          <select
            v-model="serviceFilter"
            class="field-select"
            :aria-label="t('services.filterAria')"
            @change="onFilterChange"
          >
            <option v-for="opt in SERVICE_OPTIONS" :key="opt.value" :value="opt.value">
              {{ opt.label }}
            </option>
          </select>
          <svg class="select-arrow" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
            <path d="M6 9l6 6 6-6"/>
          </svg>
        </div>
      </div>
    </div>

    <!-- ─── Loading skeleton ─────────────────────────────────────────────── -->
    <template v-if="loadState === 'loading'">
      <div class="table-wrap" aria-busy="true" :aria-label="t('runs.loading')">
        <div class="skel-group-label skel" />
        <div
          v-for="i in 5"
          :key="i"
          class="skel-row"
          aria-hidden="true"
        >
          <div class="skel skel--pill" />
          <div class="skel skel--name" />
          <div class="skel skel--branch" />
          <div class="skel skel--trigger" />
          <div class="skel skel--dur" />
          <div class="skel skel--time" />
        </div>
        <div class="skel-group-label skel" style="margin-top: 20px;" />
        <div
          v-for="i in 3"
          :key="`b${i}`"
          class="skel-row"
          aria-hidden="true"
        >
          <div class="skel skel--pill" />
          <div class="skel skel--name" />
          <div class="skel skel--branch" />
          <div class="skel skel--trigger" />
          <div class="skel skel--dur" />
          <div class="skel skel--time" />
        </div>
      </div>
    </template>

    <!-- ─── Empty state ──────────────────────────────────────────────────── -->
    <template v-else-if="loadState === 'idle' && runs.length === 0">
      <div class="empty-state" role="status">
        <div class="empty-icon" aria-hidden="true">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6">
            <circle cx="12" cy="12" r="3"/>
            <path d="M12 3v3m0 12v3M3 12h3m12 0h3M5.64 5.64l2.12 2.12m8.48 8.48 2.12 2.12M5.64 18.36l2.12-2.12m8.48-8.48 2.12-2.12"/>
          </svg>
        </div>
        <p class="empty-label">{{ t('runs.empty') }}</p>
        <p class="empty-hint">
          <template v-if="statusFilter !== 'all' || projectId || serviceFilter !== SERVICE_ALL">{{ t('runs.emptyFiltered') }}</template>
          <template v-else>{{ t('runs.emptyHint') }}</template>
        </p>
        <button
          v-if="statusFilter !== 'all' || projectId || serviceFilter !== SERVICE_ALL"
          class="btn-secondary"
          @click="clearFilters"
        >{{ t('runs.clearFilter') }}</button>
      </div>
    </template>

    <!-- ─── Runs table (grouped by date) ────────────────────────────────── -->
    <template v-else-if="loadState === 'idle'">
      <p class="result-count" aria-live="polite">
        {{ t('runs.resultCount', { n: totalRuns }) }}
      </p>

      <div class="table-wrap">
        <!-- Table header -->
        <div class="table-head" role="row" :aria-label="t('runs.tableHeaderAria')">
          <span class="th">{{ t('runs.colStatus') }}</span>
          <span class="th">{{ t('runs.colProject') }}</span>
          <span class="th">{{ t('runs.colBranchCommit') }}</span>
          <span class="th">{{ t('runs.colTrigger') }}</span>
          <span class="th">{{ t('runs.colDuration') }}</span>
          <span class="th">{{ t('runs.colTime') }}</span>
          <span class="th th--action" />
        </div>

        <!-- Date groups -->
        <template v-for="group in groupedRuns" :key="group.label">
          <!-- Group header -->
          <div class="group-label" role="rowgroup">
            <span class="group-label-text">{{ group.label }}</span>
            <span class="group-label-count">{{ t('runs.groupCount', { n: group.items.length }) }}</span>
          </div>

          <!-- Run rows -->
          <div
            v-for="run in group.items"
            :key="run.id"
            class="run-row"
            :class="{
              'run-row--failed': isFailedStatus(run.status),
              'run-row--running': run.status === 'running',
            }"
            role="row"
            tabindex="0"
            :aria-label="t('runs.rowAria', { id: shortId(run.id), status: t(`runStatus.${run.status}`) })"
            @click="goToDetail(run.id)"
            @keydown.enter="goToDetail(run.id)"
            @keydown.space.prevent="goToDetail(run.id)"
          >
            <!-- Status pill -->
            <div class="col-status">
              <span
                class="status-pill"
                :style="{
                  background: STATUS_CONFIG[run.status].bg,
                  border: `1px solid ${STATUS_CONFIG[run.status].border}`,
                  color: STATUS_CONFIG[run.status].text,
                }"
                :aria-label="t('runs.statusAria', { status: t(`runStatus.${run.status}`) })"
              >
                <span
                  class="status-dot"
                  :class="{ 'status-dot--pulse': STATUS_CONFIG[run.status].pulse }"
                  :style="{ background: STATUS_CONFIG[run.status].dot }"
                  aria-hidden="true"
                />
                {{ t(`runStatus.${run.status}`) }}
              </span>
            </div>

            <!-- Project name + run ID -->
            <div class="col-project">
              <span class="project-name">{{ run.projectName }}</span>
              <span class="run-id mono">#{{ shortId(run.id) }}</span>
            </div>

            <!-- Branch + commit -->
            <div class="col-branch">
              <span class="branch-tag mono">{{ run.trigger.branch }}</span>
              <span class="commit-hash mono">{{ shortCommit(run.trigger.commit) }}</span>
            </div>

            <!-- Trigger type + actor(+ 手动触发选定的主机) -->
            <div class="col-trigger">
              <span class="trigger-badge">{{ triggerTypeLabel(run.trigger.type) }}</span>
              <span class="trigger-actor" :title="run.trigger.serverName || undefined">
                {{ run.trigger.actor }}<template v-if="run.trigger.serverName"><span class="trigger-host mono"> · {{ run.trigger.serverName }}</span></template>
              </span>
            </div>

            <!-- Duration -->
            <div class="col-dur">
              <span class="dur-value mono">{{ formatDuration(run.durationMs) }}</span>
            </div>

            <!-- Time -->
            <div class="col-time">
              <span class="time-value">{{ formatTime(run.createdAt) }}</span>
            </div>

            <!-- Failed row: diagnosis shortcut -->
            <div class="col-action">
              <span
                v-if="isFailedStatus(run.status)"
                class="diag-link"
                aria-hidden="true"
              >{{ t('runs.viewDiagnosis') }} →</span>
            </div>

            <!-- Running row: mini pulse bar -->
            <div
              v-if="run.status === 'running'"
              class="run-row-progress"
              aria-hidden="true"
            />
          </div>
        </template>
      </div>

      <!-- 这页没有翻页控件:一次取 100 条,取满了就照实说「还有更早的没显示」。 -->
      <div class="pagination-placeholder" :aria-label="t('runs.paginationAria')">
        <span v-if="runs.length < totalRuns" class="pagination-hint">
          {{ t('runs.paginationHint', { n: runs.length, total: totalRuns }) }}
        </span>
        <span v-else class="pagination-hint">{{ t('runs.paginationAll', { total: totalRuns }) }}</span>
      </div>
    </template>
  </div>

  <!-- ═══════════════════════════════════════════════════════════════════════
       Manual trigger modal
  ════════════════════════════════════════════════════════════════════════ -->
  <Teleport to="body">
    <div
      v-if="triggerModalOpen"
      class="modal-scrim"
      role="dialog"
      :aria-label="t('runs.modalAria')"
      aria-modal="true"
      @keydown.esc="closeTriggerModal"
      v-backdrop-close="closeTriggerModal"
    >
      <div class="modal modal--sm">
        <!-- Header -->
        <div class="modal-head">
          <div class="modal-icon" aria-hidden="true">
            <svg width="17" height="17" viewBox="0 0 24 24" fill="none" aria-hidden="true">
              <polygon points="5 3 19 12 5 21 5 3" fill="currentColor"/>
            </svg>
          </div>
          <div>
            <h3 class="modal-title">{{ t('runs.modalTitle') }}</h3>
            <p class="modal-sub">{{ t('runs.modalSub') }}</p>
          </div>
          <button
            class="modal-close"
            :aria-label="t('runs.closeDialog')"
            :disabled="triggerSubmitting"
            @click="closeTriggerModal"
          >
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
              <path d="M18 6 6 18M6 6l12 12"/>
            </svg>
          </button>
        </div>

        <!-- Error banner -->
        <div
          v-if="triggerBanner"
          class="banner banner--error modal-banner"
          role="alert"
        >
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
            <circle cx="12" cy="12" r="9"/><path d="M12 8v4M12 16h.01"/>
          </svg>
          {{ triggerBanner }}
        </div>

        <form
          class="modal-form"
          novalidate
          @submit.prevent="handleTriggerSubmit"
        >
          <!-- Project dropdown -->
          <div class="field">
            <label class="field-label" for="trigger-project">{{ t('runs.fieldProject') }}</label>
            <div class="select-wrap">
              <select
                id="trigger-project"
                v-model="triggerForm.projectId"
                class="field-select"
                :class="{ 'field-input--error': triggerProjectError }"
                :disabled="triggerSubmitting || projectsLoading"
                :aria-invalid="triggerProjectError ? 'true' : undefined"
                :aria-describedby="triggerProjectError ? 'trigger-proj-err' : undefined"
                @change="onProjectSelect"
              >
                <option value="" disabled>
                  {{ projectsLoading ? t('runs.loadingProjects') : t('runs.selectProject') }}
                </option>
                <option
                  v-for="proj in projects"
                  :key="proj.id"
                  :value="proj.id"
                >{{ proj.name }}</option>
              </select>
              <svg class="select-arrow" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" aria-hidden="true">
                <path d="M6 9l6 6 6-6"/>
              </svg>
            </div>
            <span
              v-if="triggerProjectError"
              id="trigger-proj-err"
              class="field-error"
              role="alert"
            >{{ triggerProjectError }}</span>
          </div>

          <!-- Branch -->
          <div class="field">
            <label class="field-label" for="trigger-branch">
              {{ t('runs.fieldBranch') }}
              <span class="field-hint-inline">{{ t('runs.fieldBranchHint') }}</span>
            </label>
            <RefPicker
              input-id="trigger-branch"
              v-model="triggerForm.branch"
              :branches="triggerBranches"
              :tags="[]"
              :disabled="triggerSubmitting"
              :has-error="!!triggerBranchError"
              :described-by="triggerBranchError ? 'trigger-branch-err' : undefined"
              placeholder="main"
              :branches-label="t('projects.refGroupBranches')"
              :tags-label="t('projects.refGroupTags')"
              @update:model-value="triggerBranchError = ''"
            />
            <span
              v-if="triggerBranchError"
              id="trigger-branch-err"
              class="field-error"
              role="alert"
            >{{ triggerBranchError }}</span>
          </div>

          <!-- Tag (optional; fixed commit takes precedence over branch/commit) -->
          <div class="field">
            <label class="field-label" for="trigger-tag">
              {{ t('runs.fieldTag') }}
              <span class="field-hint-inline">{{ t('runs.fieldTagHint') }}</span>
            </label>
            <RefPicker
              input-id="trigger-tag"
              v-model="triggerForm.tag"
              :branches="[]"
              :tags="triggerTags"
              :disabled="triggerSubmitting"
              :placeholder="t('runs.tagPlaceholder')"
              :branches-label="t('projects.refGroupBranches')"
              :tags-label="t('projects.refGroupTags')"
              @update:model-value="onTriggerTagInput"
            />
          </div>

          <!-- Commit (optional) -->
          <div class="field">
            <label class="field-label" for="trigger-commit">
              {{ t('runs.fieldCommit') }}
              <span class="field-hint-inline">{{ t('runs.fieldCommitHint') }}</span>
            </label>
            <input
              id="trigger-commit"
              v-model="triggerForm.commit"
              class="field-input field-input--mono"
              type="text"
              :placeholder="t('runs.commitPlaceholder')"
              autocomplete="off"
              :disabled="triggerSubmitting || !!triggerForm.tag.trim()"
            />
          </div>

          <!-- 主机(可选;候选 = 流水线部署节点配置过的机器,无可选时不显示) -->
          <div v-if="triggerHosts.length" class="field">
            <label class="field-label" for="trigger-host">
              {{ t('runs.fieldHost') }}
              <span class="field-hint-inline">{{ t('runs.fieldHostHint') }}</span>
            </label>
            <AppSelect
              input-id="trigger-host"
              :model-value="triggerForm.serverId"
              :options="triggerHostOptions"
              :disabled="triggerSubmitting"
              :aria-label="t('runs.fieldHost')"
              @update:model-value="triggerForm.serverId = $event"
            />
          </div>

          <!-- Parameters · 有类型化定义(P0)→ 类型化控件;无 → 自由 KV(Story 8-11) -->
          <div class="field">
            <label class="field-label">
              {{ t('runs.fieldParams') }}
              <span class="field-hint-inline">{{ triggerDefs.length ? t('runs.fieldParamsHintTyped') : t('runs.fieldParamsHintFree') }}</span>
            </label>
            <TypedRunParams
              v-if="triggerDefs.length"
              :key="`typed-${triggerForm.projectId}`"
              :defs="triggerDefs"
              v-model="triggerParams"
            />
            <RunParamsEditor v-else v-model="triggerParams" :disabled="triggerSubmitting" />
          </div>

          <!-- Footer -->
          <div class="modal-footer">
            <button
              type="button"
              class="btn-secondary"
              :disabled="triggerSubmitting"
              @click="closeTriggerModal"
            >{{ t('runs.cancel') }}</button>
            <button
              type="submit"
              class="btn-run"
              :disabled="triggerSubmitting"
              :aria-busy="triggerSubmitting"
            >
              <span v-if="triggerSubmitting" class="spinner" aria-hidden="true" />
              <svg v-else width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
                <polygon points="5 3 19 12 5 21 5 3" fill="currentColor"/>
              </svg>
              {{ triggerSubmitting ? t('runs.triggering') : t('runs.runNow') }}
            </button>
          </div>
        </form>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
/* ─── root ───────────────────────────────────────────────────────────────── */
.runs-root {
  display: flex;
  flex-direction: column;
  gap: var(--card-gap);
}

/* ─── page header ────────────────────────────────────────────────────────── */
.page-header {
  display: flex;
  align-items: flex-start;
  gap: 16px;
}

.page-header-text {
  flex: 1;
}

.page-title {
  font-size: 1.5rem;
  font-weight: 700;
  letter-spacing: -0.02em;
  color: var(--color-text);
  line-height: 1.2;
}

.page-sub {
  font-size: 0.82rem;
  color: var(--color-faint);
  margin-top: 5px;
  line-height: 1.5;
}

/* ─── filters row:状态页签 + 项目筛选 ────────────────────────────────────── */
.filters-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

/* ─── filter bar ─────────────────────────────────────────────────────────── */
.filter-bar {
  display: flex;
  gap: 4px;
  background: var(--color-inset);
  border-radius: var(--rounded);
  padding: 3px;
  width: fit-content;
  flex-wrap: wrap;
}

.filter-tab {
  height: 30px;
  padding: 0 12px;
  border: none;
  background: transparent;
  color: var(--color-dim);
  font-family: var(--font-sans);
  font-size: 0.78rem;
  font-weight: 500;
  border-radius: var(--rounded-md);
  cursor: pointer;
  white-space: nowrap;
  transition: color var(--duration-fast), background-color var(--duration-fast), box-shadow var(--duration-fast);
}

.filter-tab:hover {
  color: var(--color-text);
  background: oklch(100% 0 0 / 0.04);
}

.filter-tab--active {
  background: var(--color-card);
  color: var(--color-text);
  box-shadow: var(--shadow);
}

.filter-tab:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

/* ─── project filter ─────────────────────────────────────────────────────── */
.project-filter {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

/* ─── service filter(与项目筛选同款,单独一组)────────────────────────────── */
.service-filter {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.project-filter-label {
  font-size: 0.75rem;
  color: var(--color-faint);
  white-space: nowrap;
}

.project-filter-select {
  /* 写死 width 而不是 flex-basis:basis 在这一栏算不出来(父项按内容定宽,
     里面那格又是 width:100% 的 <input>,百分比退回浏览器默认宽 ≈157px)。
     240 是搜索提示文案放得下的宽度,窄屏允许收到 190。 */
  width: 240px;
  min-width: 190px;
}

/* 页签那颗胶囊是 30px 高、整栏 padding 3px;下拉跟它们同排,收一档高度才对齐。 */
.project-filter-select .field-select {
  height: 30px;
  font-size: 0.78rem;
}

.project-filter-clear {
  height: 30px;
  padding: 0 10px;
  border: 1px solid var(--color-border);
  background: transparent;
  color: var(--color-dim);
  font-family: var(--font-sans);
  font-size: 0.75rem;
  border-radius: var(--rounded-md);
  cursor: pointer;
  white-space: nowrap;
  transition: color var(--duration-fast), border-color var(--duration-fast);
}

.project-filter-clear:hover {
  color: var(--color-text);
  border-color: var(--color-border-strong);
}

.project-filter-clear:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

/* ─── result count ────────────────────────────────────────────────────────── */
.result-count {
  font-size: 0.78rem;
  color: var(--color-faint);
  margin-top: -4px;
}

/* ─── table ──────────────────────────────────────────────────────────────── */
.table-wrap {
  background: var(--color-card);
  border: 1px solid var(--color-border);
  border-radius: var(--rounded-card);
  overflow: hidden;
}

.table-head {
  display: grid;
  grid-template-columns: 110px 1fr 160px 120px 80px 90px 100px;
  padding: 0 18px;
  height: 38px;
  align-items: center;
  background: var(--color-card-2);
  border-bottom: 1px solid var(--color-border);
  gap: 12px;
}

.th {
  font-size: 0.71rem;
  font-weight: 600;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-faint);
}

.th--action {
  text-align: right;
}

/* ─── group label ────────────────────────────────────────────────────────── */
.group-label {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 7px 18px;
  background: var(--color-inset);
  border-bottom: 1px solid var(--color-border);
}

.group-label-text {
  font-size: 0.75rem;
  font-weight: 600;
  letter-spacing: 0.03em;
  color: var(--color-dim);
}

.group-label-count {
  font-size: 0.72rem;
  color: var(--color-faint);
}

/* ─── run row ────────────────────────────────────────────────────────────── */
.run-row {
  position: relative;
  display: grid;
  grid-template-columns: 110px 1fr 160px 120px 80px 90px 100px;
  padding: 0 18px;
  min-height: 52px;
  align-items: center;
  gap: 12px;
  border-bottom: 1px solid var(--color-border);
  cursor: pointer;
  transition: background-color var(--duration-fast);
  outline: none;
}

.run-row:last-child {
  border-bottom: none;
}

.run-row:hover {
  background: var(--color-inset);
}

.run-row:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: -2px;
}

/* Failed row: left-side red gradient */
.run-row--failed {
  background: linear-gradient(
    90deg,
    var(--color-red-soft) 0%,
    transparent 48%
  );
}

.run-row--failed:hover {
  background: linear-gradient(
    90deg,
    oklch(62% 0.18 22 / 0.2) 0%,
    var(--color-inset) 55%
  );
}

/* Running row: progress shimmer at bottom */
.run-row-progress {
  position: absolute;
  bottom: 0;
  left: 0;
  right: 0;
  height: 2px;
  background: linear-gradient(
    90deg,
    transparent 0%,
    var(--color-amber) 40%,
    var(--color-primary) 60%,
    transparent 100%
  );
  background-size: 200% 100%;
  animation: flow 2s linear infinite;
}

@keyframes flow {
  0%   { background-position: 200% center; }
  100% { background-position: -200% center; }
}

@media (prefers-reduced-motion: reduce) {
  .run-row-progress { animation: none; background: var(--color-amber); }
}

/* ─── status pill ────────────────────────────────────────────────────────── */
.status-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border-radius: var(--rounded-md);
  font-size: var(--text-micro);
  font-weight: 600;
  white-space: nowrap;
}

.status-dot {
  width: 6px;
  height: 6px;
  border-radius: var(--rounded-full);
  flex-shrink: 0;
}

.status-dot--pulse {
  animation: dot-pulse 1.1s ease-in-out infinite;
}

@keyframes dot-pulse {
  0%, 100% { opacity: 1; transform: scale(1); }
  50%       { opacity: 0.5; transform: scale(0.8); }
}

@media (prefers-reduced-motion: reduce) {
  .status-dot--pulse { animation: none; }
}

/* ─── columns ────────────────────────────────────────────────────────────── */
.col-status {
  display: flex;
  align-items: center;
}

.col-project {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.project-name {
  font-size: 0.86rem;
  font-weight: 500;
  color: var(--color-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.run-id {
  font-size: 0.72rem;
  color: var(--color-faint);
}

.col-branch {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

.branch-tag {
  font-size: 0.78rem;
  color: var(--color-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.commit-hash {
  font-size: 0.72rem;
  color: var(--color-faint);
}

.col-trigger {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.trigger-badge {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--color-dim);
}

.trigger-actor {
  font-size: 0.72rem;
  color: var(--color-faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.trigger-host {
  color: var(--color-dim);
}

.col-dur {
  display: flex;
  align-items: center;
}

.dur-value {
  font-size: 0.8rem;
  color: var(--color-dim);
}

.col-time {
  display: flex;
  align-items: center;
}

.time-value {
  font-size: 0.78rem;
  color: var(--color-faint);
}

.col-action {
  display: flex;
  align-items: center;
  justify-content: flex-end;
}

.diag-link {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--color-red);
  white-space: nowrap;
  opacity: 0.7;
  transition: opacity var(--duration-fast);
}

.run-row:hover .diag-link {
  opacity: 1;
}

.mono {
  font-family: var(--font-mono);
}

/* ─── pagination placeholder ─────────────────────────────────────────────── */
.pagination-placeholder {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  border-top: 1px solid var(--color-border);
}

.pagination-hint {
  font-size: 0.75rem;
  color: var(--color-faint);
}

/* ─── skeleton ───────────────────────────────────────────────────────────── */
.skel-group-label {
  height: 32px;
  border-radius: 0;
  width: 100%;
}

.skel-row {
  display: grid;
  grid-template-columns: 110px 1fr 160px 120px 80px 90px;
  gap: 12px;
  padding: 12px 18px;
  border-bottom: 1px solid var(--color-border);
  align-items: center;
}

.skel {
  display: block;
  background: linear-gradient(
    90deg,
    var(--color-inset) 0%,
    oklch(100% 0 0 / 0.06) 50%,
    var(--color-inset) 100%
  );
  background-size: 200% 100%;
  border-radius: var(--rounded-md);
  animation: shimmer 1.4s ease-in-out infinite;
}

@keyframes shimmer {
  0%   { background-position: 200% center; }
  100% { background-position: -200% center; }
}

@media (prefers-reduced-motion: reduce) {
  .skel { animation: none; background: var(--color-inset); }
}

.skel--pill    { height: 22px; width: 80px; }
.skel--name    { height: 14px; width: 70%; }
.skel--branch  { height: 12px; width: 90px; }
.skel--trigger { height: 12px; width: 70px; }
.skel--dur     { height: 12px; width: 50px; }
.skel--time    { height: 12px; width: 70px; }

/* ─── error banner ────────────────────────────────────────────────────────── */
.banner {
  display: flex;
  align-items: flex-start;
  gap: 9px;
  padding: 11px 14px;
  border-radius: var(--rounded);
  font-size: 0.83rem;
  line-height: 1.5;
}

.banner--error {
  background: var(--color-red-soft);
  border: 1px solid var(--color-red-line);
  color: var(--color-red);
}

.banner-retry {
  margin-left: auto;
  flex-shrink: 0;
  background: none;
  border: none;
  color: var(--color-red);
  font-size: 0.83rem;
  font-weight: 600;
  cursor: pointer;
  padding: 0;
  text-decoration: underline;
  text-underline-offset: 2px;
}

.banner-retry:hover { opacity: 0.8; }

/* ─── empty state ────────────────────────────────────────────────────────── */
.empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 72px 32px;
  text-align: center;
  background: var(--color-card);
  border: 1.5px dashed var(--color-border-strong);
  border-radius: var(--rounded-card);
}

.empty-icon {
  width: 56px;
  height: 56px;
  border-radius: var(--rounded-xl);
  background: var(--color-inset);
  border: 1.5px dashed var(--color-border-strong);
  display: grid;
  place-items: center;
  color: var(--color-dim);
  margin-bottom: 4px;
}

.empty-label {
  font-size: 1rem;
  font-weight: 600;
  color: var(--color-text);
}

.empty-hint {
  font-size: 0.82rem;
  color: var(--color-faint);
  max-width: 44ch;
  line-height: 1.6;
  margin-bottom: 6px;
}

/* ─── buttons ─────────────────────────────────────────────────────────────── */
.btn-secondary {
  display: inline-flex;
  align-items: center;
  height: 34px;
  padding: 0 15px;
  background: var(--color-card-2);
  color: var(--color-text);
  border: 1px solid var(--color-border-strong);
  font-family: var(--font-sans);
  font-size: 0.83rem;
  font-weight: 500;
  border-radius: var(--rounded);
  cursor: pointer;
  transition: border-color var(--duration-fast), background-color var(--duration-fast);
}

.btn-secondary:hover {
  border-color: var(--color-faint);
}

.btn-secondary:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

/* ─── run button ─────────────────────────────────────────────────────────── */
.btn-run {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 34px;
  padding: 0 15px;
  border: none;
  background: var(--color-primary);
  color: #fff;
  font-family: var(--font-sans);
  font-size: 0.83rem;
  font-weight: 600;
  border-radius: var(--rounded);
  cursor: pointer;
  box-shadow: 0 5px 16px var(--color-primary-soft);
  transition: background-color var(--duration-fast), transform var(--duration-fast), box-shadow var(--duration-fast);
  white-space: nowrap;
  flex-shrink: 0;
}

.btn-run:hover:not(:disabled) {
  background: var(--color-primary-press);
  transform: translateY(-1px);
}

.btn-run:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 3px;
}

.btn-run:disabled {
  opacity: 0.45;
  cursor: not-allowed;
  transform: none;
  box-shadow: none;
}

/* ─── modal ──────────────────────────────────────────────────────────────── */
.modal-scrim {
  position: fixed;
  inset: 0;
  background: oklch(0% 0 0 / 0.62);
  display: grid;
  place-items: center;
  z-index: 100;
  padding: 24px;
  animation: scrim-in var(--duration-fast) ease both;
}

@keyframes scrim-in {
  from { opacity: 0; }
  to   { opacity: 1; }
}

.modal {
  width: 100%;
  max-width: 520px;
  background: var(--color-card);
  border: 1px solid var(--color-border-strong);
  border-radius: var(--rounded-xl);
  box-shadow: var(--shadow-modal);
  overflow: hidden;
  animation: modal-in 0.35s var(--ease-out-expo) both;
}

.modal--sm {
  max-width: 420px;
}

@keyframes modal-in {
  from { opacity: 0; transform: translateY(14px) scale(0.98); }
  to   { opacity: 1; transform: none; }
}

@media (prefers-reduced-motion: reduce) {
  .modal-scrim { animation: none; }
  .modal       { animation: none; }
}

.modal-head {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 20px 20px 16px;
  border-bottom: 1px solid var(--color-border);
}

.modal-icon {
  width: 36px;
  height: 36px;
  border-radius: var(--rounded-lg);
  background: var(--color-primary-soft);
  color: var(--color-primary);
  display: grid;
  place-items: center;
  flex-shrink: 0;
}

.modal-title {
  font-size: 1rem;
  font-weight: 600;
  color: var(--color-text);
  margin-top: 2px;
  letter-spacing: -0.01em;
}

.modal-sub {
  font-size: 0.78rem;
  color: var(--color-faint);
  margin-top: 3px;
  line-height: 1.4;
}

.modal-close {
  margin-left: auto;
  flex-shrink: 0;
  width: 30px;
  height: 30px;
  border-radius: var(--rounded-md);
  border: none;
  background: transparent;
  color: var(--color-faint);
  cursor: pointer;
  display: grid;
  place-items: center;
  transition: color var(--duration-fast), background-color var(--duration-fast);
}

.modal-close:hover {
  color: var(--color-text);
  background: var(--color-inset);
}

.modal-close:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

.modal-close:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.modal-banner {
  margin: 16px 20px 0;
  border-radius: var(--rounded);
}

.modal-form {
  padding: 20px;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.modal-footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 4px;
}

/* ─── form fields ─────────────────────────────────────────────────────────── */
.field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.field-label {
  font-size: 0.78rem;
  font-weight: 500;
  color: var(--color-dim);
}

.field-hint-inline {
  font-weight: 400;
  color: var(--color-faint);
}

.field-input {
  width: 100%;
  height: 38px;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: var(--rounded);
  padding: 0 12px;
  color: var(--color-text);
  font-family: var(--font-sans);
  font-size: 0.86rem;
  transition: border-color var(--duration-fast), box-shadow var(--duration-fast);
}

.field-input::placeholder {
  color: var(--color-faint);
}

.field-input:focus {
  outline: none;
  border-color: var(--color-primary);
  box-shadow: 0 0 0 3px var(--color-primary-soft);
}

.field-input--error {
  border-color: var(--color-red);
}

.field-input--error:focus {
  border-color: var(--color-red);
  box-shadow: 0 0 0 3px var(--color-red-soft);
}

.field-input:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.field-input--mono {
  font-family: var(--font-mono);
  font-size: 0.8rem;
}

.select-wrap {
  position: relative;
}

.field-select {
  width: 100%;
  height: 38px;
  background: var(--color-inset);
  border: 1px solid var(--color-border);
  border-radius: var(--rounded);
  padding: 0 36px 0 12px;
  color: var(--color-text);
  font-family: var(--font-sans);
  font-size: 0.86rem;
  appearance: none;
  cursor: pointer;
  transition: border-color var(--duration-fast), box-shadow var(--duration-fast);
}

.field-select:focus {
  outline: none;
  border-color: var(--color-primary);
  box-shadow: 0 0 0 3px var(--color-primary-soft);
}

.field-select.field-input--error {
  border-color: var(--color-red);
}

.field-select:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.field-select option {
  background: var(--color-card-2);
  color: var(--color-text);
}

.select-arrow {
  position: absolute;
  right: 11px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--color-faint);
  pointer-events: none;
}

.field-error {
  font-size: 0.76rem;
  color: var(--color-red);
  line-height: 1.4;
}

/* ─── spinner ─────────────────────────────────────────────────────────────── */
.spinner {
  display: inline-block;
  width: 13px;
  height: 13px;
  border: 2px solid rgba(255, 255, 255, 0.35);
  border-top-color: #fff;
  border-radius: var(--rounded-full);
  animation: spin 0.7s linear infinite;
  flex-shrink: 0;
}

@keyframes spin {
  to { transform: rotate(360deg); }
}

@media (prefers-reduced-motion: reduce) {
  .spinner { animation: none; border-top-color: currentColor; }
}
</style>
