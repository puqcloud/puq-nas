<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Folder, FolderPlus, File as FileIcon, RefreshCw, HardDrive, X, Check } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'

interface BrowseRoot {
  id: string
  name: string
  real_path: string
  kind?: string
  free_bytes?: number
}

interface BrowseEntry {
  name: string
  path: string
  is_dir: boolean
  size_bytes?: number
  is_disk_image?: boolean
}

interface QuotaVolumeItem {
  id: string
  name: string
  project_name: string
  mount_point: string
  fs_type: string
  provisioning: string
  quota_bytes: number
  used_bytes: number
  status?: string
  attached_containers?: Array<{ name: string; state: string }>
}

const props = defineProps<{
  projectPath?: string
  mode?: 'mount' | 'directory' | 'file'
  fileExtensions?: string[]
}>()

const emit = defineEmits<{
  close: []
  select: [payload: { hostPath: string; containerPath: string; readOnly: boolean; type: 'bind' }]
  openQuotaVolume: []
}>()

const effectiveMode = computed(() => props.mode || 'mount')
const activeTab = ref<'nas' | 'quota'>('nas')
const roots = ref<BrowseRoot[]>([])
const activeRootPath = ref('')
const currentPath = ref('')
const entries = ref<BrowseEntry[]>([])
const quotaVolumes = ref<QuotaVolumeItem[]>([])
const loading = ref(false)
const error = ref('')
const selectedHostPath = ref('')
const selectedIsDir = ref(true)
const containerPath = ref('/data')
const readOnly = ref(false)
const creatingDir = ref(false)
const creatingDirBusy = ref(false)
const newDirName = ref('')

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, { credentials: 'include', ...init })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data as T
}

function matchesExt(name: string): boolean {
  if (!props.fileExtensions?.length) return true
  const low = name.toLowerCase()
  return props.fileExtensions.some((ext) => low.endsWith(ext.toLowerCase()))
}

const canGoUp = computed(() => {
  if (!currentPath.value || !activeRootPath.value) return false
  return currentPath.value.length > activeRootPath.value.length && currentPath.value.startsWith(activeRootPath.value + '/')
})

const canConfirm = computed(() => {
  const hp = (selectedHostPath.value || '').trim()
  if (!hp) return false
  if (effectiveMode.value === 'file') {
    return !selectedIsDir.value && matchesExt(hp)
  }
  return true
})

async function loadRoots() {
  loading.value = true
  error.value = ''
  try {
    const data = await apiJson<{ roots: BrowseRoot[] }>('/api/v1/docker/fs/roots')
    roots.value = data.roots || []
    if (roots.value.length > 0 && !currentPath.value) {
      await selectRoot(roots.value[0])
    } else if (currentPath.value) {
      await openDir(currentPath.value)
    }
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Failed to load NAS folders'
  } finally {
    loading.value = false
  }
}

async function selectRoot(r: BrowseRoot) {
  activeRootPath.value = r.real_path
  await openDir(r.real_path)
}

async function loadQuotaVolumes() {
  if (effectiveMode.value !== 'mount') return
  loading.value = true
  error.value = ''
  try {
    const data = await apiJson<{ volumes: QuotaVolumeItem[] }>('/api/v1/docker/volumes/quota')
    quotaVolumes.value = data.volumes || []
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Failed to load quota volumes'
  } finally {
    loading.value = false
  }
}

async function openDir(path: string) {
  loading.value = true
  error.value = ''
  try {
    const qs = new URLSearchParams({ path })
    const data = await apiJson<{ entries: BrowseEntry[] }>(`/api/v1/docker/fs/list?${qs.toString()}`)
    currentPath.value = path
    if (effectiveMode.value !== 'file') {
      selectedHostPath.value = path
      selectedIsDir.value = true
    } else {
      selectedHostPath.value = ''
      selectedIsDir.value = true
    }
    entries.value = data.entries || []
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Failed to list directory'
  } finally {
    loading.value = false
  }
}

function goUp() {
  if (!canGoUp.value) return
  const parts = currentPath.value.split('/').filter(Boolean)
  parts.pop()
  const next = '/' + parts.join('/')
  if (next.length >= activeRootPath.value.length) {
    void openDir(next)
  }
}

