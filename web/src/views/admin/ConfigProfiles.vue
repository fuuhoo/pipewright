<script setup lang="ts">
/**
 * v6.2 配置资源管理(admin-only)。
 *
 * 覆盖 §3.3:
 *   - CRUD;内置行(is_builtin)仅可改 description/enabled → 403 builtin_readonly
 *   - multipart 上传(扩展名白名单 + 大小上限,后端 PIPEWRIGHT_CONFIG_UPLOAD_MAX_SIZE)
 *   - 编辑时读详情看文件正文(正文以磁盘权威副本为准),并可重新上传覆盖同一行
 *   - 语言字段是下拉:已添加的语言 / 自定义新增 / 其他(不绑定语言),不给自由输入
 *   - 磁盘权威副本在 DATA_DIR/config_profiles/<id>/,DB content 为冗余快照
 */
import { ref, computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  listConfigProfiles,
  getConfigProfile,
  createConfigProfile,
  updateConfigProfile,
  deleteConfigProfile,
  uploadConfigProfile,
  replaceConfigProfileFile,
  isExtAllowed,
  CONFIG_UPLOAD_EXTS,
} from '../../api/configProfiles'
import type { ConfigProfile, ConfigProfileInput } from '../../api/configProfiles'
import { exceedsUploadLimit, submitMode } from '../../lib/configProfileFile'
import { listBuildEnvLanguages } from '../../api/buildEnvs'
import { languagesFrom, mergeLanguageLists } from '../../lib/languageOptions'
import { targetPathPresets } from '../../lib/configProfileTargets'
import LanguageSelect from '../../components/ui/LanguageSelect.vue'
import { HttpError } from '../../api/http'

const { t } = useI18n()

const extsText = CONFIG_UPLOAD_EXTS.join(' / ')
const maxText = '1 MB'

// ─── state ──────────────────────────────────────────────────────────────────

const loadState = ref<'idle' | 'loading' | 'error'>('idle')
const loadError = ref('')
const profiles = ref<ConfigProfile[]>([])

// 构建环境目录里的语言:配置资源要和构建环境按 language 精确配对才生效,下拉并上这一份才好用。
// 取不到不算故障(本页记录的语言仍在候选里),所以只在 load 里静默兜住。
const envLanguages = ref<string[]>([])

const knownLanguages = computed(() =>
  mergeLanguageLists(languagesFrom(profiles.value), envLanguages.value),
)

// ─── form modal ─────────────────────────────────────────────────────────────

const modalOpen = ref(false)
const editingId = ref<string | null>(null)
const formSubmitting = ref(false)
const formBanner = ref('')

const emptyForm = (): ConfigProfileInput => ({
  language: '',
  configType: '',
  name: '',
  targetPath: '',
  content: '',
  isDefault: false,
  description: '',
  enabled: true,
})

const form = ref<ConfigProfileInput>(emptyForm())
const editingBuiltin = ref(false)

// 编辑弹窗的文件态:正文靠详情接口单独取(列表不带),来源决定是否可信。
const detailLoading = ref(false)
const contentSource = ref<'disk' | 'db'>('disk')

// 目标路径的可点值:填错是静默的(文件照样挂进容器,只是工具不去那个位置读),所以把常用值抬到脸上。
const pathPresets = computed(() => targetPathPresets(form.value.language, form.value.configType))

function openAdd(): void {
  editingId.value = null
  editingBuiltin.value = false
  form.value = emptyForm()
  formFile.value = null
  formBanner.value = ''
  contentSource.value = 'disk'
  modalOpen.value = true
}

async function openEdit(p: ConfigProfile): Promise<void> {
  editingId.value = p.id
  editingBuiltin.value = p.isBuiltin
  // 内置行回传全部原值,只放开 description/enabled(后端同样会校验白名单)。
  form.value = {
    language: p.language,
    configType: p.configType,
    name: p.name,
    targetPath: p.targetPath,
    content: '',
    isDefault: p.isDefault,
    description: p.description,
    enabled: p.enabled,
  }
  formFile.value = null
  formBanner.value = ''
  contentSource.value = 'disk'
  modalOpen.value = true
  detailLoading.value = true
  try {
    const detail = await getConfigProfile(p.id)
    form.value.content = detail.content
    contentSource.value = detail.contentSource
  } catch (err) {
    // 取不到正文只影响文件区:说明/启停照样能改,所以不关弹窗、不阻断编辑
    formBanner.value = msg(err, 'configProfiles.errLoadContent')
  } finally {
    detailLoading.value = false
  }
}

