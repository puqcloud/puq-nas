<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  X, Upload, FileText, FolderClosed, ClipboardPaste, CheckCircle2,
  AlertTriangle, Eye, EyeOff, FolderInput, Activity, RefreshCw,
} from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import WindowLoaderOverlay from '../WindowLoaderOverlay.vue'
import VolumePickerModal from './VolumePickerModal.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'

const props = defineProps<{
  projects: Array<{ name: string }>
}>()

const emit = defineEmits<{
  close: []
  imported: [detail: any, startNow: boolean]
}>()

type SourceKind = 'files' | 'archive' | 'nas' | 'paste'

const sourceKind = ref<SourceKind>('files')
const projectName = ref('')
const composeFile = ref<File | null>(null)
const envFile = ref<File | null>(null)
const archiveFile = ref<File | null>(null)
const nasPath = ref('')
const pasteYAML = ref('')
const pasteEnv = ref('')
const pathMode = ref<'default' | 'share' | 'existing'>('default')
const customPath = ref('')
const autoCreateDirs = ref(true)
const startNow = ref(false)
const preview = ref<any | null>(null)
const warnings = ref<string[]>([])
const inspecting = ref(false)
const importing = ref(false)
const error = ref('')
const showDirPicker = ref(false)
const revealEnv = ref(false)
const dragOver = ref(false)
const composeInput = ref<HTMLInputElement | null>(null)
const envInput = ref<HTMLInputElement | null>(null)
const archiveInput = ref<HTMLInputElement | null>(null)

const sourceTabs: Array<{ id: SourceKind; label: string; icon: any }> = [
  { id: 'files', label: 'Files', icon: FileText },
  { id: 'archive', label: 'Archive', icon: Upload },
  { id: 'nas', label: 'NAS Folder', icon: FolderClosed },
  { id: 'paste', label: 'Paste YAML', icon: ClipboardPaste },
]

const sourceValid = computed(() => {
  switch (sourceKind.value) {
    case 'files':
      return Boolean(composeFile.value)
    case 'archive':
      return Boolean(archiveFile.value)
    case 'nas':
      return Boolean(nasPath.value.trim())
    case 'paste':
      return Boolean(pasteYAML.value.trim())
    default:
      return false
  }
})

const duplicateName = computed(() => {
  const n = (projectName.value || preview.value?.detected_name || '').trim().toLowerCase()
  if (!n) return false
  return props.projects.some((p) => (p.name || '').toLowerCase() === n)
})

const canInspect = computed(() => sourceValid.value && !inspecting.value && !importing.value && !duplicateName.value)
const canImport = computed(
  () => Boolean(preview.value) && sourceValid.value && !inspecting.value && !importing.value && !duplicateName.value,
)

function setFileFromEvent(ev: Event, target: 'compose' | 'env' | 'archive') {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0] || null
  if (target === 'compose') composeFile.value = file
  else if (target === 'env') envFile.value = file
  else archiveFile.value = file
  invalidatePreview()
}

function onComposeDrop(ev: DragEvent) {
  dragOver.value = false
  const file = ev.dataTransfer?.files?.[0]
  if (!file) return
  const low = file.name.toLowerCase()
  if (low.endsWith('.tar') || low.endsWith('.tar.gz') || low.endsWith('.tgz') || low.endsWith('.zip')) {
    sourceKind.value = 'archive'
    archiveFile.value = file
  } else {
    sourceKind.value = 'files'
    composeFile.value = file
  }
  invalidatePreview()
}

function selectSource(kind: SourceKind) {
  sourceKind.value = kind
  error.value = ''
  invalidatePreview()
  if (kind === 'nas') {
    pathMode.value = 'existing'
  } else if (pathMode.value === 'existing') {
    pathMode.value = 'default'
  }
}

function invalidatePreview() {
  preview.value = null
  warnings.value = []
}