async function createFolder() {
  const name = newDirName.value.trim()
  if (!name || !currentPath.value || creatingDirBusy.value) return
  creatingDirBusy.value = true
  error.value = ''
  try {
    const created = await apiJson<BrowseEntry>('/api/v1/docker/fs/mkdir', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ parent_path: currentPath.value, name }),
    })
    newDirName.value = ''
    creatingDir.value = false
    await openDir(currentPath.value)
    if (created?.path && effectiveMode.value !== 'file') {
      selectedHostPath.value = created.path
      selectedIsDir.value = true
    }
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Failed to create folder'
  } finally {
    creatingDirBusy.value = false
  }
}

function selectEntry(entry: BrowseEntry) {
  if (effectiveMode.value === 'file' && entry.is_dir) {
    void openDir(entry.path)
    return
  }
  if (effectiveMode.value === 'file' && !matchesExt(entry.name)) {
    return
  }
  selectedHostPath.value = entry.path
  selectedIsDir.value = entry.is_dir
}

function selectQuotaVolume(v: QuotaVolumeItem) {
  selectedHostPath.value = v.mount_point
  selectedIsDir.value = true
  if (effectiveMode.value === 'mount' && (!containerPath.value || containerPath.value === '/data' || containerPath.value.startsWith('/data/'))) {
    containerPath.value = `/data/${v.name}`
  }
}

function confirmSelection() {
  if (!canConfirm.value) return
  const hp = selectedHostPath.value.trim()
  if (!hp) return
  emit('select', {
    hostPath: hp,
    containerPath: containerPath.value.trim() || '/data',
    readOnly: readOnly.value,
    type: 'bind',
  })
}

onMounted(() => {
  void loadRoots()
  if (effectiveMode.value === 'mount') {
    void loadQuotaVolumes()
  }
})
</script>