// ─── delete ─────────────────────────────────────────────────────────────────

const deleteOpen = ref(false)
const deleting = ref<ConfigProfile | null>(null)
const deleteSubmitting = ref(false)
const deleteBanner = ref('')

// ─── upload (选了文件就走 multipart:新建是上传,编辑是覆盖同一行) ───

const formFile = ref<File | null>(null)
const acceptExts = CONFIG_UPLOAD_EXTS.join(',')

function onFormFilePick(ev: Event): void {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0] ?? null
  if (file && !isExtAllowed(file.name)) {
    formBanner.value = t('configProfiles.errExt', { exts: extsText })
    formFile.value = null
    input.value = ''
    return
  }
  if (file && exceedsUploadLimit(file.size)) {
    formBanner.value = t('configProfiles.errTooLarge', { max: maxText })
    formFile.value = null
    input.value = ''
    return
  }
  formFile.value = file
}

// ─── data ───────────────────────────────────────────────────────────────────

async function load(): Promise<void> {
  loadState.value = 'loading'
  loadError.value = ''
  try {
    profiles.value = await listConfigProfiles()
    loadState.value = 'idle'
  } catch (err) {
    loadError.value = msg(err, 'configProfiles.errLoad')
    loadState.value = 'error'
  }
  try {
    envLanguages.value = await listBuildEnvLanguages()
  } catch {
    // 构建环境不可用只让下拉少几项,不影响本页读写。
  }
}

onMounted(load)

function msg(err: unknown, fallback: string): string {
  if (err instanceof HttpError) {
    if (err.status === 0) return t('configProfiles.errLoadConn')
    return err.apiError?.message ?? t(fallback)
  }
  return t(fallback)
}

// ─── actions ────────────────────────────────────────────────────────────────

async function submitForm(): Promise<void> {
  formSubmitting.value = true
  formBanner.value = ''
  try {
    const id = editingId.value
    switch (submitMode(!!id, !!formFile.value)) {
      case 'update': {
        // 内置行正文只读:content 传空 = 让后端沿用原正文(详情里的正文可能来自磁盘,
        // 原样回传会被字段白名单判成「改内容」→ 403)。
        const payload = editingBuiltin.value ? { ...form.value, content: '' } : form.value
        await updateConfigProfile(id!, payload)
        break
      }
      case 'replace':
        await replaceConfigProfileFile(id!, {
          file: formFile.value!,
          targetPath: form.value.targetPath,
        })
        break
      case 'upload':
        await uploadConfigProfile({
          file: formFile.value!,
          language: form.value.language,
          configType: form.value.configType,
          name: form.value.name,
          targetPath: form.value.targetPath,
          description: form.value.description,
          isDefault: form.value.isDefault,
        })
        break
      case 'create':
        await createConfigProfile(form.value)
        break
    }
    modalOpen.value = false
    await load()
  } catch (err) {
    formBanner.value = msg(err, 'configProfiles.errSave')
  } finally {
    formSubmitting.value = false
  }
}

async function confirmDelete(): Promise<void> {
  if (!deleting.value) return
  deleteSubmitting.value = true
  deleteBanner.value = ''
  try {
    await deleteConfigProfile(deleting.value.id)
    deleteOpen.value = false
    await load()
  } catch (err) {
    deleteBanner.value = msg(err, 'configProfiles.errDelete')
  } finally {
    deleteSubmitting.value = false
  }
}
</script>

