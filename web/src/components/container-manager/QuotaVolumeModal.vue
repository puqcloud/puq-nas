<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { HardDrive, X, AlertTriangle, FolderOpen, FileSearch, CheckCircle2 } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import VolumePickerModal from './VolumePickerModal.vue'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'

interface StorageVolume {
  volume_id: string
  name: string
  pool_name: string
  mount_path: string
  mounted: boolean
}

interface InspectResult {
  image_path: string
  suggested_name: string
  fs_type: string
  label?: string
  size_bytes: number
  actual_pool_bytes: number
  provisioning: string
  volume_id?: string
  volume_name?: string
  already_registered: boolean
  existing_id?: string
}

const props = defineProps<{
  mode: 'create' | 'resize' | 'move' | 'import' | 'relink'
  projectName?: string
  projects?: Array<{ id?: string; name: string }>
  existing?: {
    id: string
    name: string
    project_name?: string
    volume_id?: string
    image_path?: string
    fs_type: string
    quota_bytes: number
    used_bytes: number
  } | null
}>()

const emit = defineEmits<{
  close: []
  done: [created?: { mount_point: string; name: string }]
}>()

const dockerTaskStore = useDockerTaskStore()

const volumes = ref<StorageVolume[]>([])
const storagePools = ref<Array<{ id: string; name: string; type: string; path?: string; enabled: boolean; content_types?: string[] }>>([])
const locationMode = ref<'pool' | 'custom'>('pool')
const selectedStorageId = ref('')
const autoStopContainers = ref(true)
const volumesLoading = ref(false)
const fetchedProjects = ref<Array<{ id?: string; name: string }>>([])
const selectedVolumeId = ref('')
const name = ref('')
const projName = ref(props.projectName || 'shared')
const customDir = ref('')
const customDirOverridden = ref(false)
const showDirPicker = ref(false)
const showFilePicker = ref(false)
const sizeGiB = ref(10)
const fsType = ref<'btrfs' | 'ext4'>('btrfs')
const provisioning = ref<'thin' | 'thick'>('thin')

// Import & Relink state
const importImagePath = ref('')
const inspectLoading = ref(false)
const inspectResult = ref<InspectResult | null>(null)
const relocateToDefault = ref(false)
const mountNow = ref(true)

const busy = ref(false)
const error = ref('')

const selectedVolume = computed(() => volumes.value.find((v) => v.volume_id === selectedVolumeId.value) || null)

const defaultDirForSelection = computed(() => {
  const mp = selectedVolume.value?.mount_path
  if (!mp) return ''
  const cleanMp = mp.replace(/\/+$/, '')
  const proj = (projName.value || 'shared').trim() || 'shared'
  return `${cleanMp}/@puq-docker-user/${proj}/.vdisks`
})

const effectiveSaveDir = computed(() => {
  if (customDirOverridden.value && customDir.value.trim()) {
    return customDir.value.trim()
  }
  return defaultDirForSelection.value
})

const targetImagePreview = computed(() => {
  const dir = effectiveSaveDir.value
  const diskName = (props.mode === 'move' ? props.existing?.name : name.value.trim()) || '<name>'
  if (!dir) return ''
  return `${dir.replace(/\/+$/, '')}/${diskName}.img`
})

const projectOptions = computed(() => {
  const names = new Set<string>(['shared'])
  if (props.projectName) names.add(props.projectName)
  if (props.existing?.project_name) names.add(props.existing.project_name)
  for (const p of props.projects || fetchedProjects.value) {
    if (p.name) names.add(p.name)
  }
  return Array.from(names).sort((a, b) => (a === 'shared' ? -1 : b === 'shared' ? 1 : a.localeCompare(b)))
})

const modalTitle = computed(() => {
  if (props.mode === 'create') return 'Create Quota Volume (Virtual Disk)'
  if (props.mode === 'move') return `Move / Reassign Disk: ${props.existing?.name || ''}`
  if (props.mode === 'import') return 'Import Existing Quota Volume (.img)'
  if (props.mode === 'relink') return `Locate Missing Disk Image: ${props.existing?.name || ''}`
  return `Resize Quota Volume: ${props.existing?.name || ''}`
})