function buildRequestPayload(): { body: BodyInit; headers?: Record<string, string> } {
  if (sourceKind.value === 'files' || sourceKind.value === 'archive') {
    const fd = new FormData()
    if (projectName.value.trim()) fd.append('name', projectName.value.trim())
    if (sourceKind.value === 'files') {
      if (!composeFile.value) throw new Error('Select compose.yaml or docker-compose.yml')
      fd.append('compose', composeFile.value, composeFile.value.name)
      if (envFile.value) fd.append('env', envFile.value, envFile.value.name)
    } else {
      if (!archiveFile.value) throw new Error('Select a .tar, .tar.gz or .zip archive')
      fd.append('archive', archiveFile.value, archiveFile.value.name)
    }
    fd.append('path_mode', pathMode.value)
    if (customPath.value.trim()) fd.append('custom_path', customPath.value.trim())
    fd.append('auto_create_dirs', String(autoCreateDirs.value))
    return { body: fd }
  }
  if (sourceKind.value === 'nas') {
    return {
      body: JSON.stringify({
        name: projectName.value.trim(),
        path: nasPath.value.trim(),
        path_mode: pathMode.value,
        custom_path: customPath.value.trim(),
        auto_create_dirs: autoCreateDirs.value,
      }),
      headers: { 'Content-Type': 'application/json' },
    }
  }
  return {
    body: JSON.stringify({
      name: projectName.value.trim(),
      compose_yaml: pasteYAML.value,
      env_text: pasteEnv.value,
      path_mode: pathMode.value,
      custom_path: customPath.value.trim(),
      auto_create_dirs: autoCreateDirs.value,
    }),
    headers: { 'Content-Type': 'application/json' },
  }
}

async function apiJson<T>(url: string, init: RequestInit): Promise<T> {
  const res = await fetch(url, { credentials: 'include', ...init })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data as T
}

async function inspectSource() {
  if (!canInspect.value) return
  error.value = ''
  warnings.value = []
  inspecting.value = true
  try {
    const payload = buildRequestPayload()
    const data = await apiJson<any>('/api/v1/docker/projects/import/inspect', {
      method: 'POST',
      headers: payload.headers,
      body: payload.body,
    })
    preview.value = data
    warnings.value = data.warnings || []
    if (!projectName.value.trim() && data.detected_name) {
      projectName.value = data.detected_name
    }
  } catch (e: unknown) {
    preview.value = null
    error.value = e instanceof Error ? e.message : 'Failed to inspect import source'
  } finally {
    inspecting.value = false
  }
}

async function importProject() {
  if (!canImport.value) return
  error.value = ''
  importing.value = true
  try {
    const payload = buildRequestPayload()
    const detail = await apiJson<any>('/api/v1/docker/projects/import', {
      method: 'POST',
      headers: payload.headers,
      body: payload.body,
    })
    emit('imported', detail, startNow.value)
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Failed to import project'
  } finally {
    importing.value = false
  }
}

function onDirSelected(p: { hostPath: string }) {
  if (sourceKind.value === 'nas' && pathMode.value === 'existing') {
    nasPath.value = p.hostPath
    invalidatePreview()
  } else {
    customPath.value = p.hostPath
  }
  showDirPicker.value = false
}

function isSecretKey(key: string): boolean {
  return /pass|secret|token|key|pwd/i.test(key)
}

function maskEnvLine(line: string): string {
  const trimmed = line.trim()
  if (!trimmed || trimmed.startsWith('#')) return line
  const eq = line.indexOf('=')
  if (eq <= 0) return line
  const key = line.slice(0, eq).trim()
  if (!isSecretKey(key)) return line
  return `${line.slice(0, eq + 1)}••••••••`
}

const previewEnvLines = computed(() => {
  const text = preview.value?.env_text || ''
  if (!text.trim()) return []
  return text.split(/\r?\n/).map((l: string) => (revealEnv.value ? l : maskEnvLine(l)))
})

function envCount(env: Record<string, string> | undefined): number {
  return Object.keys(env || {}).length
}

function serviceHealthcheck(svc: any): string {
  const hc = svc?.healthcheck
  if (!hc) return ''
  if (hc.disable) return 'disabled'
  if (!hc.test && !hc.interval) return ''
  return hc.test ? String(hc.test) : 'configured'
}

watch(
  () => [sourceKind.value, composeFile.value?.name, envFile.value?.name, archiveFile.value?.name, nasPath.value, pasteYAML.value, pasteEnv.value],
  () => {
    if (preview.value) invalidatePreview()
  },
)

watch(projectName, (value) => {
  if (!preview.value) return
  const normalized = (value || '').trim().toLowerCase()
  if (normalized !== String(preview.value.detected_name || '').toLowerCase()) {
    invalidatePreview()
  }
})
</script>

