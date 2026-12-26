<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Folder, FolderPlus, File, HardDrive, X } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import WindowLoaderOverlay from '../WindowLoaderOverlay.vue'

const props = defineProps<{
  open: boolean
  mode?: 'dir' | 'file'
  pickDirs?: boolean
  title?: string
  extensions?: string[]
}>()

const effectiveMode = computed<'dir' | 'file'>(() => props.mode || (props.pickDirs ? 'dir' : 'file'))

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'select', path: string): void
}>()

interface BrowseRoot {
  id: string
  name?: string
  label?: string
  volume_name?: string
  mount_path?: string
  real_path?: string
  path?: string
  free_bytes?: number
  kind: string
}
interface BrowseEntry {
  name: string
  path: string
  is_dir: boolean
  size_bytes: number
}

const roots = ref<BrowseRoot[]>([])
const activeRootId = ref('')
const currentPath = ref('')
const entries = ref<BrowseEntry[]>([])
const selectedPath = ref('')
const loading = ref(false)
const errText = ref('')
const newDirName = ref('')
const creatingDir = ref(false)

function rootPath(r: BrowseRoot): string {
  return (r.real_path || r.mount_path || r.path || '').replace(/\/+$/, '')
}

function isRootActive(r: BrowseRoot): boolean {
  if (activeRootId.value && r.id === activeRootId.value) return true
  const rp = rootPath(r)
  if (!rp || !currentPath.value) return false
  return currentPath.value === rp || currentPath.value.startsWith(rp + '/')
}

const activeRootPath = computed(() => {
  const byId = roots.value.find((r) => r.id === activeRootId.value)
  if (byId) return rootPath(byId)
  const byPrefix = roots.value.find((r) => {
    const rp = rootPath(r)
    return rp && (currentPath.value === rp || currentPath.value.startsWith(rp + '/'))
  })
  return byPrefix ? rootPath(byPrefix) : ''
})

const canGoUp = computed(() => {
  if (!currentPath.value || currentPath.value === '/') return false
  if (activeRootPath.value && currentPath.value === activeRootPath.value) return false
  return true
})

function formatFree(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  const gib = bytes / (1024 ** 3)
  return gib >= 1024 ? `${(gib / 1024).toFixed(1)} TiB free` : `${gib.toFixed(1)} GiB free`
}

async function loadRoots() {
  loading.value = true
  errText.value = ''
  try {
    const res = await fetch('/api/v1/vms/fs/roots', { credentials: 'include' })
    const data = await res.json()
    roots.value = Array.isArray(data.roots) ? data.roots : []
    if (roots.value.length > 0 && !currentPath.value) {
      await selectRoot(roots.value[0])
    }
  } catch (err) {
    errText.value = err instanceof Error ? err.message : 'Failed to load NAS roots'
  } finally {
    loading.value = false
  }
}

async function selectRoot(r: BrowseRoot) {
  activeRootId.value = r.id
  await openDir(rootPath(r))
}

async function openDir(path: string) {
  const clean = path.replace(/\/+$/, '') || '/'
  currentPath.value = clean
  selectedPath.value = effectiveMode.value === 'dir' ? clean : ''
  loading.value = true
  errText.value = ''
  try {
    const res = await fetch(`/api/v1/vms/fs/list?path=${encodeURIComponent(clean)}`, { credentials: 'include' })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || 'Failed to list directory')
    entries.value = Array.isArray(data.entries) ? data.entries : []
  } catch (err) {
    errText.value = err instanceof Error ? err.message : 'Directory list failed'
    entries.value = []
  } finally {
    loading.value = false
  }
}

const visibleEntries = computed(() => {
  return entries.value.filter((ent) => {
    if (ent.is_dir) return true
    if (effectiveMode.value === 'dir') return false
    if (!props.extensions || props.extensions.length === 0) return true
    const low = ent.name.toLowerCase()
    return props.extensions.some((ext) => low.endsWith(ext.toLowerCase()))
  })
})

function goUp() {
  if (!canGoUp.value) return
  const idx = currentPath.value.lastIndexOf('/')
  const parent = idx <= 0 ? '/' : currentPath.value.slice(0, idx)
  if (activeRootPath.value && parent.length < activeRootPath.value.length) {
    void openDir(activeRootPath.value)
    return
  }
  void openDir(parent)
}

async function createSubfolder() {
  if (!currentPath.value || !newDirName.value.trim()) return
  creatingDir.value = true
  errText.value = ''
  try {
    const res = await fetch('/api/v1/vms/fs/mkdir', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: currentPath.value, name: newDirName.value.trim() }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || 'Failed to create folder')
    newDirName.value = ''
    await openDir(data.path || currentPath.value)
  } catch (err) {
    errText.value = err instanceof Error ? err.message : 'Create folder failed'
  } finally {
    creatingDir.value = false
  }
}