function sanitizeDiskSlug(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .replace(/\s+/g, '-')
    .replace(/[^a-z0-9_.-]/g, '')
    .replace(/^[-_.]+|[-_.]+$/g, '')
    .slice(0, 63)
}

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

watch([selectedVolumeId, projName], () => {
  if (!customDirOverridden.value && defaultDirForSelection.value) {
    customDir.value = defaultDirForSelection.value
  }
})

async function runInspect(path: string) {
  const clean = path.trim()
  if (!clean) {
    inspectResult.value = null
    return
  }
  inspectLoading.value = true
  error.value = ''
  try {
    const res = await apiJson<InspectResult>('/api/v1/docker/volumes/quota/inspect', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ image_path: clean }),
    })
    inspectResult.value = res
    if (props.mode === 'import' && !name.value.trim() && res.suggested_name) {
      name.value = res.suggested_name
    }
    if (res.already_registered && props.mode === 'import') {
      error.value = 'This disk image is already registered in Quota Volumes.'
    }
  } catch (e: unknown) {
    inspectResult.value = null
    error.value = e instanceof Error ? e.message : 'Failed to inspect disk image'
  } finally {
    inspectLoading.value = false
  }
}

onMounted(async () => {
  if (props.mode === 'resize' && props.existing) {
    sizeGiB.value = Math.max(1, Math.round(props.existing.quota_bytes / (1024 * 1024 * 1024)))
    return
  }
  if (props.mode === 'move' && props.existing) {
    projName.value = props.existing.project_name || 'shared'
    if (props.existing.image_path) {
      const parent = props.existing.image_path.replace(/\/[^/]+$/, '')
      if (!props.existing.image_path.includes('/@puq-docker-user/')) {
        customDirOverridden.value = true
        customDir.value = parent
      }
    }
  }
  if (props.mode === 'import' || props.mode === 'relink') {
    if (props.existing?.project_name) {
      projName.value = props.existing.project_name
    }
  }
  if (props.mode === 'resize' || props.mode === 'relink') {
    return
  }
  volumesLoading.value = true
  try {
    const reqs: Promise<any>[] = [apiJson<{ engine?: unknown; volumes?: StorageVolume[] }>('/api/v1/apps/engine')]
    if (!props.projects?.length) {
      reqs.push(apiJson<{ projects?: Array<{ id: string; name: string }> }>('/api/v1/docker/projects').catch(() => ({ projects: [] })))
    }
    const [engData, projData, stData] = await Promise.all([
      ...reqs,
      apiJson<{ storages?: any[] }>('/api/v1/docker/storages').catch(() => ({ storages: [] })),
    ])
    const pools = (stData?.storages || []).filter((s: any) => s.enabled && s.type !== 'pbs' && s.content_types?.includes('volumes'))
    storagePools.value = pools
    if (props.mode === 'move' && props.existing) {
      const curPath = props.existing.image_path || ''
      const matchedCur = pools.find((p: any) => p.path && curPath.startsWith(p.path.replace(/\/+$/, '') + '/'))
      if (customDirOverridden.value) {
        locationMode.value = 'custom'
      } else {
        locationMode.value = 'pool'
        const alt = pools.find((p: any) => !matchedCur || p.id !== matchedCur.id)
        selectedStorageId.value = (alt || pools[0])?.id || ''
      }
    } else if (pools.length > 0 && !selectedStorageId.value) {
      selectedStorageId.value = pools[0].id
    }
    const list = (engData?.volumes || []).filter((v: StorageVolume) => v.mounted)
    volumes.value = list
    if (props.mode === 'move' && props.existing?.volume_id && list.some((v: StorageVolume) => v.volume_id === props.existing?.volume_id)) {
      selectedVolumeId.value = props.existing.volume_id
    } else if (list.length > 0) {
      selectedVolumeId.value = list[0].volume_id
    }
    if (!customDirOverridden.value && defaultDirForSelection.value) {
      customDir.value = defaultDirForSelection.value
    }
    if (projData?.projects) {
      fetchedProjects.value = projData.projects
    }
  } catch {
    // ignore
  } finally {
    volumesLoading.value = false
  }
})