<template>
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!importing && !inspecting && emit('close')">
    <div class="relative w-full max-w-4xl max-h-[90vh] rounded-2xl border shadow-2xl flex flex-col overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
      <WindowLoaderOverlay :loading="importing || inspecting" :label="inspecting ? 'Inspecting project...' : 'Importing project...'" />
      <div :inert="importing || inspecting" class="flex flex-col flex-1 min-h-0">
      <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <div>
          <div class="font-semibold text-sm">Import Compose Project</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">Only <code class="font-mono">compose.yaml</code> and <code class="font-mono">.env</code> are imported. Service names are normalized to &lt;project&gt;_&lt;service&gt;.</div>
        </div>
        <button type="button" :disabled="importing || inspecting" class="cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="emit('close')"><X class="w-4 h-4" /></button>
      </div>

      <div class="p-5 space-y-4 overflow-y-auto flex-1">
        <InlineErrorAlert :message="error || null" />

        <!-- Source selector -->
        <div class="flex flex-wrap gap-2">
          <button
            v-for="tab in sourceTabs"
            :key="tab.id"
            type="button"
            :disabled="importing || inspecting"
            class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border cursor-pointer transition disabled:opacity-50"
            :class="sourceKind === tab.id ? 'bg-sky-500/15 border-sky-500 text-sky-500 font-semibold' : 'hover:border-sky-500'"
            :style="sourceKind === tab.id ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }"
            @click="selectSource(tab.id)"
          >
            <component :is="tab.icon" class="w-3.5 h-3.5" />
            <span>{{ tab.label }}</span>
          </button>
        </div>

        <!-- Source inputs -->
        <div v-if="sourceKind === 'files'" class="rounded-xl border p-3 space-y-3" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
          <div
            class="rounded-xl border-2 border-dashed p-5 text-center transition cursor-pointer"
            :class="dragOver ? 'border-sky-500 bg-sky-500/10' : 'hover:border-sky-500'"
            style="border-color: var(--puq-border-strong);"
            @click="composeInput?.click()"
            @dragover.prevent="dragOver = true"
            @dragleave.prevent="dragOver = false"
            @drop.prevent="onComposeDrop"
          >
            <Upload class="w-6 h-6 mx-auto mb-1.5 text-sky-500" />
            <div class="font-medium">{{ composeFile ? composeFile.name : 'Drop compose.yaml here or click to choose' }}</div>
            <div class="text-[11px] mt-0.5" style="color: var(--puq-text-muted);">Accepts compose.yaml, compose.yml, docker-compose.yml or docker-compose.yaml</div>
            <input ref="composeInput" type="file" accept=".yaml,.yml" class="hidden" @change="setFileFromEvent($event, 'compose')" />
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <button type="button" class="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="envInput?.click()">
              <FileText class="w-3.5 h-3.5" />
              <span>{{ envFile ? 'Change .env' : 'Add .env (optional)' }}</span>
            </button>
            <span v-if="envFile" class="font-mono text-[11px] text-emerald-500">{{ envFile.name }}</span>
            <button v-if="envFile" type="button" class="text-[11px] text-rose-500 hover:underline cursor-pointer" @click="envFile = null; invalidatePreview()">Remove</button>
            <input ref="envInput" type="file" class="hidden" @change="setFileFromEvent($event, 'env')" />
          </div>
        </div>

        <div v-else-if="sourceKind === 'archive'" class="rounded-xl border p-3 space-y-3" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
          <div
            class="rounded-xl border-2 border-dashed p-5 text-center transition cursor-pointer"
            :class="dragOver ? 'border-sky-500 bg-sky-500/10' : 'hover:border-sky-500'"
            style="border-color: var(--puq-border-strong);"
            @click="archiveInput?.click()"
            @dragover.prevent="dragOver = true"
            @dragleave.prevent="dragOver = false"
            @drop.prevent="onComposeDrop"
          >
            <Upload class="w-6 h-6 mx-auto mb-1.5 text-sky-500" />
            <div class="font-medium">{{ archiveFile ? archiveFile.name : 'Drop .tar / .tar.gz / .zip archive here or click to choose' }}</div>
            <div class="text-[11px] mt-0.5" style="color: var(--puq-text-muted);">Archive must contain compose.yaml (root or one top-level folder) and optional .env. Only these files are extracted.</div>
            <input ref="archiveInput" type="file" accept=".tar,.tar.gz,.tgz,.zip" class="hidden" @change="setFileFromEvent($event, 'archive')" />
          </div>
          <div v-if="archiveFile" class="text-[11px]" style="color: var(--puq-text-muted);">Selected: <span class="font-mono">{{ archiveFile.name }}</span> ({{ Math.ceil(archiveFile.size / 1024) }} KiB)</div>
        </div>

        <div v-else-if="sourceKind === 'nas'" class="rounded-xl border p-3 space-y-2" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
          <label class="block font-medium" style="color: var(--puq-text-muted);">NAS folder containing compose.yaml and optional .env</label>
          <div class="flex gap-2">
            <input v-model="nasPath" type="text" placeholder="/mnt/volumes/vol1/@shares/..." class="flex-1 rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <button type="button" class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="showDirPicker = true">
              <FolderInput class="w-3.5 h-3.5" /> Browse
            </button>
          </div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">Allowed paths: <code class="font-mono">@puq-docker-user</code>, <code class="font-mono">@shares/&lt;name&gt;</code>, or your home folder.</div>
        </div>

        <div v-else class="grid grid-cols-1 md:grid-cols-3 gap-3">
          <div class="md:col-span-2 space-y-1">
            <label class="font-semibold" style="color: var(--puq-text-muted);">compose.yaml</label>
            <textarea v-model="pasteYAML" rows="10" placeholder="services:&#10;  web:&#10;    image: nginx:alpine" class="w-full rounded-xl border p-3 font-mono text-[11px]" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
          </div>
          <div class="space-y-1">
            <label class="font-semibold" style="color: var(--puq-text-muted);">.env (optional)</label>
            <textarea v-model="pasteEnv" rows="10" placeholder="KEY=value" class="w-full rounded-xl border p-3 font-mono text-[11px]" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;" />
          </div>
        </div>

        <!-- Destination / options -->
        <div class="grid grid-cols-1 md:grid-cols-3 gap-3">
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Project Name</label>
            <input
              v-model="projectName"
              type="text"
              :placeholder="preview?.detected_name || 'e.g. immich-stack'"
              :disabled="importing || inspecting"
              class="w-full rounded-lg border px-3 py-1.5 font-mono"
              :class="duplicateName ? 'border-rose-500' : ''"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
            />
            <div class="mt-1 text-[10px]" :style="{ color: duplicateName ? '#f43f5e' : 'var(--puq-text-subtle)' }">
              {{ duplicateName ? 'A project with this name already exists.' : 'Lowercase letters, digits, ., _, - only. Leave empty to use the detected name.' }}
            </div>
          </div>
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Storage Location</label>
            <select v-model="pathMode" :disabled="importing || inspecting" class="w-full rounded-lg border px-2.5 py-1.5" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
              <option value="default">Default (@puq-docker-user)</option>
              <option value="share" v-if="sourceKind === 'nas'">Copy to Shared Folder</option>
              <option value="existing" v-if="sourceKind === 'nas'">Use source NAS folder</option>
              <option value="share" v-else>Shared Folder</option>
            </select>
          </div>
          <div v-if="pathMode === 'share'">
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Destination Folder</label>
            <div class="flex gap-1.5">
              <input v-model="customPath" type="text" :disabled="importing || inspecting" class="flex-1 min-w-0 rounded-lg border px-2.5 py-1.5 font-mono" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              <button type="button" :disabled="importing || inspecting" class="px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);" @click="showDirPicker = true">Browse</button>
            </div>
          </div>
        </div>

        <div class="flex flex-wrap gap-4">
          <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="autoCreateDirs" type="checkbox" :disabled="importing || inspecting" /> Auto-create missing bind-mount folders</label>
          <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="startNow" type="checkbox" :disabled="importing || inspecting" /> Start immediately</label>
        </div>

        <div class="flex flex-wrap items-center justify-end gap-2">
          <button
            type="button"
            :disabled="!canInspect"
            class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg border border-sky-500/40 text-sky-500 hover:bg-sky-500/10 font-medium cursor-pointer disabled:opacity-50"
            @click="inspectSource"
          >
            <PuqLoader variant="spinner" v-if="inspecting" class="w-3.5 h-3.5" />
            <RefreshCw v-else class="w-3.5 h-3.5" />
            <span>{{ inspecting ? 'Inspecting...' : 'Validate & Preview' }}</span>
          </button>
        </div>

        <!-- Preview -->
        <div v-if="preview" class="rounded-xl border p-3.5 space-y-3" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 font-semibold">
              <CheckCircle2 class="w-4 h-4 text-emerald-500" />
              <span>Validation Passed</span>
              <span class="px-2 py-0.5 rounded-full bg-emerald-500/15 text-emerald-500 text-[10px]">{{ preview.visual?.services?.length || 0 }} service(s)</span>
              <span v-if="preview.has_env" class="px-2 py-0.5 rounded-full bg-sky-500/15 text-sky-500 text-[10px]">.env included</span>
            </div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              Source: {{ preview.source }} · {{ preview.compose_file || 'compose.yaml' }} · Detected: <span class="font-mono">{{ preview.detected_name }}</span>
            </div>
          </div>

          <div v-if="warnings.length" class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 space-y-1">
            <div v-for="(w, i) in warnings" :key="i" class="flex items-start gap-1.5 text-amber-500">
              <AlertTriangle class="w-3.5 h-3.5 mt-0.5 shrink-0" />
              <span>{{ w }}</span>
            </div>
          </div>

          <div class="space-y-2">
            <div v-for="svc in preview.visual?.services || []" :key="svc.name" class="rounded-lg border p-2.5 space-y-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-mono font-semibold text-sky-500">{{ svc.name }}</span>
                <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ svc.image }}</span>
                <span v-if="serviceHealthcheck(svc)" class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-500 text-[10px]">
                  <Activity class="w-3 h-3" /> healthcheck
                </span>
                <span v-if="envCount(svc.environment)" class="px-1.5 py-0.5 rounded text-[10px]" style="background-color: var(--puq-bg-card); color: var(--puq-text-muted);">{{ envCount(svc.environment) }} env</span>
              </div>
              <div class="flex flex-wrap gap-x-4 gap-y-1 text-[11px]" style="color: var(--puq-text-muted);">
                <span v-if="svc.ports?.length">Ports: <span class="font-mono" style="color: var(--puq-text);">{{ svc.ports.map((p: any) => `${p.host_port || ''}${p.host_port ? '→' : ''}${p.container_port}/${p.protocol || 'tcp'}`).join(', ') }}</span></span>
                <span v-if="svc.volumes?.length">Volumes: <span class="font-mono" style="color: var(--puq-text);">{{ svc.volumes.map((v: any) => `${v.source}→${v.target}${v.read_only ? ' (ro)' : ''}`).join(', ') }}</span></span>
                <span v-if="svc.depends_on?.length">Depends on: <span class="font-mono" style="color: var(--puq-text);">{{ svc.depends_on.map((d: any) => d.service).join(', ') }}</span></span>
              </div>
              <div v-if="envCount(svc.environment)" class="flex flex-wrap gap-1">
                <span v-for="(val, key) in svc.environment" :key="key" class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border font-mono text-[10px]" style="border-color: var(--puq-border-strong);">
                  <span class="text-sky-500">{{ key }}</span>
                  <span style="color: var(--puq-text-muted);">=</span>
                  <span>{{ isSecretKey(String(key)) && !revealEnv ? '••••••••' : (String(val).length > 32 ? String(val).slice(0, 32) + '…' : val) }}</span>
                </span>
              </div>
            </div>
          </div>

          <div v-if="previewEnvLines.length" class="space-y-1">
            <div class="flex items-center justify-between">
              <span class="font-semibold" style="color: var(--puq-text-muted);">.env preview</span>
              <button type="button" class="inline-flex items-center gap-1 text-[11px] hover:underline cursor-pointer" style="color: var(--puq-text-muted);" @click="revealEnv = !revealEnv">
                <component :is="revealEnv ? EyeOff : Eye" class="w-3 h-3" />
                <span>{{ revealEnv ? 'Hide secrets' : 'Reveal secrets' }}</span>
              </button>
            </div>
            <pre class="rounded-lg border p-2.5 font-mono text-[10px] max-h-32 overflow-y-auto whitespace-pre-wrap" style="background-color: #0b1120; border-color: var(--puq-border-strong); color: #e2e8f0;">{{ previewEnvLines.join('\n') }}</pre>
          </div>
        </div>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          <template v-if="preview">Ready to import as <span class="font-mono font-semibold" style="color: var(--puq-text);">{{ projectName.trim() || preview.detected_name }}</span></template>
          <template v-else>Validate the source to preview services before importing.</template>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" :disabled="importing || inspecting" class="px-3 py-1.5 rounded-lg border cursor-pointer disabled:opacity-45" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);" @click="emit('close')">Cancel</button>
          <button
            type="button"
            :disabled="!canImport"
            class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-sky-600 hover:bg-sky-500 text-white font-semibold cursor-pointer disabled:opacity-50"
            @click="importProject"
          >
            <PuqLoader variant="spinner" v-if="importing" class="w-3.5 h-3.5" />
            <Upload v-else class="w-3.5 h-3.5" />
            <span>{{ importing ? 'Importing...' : 'Import Project' }}</span>
          </button>
        </div>
      </div>
      </div>
    </div>

    <VolumePickerModal
      v-if="showDirPicker"
      mode="directory"
      @close="showDirPicker = false"
      @select="onDirSelected"
    />
  </div>
</template>