function confirmPick() {
  const chosen = selectedPath.value || (effectiveMode.value === 'dir' ? currentPath.value : '')
  if (!chosen) return
  emit('select', chosen)
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      activeRootId.value = ''
      currentPath.value = ''
      selectedPath.value = ''
      void loadRoots()
    }
  },
  { immediate: true }
)
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-[70] flex items-center justify-center p-4 puq-modal-backdrop"
    @click.self="!creatingDir && emit('close')"
  >
    <div
      class="relative flex h-[540px] w-full max-w-3xl flex-col overflow-hidden rounded-xl border shadow-2xl"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <WindowLoaderOverlay :loading="loading || creatingDir" :label="creatingDir ? 'Creating folder...' : 'Loading directory...'" />
      <div
        class="flex items-center justify-between border-b px-4 py-3"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
      >
        <div class="text-sm font-semibold">{{ title || (effectiveMode === 'dir' ? 'Select NAS Folder' : 'Select File from NAS') }}</div>
        <button type="button" class="rounded p-1 hover:opacity-80 cursor-pointer" @click="emit('close')">
          <X class="h-4 w-4" />
        </button>
      </div>

      <div class="flex flex-1 min-h-0">
        <!-- Roots Sidebar -->
        <div
          class="w-56 shrink-0 overflow-y-auto border-r p-2 space-y-1"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
        >
          <div class="px-2 py-1 text-[10px] font-semibold uppercase tracking-wider" style="color: var(--puq-text-muted);">
            NAS Volumes &amp; Stores
          </div>
          <button
            v-for="r in roots"
            :key="r.id"
            type="button"
            class="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-left text-xs transition cursor-pointer"
            :class="isRootActive(r) ? 'bg-[#0077e6] text-white' : 'hover:opacity-85'"
            :style="!isRootActive(r) ? { backgroundColor: 'var(--puq-bg-card)' } : undefined"
            @click="selectRoot(r)"
          >
            <HardDrive class="h-3.5 w-3.5 shrink-0" />
            <div class="min-w-0 flex-1">
              <div class="truncate font-medium">{{ r.name || r.label }}</div>
              <div v-if="r.free_bytes" class="text-[10px] opacity-75">{{ formatFree(r.free_bytes) }}</div>
            </div>
          </button>
        </div>

        <!-- Directory Contents -->
        <div class="flex flex-1 flex-col min-w-0">
          <div
            class="flex items-center gap-2 border-b px-3 py-2 text-xs"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          >
            <button
              type="button"
              :disabled="!canGoUp"
              class="rounded border px-2 py-1 text-[11px] hover:opacity-85 disabled:opacity-40 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="goUp"
            >
              Up
            </button>
            <input
              v-model="currentPath"
              type="text"
              class="flex-1 rounded border px-2 py-1 font-mono text-[11px]"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              @keydown.enter="openDir(currentPath)"
            />
          </div>

          <div v-if="errText" class="bg-rose-500/15 px-3 py-1.5 text-[11px] text-rose-400">
            {{ errText }}
          </div>

          <div class="flex-1 overflow-y-auto p-2 space-y-1">
            <div v-if="loading" class="flex items-center justify-center gap-2 p-4 text-xs" style="color: var(--puq-text-muted);">
              <PuqLoader variant="spinner" size="sm" />
              <span>Loading...</span>
            </div>
            <div v-else-if="visibleEntries.length === 0" class="p-4 text-center text-xs" style="color: var(--puq-text-muted);">
              Empty folder.
            </div>
            <button
              v-for="ent in visibleEntries"
              :key="ent.path"
              type="button"
              class="flex w-full items-center justify-between rounded-lg border px-3 py-1.5 text-left text-xs transition cursor-pointer"
              :class="selectedPath === ent.path ? 'border-[#0077e6] bg-[#0077e6]/15' : 'border-transparent hover:border-[var(--puq-border)]'"
              @click="selectedPath = ent.path"
              @dblclick="ent.is_dir ? openDir(ent.path) : confirmPick()"
            >
              <div class="flex items-center gap-2 min-w-0">
                <Folder v-if="ent.is_dir" class="h-4 w-4 shrink-0 text-amber-400" />
                <File v-else class="h-4 w-4 shrink-0 text-sky-400" />
                <span class="truncate">{{ ent.name }}</span>
              </div>
              <span v-if="!ent.is_dir" class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                {{ (ent.size_bytes / (1024 * 1024)).toFixed(1) }} MB
              </span>
            </button>
          </div>

          <div
            v-if="effectiveMode === 'dir'"
            class="flex items-center gap-2 border-t px-3 py-2 text-xs"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          >
            <input
              v-model="newDirName"
              type="text"
              placeholder="New folder name..."
              class="flex-1 rounded border px-2 py-1 text-xs"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              @keydown.enter="createSubfolder"
            />
            <button
              type="button"
              :disabled="creatingDir || !newDirName.trim()"
              class="inline-flex items-center gap-1 rounded border px-2.5 py-1 text-xs font-medium disabled:opacity-50 cursor-pointer"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
              @click="createSubfolder"
            >
              <PuqLoader v-if="creatingDir" variant="spinner" size="xs" />
              <FolderPlus v-else class="h-3.5 w-3.5" />
              <span>Create Folder</span>
            </button>
          </div>
        </div>
      </div>

      <div
        class="flex items-center justify-between border-t px-4 py-2.5 text-xs"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
      >
        <div class="truncate font-mono text-[11px]" style="color: var(--puq-text-muted);">
          Selected: {{ selectedPath || currentPath || '—' }}
        </div>
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="rounded-lg border px-3 py-1.5 font-medium cursor-pointer"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
            @click="emit('close')"
          >
            Cancel
          </button>
          <button
            type="button"
            :disabled="!(selectedPath || (effectiveMode === 'dir' && currentPath))"
            class="rounded-lg bg-[#0077e6] px-4 py-1.5 font-semibold text-white hover:bg-[#0066cc] disabled:opacity-50 cursor-pointer"
            @click="confirmPick"
          >
            Select
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