<template>
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" @click.self="emit('close')">
    <div
      class="w-full max-w-2xl rounded-2xl border shadow-2xl overflow-hidden flex flex-col max-h-[82vh]"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <div class="flex items-center gap-2 font-semibold text-sm">
          <Folder class="w-4 h-4 text-sky-500" />
          <span>
            {{
              effectiveMode === 'directory'
                ? 'Select NAS Directory'
                : effectiveMode === 'file'
                  ? 'Select Virtual Disk Image (.img / .raw)'
                  : 'Mount NAS Folder, File or Quota Disk'
            }}
          </span>
        </div>
        <button type="button" class="hover:opacity-80 cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>

      <!-- Tab Switcher (only shown in mount mode) -->
      <div v-if="effectiveMode === 'mount'" class="flex items-center gap-2 px-4 pt-3 pb-2 border-b" style="border-color: var(--puq-border);">
        <button
          type="button"
          class="flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs border cursor-pointer transition"
          :class="activeTab === 'nas' ? 'bg-sky-500/20 border-sky-500 text-sky-500 font-semibold' : 'hover:border-sky-500'"
          :style="activeTab === 'nas' ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }"
          @click="activeTab = 'nas'"
        >
          <Folder class="w-3.5 h-3.5" />
          <span>NAS Folders &amp; Files</span>
        </button>
        <button
          type="button"
          class="flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs border cursor-pointer transition"
          :class="activeTab === 'quota' ? 'bg-emerald-500/20 border-emerald-500 text-emerald-500 font-semibold' : 'hover:border-emerald-500'"
          :style="activeTab === 'quota' ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }"
          @click="activeTab = 'quota'; loadQuotaVolumes()"
        >
          <HardDrive class="w-3.5 h-3.5" />
          <span>Quota Volumes ({{ quotaVolumes.length }})</span>
        </button>
      </div>

      <div class="p-4 space-y-3 overflow-y-auto flex-1">
        <template v-if="activeTab === 'nas'">
          <div class="flex flex-wrap items-center gap-2">
            <button
              v-for="r in roots"
              :key="r.id"
              type="button"
              class="px-2.5 py-1 rounded-lg text-xs border transition cursor-pointer"
              :class="activeRootPath === r.real_path ? 'bg-sky-500/20 border-sky-500 text-sky-500 font-semibold' : 'hover:border-sky-500'"
              :style="activeRootPath === r.real_path ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-muted)', color: 'var(--puq-text)' }"
              @click="selectRoot(r)"
            >
              {{ r.name }}
            </button>
          </div>

          <div class="flex items-center gap-2">
            <button
              type="button"
              :disabled="!canGoUp"
              class="px-2.5 py-1.5 rounded-lg border text-xs cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
              style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
              @click="goUp"
            >
              Up
            </button>
            <input
              v-model="selectedHostPath"
              type="text"
              class="flex-1 rounded-lg border px-3 py-1.5 text-xs font-mono focus:outline-none focus:border-sky-500"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              placeholder="/mnt/volumes/.../@puq-docker-user/..."
            />
            <button
              type="button"
              class="p-1.5 rounded-lg border cursor-pointer"
              style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
              title="Refresh"
              @click="currentPath ? openDir(currentPath) : loadRoots()"
            >
              <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': loading }" />
            </button>
            <button
              v-if="effectiveMode !== 'file'"
              type="button"
              class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border text-xs cursor-pointer"
              style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
              @click="creatingDir = !creatingDir"
            >
              <FolderPlus class="w-3.5 h-3.5" />
              <span>New Folder</span>
            </button>
          </div>

          <div v-if="creatingDir" class="flex items-center gap-2 p-2.5 rounded-xl border" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);">
            <input
              v-model="newDirName"
              type="text"
              :disabled="creatingDirBusy"
              class="flex-1 rounded-lg border px-2.5 py-1 text-xs"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              placeholder="New folder name"
              @keyup.enter="createFolder"
            />
            <button
              type="button"
              :disabled="creatingDirBusy || !newDirName.trim()"
              class="inline-flex items-center gap-1.5 px-3 py-1 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-medium cursor-pointer disabled:opacity-50"
              @click="createFolder"
            >
              <PuqLoader variant="spinner" v-if="creatingDirBusy" class="w-3 h-3" />
              <span>{{ creatingDirBusy ? 'Creating...' : 'Create' }}</span>
            </button>
          </div>

          <InlineErrorAlert :message="error || null" />

          <div class="rounded-xl border overflow-hidden max-h-56 overflow-y-auto" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
            <div v-if="loading && entries.length === 0" class="p-6 flex items-center justify-center gap-2 text-xs" style="color: var(--puq-text-muted);">
              <PuqLoader variant="spinner" class="w-4 h-4" />
              <span>Loading folders...</span>
            </div>
            <div v-else-if="entries.length === 0" class="p-6 text-center text-xs" style="color: var(--puq-text-muted);">
              Empty directory
            </div>
            <div
              v-for="entry in entries"
              :key="entry.path"
              class="flex items-center justify-between px-3 py-2 text-xs border-b last:border-b-0 cursor-pointer transition"
              :class="[
                selectedHostPath === entry.path ? 'bg-sky-500/15' : 'hover:bg-sky-500/5',
                effectiveMode === 'file' && !entry.is_dir && !matchesExt(entry.name) ? 'opacity-40 cursor-not-allowed' : '',
              ]"
              style="border-color: var(--puq-border);"
              @click="selectEntry(entry)"
              @dblclick="entry.is_dir ? openDir(entry.path) : confirmSelection()"
            >
              <div class="flex items-center gap-2 min-w-0">
                <Folder v-if="entry.is_dir" class="w-4 h-4 text-amber-500 shrink-0" />
                <HardDrive v-else-if="entry.is_disk_image" class="w-4 h-4 text-emerald-500 shrink-0" />
                <FileIcon v-else class="w-4 h-4 shrink-0" style="color: var(--puq-text-muted);" />
                <span class="truncate">{{ entry.name }}</span>
              </div>
              <span class="text-[11px] font-mono shrink-0" style="color: var(--puq-text-muted);">
                {{ entry.is_dir ? 'DIR' : entry.size_bytes ? formatBytes(entry.size_bytes) : 'FILE' }}
              </span>
            </div>
          </div>
        </template>

        <template v-else>
          <InlineErrorAlert :message="error || null" />
          <div class="rounded-xl border overflow-hidden max-h-64 overflow-y-auto" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-card);">
            <div v-if="loading && quotaVolumes.length === 0" class="p-6 flex items-center justify-center gap-2 text-xs" style="color: var(--puq-text-muted);">
              <PuqLoader variant="spinner" class="w-4 h-4" />
              <span>Loading quota volumes...</span>
            </div>
            <div v-else-if="quotaVolumes.length === 0" class="p-6 text-center text-xs" style="color: var(--puq-text-muted);">
              No Quota Volumes created yet. Click "+ Add Quota Volume" below to create one.
            </div>
            <div
              v-for="v in quotaVolumes"
              :key="v.id"
              class="flex items-center justify-between gap-3 px-3.5 py-2.5 text-xs border-b last:border-b-0 cursor-pointer transition"
              :class="selectedHostPath === v.mount_point ? 'bg-emerald-500/15' : 'hover:bg-emerald-500/5'"
              style="border-color: var(--puq-border);"
              @click="selectQuotaVolume(v)"
              @dblclick="selectQuotaVolume(v); confirmSelection()"
            >
              <div class="min-w-0 space-y-0.5">
                <div class="flex items-center gap-2">
                  <HardDrive class="w-3.5 h-3.5 text-emerald-500 shrink-0" />
                  <span class="font-semibold">{{ v.name }}</span>
                  <span class="px-1.5 py-0.5 rounded text-[10px] bg-sky-500/15 text-sky-500">{{ v.project_name }}</span>
                  <span class="text-[10px] uppercase font-mono" style="color: var(--puq-text-muted);">{{ v.fs_type }} · {{ v.provisioning }}</span>
                </div>
                <div class="text-[11px] font-mono truncate" style="color: var(--puq-text-muted);">{{ v.mount_point }}</div>
              </div>
              <div class="text-right shrink-0 space-y-0.5">
                <div class="font-mono text-[11px]">{{ formatBytes(v.used_bytes) }} / {{ formatBytes(v.quota_bytes) }}</div>
                <div v-if="v.attached_containers?.length" class="text-[10px] text-emerald-500">
                  Used by: {{ v.attached_containers.map((c) => c.name).join(', ') }}
                </div>
                <div v-else class="text-[10px]" style="color: var(--puq-text-subtle);">Unattached</div>
              </div>
            </div>
          </div>
        </template>

        <div v-if="effectiveMode === 'mount'" class="grid grid-cols-1 sm:grid-cols-3 gap-3 pt-1">
          <div class="sm:col-span-2">
            <label class="block text-[11px] mb-1 font-medium" style="color: var(--puq-text-muted);">Container Mount Path</label>
            <input
              v-model="containerPath"
              type="text"
              class="w-full rounded-lg border px-3 py-1.5 text-xs font-mono focus:outline-none focus:border-sky-500"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              placeholder="/data"
            />
          </div>
          <div>
            <label class="block text-[11px] mb-1 font-medium" style="color: var(--puq-text-muted);">Access Mode</label>
            <select
              v-model="readOnly"
              class="w-full rounded-lg border px-2.5 py-1.5 text-xs focus:outline-none focus:border-sky-500"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
            >
              <option :value="false">Read / Write (rw)</option>
              <option :value="true">Read-Only (ro)</option>
            </select>
          </div>
        </div>
      </div>

      <div class="flex items-center justify-between px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <button
          v-if="effectiveMode === 'mount'"
          type="button"
          class="flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-emerald-500/50 bg-emerald-500/15 text-emerald-500 font-medium text-xs hover:bg-emerald-500/25 cursor-pointer"
          @click="emit('openQuotaVolume')"
        >
          <HardDrive class="w-3.5 h-3.5" />
          <span>+ Add Quota Volume</span>
        </button>
        <div v-else />
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer"
            style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);"
            @click="emit('close')"
          >
            Cancel
          </button>
          <button
            type="button"
            :disabled="!canConfirm"
            class="flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
            @click="confirmSelection"
          >
            <Check class="w-3.5 h-3.5" />
            <span>Select</span>
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