async function submit() {
  busy.value = true
  error.value = ''
  try {
    if (props.mode === 'create') {
      const bytes = Math.max(256 * 1024 * 1024, Math.round(sizeGiB.value * 1024 * 1024 * 1024))
      const useCustom = locationMode.value === 'custom' && Boolean(customDir.value.trim())
      await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/volumes/quota', {
        name: name.value.trim(),
        project_name: projName.value.trim() || 'shared',
        storage_id: useCustom ? '' : (selectedStorageId.value || ''),
        volume_id: useCustom ? '' : (selectedStorageId.value ? '' : selectedVolumeId.value),
        custom_dir: useCustom ? customDir.value.trim() : '',
        size_bytes: bytes,
        fs_type: fsType.value,
        provisioning: provisioning.value,
      })
      const diskSlug = sanitizeDiskSlug(name.value)
      const projSlug = sanitizeDiskSlug(projName.value) || 'shared'
      emit('done', diskSlug ? { mount_point: `/mnt/puq-docker-vdisks/${projSlug}/${diskSlug}`, name: diskSlug } : undefined)
    } else if (props.mode === 'move' && props.existing) {
      const useCustom = locationMode.value === 'custom' && Boolean(customDir.value.trim())
      await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/volumes/quota/${encodeURIComponent(props.existing.id)}/move`, {
        project_name: projName.value.trim() || 'shared',
        storage_id: useCustom ? '' : (selectedStorageId.value || ''),
        volume_id: useCustom ? '' : (selectedStorageId.value ? '' : selectedVolumeId.value),
        custom_dir: useCustom ? customDir.value.trim() : '',
        auto_stop_containers: autoStopContainers.value,
      })
      emit('done')
    } else if (props.mode === 'resize' && props.existing) {
      const bytes = Math.max(256 * 1024 * 1024, Math.round(sizeGiB.value * 1024 * 1024 * 1024))
      await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/volumes/quota/${encodeURIComponent(props.existing.id)}/resize`, {
        size_bytes: bytes,
      })
      emit('done')
    } else if (props.mode === 'import') {
      await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/volumes/quota/import', {
        image_path: importImagePath.value.trim(),
        name: name.value.trim(),
        project_name: projName.value.trim() || 'shared',
        relocate_to_default: relocateToDefault.value,
        mount_now: mountNow.value,
      })
      const diskSlug = sanitizeDiskSlug(name.value || inspectResult.value?.suggested_name || '')
      const projSlug = sanitizeDiskSlug(projName.value) || 'shared'
      emit('done', diskSlug ? { mount_point: `/mnt/puq-docker-vdisks/${projSlug}/${diskSlug}`, name: diskSlug } : undefined)
    } else if (props.mode === 'relink' && props.existing) {
      await dockerTaskStore.enqueueAsyncPost(`/api/v1/docker/volumes/quota/${encodeURIComponent(props.existing.id)}/relink`, {
        image_path: importImagePath.value.trim(),
      })
      emit('done')
    }
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'Operation failed'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!busy && emit('close')">
    <div
      class="relative w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <div>
      <div class="flex items-center justify-between px-5 py-3.5 border-b" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <div class="flex items-center gap-2 font-semibold text-sm">
          <HardDrive class="w-4 h-4 text-emerald-500" />
          <span>{{ modalTitle }}</span>
        </div>
        <button type="button" :disabled="busy" class="hover:opacity-80 cursor-pointer disabled:opacity-40" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>

      <div class="p-5 space-y-3.5 text-xs">
        <template v-if="mode === 'create'">
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Volume Name</label>
            <input
              v-model="name"
              type="text"
              :disabled="busy"
              placeholder="e.g. minio-data"
              class="w-full rounded-lg border px-3 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
            />
          </div>
        </template>

        <template v-if="mode === 'create' || mode === 'move'">
          <div class="grid grid-cols-2 gap-2">
            <button
              type="button"
              :disabled="busy"
              class="rounded-lg border px-3 py-1.5 font-medium cursor-pointer transition"
              :class="locationMode === 'pool' ? 'bg-[#0077e6] text-white border-[#0077e6]' : ''"
              :style="locationMode !== 'pool' ? 'border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);' : undefined"
              @click="locationMode = 'pool'"
            >
              Managed Storage Pool
            </button>
            <button
              type="button"
              :disabled="busy"
              class="rounded-lg border px-3 py-1.5 font-medium cursor-pointer transition"
              :class="locationMode === 'custom' ? 'bg-[#0077e6] text-white border-[#0077e6]' : ''"
              :style="locationMode !== 'custom' ? 'border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);' : undefined"
              @click="locationMode = 'custom'; customDirOverridden = true"
            >
              Custom NAS Folder
            </button>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div v-if="locationMode === 'pool'">
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Storage Pool</label>
              <select
                v-if="storagePools.length > 0"
                v-model="selectedStorageId"
                :disabled="busy"
                class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 disabled:opacity-60"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <option v-for="sp in storagePools" :key="sp.id" :value="sp.id">
                  {{ sp.name }} ({{ sp.type.toUpperCase() }})
                </option>
              </select>
              <select
                v-else
                v-model="selectedVolumeId"
                :disabled="busy || volumesLoading"
                class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 disabled:opacity-60"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <option v-if="volumesLoading" value="">Loading volumes...</option>
                <option v-for="v in volumes" :key="v.volume_id" :value="v.volume_id">
                  {{ v.name }} ({{ v.pool_name }})
                </option>
              </select>
            </div>
            <div v-else>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Save Folder (Directory on NAS)</label>
              <div class="flex items-center gap-2">
                <input
                  v-model="customDir"
                  type="text"
                  :disabled="busy"
                  placeholder="/mnt/volumes/.../@shares/docker"
                  class="flex-1 rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
                  style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
                  @input="customDirOverridden = true"
                />
                <button
                  type="button"
                  :disabled="busy"
                  class="px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer flex items-center gap-1 shrink-0"
                  style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                  @click="showDirPicker = true"
                >
                  <FolderOpen class="w-3.5 h-3.5 text-amber-500" />
                  <span>Browse...</span>
                </button>
              </div>
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Project Assignment</label>
              <select
                v-model="projName"
                :disabled="busy"
                class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <option v-for="pn in projectOptions" :key="pn" :value="pn">
                  {{ pn === 'shared' ? 'shared (Unassigned / Shared)' : pn }}
                </option>
              </select>
            </div>
          </div>

          <label v-if="mode === 'move'" class="flex items-center gap-2 cursor-pointer">
            <input v-model="autoStopContainers" type="checkbox" :disabled="busy" />
            <span>Automatically stop &amp; restart attached containers during move</span>
          </label>
        </template>

        <template v-if="mode === 'create'">
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Filesystem</label>
              <select
                v-model="fsType"
                :disabled="busy"
                class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <option value="btrfs">Btrfs (Online Grow & Shrink)</option>
                <option value="ext4">ext4 (Recommended for DBs)</option>
              </select>
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Provisioning</label>
              <select
                v-model="provisioning"
                :disabled="busy"
                class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <option value="thin">Thin (Sparse + TRIM)</option>
                <option value="thick">Thick (Preallocated)</option>
              </select>
            </div>
          </div>
        </template>

        <div v-if="mode === 'create' || mode === 'resize'">
          <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Quota Size (GiB)</label>
          <input
            v-model.number="sizeGiB"
            type="number"
            min="0.5"
            step="0.5"
            :disabled="busy"
            class="w-full rounded-lg border px-3 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
            style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
          />
        </div>

        <!-- Import / Relink Mode -->
        <template v-if="mode === 'import' || mode === 'relink'">
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Disk Image File (.img / .raw)</label>
            <div class="flex items-center gap-2">
              <input
                v-model="importImagePath"
                type="text"
                :disabled="busy"
                placeholder="/mnt/volumes/.../@shares/.../disk.img"
                class="flex-1 rounded-lg border px-3 py-1.5 font-mono focus:outline-none focus:border-sky-500"
                style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              />
              <button
                type="button"
                :disabled="busy"
                class="px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer flex items-center gap-1 shrink-0"
                style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
                @click="showFilePicker = true"
              >
                <FolderOpen class="w-3.5 h-3.5 text-amber-500" />
                <span>Browse .img...</span>
              </button>
              <button
                type="button"
                :disabled="busy || inspectLoading || !importImagePath.trim()"
                class="px-2.5 py-1.5 rounded-lg border hover:border-sky-500 cursor-pointer flex items-center gap-1 shrink-0 disabled:opacity-45"
                style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);"
                @click="runInspect(importImagePath)"
              >
                <PuqLoader variant="spinner" v-if="inspectLoading" class="w-3.5 h-3.5" />
                <FileSearch v-else class="w-3.5 h-3.5 text-sky-500" />
                <span>{{ inspectLoading ? 'Inspecting...' : 'Inspect' }}</span>
              </button>
            </div>
          </div>

          <div
            v-if="inspectResult"
            class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-3 space-y-1 text-[11px]"
          >
            <div class="flex items-center gap-1.5 font-semibold text-emerald-500">
              <CheckCircle2 class="w-3.5 h-3.5" />
              <span>Detected {{ inspectResult.fs_type.toUpperCase() }} Disk Image ({{ inspectResult.provisioning }})</span>
            </div>
            <div class="grid grid-cols-2 gap-1.5 pt-1" style="color: var(--puq-text-muted);">
              <div>Quota Size: <strong class="font-mono" style="color: var(--puq-text);">{{ formatBytes(inspectResult.size_bytes) }}</strong></div>
              <div>Pool Used: <strong class="font-mono" style="color: var(--puq-text);">{{ formatBytes(inspectResult.actual_pool_bytes) }}</strong></div>
              <div v-if="inspectResult.label">FS Label: <strong class="font-mono" style="color: var(--puq-text);">{{ inspectResult.label }}</strong></div>
              <div v-if="inspectResult.volume_name">Volume: <strong style="color: var(--puq-text);">{{ inspectResult.volume_name }}</strong></div>
            </div>
          </div>

          <template v-if="mode === 'import'">
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Volume Name</label>
                <input
                  v-model="name"
                  type="text"
                  :disabled="busy"
                  placeholder="e.g. legacy-db"
                  class="w-full rounded-lg border px-3 py-1.5 focus:outline-none focus:border-sky-500"
                  style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
                />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Project Assignment</label>
                <select
                  v-model="projName"
                  :disabled="busy"
                  class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500"
                  style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
                >
                  <option v-for="pn in projectOptions" :key="pn" :value="pn">
                    {{ pn === 'shared' ? 'shared (Unassigned / Shared)' : pn }}
                  </option>
                </select>
              </div>
            </div>

            <div class="space-y-1.5 pt-1">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="mountNow" type="checkbox" :disabled="busy" />
                <span>Mount immediately after import</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="relocateToDefault" type="checkbox" :disabled="busy" />
                <span>Move <code class="font-mono">.img</code> into project default NOCOW folder</span>
              </label>
            </div>
          </template>
        </template>

        <div
          v-if="mode === 'resize' && existing?.fs_type === 'ext4'"
          class="flex items-start gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-[11px] text-amber-500"
        >
          <AlertTriangle class="w-4 h-4 shrink-0 mt-0.5" />
          <span>Growing ext4 is online. Shrinking ext4 will briefly stop dependent containers, run e2fsck, resize, and restart them automatically.</span>
        </div>

        <InlineErrorAlert :message="error || null" />
      </div>

      <div class="flex justify-end gap-2 px-5 py-3 border-t" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
        <button
          type="button"
          :disabled="busy"
          class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer disabled:opacity-40"
          style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input); color: var(--puq-text);"
          @click="emit('close')"
        >
          Cancel
        </button>
        <button
          type="button"
          :disabled="busy || (mode === 'import' && Boolean(inspectResult?.already_registered))"
          class="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer disabled:opacity-50"
          @click="submit"
        >
          <PuqLoader variant="spinner" v-if="busy" class="w-3.5 h-3.5" />
          <span>{{
            busy
              ? 'Starting...'
              : mode === 'create'
                ? 'Create Disk'
                : mode === 'move'
                  ? 'Move in Background'
                  : mode === 'import'
                    ? 'Import Disk'
                    : mode === 'relink'
                      ? 'Relink & Mount'
                      : 'Apply Resize'
          }}</span>
        </button>
      </div>
      </div>
    </div>

    <VolumePickerModal
      v-if="showDirPicker"
      mode="directory"
      @close="showDirPicker = false"
      @select="(p) => { customDir = p.hostPath; customDirOverridden = true; showDirPicker = false }"
    />

    <VolumePickerModal
      v-if="showFilePicker"
      mode="file"
      :file-extensions="['.img', '.raw']"
      @close="showFilePicker = false"
      @select="(p) => { importImagePath = p.hostPath; showFilePicker = false; void runInspect(p.hostPath) }"
    />
  </div>
</template>