<template>
  <div class="cp-view">
    <header class="view-header">
      <div>
        <h1 class="view-title">{{ t('configProfiles.title') }}</h1>
        <p class="view-sub">{{ t('configProfiles.desc') }}</p>
      </div>
      <div class="header-actions">
        <button class="btn btn--primary" @click="openAdd">
          + {{ t('configProfiles.add') }}
        </button>
      </div>
    </header>

    <p v-if="loadState === 'loading'" class="state">{{ t('common.refresh') }}…</p>
    <div v-else-if="loadState === 'error'" class="state state--error">
      <p>{{ loadError }}</p>
      <button class="btn" @click="load">{{ t('configProfiles.save') }}</button>
    </div>
    <p v-else-if="profiles.length === 0" class="state">{{ t('configProfiles.empty') }}</p>

    <table v-else class="grid">
      <thead>
        <tr>
          <th>{{ t('configProfiles.colProfile') }}</th>
          <th>{{ t('configProfiles.colTarget') }}</th>
          <th>{{ t('configProfiles.colBuiltin') }}</th>
          <th>{{ t('configProfiles.colEnabled') }}</th>
          <th>{{ t('configProfiles.colActions') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="p in profiles" :key="p.id">
          <td>
            <div class="cell-strong">
              {{ p.name }}
              <span v-if="p.isDefault" class="tag">{{ t('configProfiles.default') }}</span>
            </div>
            <div class="cell-dim">{{ p.language }} · {{ p.configType }}</div>
          </td>
          <td>
            <code class="mono">{{ p.targetPath }}</code>
            <div class="cell-dim mono mono--sm">{{ p.filePath }}</div>
          </td>
          <td>
            <span class="tag" :class="p.isBuiltin ? 'tag--builtin' : 'tag--custom'">
              {{ p.isBuiltin ? t('configProfiles.builtin') : t('configProfiles.custom') }}
            </span>
            <div v-if="p.isBuiltin" class="cell-dim">{{ t('configProfiles.builtinHint') }}</div>
          </td>
          <td>{{ p.enabled ? t('configProfiles.colEnabled') : '—' }}</td>
          <td class="actions">
            <button class="btn btn--sm" @click="openEdit(p)">{{ t('configProfiles.editAction') }}</button>
            <button
              class="btn btn--sm btn--danger"
              :disabled="p.isBuiltin"
              :title="p.isBuiltin ? t('configProfiles.builtinHint') : ''"
              @click="(deleting = p), (deleteOpen = true), (deleteBanner = '')"
            >
              {{ t('configProfiles.delete') }}
            </button>
          </td>
        </tr>
      </tbody>
    </table>

    <!-- ── add / edit ── -->
    <div v-if="modalOpen" class="modal-mask" v-backdrop-close="() => (modalOpen = false)">
      <div class="modal" role="dialog">
        <h2 class="modal-title">
          {{ editingId ? t('configProfiles.edit') : t('configProfiles.create') }}
        </h2>

        <div class="form-grid">
          <label class="field">
            <span>{{ t('configProfiles.fieldLanguage') }}</span>
            <LanguageSelect
              v-model="form.language"
              :known="knownLanguages"
              :disabled="editingBuiltin"
            />
          </label>
          <label class="field">
            <span>{{ t('configProfiles.fieldConfigType') }}</span>
            <input
              v-model="form.configType"
              type="text"
              :disabled="editingBuiltin"
              placeholder="maven-settings"
            />
          </label>
          <label class="field">
            <span>{{ t('configProfiles.fieldName') }}</span>
            <input v-model="form.name" type="text" :disabled="editingBuiltin" />
          </label>
          <label class="field">
            <span>{{ t('configProfiles.fieldIsDefault') }}</span>
            <select v-model="form.isDefault" :disabled="editingBuiltin">
              <option :value="false">—</option>
              <option :value="true">{{ t('configProfiles.default') }}</option>
            </select>
          </label>
          <label class="field field--wide">
            <span>{{ t('configProfiles.fieldTargetPath') }}</span>
            <input
              v-model="form.targetPath"
              type="text"
              :disabled="editingBuiltin"
              :placeholder="t('configProfiles.targetPathPlaceholder')"
            />
            <!-- 值本身是路径,不进 i18n;只有行首说明走 i18n。 -->
            <div v-if="!editingBuiltin && pathPresets.length" class="tpl-chips">
              <span class="tpl-chips-label">{{ t('configProfiles.targetPathPresetsLabel') }}</span>
              <button
                v-for="p in pathPresets"
                :key="p"
                type="button"
                class="tpl-chip"
                :title="p"
                :aria-label="t('configProfiles.presetChipTitle')"
                @click="form.targetPath = p"
              >
                {{ p }}
              </button>
            </div>
            <small>{{ t('configProfiles.targetPathHint') }}</small>
          </label>
          <div v-if="!editingBuiltin" class="field field--wide">
            <span>{{ t('configProfiles.fieldContent') }}</span>
            <input type="file" :accept="acceptExts" @change="onFormFilePick" />
            <small v-if="formFile">
              {{
                editingId
                  ? t('configProfiles.fileWillReplace', { name: formFile.name })
                  : t('configProfiles.uploadOk') + ': ' + formFile.name
              }}
            </small>
            <small v-else-if="editingId">
              {{ t('configProfiles.replaceHint', { exts: extsText, max: maxText }) }}
            </small>
            <small v-else>{{ t('configProfiles.uploadHint', { exts: extsText, max: maxText }) }}</small>
            <textarea
              v-if="!formFile"
              v-model="form.content"
              rows="10"
              class="mono"
              :disabled="detailLoading"
              :placeholder="detailLoading ? t('configProfiles.contentLoading') : ''"
            />
            <small v-if="!formFile">{{ t('configProfiles.contentHint') }}</small>
            <small v-if="!formFile && editingId && contentSource === 'db'" class="note--warn">
              {{ t('configProfiles.contentFromDb') }}
            </small>
          </div>
          <div v-else class="field field--wide">
            <span>{{ t('configProfiles.fieldContent') }}</span>
            <pre class="file-view mono">{{ detailLoading ? t('configProfiles.contentLoading') : form.content }}</pre>
            <small>{{ t('configProfiles.builtinContentHint') }}</small>
            <small v-if="contentSource === 'db'" class="note--warn">
              {{ t('configProfiles.contentFromDb') }}
            </small>
          </div>
          <label class="field field--wide">
            <span>{{ t('configProfiles.fieldDescription') }}</span>
            <input v-model="form.description" type="text" />
          </label>
          <label class="field field--wide field--inline">
            <span>{{ t('configProfiles.fieldEnabled') }}</span>
            <input v-model="form.enabled" type="checkbox" />
          </label>
        </div>

        <p v-if="formBanner" class="banner banner--err">{{ formBanner }}</p>

        <footer class="modal-actions">
          <button class="btn" @click="modalOpen = false">{{ t('configProfiles.cancel') }}</button>
          <button class="btn btn--primary" :disabled="formSubmitting" @click="submitForm">
            {{ formSubmitting ? t('configProfiles.saving') : t('configProfiles.save') }}
          </button>
        </footer>
      </div>
    </div>

    <!-- ── delete ── -->
    <div v-if="deleteOpen" class="modal-mask" v-backdrop-close="() => (deleteOpen = false)">
      <div class="modal modal--sm" role="dialog">
        <h2 class="modal-title">{{ t('configProfiles.confirmDelete') }}</h2>
        <p class="modal-body"><strong>{{ deleting?.name }}</strong></p>
        <p v-if="deleteBanner" class="banner banner--err">{{ deleteBanner }}</p>
        <footer class="modal-actions">
          <button class="btn" @click="deleteOpen = false">{{ t('configProfiles.cancel') }}</button>
          <button class="btn btn--danger" :disabled="deleteSubmitting" @click="confirmDelete">
            {{ t('configProfiles.delete') }}
          </button>
        </footer>
      </div>
    </div>
  </div>
</template>

<style scoped>
.view-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 16px;
}
.view-title {
  font-size: var(--text-display);
  font-weight: 700;
  color: var(--color-text);
}
.view-sub {
  font-size: var(--text-body);
  color: var(--color-faint);
  margin-top: 4px;
  max-width: 76ch;
}
.header-actions {
  display: flex;
  gap: 8px;
  flex-shrink: 0;
}
.state {
  padding: 32px;
  text-align: center;
  color: var(--color-faint);
}
.state--error {
  color: var(--color-danger, #dc2626);
}
.grid {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-label);
}
.grid th {
  text-align: left;
  padding: 10px 12px;
  border-bottom: 1px solid var(--color-border);
  color: var(--color-faint);
  font-weight: 600;
  white-space: nowrap;
}
.grid td {
  padding: 12px;
  border-bottom: 1px solid var(--color-border);
  vertical-align: top;
}
.cell-strong {
  font-weight: 600;
  color: var(--color-text);
}
.cell-dim {
  font-size: var(--text-small, 0.85em);
  color: var(--color-faint);
}
.mono {
  font-family: var(--font-mono, monospace);
  font-size: var(--text-small, 0.85em);
  word-break: break-all;
}
.mono--sm {
  opacity: 0.75;
}
.tag {
  display: inline-block;
  margin-left: 6px;
  padding: 1px 8px;
  border-radius: 999px;
  font-size: var(--text-small, 0.78em);
  font-weight: 600;
}
.tag--builtin {
  background: rgba(59, 130, 246, 0.15);
  color: #2563eb;
}
.tag--custom {
  background: rgba(120, 120, 120, 0.15);
  color: var(--color-dim);
}
.actions {
  display: flex;
  gap: 6px;
}
.btn {
  padding: 7px 14px;
  border: 1px solid var(--color-border);
  border-radius: 8px;
  background: var(--color-bg, #fff);
  color: var(--color-text);
  font-size: var(--text-label);
  cursor: pointer;
}
.btn:hover:not(:disabled) {
  border-color: var(--color-primary);
}
.btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.btn--primary {
  background: var(--color-primary);
  border-color: var(--color-primary);
  color: #fff;
}
.btn--danger {
  color: var(--color-danger, #dc2626);
  border-color: var(--color-danger, #dc2626);
}
.btn--sm {
  padding: 4px 10px;
  font-size: var(--text-small, 0.85em);
}
.banner {
  padding: 10px 14px;
  border-radius: 8px;
  background: rgba(0, 0, 0, 0.04);
  font-size: var(--text-label);
}
.banner--err {
  background: rgba(220, 38, 38, 0.1);
  color: #dc2626;
}
.modal-mask {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.5);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 100;
}
.modal {
  background: var(--color-bg, #fff);
  border-radius: 12px;
  padding: 24px;
  width: min(680px, 92vw);
  max-height: 88vh;
  overflow: auto;
}
.modal--sm {
  width: min(420px, 92vw);
}
.modal-title {
  font-size: var(--text-h3, 1.1rem);
  font-weight: 700;
  margin-bottom: 8px;
}
.modal-sub {
  font-size: var(--text-label);
  color: var(--color-faint);
  margin-bottom: 16px;
}
.modal-body {
  color: var(--color-dim);
}
.modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 20px;
}
.form-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 14px;
}
.field {
  display: flex;
  flex-direction: column;
  gap: 5px;
  font-size: var(--text-label);
}
.field--wide {
  grid-column: 1 / -1;
}
.field--inline {
  flex-direction: row;
  align-items: center;
  gap: 8px;
}
.field > span {
  font-weight: 600;
  color: var(--color-dim);
}
.field input,
.field select,
.field textarea {
  padding: 8px 10px;
  border: 1px solid var(--color-border);
  border-radius: 8px;
  background: var(--color-bg, #fff);
  color: var(--color-text);
  font-size: var(--text-label);
  font-family: inherit;
}
.field textarea {
  resize: vertical;
}
.file-view {
  margin: 0;
  padding: 10px 12px;
  border: 1px solid var(--color-border);
  border-radius: 8px;
  background: rgba(0, 0, 0, 0.03);
  max-height: 260px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
}
.note--warn {
  padding: 6px 10px;
  border-radius: 6px;
  background: rgba(245, 158, 11, 0.14);
  color: #b45309;
}
.field small {
  color: var(--color-faint);
  font-size: var(--text-small, 0.85em);
}
</style>
