<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import {
  Archive,
  ArrowDownToLine,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  ArrowUpFromLine,
  Check,
  ChevronDown,
  ChevronRight,
  Columns3,
  Copy,
  Edit3,
  File as FileIcon,
  FileArchive,
  FileCode2,
  FileImage,
  FileText,
  Folder,
  FolderInput,
  FolderOpen,
  FolderPlus,
  HardDrive,
  Home,
  Info,
  LayoutGrid,
  List,
  Lock,
  MoreHorizontal,
  PackageOpen,
  RefreshCw,
  Search,
  Server,
  Settings as SettingsIcon,
  ShieldCheck,
  Trash2,
  Upload,
  Usb,
  Users,
  X,
} from 'lucide-vue-next'
import PuqLoader from '../components/PuqLoader.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import ActionButton from '../components/ActionButton.vue'
import { useFileTaskStore } from '../desktop/useFileTaskStore'
import type {
  FileConflictItem,
  FileEntry,
  FileProperties,
  FileRoot,
  RuntimeState,
} from '../desktop/types'

const props = defineProps<{ state: RuntimeState; initialSection?: string }>()

function normalizeVirtualTarget(raw?: string): string {
  const trimmed = (raw || '').trim()
  if (!trimmed) return ''
  return trimmed.startsWith('/') ? trimmed : '/' + trimmed
}

// Navigation & roots
const roots = ref<FileRoot[]>([])
const currentRoot = ref<FileRoot | null>(null)
const currentPath = ref('')
const entries = ref<FileEntry[]>([])
const loadingRoots = ref(false)
const loadingDir = ref(false)
const listError = ref('')

// History stack
const historyStack = ref<string[]>([])
const historyIndex = ref(-1)

// Path editing & search
const editingPath = ref(false)
const pathInput = ref('')
const searchQuery = ref('')
let searchTimer: number | undefined

// View & Columns & Sort
const viewMode = ref<'list' | 'tile'>('list')
const sortBy = ref<'name' | 'size' | 'type' | 'modified'>('name')
const sortAsc = ref(true)
const showColumnsMenu = ref(false)
const optionalCols = reactive({
  created: false,
  accessed: false,
  owner: false,
  group: false,
  mode: false,
})

// Selection
const selectedPaths = ref<Set<string>>(new Set())

// Toolbar dropdowns
const showCreateMenu = ref(false)
const showUploadMenu = ref(false)
const showActionMenu = ref(false)

// Tree sidebar state
interface TreeNode {
  path: string
  name: string
  expanded: boolean
  loading: boolean
  loaded: boolean
  children: { path: string; name: string }[]
}
const treeNodes = reactive<Record<string, TreeNode>>({})
const treeRootOpen = ref(true)

// Context menu
const contextMenu = reactive<{
  open: boolean
  x: number
  y: number
  entry: FileEntry | null
  treeItem: { path: string; name: string } | null
}>({
  open: false,
  x: 0,
  y: 0,
  entry: null,
  treeItem: null,
})

// Settings (Smart Drag & Drop + hidden files + admin volume roots)
type DropPolicy = 'overwrite' | 'skip' | 'keep_both' | 'ask'
const smartDropPolicy = ref<DropPolicy>(
  (localStorage.getItem('puqnas_fm_drop_policy') as DropPolicy) || 'ask'
)
const showSystemFiles = ref(localStorage.getItem('puqnas_fm_show_system') === 'true')
const isAdminUser = computed(() => Boolean(props.state?.is_admin || props.state?.role === 'admin'))
const showAdminVolumeRoots = ref(localStorage.getItem('puqnas_fm_admin_volumes') === 'true')
const showSettingsModal = ref(false)
const calculatedDirSizes = ref<Record<string, number>>({})
const calculatingSizes = ref(false)
const calculatingSinglePath = ref<Record<string, boolean>>({})
let dirSizeAbort: AbortController | null = null

function rootsApiUrl(): string {
  return isAdminUser.value && showAdminVolumeRoots.value
    ? '/api/v1/storage/files/roots?include_volumes=1'
    : '/api/v1/storage/files/roots'
}

// System-level Upload / Download / Background task store
const fileTaskStore = useFileTaskStore()

// Drag & Drop state
const externalDragOver = ref(false)
let externalDragCounter = 0
const internalDragSources = ref<string[]>([])
const dragOverTargetPath = ref('')
const dragHoverBadge = reactive({
  visible: false,
  x: 0,
  y: 0,
  targetName: '',
})
const dropMenu = reactive<{
  open: boolean
  x: number
  y: number
  targetPath: string
  targetName: string
  sources: string[]
}>({
  open: false,
  x: 0,
  y: 0,
  targetPath: '',
  targetName: '',
  sources: [],
})

// File inputs
const fileInputRef = ref<HTMLInputElement | null>(null)
const folderInputRef = ref<HTMLInputElement | null>(null)
const uploadConflictPolicy = ref<'overwrite' | 'skip' | 'keep_both'>('keep_both')
const uploadTargetDest = ref('')

// Modals
const createFolderModal = reactive({
  open: false,
  parentPath: '',
  name: '',
  busy: false,
  error: '',
})

const renameModal = reactive({
  open: false,
  path: '',
  name: '',
  busy: false,
  error: '',
})

const archiveModal = reactive({
  open: false,
  sources: [] as string[],
  name: '',
  format: 'zip' as 'zip' | 'tar.gz',
  busy: false,
  error: '',
})

const extractModal = reactive({
  open: false,
  source: '',
  destination: '',
  conflictPolicy: 'overwrite' as 'overwrite' | 'skip' | 'keep_both',
  pickerCurrent: '',
  pickerEntries: [] as FileEntry[],
  pickerLoading: false,
  busy: false,
  error: '',
})

const destModal = reactive({
  open: false,
  mode: 'copy' as 'copy' | 'move',
  sources: [] as string[],
  selectedDest: '',
  pickerCurrent: '',
  pickerEntries: [] as FileEntry[],
  pickerLoading: false,
  busy: false,
  error: '',
})

const conflictModal = reactive<{
  open: boolean
  mode: 'copy' | 'move' | 'upload'
  sources: string[]
  destination: string
  conflicts: FileConflictItem[]
  pendingUpload?: { file: File; relativePath: string }[]
  busy: boolean
  error: string
}>({
  open: false,
  mode: 'copy',
  sources: [],
  destination: '',
  conflicts: [],
  busy: false,
  error: '',
})

const deleteModal = reactive({
  open: false,
  paths: [] as string[],
  permanent: false,
  recycleEnabled: true,
  busy: false,
  error: '',
})

const propertiesModal = reactive<{
  open: boolean
  loading: boolean
  saving: boolean
  error: string
  tab: 'general' | 'permission'
  data: FileProperties | null
  editName: string
  editMode: string
  recursive: boolean
  copiedLink: boolean
}>({
  open: false,
  loading: false,
  saving: false,
  error: '',
  tab: 'general',
  data: null,
  editName: '',
  editMode: '',
  recursive: false,
  copiedLink: false,
})

// Computed helpers
const isReadOnly = computed(() => currentRoot.value?.permission === 'read_only')

const selectedEntries = computed(() =>
  entries.value.filter((e) => selectedPaths.value.has(e.path))
)

const hasSelection = computed(() => selectedEntries.value.length > 0)
const singleSelected = computed(() =>
  selectedEntries.value.length === 1 ? selectedEntries.value[0] : null
)
const allSelected = computed(
  () => entries.value.length > 0 && selectedEntries.value.length === entries.value.length
)

const canGoBack = computed(() => historyIndex.value > 0)
const canGoForward = computed(() => historyIndex.value < historyStack.value.length - 1)
const canGoUp = computed(() => {
  if (!currentPath.value) return false
  const parts = currentPath.value.split('/').filter(Boolean)
  return parts.length > 1
})

const breadcrumbs = computed(() => {
  if (!currentPath.value) return []
  const parts = currentPath.value.split('/').filter(Boolean)
  return parts.map((name, idx) => ({
    name,
    path: '/' + parts.slice(0, idx + 1).join('/'),
  }))
})

function entryEffectiveSize(e: FileEntry): number {
  if (!e.is_dir) return e.size_bytes
  const calc = calculatedDirSizes.value[e.path]
  return calc !== undefined ? calc : -1
}

const visibleEntries = computed(() => {
  let list = showSystemFiles.value ? entries.value.slice() : entries.value.filter((e) => !e.is_system)
  list.sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1
    let cmp = 0
    if (sortBy.value === 'name') {
      cmp = a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' })
    } else if (sortBy.value === 'size') {
      cmp = entryEffectiveSize(a) - entryEffectiveSize(b)
    } else if (sortBy.value === 'type') {
      cmp = a.file_type.localeCompare(b.file_type)
    } else {
      cmp = a.modified_at.localeCompare(b.modified_at)
    }
    return sortAsc.value ? cmp : -cmp
  })
  return list
})

const selectedSizeTotal = computed(() =>
  selectedEntries.value.reduce((acc, e) => acc + (e.is_dir ? 0 : e.size_bytes), 0)
)

const activeUploads = fileTaskStore.activeUploads
const activeCount = fileTaskStore.activeCount
const latestFloatingTask = fileTaskStore.latestFloatingTask
const latestFloatingUpload = fileTaskStore.latestFloatingUpload

// Utility functions
function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

function formatDate(iso: string): string {
  if (!iso) return '--'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleString()
}

function formatSpeed(bps: number): string {
  if (!bps || bps <= 0) return '0 B/s'
  return `${formatBytes(bps)}/s`
}

function rootIcon(kind: string) {
  switch (kind) {
    case 'user_home':
      return Home
    case 'homes_root':
      return Users
    case 'remote':
      return Server
    case 'external':
      return Usb
    case 'volume_root':
      return HardDrive
    default:
      return HardDrive
  }
}

function entryIcon(entry: FileEntry) {
  if (entry.is_dir) return entry.name === '#recycle' ? Trash2 : Folder
  const ext = entry.name.split('.').pop()?.toLowerCase() ?? ''
  if (entry.is_archive || ['zip', 'gz', 'tgz', 'tar'].includes(ext)) return FileArchive
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg', 'bmp'].includes(ext)) return FileImage
  if (['ts', 'js', 'vue', 'go', 'py', 'sh', 'json', 'yaml', 'yml', 'xml', 'html', 'css'].includes(ext)) {
    return FileCode2
  }
  if (['txt', 'md', 'log', 'csv', 'pdf', 'doc', 'docx'].includes(ext)) return FileText
  return FileIcon
}

function isArchiveName(name: string): boolean {
  const lower = name.toLowerCase()
  return (
    lower.endsWith('.zip') ||
    lower.endsWith('.tar.gz') ||
    lower.endsWith('.tgz') ||
    lower.endsWith('.tar')
  )
}

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init)
  const text = await res.text()
  let parsed: any = null
  try {
    parsed = text ? JSON.parse(text) : {}
  } catch {
    parsed = { error: text }
  }
  if (!res.ok) {
    throw new Error(parsed?.error || `HTTP ${res.status}`)
  }
  return parsed as T
}

function quotaPercent(used?: number, total?: number): number {
  if (!total || total <= 0 || !used || used <= 0) return 0
  return Math.min(100, (used / total) * 100)
}

function quotaBarColor(pct: number): string {
  if (pct >= 90) return 'bg-rose-500'
  if (pct >= 75) return 'bg-amber-500'
  return 'bg-sky-500'
}

function quotaTooltip(used?: number, total?: number, free?: number, volFree?: number): string {
  const u = used ?? 0
  const t = total ?? 0
  const f = free ?? 0
  if (t > 0) {
    const pct = quotaPercent(u, t).toFixed(1)
    let tip = `Used: ${formatBytes(u)} / Quota: ${formatBytes(t)} (${pct}%) — Remaining: ${formatBytes(f)}`
    if (volFree && volFree > 0) tip += ` · Volume free: ${formatBytes(volFree)}`
    return tip
  }
  if (f > 0) return `Volume free space: ${formatBytes(f)} (No quota limit)`
  return ''
}

function closeAllDropdowns() {
  showCreateMenu.value = false
  showUploadMenu.value = false
  showActionMenu.value = false
  showColumnsMenu.value = false
  contextMenu.open = false
  dropMenu.open = false
}

async function refreshRootQuotas() {
  try {
    const data = await apiJson<{ roots: FileRoot[] }>(rootsApiUrl())
    roots.value = data.roots ?? []
    if (currentRoot.value) {
      const updated = roots.value.find((r) => r.virtual_path === currentRoot.value?.virtual_path)
      if (updated) currentRoot.value = updated
    }
  } catch {
    // non-fatal quota refresh
  }
}

// Roots & Directory navigation
async function loadRoots(preservePath = false) {
  loadingRoots.value = true
  listError.value = ''
  try {
    const data = await apiJson<{ roots: FileRoot[] }>(rootsApiUrl())
    roots.value = data.roots ?? []
    for (const r of roots.value) {
      if (!treeNodes[r.virtual_path]) {
        treeNodes[r.virtual_path] = {
          path: r.virtual_path,
          name: r.name,
          expanded: false,
          loading: false,
          loaded: false,
          children: [],
        }
      }
    }
    if (roots.value.length === 0) {
      currentRoot.value = null
      currentPath.value = ''
      entries.value = []
      return
    }
    if (preservePath && currentPath.value) {
      await navigateTo(currentPath.value, false)
    } else if (props.initialSection) {
      const target = normalizeVirtualTarget(props.initialSection)
      await navigateTo(target, true)
      if (listError.value) {
        const parts = target.split('/').filter(Boolean)
        if (parts.length > 1) {
          await navigateTo('/' + parts[0], true)
        }
        if (listError.value) {
          await navigateTo(roots.value[0].virtual_path, true)
        }
      }
    } else {
      await navigateTo(roots.value[0].virtual_path, true)
    }
  } catch (err: any) {
    listError.value = err?.message || 'Failed to load shared folders.'
  } finally {
    loadingRoots.value = false
  }
}

async function navigateTo(path: string, recordHistory = true) {
  closeAllDropdowns()
  loadingDir.value = true
  listError.value = ''
  selectedPaths.value = new Set()
  try {
    const qs = new URLSearchParams({ path })
    if (searchQuery.value.trim()) qs.set('search', searchQuery.value.trim())
    const data = await apiJson<{ root: FileRoot; path: string; entries: FileEntry[] }>(
      `/api/v1/storage/files/list?${qs.toString()}`
    )
    currentRoot.value = data.root
    currentPath.value = data.path
    entries.value = data.entries ?? []

    // Update tree children cache for current node
    const node = treeNodes[data.path]
    if (node) {
      node.children = (data.entries ?? [])
        .filter((e) => e.is_dir && !e.is_system)
        .map((e) => ({ path: e.path, name: e.name }))
      node.loaded = true
    }

    if (recordHistory) {
      if (historyIndex.value < historyStack.value.length - 1) {
        historyStack.value = historyStack.value.slice(0, historyIndex.value + 1)
      }
      if (historyStack.value[historyStack.value.length - 1] !== data.path) {
        historyStack.value.push(data.path)
        historyIndex.value = historyStack.value.length - 1
      }
    }
    if (data.root?.kind !== 'volume_root') {
      void autoCalculateVisibleDirSizes(true)
    } else if (dirSizeAbort) {
      dirSizeAbort.abort()
      dirSizeAbort = null
    }
  } catch (err: any) {
    listError.value = err?.message || 'Failed to list folder.'
  } finally {
    loadingDir.value = false
  }
}

function goBack() {
  if (!canGoBack.value) return
  historyIndex.value--
  navigateTo(historyStack.value[historyIndex.value], false)
}

function goForward() {
  if (!canGoForward.value) return
  historyIndex.value++
  navigateTo(historyStack.value[historyIndex.value], false)
}

function goUp() {
  if (!canGoUp.value) return
  const parts = currentPath.value.split('/').filter(Boolean)
  parts.pop()
  navigateTo('/' + parts.join('/'), true)
}

async function reloadTreeNode(path: string) {
  const node = treeNodes[path]
  if (!node) return
  node.loading = true
  try {
    const qs = new URLSearchParams({ path })
    const data = await apiJson<{ entries: FileEntry[] }>(`/api/v1/storage/files/list?${qs.toString()}`)
    node.children = (data.entries ?? [])
      .filter((e) => e.is_dir && !e.is_system)
      .map((e) => ({ path: e.path, name: e.name }))
    node.loaded = true
    for (const child of node.children) {
      if (!treeNodes[child.path]) {
        treeNodes[child.path] = {
          path: child.path,
          name: child.name,
          expanded: false,
          loading: false,
          loaded: false,
          children: [],
        }
      }
    }
  } catch {
    // ignore tree refresh error
  } finally {
    node.loading = false
  }
}

async function refreshCurrent() {
  await loadRoots(Boolean(currentPath.value))
  const expanded = Object.values(treeNodes).filter((n) => n.expanded)
  await Promise.all(expanded.map((n) => reloadTreeNode(n.path)))
  void fileTaskStore.loadTasks()
}

function startPathEdit() {
  editingPath.value = true
  pathInput.value = currentPath.value
}

function submitPathEdit() {
  editingPath.value = false
  const target = pathInput.value.trim()
  if (target && target !== currentPath.value) {
    navigateTo(target, true)
  }
}

watch(searchQuery, () => {
  if (searchTimer) window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(() => {
    if (currentPath.value) navigateTo(currentPath.value, false)
  }, 240)
})

// Tree sidebar expansion
async function toggleTreeNode(path: string, name: string) {
  let node = treeNodes[path]
  if (!node) {
    node = { path, name, expanded: false, loading: false, loaded: false, children: [] }
    treeNodes[path] = node
  }
  node.expanded = !node.expanded
  if (node.expanded && !node.loaded) {
    node.loading = true
    try {
      const qs = new URLSearchParams({ path })
      const data = await apiJson<{ entries: FileEntry[] }>(`/api/v1/storage/files/list?${qs.toString()}`)
      node.children = (data.entries ?? [])
        .filter((e) => e.is_dir && !e.is_system)
        .map((e) => ({ path: e.path, name: e.name }))
      node.loaded = true
      for (const child of node.children) {
        if (!treeNodes[child.path]) {
          treeNodes[child.path] = {
            path: child.path,
            name: child.name,
            expanded: false,
            loading: false,
            loaded: false,
            children: [],
          }
        }
      }
    } catch {
      // ignore tree expand error
    } finally {
      node.loading = false
    }
  }
}

function flattenedTreeItems(): { path: string; name: string; depth: number; root?: FileRoot }[] {
  const out: { path: string; name: string; depth: number; root?: FileRoot }[] = []
  function walk(path: string, name: string, depth: number, root?: FileRoot) {
    out.push({ path, name, depth, root })
    const node = treeNodes[path]
    if (node?.expanded) {
      for (const child of node.children) {
        walk(child.path, child.name, depth + 1)
      }
    }
  }
  for (const r of roots.value) {
    walk(r.virtual_path, r.name, 0, r)
  }
  return out
}

// Selection & click handlers
function selectEntry(entry: FileEntry, event: MouseEvent) {
  closeAllDropdowns()
  const next = new Set(selectedPaths.value)
  if (event.ctrlKey || event.metaKey) {
    if (next.has(entry.path)) next.delete(entry.path)
    else next.add(entry.path)
  } else if (event.shiftKey && next.size > 0) {
    const list = visibleEntries.value
    const last = Array.from(next).pop()
    const idxA = list.findIndex((e) => e.path === last)
    const idxB = list.findIndex((e) => e.path === entry.path)
    if (idxA !== -1 && idxB !== -1) {
      const [from, to] = idxA < idxB ? [idxA, idxB] : [idxB, idxA]
      for (let i = from; i <= to; i++) next.add(list[i].path)
    } else {
      next.clear()
      next.add(entry.path)
    }
  } else {
    next.clear()
    next.add(entry.path)
  }
  selectedPaths.value = next
}

function toggleSelectPath(path: string) {
  const next = new Set(selectedPaths.value)
  if (next.has(path)) next.delete(path)
  else next.add(path)
  selectedPaths.value = next
}

function toggleSelectAll() {
  if (allSelected.value) {
    selectedPaths.value = new Set()
  } else {
    selectedPaths.value = new Set(visibleEntries.value.map((e) => e.path))
  }
}

function openEntry(entry: FileEntry) {
  if (entry.is_dir) {
    navigateTo(entry.path, true)
  } else if (isArchiveName(entry.name)) {
    openExtractModal(entry.path)
  } else {
    triggerDownload([entry.path], entry.name, entry.size_bytes)
  }
}

function openContextMenu(event: MouseEvent, entry: FileEntry | null) {
  event.preventDefault()
  closeAllDropdowns()
  if (entry && !selectedPaths.value.has(entry.path)) {
    selectedPaths.value = new Set([entry.path])
  }
  contextMenu.open = true
  contextMenu.entry = entry
  contextMenu.treeItem = null
  contextMenu.x = Math.min(event.clientX, window.innerWidth - 220)
  contextMenu.y = Math.min(event.clientY, window.innerHeight - 320)
}

function openTreeContextMenu(event: MouseEvent, item: { path: string; name: string }) {
  event.preventDefault()
  closeAllDropdowns()
  contextMenu.open = true
  contextMenu.entry = null
  contextMenu.treeItem = item
  contextMenu.x = Math.min(event.clientX, window.innerWidth - 220)
  contextMenu.y = Math.min(event.clientY, window.innerHeight - 280)
}

function toggleSort(col: 'name' | 'size' | 'type' | 'modified') {
  if (sortBy.value === col) sortAsc.value = !sortAsc.value
  else {
    sortBy.value = col
    sortAsc.value = true
  }
}

// Create folder
function openCreateFolder(parentPath?: string) {
  closeAllDropdowns()
  createFolderModal.open = true
  createFolderModal.parentPath = parentPath || currentPath.value
  createFolderModal.name = ''
  createFolderModal.error = ''
  createFolderModal.busy = false
}

async function submitCreateFolder() {
  if (!createFolderModal.name.trim()) {
    createFolderModal.error = 'Folder name is required.'
    return
  }
  const targetParent = createFolderModal.parentPath || currentPath.value
  createFolderModal.busy = true
  createFolderModal.error = ''
  try {
    await apiJson('/api/v1/storage/files/mkdir', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        parent_path: targetParent,
        name: createFolderModal.name.trim(),
      }),
    })
    createFolderModal.open = false
    if (treeNodes[targetParent]) {
      treeNodes[targetParent].loaded = false
      if (treeNodes[targetParent].expanded) void reloadTreeNode(targetParent)
    }
    if (currentPath.value === targetParent) {
      await navigateTo(currentPath.value, false)
    }
  } catch (err: any) {
    createFolderModal.error = err?.message || 'Failed to create folder.'
  } finally {
    createFolderModal.busy = false
  }
}

// Rename
function openRename(entry?: FileEntry | null) {
  closeAllDropdowns()
  const target = entry ?? singleSelected.value
  if (!target) return
  renameModal.open = true
  renameModal.path = target.path
  renameModal.name = target.name
  renameModal.error = ''
  renameModal.busy = false
}

async function submitRename() {
  if (!renameModal.name.trim()) {
    renameModal.error = 'New name is required.'
    return
  }
  renameModal.busy = true
  renameModal.error = ''
  try {
    await apiJson('/api/v1/storage/files/rename', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: renameModal.path,
        new_name: renameModal.name.trim(),
      }),
    })
    renameModal.open = false
    if (treeNodes[currentPath.value]) treeNodes[currentPath.value].loaded = false
    await navigateTo(currentPath.value, false)
  } catch (err: any) {
    renameModal.error = err?.message || 'Failed to rename item.'
  } finally {
    renameModal.busy = false
  }
}

// Download (delegated to system-level File Task Monitor store)
function triggerDownload(paths: string[], label?: string, sizeHint = 0) {
  closeAllDropdowns()
  void fileTaskStore.triggerDownload(paths, label, sizeHint)
}

// Streaming Uploads (delegated to system-level File Task Monitor store)
function triggerFileUpload(policy: 'overwrite' | 'skip' | 'keep_both', dest?: string) {
  closeAllDropdowns()
  uploadConflictPolicy.value = policy
  uploadTargetDest.value = dest || currentPath.value
  fileInputRef.value?.click()
}

function triggerFolderUpload(policy: 'overwrite' | 'skip' | 'keep_both', dest?: string) {
  closeAllDropdowns()
  uploadConflictPolicy.value = policy
  uploadTargetDest.value = dest || currentPath.value
  folderInputRef.value?.click()
}

function handleFileInputChange(event: Event) {
  const input = event.target as HTMLInputElement
  if (!input.files?.length) return
  const items = Array.from(input.files).map((file) => ({
    file,
    relativePath: (file as any).webkitRelativePath || file.name,
  }))
  const dest = uploadTargetDest.value || currentPath.value
  uploadTargetDest.value = ''
  void fileTaskStore.enqueueUploads(items, dest, uploadConflictPolicy.value)
  input.value = ''
}

// Drag & Drop from OS (recursive folder traversal) & Internal move
async function readAllDirectoryEntries(reader: any): Promise<any[]> {
  const out: any[] = []
  while (true) {
    const batch: any[] = await new Promise((resolve, reject) => {
      reader.readEntries(resolve, reject)
    })
    if (!batch || batch.length === 0) break
    out.push(...batch)
  }
  return out
}

async function traverseEntry(
  entry: any,
  prefix: string
): Promise<{ files: { file: File; relativePath: string }[]; dirs: string[] }> {
  if (entry.isFile) {
    const file: File = await new Promise((resolve, reject) => entry.file(resolve, reject))
    return {
      files: [{ file, relativePath: prefix ? `${prefix}/${entry.name}` : entry.name }],
      dirs: [],
    }
  }
  if (entry.isDirectory) {
    const reader = entry.createReader()
    const children = await readAllDirectoryEntries(reader)
    const nextPrefix = prefix ? `${prefix}/${entry.name}` : entry.name
    const files: { file: File; relativePath: string }[] = []
    const dirs: string[] = [nextPrefix]
    for (const child of children) {
      const sub = await traverseEntry(child, nextPrefix)
      files.push(...sub.files)
      dirs.push(...sub.dirs)
    }
    return { files, dirs }
  }
  return { files: [], dirs: [] }
}

function onPaneDragEnter(e: DragEvent) {
  if (internalDragSources.value.length > 0) return
  if (!e.dataTransfer?.types?.includes('Files')) return
  externalDragCounter++
  externalDragOver.value = true
}

function onPaneDragLeave() {
  if (internalDragSources.value.length > 0) return
  externalDragCounter = Math.max(0, externalDragCounter - 1)
  if (externalDragCounter === 0) externalDragOver.value = false
}

async function onPaneDrop(e: DragEvent) {
  e.preventDefault()
  externalDragCounter = 0
  externalDragOver.value = false
  if (internalDragSources.value.length > 0 || !currentPath.value || isReadOnly.value) return
  const items = e.dataTransfer?.items
  const collected: { file: File; relativePath: string }[] = []
  const dirs: string[] = []
  if (items && items.length > 0) {
    const entriesToWalk: any[] = []
    for (let i = 0; i < items.length; i++) {
      const webkit = (items[i] as any).webkitGetAsEntry?.()
      if (webkit) entriesToWalk.push(webkit)
      else {
        const f = items[i].getAsFile()
        if (f) collected.push({ file: f, relativePath: f.name })
      }
    }
    for (const entry of entriesToWalk) {
      const res = await traverseEntry(entry, '')
      collected.push(...res.files)
      dirs.push(...res.dirs)
    }
  } else if (e.dataTransfer?.files?.length) {
    for (const f of Array.from(e.dataTransfer.files)) {
      collected.push({ file: f, relativePath: f.name })
    }
  }
  if (collected.length === 0 && dirs.length === 0) return
  const policy: 'overwrite' | 'skip' | 'keep_both' =
    smartDropPolicy.value === 'ask' ? 'keep_both' : smartDropPolicy.value
  await fileTaskStore.enqueueUploads(collected, currentPath.value, policy, dirs)
}

function onEntryDragStart(entry: FileEntry, e: DragEvent) {
  if (entry.is_system) {
    e.preventDefault()
    return
  }
  const sources = selectedPaths.value.has(entry.path)
    ? Array.from(selectedPaths.value)
    : [entry.path]
  internalDragSources.value = sources
  if (e.dataTransfer) {
    e.dataTransfer.effectAllowed = 'copyMove'
    e.dataTransfer.setData('text/plain', sources.join('\n'))
  }
}

function onEntryDragEnd() {
  internalDragSources.value = []
  dragOverTargetPath.value = ''
  dragHoverBadge.visible = false
}

function onTargetDragOver(targetPath: string, targetName: string, e: DragEvent) {
  if (internalDragSources.value.length === 0) return
  if (internalDragSources.value.includes(targetPath)) return
  e.preventDefault()
  dragOverTargetPath.value = targetPath
  dragHoverBadge.visible = true
  dragHoverBadge.x = Math.min(e.clientX + 14, window.innerWidth - 230)
  dragHoverBadge.y = Math.min(e.clientY + 14, window.innerHeight - 48)
  dragHoverBadge.targetName = targetName
}

function onTargetDragLeave() {
  dragOverTargetPath.value = ''
  dragHoverBadge.visible = false
}

function onTargetDrop(targetPath: string, targetName: string, e: DragEvent) {
  e.preventDefault()
  e.stopPropagation()
  dragOverTargetPath.value = ''
  dragHoverBadge.visible = false
  const sources = internalDragSources.value.slice()
  internalDragSources.value = []
  if (sources.length === 0) return
  closeAllDropdowns()
  dropMenu.open = true
  dropMenu.x = Math.min(e.clientX, window.innerWidth - 230)
  dropMenu.y = Math.min(e.clientY, window.innerHeight - 250)
  dropMenu.targetPath = targetPath
  dropMenu.targetName = targetName || targetPath.split('/').filter(Boolean).pop() || targetPath
  dropMenu.sources = sources
}

async function executeDropAction(kind: 'copy' | 'move', policy: 'overwrite' | 'skip') {
  const sources = dropMenu.sources.slice()
  const destination = dropMenu.targetPath
  dropMenu.open = false
  if (sources.length === 0 || !destination) return
  try {
    await enqueueTask({
      kind,
      sources,
      destination,
      conflict_policy: policy,
    })
  } catch (err: any) {
    listError.value = err?.message || `Failed to start ${kind} operation.`
  }
}

// Selective refresh when system File Task Monitor completes a task/upload affecting current view or tree
watch(
  () => fileTaskStore.lastChange.seq,
  () => {
    const { affectedPaths, removedOrMovedPaths } = fileTaskStore.lastChange
    if (removedOrMovedPaths.length > 0) {
      const removedSet = new Set(removedOrMovedPaths)
      entries.value = entries.value.filter((e) => !removedSet.has(e.path))
    }
    const cur = currentPath.value
    if (cur) {
      const removedHere = removedOrMovedPaths.some(
        (p) => cur === p || cur.startsWith(`${p}/`)
      )
      if (removedHere) {
        const parts = cur.split('/').filter(Boolean)
        parts.pop()
        const nextTarget = parts.length >= 1 ? `/${parts.join('/')}` : roots.value[0]?.virtual_path || ''
        if (nextTarget) void navigateTo(nextTarget, false)
      } else if (affectedPaths.includes(cur)) {
        void navigateTo(cur, false)
      }
    }
    for (const p of affectedPaths) {
      if (treeNodes[p]) {
        treeNodes[p].loaded = false
        if (treeNodes[p].expanded) void reloadTreeNode(p)
      }
    }
    void refreshRootQuotas()
  }
)

async function enqueueTask(payload: {
  kind: 'copy' | 'move' | 'compress' | 'extract' | 'delete'
  sources: string[]
  destination?: string
  archive_format?: 'zip' | 'tar.gz'
  archive_name?: string
  conflict_policy?: 'overwrite' | 'skip' | 'keep_both'
  permanent?: boolean
}) {
  return fileTaskStore.enqueueTask(payload)
}

async function startTransferWithConflictCheck(
  mode: 'copy' | 'move',
  sources: string[],
  destination: string
) {
  const res = await apiJson<{ conflicts: FileConflictItem[] }>('/api/v1/storage/files/check-conflicts', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ sources, destination }),
  })
  const conflicts = res.conflicts ?? []
  if (conflicts.length > 0) {
    if (smartDropPolicy.value !== 'ask') {
      await enqueueTask({
        kind: mode,
        sources,
        destination,
        conflict_policy: smartDropPolicy.value,
      })
      return
    }
    conflictModal.open = true
    conflictModal.mode = mode
    conflictModal.sources = sources
    conflictModal.destination = destination
    conflictModal.conflicts = conflicts
    conflictModal.busy = false
    conflictModal.error = ''
    return
  }
  await enqueueTask({
    kind: mode,
    sources,
    destination,
    conflict_policy: 'overwrite',
  })
}

async function resolveConflict(policy: 'overwrite' | 'skip' | 'keep_both') {
  conflictModal.busy = true
  conflictModal.error = ''
  try {
    if (conflictModal.mode === 'upload' && conflictModal.pendingUpload) {
      await fileTaskStore.enqueueUploads(conflictModal.pendingUpload, conflictModal.destination, policy)
    } else {
      await enqueueTask({
        kind: conflictModal.mode === 'move' ? 'move' : 'copy',
        sources: conflictModal.sources,
        destination: conflictModal.destination,
        conflict_policy: policy,
      })
    }
    conflictModal.open = false
  } catch (err: any) {
    conflictModal.error = err?.message || 'Operation failed.'
  } finally {
    conflictModal.busy = false
  }
}

// Destination picker (Copy to / Move to...)
async function loadPickerDirectory(path: string, target: 'dest' | 'extract') {
  if (target === 'dest') destModal.pickerLoading = true
  else extractModal.pickerLoading = true
  try {
    const qs = new URLSearchParams({ path })
    const data = await apiJson<{ entries: FileEntry[] }>(`/api/v1/storage/files/list?${qs.toString()}`)
    const dirs = (data.entries ?? []).filter((e) => e.is_dir && !e.is_system)
    if (target === 'dest') {
      destModal.pickerCurrent = path
      destModal.selectedDest = path
      destModal.pickerEntries = dirs
    } else {
      extractModal.pickerCurrent = path
      extractModal.destination = path
      extractModal.pickerEntries = dirs
    }
  } finally {
    if (target === 'dest') destModal.pickerLoading = false
    else extractModal.pickerLoading = false
  }
}

function openDestModal(mode: 'copy' | 'move', sources?: string[]) {
  closeAllDropdowns()
  const items = sources && sources.length ? sources : selectedEntries.value.map((e) => e.path)
  if (items.length === 0) return
  destModal.open = true
  destModal.mode = mode
  destModal.sources = items
  destModal.error = ''
  destModal.busy = false
  loadPickerDirectory(currentPath.value || roots.value[0]?.virtual_path || '', 'dest')
}

async function submitDestModal() {
  if (!destModal.selectedDest) {
    destModal.error = 'Select a destination folder.'
    return
  }
  destModal.busy = true
  destModal.error = ''
  try {
    await startTransferWithConflictCheck(destModal.mode, destModal.sources, destModal.selectedDest)
    destModal.open = false
  } catch (err: any) {
    destModal.error = err?.message || 'Failed to start transfer.'
  } finally {
    destModal.busy = false
  }
}

// Archive modal (.zip / .tar.gz)
function openArchiveModal(sources?: string[]) {
  closeAllDropdowns()
  const items = sources && sources.length ? sources : selectedEntries.value.map((e) => e.path)
  if (items.length === 0) return
  const baseName =
    items.length === 1
      ? (items[0].split('/').filter(Boolean).pop() || 'archive').replace(/\.[^.]+$/, '')
      : (currentRoot.value?.name || 'archive')
  archiveModal.open = true
  archiveModal.sources = items
  archiveModal.format = 'zip'
  archiveModal.name = `${baseName}.zip`
  archiveModal.error = ''
  archiveModal.busy = false
}

watch(
  () => archiveModal.format,
  (fmt) => {
    if (!archiveModal.open) return
    const stripped = archiveModal.name.replace(/\.(zip|tar\.gz|tgz)$/i, '')
    archiveModal.name = `${stripped || 'archive'}.${fmt}`
  }
)

async function submitArchiveModal() {
  if (!archiveModal.name.trim()) {
    archiveModal.error = 'Archive name is required.'
    return
  }
  archiveModal.busy = true
  archiveModal.error = ''
  try {
    await enqueueTask({
      kind: 'compress',
      sources: archiveModal.sources,
      archive_format: archiveModal.format,
      archive_name: archiveModal.name.trim(),
    })
    archiveModal.open = false
  } catch (err: any) {
    archiveModal.error = err?.message || 'Failed to create archive task.'
  } finally {
    archiveModal.busy = false
  }
}

// Extract modal
function openExtractModal(source?: string) {
  closeAllDropdowns()
  const src = source ?? singleSelected.value?.path
  if (!src) return
  extractModal.open = true
  extractModal.source = src
  extractModal.conflictPolicy = 'overwrite'
  extractModal.error = ''
  extractModal.busy = false
  loadPickerDirectory(currentPath.value || roots.value[0]?.virtual_path || '', 'extract')
}

async function submitExtractModal() {
  if (!extractModal.destination) {
    extractModal.error = 'Destination folder is required.'
    return
  }
  extractModal.busy = true
  extractModal.error = ''
  try {
    await enqueueTask({
      kind: 'extract',
      sources: [extractModal.source],
      destination: extractModal.destination,
      conflict_policy: extractModal.conflictPolicy,
    })
    extractModal.open = false
  } catch (err: any) {
    extractModal.error = err?.message || 'Failed to start extraction.'
  } finally {
    extractModal.busy = false
  }
}

// Delete modal (#recycle vs permanent)
function openDeleteModal(paths?: string[]) {
  closeAllDropdowns()
  const items = paths && paths.length ? paths : selectedEntries.value.map((e) => e.path)
  if (items.length === 0) return
  const insideRecycle = items.some((p) => p.includes('/#recycle'))
  deleteModal.open = true
  deleteModal.paths = items
  deleteModal.recycleEnabled = Boolean(currentRoot.value?.recycle_bin_enabled && !insideRecycle)
  deleteModal.permanent = !deleteModal.recycleEnabled
  deleteModal.error = ''
  deleteModal.busy = false
}

async function submitDeleteModal() {
  deleteModal.busy = true
  deleteModal.error = ''
  try {
    await enqueueTask({
      kind: 'delete',
      sources: deleteModal.paths,
      permanent: deleteModal.permanent,
    })
    deleteModal.open = false
    selectedPaths.value = new Set()
  } catch (err: any) {
    deleteModal.error = err?.message || 'Failed to delete selection.'
  } finally {
    deleteModal.busy = false
  }
}

// Properties modal (General & Permission)
async function openPropertiesModal(entry?: FileEntry | null) {
  closeAllDropdowns()
  const targetPath = entry?.path ?? singleSelected.value?.path ?? currentPath.value
  if (!targetPath) return
  propertiesModal.open = true
  propertiesModal.loading = true
  propertiesModal.saving = false
  propertiesModal.error = ''
  propertiesModal.tab = 'general'
  propertiesModal.copiedLink = false
  propertiesModal.recursive = false
  try {
    const qs = new URLSearchParams({ path: targetPath })
    const data = await apiJson<FileProperties>(`/api/v1/storage/files/properties?${qs.toString()}`)
    propertiesModal.data = data
    propertiesModal.editName = data.name
    propertiesModal.editMode = data.mode
  } catch (err: any) {
    propertiesModal.error = err?.message || 'Failed to load properties.'
  } finally {
    propertiesModal.loading = false
  }
}

async function savePropertiesModal() {
  if (!propertiesModal.data) return
  propertiesModal.saving = true
  propertiesModal.error = ''
  try {
    const updated = await apiJson<FileProperties>('/api/v1/storage/files/properties', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: propertiesModal.data.path,
        name:
          propertiesModal.editName.trim() !== propertiesModal.data.name
            ? propertiesModal.editName.trim()
            : undefined,
        mode:
          propertiesModal.editMode.trim() !== propertiesModal.data.mode
            ? propertiesModal.editMode.trim()
            : undefined,
        recursive: propertiesModal.recursive,
      }),
    })
    propertiesModal.data = updated
    propertiesModal.open = false
    await navigateTo(currentPath.value, false)
  } catch (err: any) {
    propertiesModal.error = err?.message || 'Failed to save properties.'
  } finally {
    propertiesModal.saving = false
  }
}

function copyAccessLink() {
  if (!propertiesModal.data?.access_link) return
  const full = `${window.location.origin}${propertiesModal.data.access_link}`
  navigator.clipboard?.writeText(full)
  propertiesModal.copiedLink = true
  window.setTimeout(() => {
    propertiesModal.copiedLink = false
  }, 2000)
}

async function calculateSingleDirSize(entry: FileEntry) {
  if (!entry.is_dir || calculatingSinglePath.value[entry.path]) return
  calculatingSinglePath.value = { ...calculatingSinglePath.value, [entry.path]: true }
  try {
    const qs = new URLSearchParams({ path: entry.path })
    const data = await apiJson<FileProperties>(`/api/v1/storage/files/properties?${qs.toString()}`)
    calculatedDirSizes.value = { ...calculatedDirSizes.value, [entry.path]: data.size_bytes ?? 0 }
  } catch {
    // ignore
  } finally {
    const next = { ...calculatingSinglePath.value }
    delete next[entry.path]
    calculatingSinglePath.value = next
  }
}

async function calculateCurrentFolderSizes() {
  const dirs = visibleEntries.value.filter((e) => e.is_dir)
  if (!dirs.length || calculatingSizes.value) return
  calculatingSizes.value = true
  try {
    const queue = dirs.slice()
    const workers = Array.from({ length: Math.min(3, queue.length) }, async () => {
      while (queue.length > 0) {
        const next = queue.shift()
        if (next) await calculateSingleDirSize(next)
      }
    })
    await Promise.all(workers)
  } finally {
    calculatingSizes.value = false
  }
}

async function autoCalculateVisibleDirSizes(forceRefresh = false) {
  const dirs = entries.value.filter((e) => e.is_dir && !e.is_system)
  if (dirs.length === 0) return
  if (dirSizeAbort) {
    dirSizeAbort.abort()
    dirSizeAbort = null
  }
  const targetDirs = forceRefresh
    ? dirs
    : dirs.filter((d) => calculatedDirSizes.value[d.path] === undefined)
  if (targetDirs.length === 0) return

  const ctrl = new AbortController()
  dirSizeAbort = ctrl
  const busyMap: Record<string, boolean> = { ...calculatingSinglePath.value }
  for (const d of targetDirs) busyMap[d.path] = true
  calculatingSinglePath.value = busyMap

  try {
    const res = await fetch('/api/v1/storage/files/dir-sizes', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths: targetDirs.map((d) => d.path) }),
      signal: ctrl.signal,
    })
    if (!res.ok) return
    const data = (await res.json()) as { sizes?: Record<string, number> }
    if (data?.sizes) {
      calculatedDirSizes.value = { ...calculatedDirSizes.value, ...data.sizes }
    }
  } catch {
    // ignore aborted/transient dir size computation
  } finally {
    if (dirSizeAbort === ctrl) dirSizeAbort = null
    const nextBusy = { ...calculatingSinglePath.value }
    for (const d of targetDirs) delete nextBusy[d.path]
    calculatingSinglePath.value = nextBusy
  }
}

function saveSettings() {
  const prevVolRoots = localStorage.getItem('puqnas_fm_admin_volumes') === 'true'
  localStorage.setItem('puqnas_fm_drop_policy', smartDropPolicy.value)
  localStorage.setItem('puqnas_fm_show_system', String(showSystemFiles.value))
  localStorage.setItem('puqnas_fm_admin_volumes', String(showAdminVolumeRoots.value))
  showSettingsModal.value = false
  if (prevVolRoots !== showAdminVolumeRoots.value) {
    const onVolRoot = currentRoot.value?.kind === 'volume_root'
    void loadRoots(!onVolRoot || showAdminVolumeRoots.value)
  }
}

onMounted(() => {
  loadRoots(false)
  window.addEventListener('click', closeAllDropdowns)
})

watch(
  () => props.initialSection,
  (next) => {
    const target = normalizeVirtualTarget(next)
    if (target && roots.value.length > 0 && target !== currentPath.value) {
      void navigateTo(target, true)
    }
  }
)

onBeforeUnmount(() => {
  window.removeEventListener('click', closeAllDropdowns)
  if (searchTimer) window.clearTimeout(searchTimer)
  if (dirSizeAbort) {
    dirSizeAbort.abort()
    dirSizeAbort = null
  }
})
</script>

<template>
  <div class="relative flex h-full flex-col overflow-hidden bg-slate-900 text-slate-100 select-none">
    <!-- Hidden Upload Inputs -->
    <input ref="fileInputRef" type="file" multiple class="hidden" @change="handleFileInputChange" />
    <input
      ref="folderInputRef"
      type="file"
      webkitdirectory
      multiple
      class="hidden"
      @change="handleFileInputChange"
    />

    <!-- Top Address & Search Bar (ref-148) -->
    <div class="flex flex-wrap items-center gap-2 border-b border-slate-800 bg-slate-950/60 px-3 py-2">
      <div class="flex items-center gap-1">
        <button
          type="button"
          class="rounded-md border border-slate-800 bg-slate-900 p-1.5 text-slate-300 transition hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
          :disabled="!canGoBack"
          title="Back"
          @click="goBack"
        >
          <ArrowLeft class="h-4 w-4" />
        </button>
        <button
          type="button"
          class="rounded-md border border-slate-800 bg-slate-900 p-1.5 text-slate-300 transition hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
          :disabled="!canGoForward"
          title="Forward"
          @click="goForward"
        >
          <ArrowRight class="h-4 w-4" />
        </button>
        <button
          type="button"
          class="rounded-md border border-slate-800 bg-slate-900 p-1.5 text-slate-300 transition hover:bg-slate-800 disabled:cursor-not-allowed disabled:opacity-40"
          :disabled="!canGoUp"
          title="Up one level"
          @click="goUp"
        >
          <ArrowUp class="h-4 w-4" />
        </button>
        <button
          type="button"
          class="rounded-md border border-slate-800 bg-slate-900 p-1.5 text-slate-300 transition hover:bg-slate-800"
          title="Refresh"
          @click="refreshCurrent"
        >
          <RefreshCw class="h-4 w-4" :class="{ 'animate-spin': loadingDir }" />
        </button>
      </div>

      <!-- Breadcrumb / Path Input -->
      <div
        class="flex min-w-[200px] flex-1 items-center gap-1 overflow-x-auto rounded-lg border border-slate-800 bg-slate-900 px-2.5 py-1 text-xs"
        @dblclick="startPathEdit"
      >
        <template v-if="editingPath">
          <input
            v-model="pathInput"
            type="text"
            class="w-full bg-transparent text-xs text-slate-100 outline-none"
            autofocus
            @keydown.enter="submitPathEdit"
            @keydown.esc="editingPath = false"
            @blur="editingPath = false"
          />
        </template>
        <template v-else>
          <Server class="h-3.5 w-3.5 shrink-0 text-sky-400" />
          <span class="shrink-0 font-medium text-slate-400">PUQ-NAS</span>
          <template v-for="crumb in breadcrumbs" :key="crumb.path">
            <ChevronRight class="h-3.5 w-3.5 shrink-0 text-slate-500" />
            <button
              type="button"
              class="shrink-0 rounded px-1.5 py-0.5 font-medium transition hover:bg-slate-800"
              :class="crumb.path === currentPath ? 'text-sky-400' : 'text-slate-300'"
              @click="navigateTo(crumb.path, true)"
            >
              {{ crumb.name }}
            </button>
          </template>
        </template>
      </div>

      <!-- Search -->
      <div class="relative w-56">
        <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
        <input
          v-model="searchQuery"
          type="text"
          placeholder="Search this folder..."
          class="w-full rounded-lg border border-slate-800 bg-slate-900 py-1 pr-7 pl-8 text-xs text-slate-100 placeholder-slate-500 outline-none focus:border-sky-500"
        />
        <button
          v-if="searchQuery"
          type="button"
          class="absolute top-1/2 right-2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
          @click="searchQuery = ''"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>

    <!-- Main Action Toolbar (ref-148..ref-186) -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-slate-900/90 px-3 py-2">
      <div class="flex flex-wrap items-center gap-1.5">
        <!-- Create -->
        <div class="relative" @click.stop>
          <button
            type="button"
            class="flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs font-medium text-slate-200 transition hover:bg-slate-700 disabled:opacity-40"
            :disabled="!currentPath || isReadOnly"
            @click="showCreateMenu = !showCreateMenu; showUploadMenu = false; showActionMenu = false"
          >
            <FolderPlus class="h-3.5 w-3.5 text-sky-400" />
            <span>Create</span>
            <ChevronDown class="h-3 w-3 text-slate-400" />
          </button>
          <div
            v-if="showCreateMenu"
            class="absolute top-full left-0 z-30 mt-1 w-44 rounded-lg border border-slate-700 bg-slate-900 py-1 shadow-xl"
          >
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="openCreateFolder()"
            >
              <FolderPlus class="h-3.5 w-3.5 text-sky-400" />
              <span>Create folder</span>
            </button>
          </div>
        </div>

        <!-- Upload -->
        <div class="relative" @click.stop>
          <button
            type="button"
            class="flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs font-medium text-slate-200 transition hover:bg-slate-700 disabled:opacity-40"
            :disabled="!currentPath || isReadOnly"
            @click="showUploadMenu = !showUploadMenu; showCreateMenu = false; showActionMenu = false"
          >
            <Upload class="h-3.5 w-3.5 text-emerald-400" />
            <span>Upload</span>
            <ChevronDown class="h-3 w-3 text-slate-400" />
          </button>
          <div
            v-if="showUploadMenu"
            class="absolute top-full left-0 z-30 mt-1 w-56 rounded-lg border border-slate-700 bg-slate-900 py-1 shadow-xl"
          >
            <div class="px-3 py-1 text-[10px] font-semibold uppercase text-slate-400">Upload Files</div>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFileUpload('overwrite')"
            >
              <ArrowUpFromLine class="h-3.5 w-3.5 text-sky-400" />
              <span>Files - Overwrite</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFileUpload('skip')"
            >
              <ArrowUpFromLine class="h-3.5 w-3.5 text-amber-400" />
              <span>Files - Skip</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFileUpload('keep_both')"
            >
              <ArrowUpFromLine class="h-3.5 w-3.5 text-emerald-400" />
              <span>Files - Keep Both</span>
            </button>
            <div class="my-1 border-t border-slate-800" />
            <div class="px-3 py-1 text-[10px] font-semibold uppercase text-slate-400">Upload Folder</div>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFolderUpload('overwrite')"
            >
              <FolderOpen class="h-3.5 w-3.5 text-sky-400" />
              <span>Folder - Overwrite</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFolderUpload('skip')"
            >
              <FolderOpen class="h-3.5 w-3.5 text-amber-400" />
              <span>Folder - Skip</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="triggerFolderUpload('keep_both')"
            >
              <FolderOpen class="h-3.5 w-3.5 text-emerald-400" />
              <span>Folder - Keep Both</span>
            </button>
          </div>
        </div>

        <!-- Action -->
        <div class="relative" @click.stop>
          <button
            type="button"
            class="flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs font-medium text-slate-200 transition hover:bg-slate-700 disabled:opacity-40"
            :disabled="!currentPath"
            @click="showActionMenu = !showActionMenu; showCreateMenu = false; showUploadMenu = false"
          >
            <MoreHorizontal class="h-3.5 w-3.5 text-sky-400" />
            <span>Action</span>
            <ChevronDown class="h-3 w-3 text-slate-400" />
          </button>
          <div
            v-if="showActionMenu"
            class="absolute top-full left-0 z-30 mt-1 w-52 rounded-lg border border-slate-700 bg-slate-900 py-1 shadow-xl"
          >
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!hasSelection"
              @click="triggerDownload(selectedEntries.map((e) => e.path))"
            >
              <ArrowDownToLine class="h-3.5 w-3.5 text-sky-400" />
              <span>Download</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!singleSelected || isReadOnly || singleSelected.is_system"
              @click="openRename()"
            >
              <Edit3 class="h-3.5 w-3.5 text-slate-300" />
              <span>Rename</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!hasSelection"
              @click="openDestModal('copy')"
            >
              <Copy class="h-3.5 w-3.5 text-sky-400" />
              <span>Copy to...</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!hasSelection || isReadOnly"
              @click="openDestModal('move')"
            >
              <FolderInput class="h-3.5 w-3.5 text-amber-400" />
              <span>Move to...</span>
            </button>
            <div class="my-1 border-t border-slate-800" />
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!hasSelection || isReadOnly"
              @click="openArchiveModal()"
            >
              <Archive class="h-3.5 w-3.5 text-indigo-400" />
              <span>Add to Archive...</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800 disabled:opacity-40"
              :disabled="!singleSelected || !isArchiveName(singleSelected.name) || isReadOnly"
              @click="openExtractModal()"
            >
              <PackageOpen class="h-3.5 w-3.5 text-emerald-400" />
              <span>Extract...</span>
            </button>
            <div class="my-1 border-t border-slate-800" />
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-rose-400 hover:bg-rose-500/10 disabled:opacity-40"
              :disabled="!hasSelection || isReadOnly"
              @click="openDeleteModal()"
            >
              <Trash2 class="h-3.5 w-3.5" />
              <span>Delete</span>
            </button>
            <button
              type="button"
              class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
              @click="openPropertiesModal()"
            >
              <Info class="h-3.5 w-3.5 text-sky-400" />
              <span>Properties</span>
            </button>
          </div>
        </div>

        <!-- Quick shortcuts when items are selected -->
        <template v-if="hasSelection">
          <button
            type="button"
            class="hidden items-center gap-1 rounded-lg border border-slate-800 bg-slate-900 px-2 py-1.5 text-xs text-slate-300 hover:bg-slate-800 sm:flex"
            @click="triggerDownload(selectedEntries.map((e) => e.path))"
          >
            <ArrowDownToLine class="h-3.5 w-3.5 text-sky-400" />
            <span>Download</span>
          </button>
          <button
            v-if="singleSelected && isArchiveName(singleSelected.name) && !isReadOnly"
            type="button"
            class="hidden items-center gap-1 rounded-lg border border-slate-800 bg-slate-900 px-2 py-1.5 text-xs text-slate-300 hover:bg-slate-800 md:flex"
            @click="openExtractModal()"
          >
            <PackageOpen class="h-3.5 w-3.5 text-emerald-400" />
            <span>Extract</span>
          </button>
        </template>
      </div>

      <!-- Right Controls: View, Columns, Settings, Task Monitor -->
      <div class="flex items-center gap-1.5">
        <!-- View Switcher -->
        <div class="flex overflow-hidden rounded-lg border border-slate-700 bg-slate-800/60">
          <button
            type="button"
            class="p-1.5 transition"
            :class="viewMode === 'list' ? 'bg-sky-600 text-white' : 'text-slate-400 hover:text-slate-200'"
            title="List View"
            @click="viewMode = 'list'"
          >
            <List class="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            class="p-1.5 transition"
            :class="viewMode === 'tile' ? 'bg-sky-600 text-white' : 'text-slate-400 hover:text-slate-200'"
            title="Tile View"
            @click="viewMode = 'tile'"
          >
            <LayoutGrid class="h-3.5 w-3.5" />
          </button>
        </div>

        <!-- Columns -->
        <div class="relative" @click.stop>
          <button
            type="button"
            class="flex items-center gap-1 rounded-lg border border-slate-700 bg-slate-800/80 px-2 py-1.5 text-xs text-slate-300 hover:bg-slate-700"
            title="Columns & Sort"
            @click="showColumnsMenu = !showColumnsMenu"
          >
            <Columns3 class="h-3.5 w-3.5" />
          </button>
          <div
            v-if="showColumnsMenu"
            class="absolute top-full right-0 z-30 mt-1 w-48 rounded-lg border border-slate-700 bg-slate-900 p-2 shadow-xl"
          >
            <div class="mb-1 px-1 text-[11px] font-semibold uppercase text-slate-400">Visible Columns</div>
            <label class="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-xs hover:bg-slate-800">
              <input v-model="optionalCols.created" type="checkbox" class="rounded" />
              <span>Date Created</span>
            </label>
            <label class="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-xs hover:bg-slate-800">
              <input v-model="optionalCols.accessed" type="checkbox" class="rounded" />
              <span>Date Accessed</span>
            </label>
            <label class="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-xs hover:bg-slate-800">
              <input v-model="optionalCols.owner" type="checkbox" class="rounded" />
              <span>Owner</span>
            </label>
            <label class="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-xs hover:bg-slate-800">
              <input v-model="optionalCols.group" type="checkbox" class="rounded" />
              <span>Group</span>
            </label>
            <label class="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-xs hover:bg-slate-800">
              <input v-model="optionalCols.mode" type="checkbox" class="rounded" />
              <span>Mode (Octal)</span>
            </label>
          </div>
        </div>

        <!-- Settings -->
        <button
          type="button"
          class="flex items-center gap-1 rounded-lg border border-slate-700 bg-slate-800/80 px-2.5 py-1.5 text-xs text-slate-200 transition hover:bg-slate-700"
          title="File Manager Settings"
          @click="showSettingsModal = true"
        >
          <SettingsIcon class="h-3.5 w-3.5" />
          <span class="hidden md:inline">Settings</span>
        </button>

        <!-- File Task Monitor Button -->
        <button
          type="button"
          class="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition"
          :class="
            activeCount > 0
              ? 'border-sky-500/60 bg-sky-500/15 text-sky-300 hover:bg-sky-500/25'
              : 'border-slate-700 bg-slate-800/80 text-slate-200 hover:bg-slate-700'
          "
          @click="fileTaskStore.openMonitor()"
        >
          <PuqLoader variant="spinner" v-if="activeCount> 0" class="h-3.5 w-3.5" />
          <Archive v-else class="h-3.5 w-3.5 text-slate-400" />
          <span>File Task Monitor</span>
          <span
            v-if="activeCount > 0"
            class="rounded-full bg-sky-500 px-1.5 py-0.5 text-[10px] font-bold text-white"
          >
            {{ activeCount }}
          </span>
        </button>
      </div>
    </div>

    <!-- Main Split Workspace -->
    <div class="relative flex min-h-0 flex-1 overflow-hidden">
      <!-- Left Folder Tree Sidebar -->
      <aside class="flex w-60 shrink-0 flex-col overflow-y-auto border-r border-slate-800 bg-slate-950/40 p-2">
        <button
          type="button"
          class="flex items-center gap-1.5 rounded-md px-2 py-1.5 text-left text-xs font-semibold text-slate-200 hover:bg-slate-800/70"
          @click="treeRootOpen = !treeRootOpen"
        >
          <ChevronDown v-if="treeRootOpen" class="h-3.5 w-3.5 text-slate-400" />
          <ChevronRight v-else class="h-3.5 w-3.5 text-slate-400" />
          <Server class="h-3.5 w-3.5 text-sky-400" />
          <span>PUQ-NAS</span>
        </button>

        <div v-if="treeRootOpen" class="mt-1 space-y-0.5">
          <div v-if="loadingRoots" class="px-3 py-2 text-xs text-slate-500">Loading roots...</div>
          <div v-else-if="roots.length === 0" class="px-3 py-2 text-xs text-slate-500">
            No accessible folders.
          </div>

          <div
            v-for="item in flattenedTreeItems()"
            :key="item.path"
            class="group flex flex-col rounded-md px-1.5 py-1 text-xs transition"
            :class="[
              currentPath === item.path
                ? 'bg-sky-500/20 text-sky-300 font-medium'
                : 'text-slate-300 hover:bg-slate-800/70',
              dragOverTargetPath === item.path ? 'ring-1 ring-sky-400 bg-sky-500/15' : '',
            ]"
            :style="{ paddingLeft: `${item.depth * 14 + 6}px` }"
            :title="item.root ? quotaTooltip(item.root.used_bytes, item.root.quota_bytes, item.root.free_bytes, item.root.volume_free_bytes) : undefined"
            @contextmenu.prevent.stop="openTreeContextMenu($event, item)"
            @dragover="onTargetDragOver(item.path, item.name, $event)"
            @dragleave="onTargetDragLeave"
            @drop="onTargetDrop(item.path, item.name, $event)"
          >
            <div class="flex items-center gap-1">
              <button
                type="button"
                class="flex h-4 w-4 shrink-0 items-center justify-center rounded text-slate-400 hover:text-slate-100"
                @click.stop="toggleTreeNode(item.path, item.name)"
              >
                <PuqLoader variant="spinner" v-if="treeNodes[item.path]?.loading" class="h-3 w-3" />
                <ChevronDown v-else-if="treeNodes[item.path]?.expanded" class="h-3 w-3" />
                <ChevronRight v-else class="h-3 w-3" />
              </button>

              <button
                type="button"
                class="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                @click="navigateTo(item.path, true)"
              >
                <component
                  :is="item.root ? rootIcon(item.root.kind) : Folder"
                  class="h-3.5 w-3.5 shrink-0"
                  :class="item.root ? 'text-sky-400' : 'text-amber-400'"
                />
                <span class="truncate">{{ item.name }}</span>
                <span
                  v-if="item.root?.kind === 'remote'"
                  class="ml-auto shrink-0 rounded bg-sky-500/15 px-1 py-0.5 text-[9px] font-semibold uppercase text-sky-300"
                >NFS</span>
                <span
                  v-else-if="item.root?.kind === 'volume_root'"
                  class="ml-auto shrink-0 rounded bg-amber-500/15 px-1 py-0.5 text-[9px] font-semibold uppercase text-amber-300"
                >ROOT</span>
                <Lock
                  v-if="item.root?.permission === 'read_only'"
                  class="shrink-0 h-3 w-3 text-amber-400"
                  :class="item.root?.kind === 'remote' ? '' : 'ml-auto'"
                  title="Read Only"
                />
              </button>
            </div>
            <!-- Windows-style quota bar on tree roots with quota configured -->
            <div
              v-if="item.root && item.root.quota_bytes && item.root.quota_bytes > 0"
              class="mt-1 ml-5 mr-1 space-y-0.5"
            >
              <div class="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
                <div
                  class="h-full transition-all"
                  :class="quotaBarColor(quotaPercent(item.root.used_bytes, item.root.quota_bytes))"
                  :style="{ width: `${quotaPercent(item.root.used_bytes, item.root.quota_bytes).toFixed(1)}%` }"
                />
              </div>
              <div class="flex justify-between text-[10px] text-slate-400">
                <span>{{ formatBytes(item.root.used_bytes ?? 0) }}</span>
                <span>{{ formatBytes(item.root.free_bytes ?? 0) }} free</span>
              </div>
            </div>
          </div>
        </div>
      </aside>

      <!-- Right File List / Tile View -->
      <main
        class="relative flex min-w-0 flex-1 flex-col overflow-hidden"
        @dragenter="onPaneDragEnter"
        @dragleave="onPaneDragLeave"
        @dragover.prevent
        @drop="onPaneDrop"
        @contextmenu.self="openContextMenu($event, null)"
      >
        <WindowLoaderOverlay :loading="loadingDir || loadingRoots" label="Loading directory contents..." />

        <div v-if="listError" class="p-3">
          <InlineErrorAlert :message="listError" @dismiss="listError = ''" />
        </div>

        <!-- External File Drag Overlay -->
        <div
          v-if="externalDragOver && currentPath && !isReadOnly"
          class="pointer-events-none absolute inset-3 z-20 flex flex-col items-center justify-center rounded-xl border-2 border-dashed border-sky-400 bg-sky-950/75 backdrop-blur-xs"
        >
          <Upload class="mb-2 h-10 w-10 text-sky-300" />
          <p class="text-sm font-semibold text-sky-100">Drop files or folders to upload</p>
          <p class="mt-1 text-xs text-sky-300">Destination: {{ currentPath }}</p>
        </div>

        <!-- Empty State -->
        <div
          v-if="!loadingDir && !loadingRoots && visibleEntries.length === 0"
          class="flex flex-1 flex-col items-center justify-center p-8 text-center"
        >
          <FolderOpen class="mb-3 h-12 w-12 text-slate-600" />
          <p class="text-sm font-medium text-slate-300">
            {{ roots.length === 0 ? 'No shared folders available' : 'This folder is empty' }}
          </p>
          <p v-if="currentPath && !isReadOnly" class="mt-1 text-xs text-slate-500">
            Drop files or folders here to upload, or click Create / Upload above.
          </p>
        </div>

        <!-- List View -->
        <div v-else-if="viewMode === 'list'" class="min-h-0 flex-1 overflow-auto">
          <div
            v-if="currentRoot?.kind === 'volume_root'"
            class="flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-[11px] text-amber-200"
          >
            <span>
              <strong>Admin Advanced Mode:</strong> Viewing raw volume root (<code>{{ currentRoot.real_path }}</code>). System <code>@*</code> subvolumes can be inspected, moved, or deleted.
            </span>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded border border-amber-400/40 bg-amber-500/20 px-2 py-0.5 text-[11px] font-semibold text-amber-200 hover:bg-amber-500/30 disabled:opacity-50"
              :disabled="calculatingSizes"
              @click="calculateCurrentFolderSizes"
            >
              <PuqLoader v-if="calculatingSizes" variant="spinner" class="h-3 w-3" />
              <span>{{ calculatingSizes ? 'Calculating...' : 'Calculate Folder Sizes' }}</span>
            </button>
          </div>
          <table class="w-full border-collapse text-left text-xs">
            <thead class="puq-table-head sticky top-0 z-10 border-b border-slate-800 text-[11px] uppercase">
              <tr>
                <th class="w-9 px-3 py-2">
                  <input type="checkbox" :checked="allSelected" class="rounded" @change="toggleSelectAll" />
                </th>
                <th class="cursor-pointer px-3 py-2 hover:text-slate-200" @click="toggleSort('name')">
                  Name {{ sortBy === 'name' ? (sortAsc ? '↑' : '↓') : '' }}
                </th>
                <th class="w-28 cursor-pointer px-3 py-2 text-right hover:text-slate-200" @click="toggleSort('size')">
                  Size {{ sortBy === 'size' ? (sortAsc ? '↑' : '↓') : '' }}
                </th>
                <th class="w-28 cursor-pointer px-3 py-2 hover:text-slate-200" @click="toggleSort('type')">
                  File Type {{ sortBy === 'type' ? (sortAsc ? '↑' : '↓') : '' }}
                </th>
                <th class="w-44 cursor-pointer px-3 py-2 hover:text-slate-200" @click="toggleSort('modified')">
                  Date Modified {{ sortBy === 'modified' ? (sortAsc ? '↑' : '↓') : '' }}
                </th>
                <th v-if="optionalCols.created" class="w-44 px-3 py-2">Date Created</th>
                <th v-if="optionalCols.accessed" class="w-44 px-3 py-2">Date Accessed</th>
                <th v-if="optionalCols.owner" class="w-24 px-3 py-2">Owner</th>
                <th v-if="optionalCols.group" class="w-24 px-3 py-2">Group</th>
                <th v-if="optionalCols.mode" class="w-20 px-3 py-2">Mode</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/60">
              <tr
                v-for="entry in visibleEntries"
                :key="entry.path"
                :draggable="!entry.is_system"
                class="cursor-pointer transition"
                :class="[
                  selectedPaths.has(entry.path)
                    ? 'bg-sky-500/15 text-slate-100'
                    : 'hover:bg-slate-800/50 text-slate-200',
                  dragOverTargetPath === entry.path ? 'ring-1 ring-inset ring-sky-400 bg-sky-500/20' : '',
                ]"
                @click="selectEntry(entry, $event)"
                @dblclick="openEntry(entry)"
                @contextmenu.prevent="openContextMenu($event, entry)"
                @dragstart="onEntryDragStart(entry, $event)"
                @dragend="onEntryDragEnd"
                @dragover="entry.is_dir ? onTargetDragOver(entry.path, entry.name, $event) : undefined"
                @dragleave="onTargetDragLeave"
                @drop="entry.is_dir ? onTargetDrop(entry.path, entry.name, $event) : undefined"
              >
                <td class="px-3 py-2" @click.stop>
                  <input
                    type="checkbox"
                    :checked="selectedPaths.has(entry.path)"
                    class="rounded"
                    @change="toggleSelectPath(entry.path)"
                  />
                </td>
                <td class="px-3 py-2">
                  <div class="flex items-center gap-2">
                    <component
                      :is="entryIcon(entry)"
                      class="h-4 w-4 shrink-0"
                      :class="
                        entry.is_dir
                          ? entry.is_system
                            ? 'text-slate-400'
                            : 'text-amber-400'
                          : entry.is_archive
                            ? 'text-indigo-400'
                            : 'text-sky-400'
                      "
                    />
                    <span class="truncate font-medium">{{ entry.name }}</span>
                  </div>
                </td>
                <td class="px-3 py-2 text-right font-mono text-slate-400">
                  <template v-if="!entry.is_dir">{{ formatBytes(entry.size_bytes) }}</template>
                  <template v-else-if="calculatedDirSizes[entry.path] !== undefined">
                    <span class="text-slate-200">{{ formatBytes(calculatedDirSizes[entry.path]) }}</span>
                  </template>
                  <button
                    v-else
                    type="button"
                    class="rounded px-1.5 py-0.5 text-[10px] text-sky-400 hover:bg-sky-500/15"
                    @click.stop="calculateSingleDirSize(entry)"
                  >
                    <PuqLoader v-if="calculatingSinglePath[entry.path]" variant="spinner" class="inline h-3 w-3" />
                    <span v-else>Calculate</span>
                  </button>
                </td>
                <td class="px-3 py-2 text-slate-400">{{ entry.file_type }}</td>
                <td class="px-3 py-2 text-slate-400">{{ formatDate(entry.modified_at) }}</td>
                <td v-if="optionalCols.created" class="px-3 py-2 text-slate-400">{{ formatDate(entry.created_at) }}</td>
                <td v-if="optionalCols.accessed" class="px-3 py-2 text-slate-400">{{ formatDate(entry.accessed_at) }}</td>
                <td v-if="optionalCols.owner" class="px-3 py-2 text-slate-400">{{ entry.owner }}</td>
                <td v-if="optionalCols.group" class="px-3 py-2 text-slate-400">{{ entry.group }}</td>
                <td v-if="optionalCols.mode" class="px-3 py-2 font-mono text-slate-400">{{ entry.mode }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- Tile View -->
        <div v-else class="min-h-0 flex-1 overflow-auto p-4">
          <div class="grid grid-cols-2 gap-3 sm:grid-cols-4 md:grid-cols-6 lg:grid-cols-7">
            <div
              v-for="entry in visibleEntries"
              :key="entry.path"
              :draggable="!entry.is_system"
              class="group relative flex cursor-pointer flex-col items-center rounded-xl border p-3 text-center transition"
              :class="[
                selectedPaths.has(entry.path)
                  ? 'border-sky-500/70 bg-sky-500/15'
                  : 'border-slate-800/80 bg-slate-950/30 hover:border-slate-700 hover:bg-slate-800/50',
                dragOverTargetPath === entry.path ? 'ring-2 ring-sky-400' : '',
              ]"
              @click="selectEntry(entry, $event)"
              @dblclick="openEntry(entry)"
              @contextmenu.prevent="openContextMenu($event, entry)"
              @dragstart="onEntryDragStart(entry, $event)"
              @dragend="onEntryDragEnd"
              @dragover="entry.is_dir ? onTargetDragOver(entry.path, entry.name, $event) : undefined"
              @dragleave="onTargetDragLeave"
              @drop="entry.is_dir ? onTargetDrop(entry.path, entry.name, $event) : undefined"
            >
              <input
                type="checkbox"
                :checked="selectedPaths.has(entry.path)"
                class="absolute top-2 left-2 rounded opacity-70 group-hover:opacity-100"
                @click.stop
                @change="toggleSelectPath(entry.path)"
              />
              <component
                :is="entryIcon(entry)"
                class="mt-2 mb-2 h-10 w-10"
                :class="
                  entry.is_dir
                    ? entry.is_system
                      ? 'text-slate-400'
                      : 'text-amber-400'
                    : entry.is_archive
                      ? 'text-indigo-400'
                      : 'text-sky-400'
                "
              />
              <span class="w-full truncate text-xs font-medium text-slate-200">{{ entry.name }}</span>
              <span class="mt-0.5 text-[10px] text-slate-500">
                {{
                  entry.is_dir
                    ? (calculatedDirSizes[entry.path] !== undefined
                        ? formatBytes(calculatedDirSizes[entry.path])
                        : entry.file_type)
                    : formatBytes(entry.size_bytes)
                }}
              </span>
            </div>
          </div>
        </div>

        <!-- Compact Floating Background Progress Pill (when active task/upload runs while Monitor is closed) -->
        <div
          v-if="(latestFloatingTask || latestFloatingUpload) && !fileTaskStore.monitorOpen.value"
          class="absolute right-4 bottom-3 z-20 w-72 cursor-pointer rounded-xl border border-slate-700 bg-slate-900/95 p-3 shadow-2xl backdrop-blur-xs transition hover:border-sky-500/60"
          @click="fileTaskStore.openMonitor(latestFloatingUpload ? 'upload' : 'background')"
        >
          <template v-if="latestFloatingTask">
            <div class="flex items-center justify-between gap-2 text-xs">
              <span class="truncate font-semibold text-slate-100">{{ latestFloatingTask.title }}</span>
              <span class="shrink-0 font-mono text-sky-400">{{ latestFloatingTask.percent.toFixed(0) }}%</span>
            </div>
            <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
              <div
                class="h-full bg-sky-500 transition-all"
                :style="{ width: `${Math.min(100, latestFloatingTask.percent).toFixed(1)}%` }"
              />
            </div>
            <div class="mt-1 flex items-center justify-between text-[11px] text-slate-400">
              <span class="truncate">{{ latestFloatingTask.current_item || 'Processing...' }}</span>
              <span class="shrink-0">{{ formatSpeed(latestFloatingTask.speed_bytes_sec) }}</span>
            </div>
          </template>
          <template v-else-if="latestFloatingUpload">
            <div class="flex items-center justify-between gap-2 text-xs">
              <span class="truncate font-semibold text-slate-100">Uploading {{ latestFloatingUpload.name }}</span>
              <span class="shrink-0 font-mono text-emerald-400">{{ latestFloatingUpload.percent.toFixed(0) }}%</span>
            </div>
            <div class="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
              <div
                class="h-full bg-emerald-500 transition-all"
                :style="{ width: `${Math.min(100, latestFloatingUpload.percent).toFixed(1)}%` }"
              />
            </div>
            <div class="mt-1 flex items-center justify-between text-[11px] text-slate-400">
              <span>{{ activeUploads.length }} active upload(s)</span>
              <span>{{ formatSpeed(latestFloatingUpload.speedBytesSec) }}</span>
            </div>
          </template>
        </div>
      </main>
    </div>

    <!-- Footer Status Bar with Quota Bar -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-slate-800 bg-slate-950/60 px-3 py-1.5 text-[11px] text-slate-400">
      <div class="flex items-center gap-3">
        <span>{{ visibleEntries.length }} item(s)</span>
        <span v-if="hasSelection" class="text-sky-400">
          {{ selectedEntries.length }} selected
          <template v-if="selectedSizeTotal > 0">({{ formatBytes(selectedSizeTotal) }})</template>
        </span>
      </div>
      <div v-if="currentRoot" class="flex flex-wrap items-center gap-3">
        <!-- Quota / Capacity Bar -->
        <div
          v-if="currentRoot.quota_bytes && currentRoot.quota_bytes > 0"
          class="flex items-center gap-2 rounded-md border border-slate-800 bg-slate-900/80 px-2 py-0.5"
          :title="quotaTooltip(currentRoot.used_bytes, currentRoot.quota_bytes, currentRoot.free_bytes, currentRoot.volume_free_bytes)"
        >
          <span class="text-slate-300">
            {{ currentRoot.quota_source === 'user_home_quota' ? 'Home Quota' : currentRoot.quota_source === 'user_quota' ? 'User Quota' : 'Quota' }}:
          </span>
          <div class="h-2 w-28 overflow-hidden rounded-full bg-slate-800">
            <div
              class="h-full transition-all"
              :class="quotaBarColor(quotaPercent(currentRoot.used_bytes, currentRoot.quota_bytes))"
              :style="{ width: `${quotaPercent(currentRoot.used_bytes, currentRoot.quota_bytes).toFixed(1)}%` }"
            />
          </div>
          <span class="font-mono text-slate-200">
            {{ formatBytes(currentRoot.used_bytes ?? 0) }} / {{ formatBytes(currentRoot.quota_bytes) }}
          </span>
          <span class="text-emerald-400 font-medium">({{ formatBytes(currentRoot.free_bytes ?? 0) }} free)</span>
        </div>
        <span
          v-else-if="currentRoot.free_bytes && currentRoot.free_bytes > 0"
          class="font-mono text-slate-400"
          :title="quotaTooltip(currentRoot.used_bytes, 0, currentRoot.free_bytes, currentRoot.volume_free_bytes)"
        >
          {{ formatBytes(currentRoot.free_bytes) }} free
        </span>

        <span class="flex items-center gap-1">
          <ShieldCheck class="h-3.5 w-3.5" :class="isReadOnly ? 'text-amber-400' : 'text-emerald-400'" />
          {{ isReadOnly ? 'Read Only' : 'Read / Write' }}
        </span>
        <span v-if="currentRoot.recycle_bin_enabled" class="flex items-center gap-1 text-slate-400">
          <Trash2 class="h-3 w-3" />
          #recycle enabled
        </span>
      </div>
    </div>

    <!-- Floating Drag Tooltip ("(+) Copy or move to ...") -->
    <div
      v-if="dragHoverBadge.visible"
      class="pointer-events-none fixed z-[75] flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs font-medium text-slate-100 shadow-2xl"
      :style="{ left: `${dragHoverBadge.x}px`, top: `${dragHoverBadge.y}px` }"
    >
      <span class="flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-emerald-500 text-[11px] font-bold text-white">+</span>
      <span>Copy or move to "{{ dragHoverBadge.targetName }}"</span>
    </div>

    <!-- Drop Action Choice Menu (Copy/Move - Overwrite/Skip/Cancel) -->
    <div
      v-if="dropMenu.open"
      class="fixed z-[75] w-52 overflow-hidden rounded-xl border border-slate-700 bg-slate-900 py-1 text-xs shadow-2xl"
      :style="{ left: `${dropMenu.x}px`, top: `${dropMenu.y}px` }"
      @click.stop
    >
      <div class="border-b border-slate-800 px-3 py-1.5 font-semibold text-slate-200 truncate">
        [{{ dropMenu.targetName }}]
      </div>
      <button
        type="button"
        class="flex w-full items-center gap-2 px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
        @click="executeDropAction('copy', 'overwrite')"
      >
        <Copy class="h-3.5 w-3.5 text-sky-400" />
        <span>Copy - Overwrite</span>
      </button>
      <button
        type="button"
        class="flex w-full items-center gap-2 px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
        @click="executeDropAction('copy', 'skip')"
      >
        <Copy class="h-3.5 w-3.5 text-amber-400" />
        <span>Copy - Skip</span>
      </button>
      <button
        type="button"
        class="flex w-full items-center gap-2 px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
        @click="executeDropAction('move', 'overwrite')"
      >
        <FolderInput class="h-3.5 w-3.5 text-sky-400" />
        <span>Move - Overwrite</span>
      </button>
      <button
        type="button"
        class="flex w-full items-center gap-2 px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
        @click="executeDropAction('move', 'skip')"
      >
        <FolderInput class="h-3.5 w-3.5 text-amber-400" />
        <span>Move - Skip</span>
      </button>
      <div class="my-1 border-t border-slate-800" />
      <button
        type="button"
        class="flex w-full items-center justify-center px-3 py-1.5 text-slate-400 hover:bg-slate-800 hover:text-slate-100"
        @click="dropMenu.open = false"
      >
        <span>Cancel</span>
      </button>
    </div>

    <!-- Right-Click Context Menu -->
    <div
      v-if="contextMenu.open"
      class="fixed z-50 w-52 rounded-lg border border-slate-700 bg-slate-900 py-1 shadow-2xl"
      :style="{ left: `${contextMenu.x}px`, top: `${contextMenu.y}px` }"
      @click.stop
    >
      <template v-if="contextMenu.entry">
        <button
          v-if="contextMenu.entry.is_dir"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openEntry(contextMenu.entry)"
        >
          <FolderOpen class="h-3.5 w-3.5 text-amber-400" />
          <span>Open</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="triggerDownload(selectedEntries.map((e) => e.path))"
        >
          <ArrowDownToLine class="h-3.5 w-3.5 text-sky-400" />
          <span>Download</span>
        </button>
        <button
          v-if="!isReadOnly && singleSelected && !singleSelected.is_system"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openRename(singleSelected)"
        >
          <Edit3 class="h-3.5 w-3.5" />
          <span>Rename</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openDestModal('copy')"
        >
          <Copy class="h-3.5 w-3.5 text-sky-400" />
          <span>Copy to...</span>
        </button>
        <button
          v-if="!isReadOnly"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openDestModal('move')"
        >
          <FolderInput class="h-3.5 w-3.5 text-amber-400" />
          <span>Move to...</span>
        </button>
        <div v-if="!isReadOnly" class="my-1 border-t border-slate-800" />
        <button
          v-if="!isReadOnly"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openArchiveModal()"
        >
          <Archive class="h-3.5 w-3.5 text-indigo-400" />
          <span>Add to Archive...</span>
        </button>
        <button
          v-if="!isReadOnly && singleSelected && isArchiveName(singleSelected.name)"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openExtractModal(singleSelected.path)"
        >
          <PackageOpen class="h-3.5 w-3.5 text-emerald-400" />
          <span>Extract...</span>
        </button>
        <div class="my-1 border-t border-slate-800" />
        <button
          v-if="!isReadOnly"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-rose-400 hover:bg-rose-500/10"
          @click="openDeleteModal()"
        >
          <Trash2 class="h-3.5 w-3.5" />
          <span>Delete</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openPropertiesModal(singleSelected)"
        >
          <Info class="h-3.5 w-3.5 text-sky-400" />
          <span>Properties</span>
        </button>
      </template>
      <template v-else-if="contextMenu.treeItem">
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="navigateTo(contextMenu.treeItem.path, true)"
        >
          <FolderOpen class="h-3.5 w-3.5 text-amber-400" />
          <span>Open</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openCreateFolder(contextMenu.treeItem.path)"
        >
          <FolderPlus class="h-3.5 w-3.5 text-sky-400" />
          <span>Create folder</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="triggerFileUpload('keep_both', contextMenu.treeItem.path)"
        >
          <Upload class="h-3.5 w-3.5 text-emerald-400" />
          <span>Upload files...</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="triggerFolderUpload('keep_both', contextMenu.treeItem.path)"
        >
          <FolderOpen class="h-3.5 w-3.5 text-sky-400" />
          <span>Upload folder...</span>
        </button>
        <div class="my-1 border-t border-slate-800" />
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="reloadTreeNode(contextMenu.treeItem.path); closeAllDropdowns()"
        >
          <RefreshCw class="h-3.5 w-3.5" />
          <span>Refresh folder</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openPropertiesModal({ name: contextMenu.treeItem.name, path: contextMenu.treeItem.path, is_dir: true, size_bytes: 0, file_type: 'Folder', modified_at: '', created_at: '', accessed_at: '', mode: '', owner: '', group: '' })"
        >
          <Info class="h-3.5 w-3.5 text-sky-400" />
          <span>Properties</span>
        </button>
      </template>
      <template v-else>
        <button
          v-if="!isReadOnly && currentPath"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openCreateFolder()"
        >
          <FolderPlus class="h-3.5 w-3.5 text-sky-400" />
          <span>Create folder</span>
        </button>
        <button
          v-if="!isReadOnly && currentPath"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="triggerFileUpload('keep_both')"
        >
          <Upload class="h-3.5 w-3.5 text-emerald-400" />
          <span>Upload files...</span>
        </button>
        <button
          v-if="!isReadOnly && currentPath"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="triggerFolderUpload('keep_both')"
        >
          <FolderOpen class="h-3.5 w-3.5 text-sky-400" />
          <span>Upload folder...</span>
        </button>
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="refreshCurrent"
        >
          <RefreshCw class="h-3.5 w-3.5" />
          <span>Refresh</span>
        </button>
        <button
          v-if="currentPath"
          type="button"
          class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-slate-200 hover:bg-slate-800"
          @click="openPropertiesModal(null)"
        >
          <Info class="h-3.5 w-3.5 text-sky-400" />
          <span>Folder properties</span>
        </button>
      </template>
    </div>

    <!-- Create Folder Modal -->
    <div
      v-if="createFolderModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop"
      @click.self="!createFolderModal.busy && (createFolderModal.open = false)"
    >
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="createFolderModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Create Folder</h3>
        </div>
        <div class="space-y-3 p-5">
          <p class="text-xs text-slate-400">Location: {{ createFolderModal.parentPath || currentPath }}</p>
          <div>
            <label class="mb-1 block text-xs font-medium text-slate-300">Folder name</label>
            <input
              v-model="createFolderModal.name"
              type="text"
              placeholder="New Folder"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 outline-none focus:border-sky-500"
              autofocus
              @keydown.enter="submitCreateFolder"
            />
          </div>
          <InlineErrorAlert v-if="createFolderModal.error" :message="createFolderModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="createFolderModal.busy" @click="createFolderModal.open = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :loading="createFolderModal.busy" @click="submitCreateFolder">
            OK
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Rename Modal -->
    <div
      v-if="renameModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop"
      @click.self="!renameModal.busy && (renameModal.open = false)"
    >
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="renameModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Rename</h3>
        </div>
        <div class="space-y-3 p-5">
          <div>
            <label class="mb-1 block text-xs font-medium text-slate-300">New name</label>
            <input
              v-model="renameModal.name"
              type="text"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 outline-none focus:border-sky-500"
              autofocus
              @keydown.enter="submitRename"
            />
          </div>
          <InlineErrorAlert v-if="renameModal.error" :message="renameModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="renameModal.busy" @click="renameModal.open = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :loading="renameModal.busy" @click="submitRename">
            OK
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Copy / Move Destination Picker Modal -->
    <div
      v-if="destModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop"
      @click.self="!destModal.busy && (destModal.open = false)"
    >
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="destModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">
            {{ destModal.mode === 'copy' ? 'Copy to...' : 'Move to...' }}
          </h3>
          <p class="mt-0.5 text-xs text-slate-400">Select a destination folder for {{ destModal.sources.length }} item(s).</p>
        </div>
        <div class="space-y-3 p-5">
          <div class="flex flex-wrap gap-1.5">
            <button
              v-for="r in roots"
              :key="r.virtual_path"
              type="button"
              class="rounded-md border px-2 py-1 text-xs transition"
              :class="
                destModal.pickerCurrent.startsWith(r.virtual_path)
                  ? 'border-sky-500 bg-sky-500/15 text-sky-300'
                  : 'border-slate-700 bg-slate-950/40 text-slate-300 hover:bg-slate-800'
              "
              @click="loadPickerDirectory(r.virtual_path, 'dest')"
            >
              {{ r.name }}
            </button>
          </div>
          <div class="rounded-lg border border-slate-800 bg-slate-950/50">
            <div class="flex items-center justify-between border-b border-slate-800 px-3 py-1.5 text-xs text-slate-300">
              <span class="truncate font-mono">{{ destModal.pickerCurrent }}</span>
              <button
                v-if="destModal.pickerCurrent.split('/').filter(Boolean).length > 1"
                type="button"
                class="text-sky-400 hover:underline"
                @click="
                  loadPickerDirectory(
                    '/' + destModal.pickerCurrent.split('/').filter(Boolean).slice(0, -1).join('/'),
                    'dest'
                  )
                "
              >
                Up
              </button>
            </div>
            <div class="max-h-52 overflow-y-auto p-2">
              <div v-if="destModal.pickerLoading" class="py-6 text-center text-xs text-slate-500">Loading...</div>
              <div v-else-if="destModal.pickerEntries.length === 0" class="py-6 text-center text-xs text-slate-500">
                No subfolders here. Selected destination: {{ destModal.selectedDest }}
              </div>
              <button
                v-for="d in destModal.pickerEntries"
                :key="d.path"
                type="button"
                class="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs transition hover:bg-slate-800"
                :class="destModal.selectedDest === d.path ? 'bg-sky-500/20 text-sky-300' : 'text-slate-200'"
                @click="destModal.selectedDest = d.path"
                @dblclick="loadPickerDirectory(d.path, 'dest')"
              >
                <Folder class="h-3.5 w-3.5 text-amber-400" />
                <span class="truncate">{{ d.name }}</span>
              </button>
            </div>
          </div>
          <div class="text-xs text-slate-400">
            Destination: <span class="font-medium text-sky-400">{{ destModal.selectedDest }}</span>
          </div>
          <InlineErrorAlert v-if="destModal.error" :message="destModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="destModal.busy" @click="destModal.open = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :loading="destModal.busy" @click="submitDestModal">
            OK
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Conflict Resolution Modal (ref-187) -->
    <div
      v-if="conflictModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/65 p-4 backdrop-blur-[1px]"
    >
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="conflictModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">
            {{ conflictModal.conflicts.length }} item(s) already exist in destination
          </h3>
          <p class="mt-0.5 text-xs text-slate-400">
            Choose how to handle existing items in {{ conflictModal.destination }}:
          </p>
        </div>
        <div class="space-y-2.5 p-5">
          <div class="max-h-28 overflow-y-auto rounded-lg border border-slate-800 bg-slate-950/50 p-2 text-xs text-slate-300">
            <div v-for="c in conflictModal.conflicts" :key="c.source_path" class="flex items-center justify-between py-0.5">
              <span class="truncate font-medium">{{ c.name }}</span>
              <span class="shrink-0 text-[11px] text-slate-400">→ Keep Both: {{ c.proposed_keep_both }}</span>
            </div>
          </div>

          <button
            type="button"
            class="flex w-full flex-col rounded-xl border border-slate-700 bg-slate-950/40 p-3.5 text-left transition hover:border-sky-500 hover:bg-sky-500/10"
            :disabled="conflictModal.busy"
            @click="resolveConflict('overwrite')"
          >
            <span class="text-xs font-semibold text-slate-100">
              {{ conflictModal.mode === 'move' ? 'Move and Replace' : 'Copy and Replace' }}
            </span>
            <span class="mt-0.5 text-[11px] text-slate-400">
              Overwrite existing file(s) or merge folders in the destination with the source items.
            </span>
          </button>

          <button
            type="button"
            class="flex w-full flex-col rounded-xl border border-slate-700 bg-slate-950/40 p-3.5 text-left transition hover:border-amber-500 hover:bg-amber-500/10"
            :disabled="conflictModal.busy"
            @click="resolveConflict('skip')"
          >
            <span class="text-xs font-semibold text-slate-100">Skip</span>
            <span class="mt-0.5 text-[11px] text-slate-400">
              Keep existing files in the destination untouched and skip conflicting items.
            </span>
          </button>

          <button
            type="button"
            class="flex w-full flex-col rounded-xl border border-slate-700 bg-slate-950/40 p-3.5 text-left transition hover:border-emerald-500 hover:bg-emerald-500/10"
            :disabled="conflictModal.busy"
            @click="resolveConflict('keep_both')"
          >
            <span class="text-xs font-semibold text-slate-100">
              {{ conflictModal.mode === 'move' ? 'Move, but keep both files' : 'Copy, but keep both files' }}
            </span>
            <span class="mt-0.5 text-[11px] text-slate-400">
              Automatically rename incoming items (for example: {{ conflictModal.conflicts[0]?.proposed_keep_both }}).
            </span>
          </button>
          <InlineErrorAlert v-if="conflictModal.error" :message="conflictModal.error" />
        </div>
        <div class="flex justify-end border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="conflictModal.busy" @click="conflictModal.open = false">
            Cancel
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Add to Archive Modal -->
    <div
      v-if="archiveModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop"
      @click.self="!archiveModal.busy && (archiveModal.open = false)"
    >
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="archiveModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Add to Archive</h3>
          <p class="mt-0.5 text-xs text-slate-400">Compress {{ archiveModal.sources.length }} selected item(s) in background.</p>
        </div>
        <div class="space-y-3 p-5">
          <div>
            <label class="mb-1 block text-xs font-medium text-slate-300">Archive filename</label>
            <input
              v-model="archiveModal.name"
              type="text"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 outline-none focus:border-sky-500"
            />
          </div>
          <div>
            <label class="mb-1 block text-xs font-medium text-slate-300">Archive format</label>
            <select
              v-model="archiveModal.format"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 outline-none focus:border-sky-500"
            >
              <option value="zip">ZIP Archive (.zip)</option>
              <option value="tar.gz">Gzipped Tarball (.tar.gz)</option>
            </select>
          </div>
          <InlineErrorAlert v-if="archiveModal.error" :message="archiveModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="archiveModal.busy" @click="archiveModal.open = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :loading="archiveModal.busy" @click="submitArchiveModal">
            OK
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Extract Archive Modal -->
    <div
      v-if="extractModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop"
      @click.self="!extractModal.busy && (extractModal.open = false)"
    >
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <!-- WindowLoaderOverlay removed on mutation modal per Instant Close standard -->
        <div :inert="extractModal.busy">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Extract Archive</h3>
          <p class="mt-0.5 truncate text-xs text-slate-400">Source: {{ extractModal.source }}</p>
        </div>
        <div class="space-y-3 p-5">
          <div class="rounded-lg border border-slate-800 bg-slate-950/50">
            <div class="flex items-center justify-between border-b border-slate-800 px-3 py-1.5 text-xs text-slate-300">
              <span class="truncate font-mono">{{ extractModal.pickerCurrent }}</span>
              <button
                v-if="extractModal.pickerCurrent.split('/').filter(Boolean).length > 1"
                type="button"
                class="text-sky-400 hover:underline"
                @click="
                  loadPickerDirectory(
                    '/' + extractModal.pickerCurrent.split('/').filter(Boolean).slice(0, -1).join('/'),
                    'extract'
                  )
                "
              >
                Up
              </button>
            </div>
            <div class="max-h-44 overflow-y-auto p-2">
              <div v-if="extractModal.pickerLoading" class="py-5 text-center text-xs text-slate-500">Loading...</div>
              <div v-else-if="extractModal.pickerEntries.length === 0" class="py-5 text-center text-xs text-slate-500">
                Extract into: {{ extractModal.destination }}
              </div>
              <button
                v-for="d in extractModal.pickerEntries"
                :key="d.path"
                type="button"
                class="flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs transition hover:bg-slate-800"
                :class="extractModal.destination === d.path ? 'bg-sky-500/20 text-sky-300' : 'text-slate-200'"
                @click="extractModal.destination = d.path"
                @dblclick="loadPickerDirectory(d.path, 'extract')"
              >
                <Folder class="h-3.5 w-3.5 text-amber-400" />
                <span class="truncate">{{ d.name }}</span>
              </button>
            </div>
          </div>

          <div>
            <label class="mb-1 block text-xs font-medium text-slate-300">When destination file already exists</label>
            <select
              v-model="extractModal.conflictPolicy"
              class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-100 outline-none focus:border-sky-500"
            >
              <option value="overwrite">Overwrite existing files</option>
              <option value="skip">Skip existing files</option>
              <option value="keep_both">Keep both files</option>
            </select>
          </div>
          <InlineErrorAlert v-if="extractModal.error" :message="extractModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" :disabled="extractModal.busy" @click="extractModal.open = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :loading="extractModal.busy" @click="submitExtractModal">
            Extract
          </ActionButton>
        </div>
        </div>
      </div>
    </div>

    <!-- Delete Confirmation Modal -->
    <div
      v-if="deleteModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-[1px]"
    >
      <div class="w-full max-w-md overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">Confirm Delete</h3>
        </div>
        <div class="space-y-3 p-5 text-xs text-slate-300">
          <p v-if="deleteModal.recycleEnabled && !deleteModal.permanent">
            Move {{ deleteModal.paths.length }} selected item(s) to the shared folder's <code>#recycle</code> bin?
          </p>
          <p v-else class="text-rose-300">
            Permanently delete {{ deleteModal.paths.length }} selected item(s)? This cannot be undone.
          </p>
          <label v-if="deleteModal.recycleEnabled" class="flex cursor-pointer items-center gap-2 text-xs text-slate-400">
            <input v-model="deleteModal.permanent" type="checkbox" class="rounded" />
            <span>Delete permanently (skip #recycle)</span>
          </label>
          <InlineErrorAlert v-if="deleteModal.error" :message="deleteModal.error" />
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" @click="deleteModal.open = false">Cancel</ActionButton>
          <ActionButton variant="danger" size="sm" :loading="deleteModal.busy" @click="submitDeleteModal">
            Delete
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- Properties Modal (General & Permission, ref-155..ref-156) -->
    <div
      v-if="propertiesModal.open"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-[1px]"
    >
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <WindowLoaderOverlay :loading="propertiesModal.loading" label="Calculating properties..." />
        <div class="puq-wizard-header flex items-center justify-between border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">
            Properties {{ propertiesModal.data ? `— ${propertiesModal.data.name}` : '' }}
          </h3>
          <button type="button" class="text-slate-400 hover:text-slate-100" @click="propertiesModal.open = false">
            <X class="h-4 w-4" />
          </button>
        </div>

        <div class="flex border-b border-slate-800 px-5">
          <button
            type="button"
            class="border-b-2 px-3 py-2 text-xs font-medium transition"
            :class="
              propertiesModal.tab === 'general'
                ? 'border-sky-500 text-sky-400'
                : 'border-transparent text-slate-400 hover:text-slate-200'
            "
            @click="propertiesModal.tab = 'general'"
          >
            General
          </button>
          <button
            type="button"
            class="border-b-2 px-3 py-2 text-xs font-medium transition"
            :class="
              propertiesModal.tab === 'permission'
                ? 'border-sky-500 text-sky-400'
                : 'border-transparent text-slate-400 hover:text-slate-200'
            "
            @click="propertiesModal.tab = 'permission'"
          >
            Permission
          </button>
        </div>

        <div v-if="propertiesModal.data" class="space-y-3 p-5 text-xs">
          <template v-if="propertiesModal.tab === 'general'">
            <div class="grid grid-cols-3 items-center gap-2">
              <span class="text-slate-400">Name</span>
              <input
                v-model="propertiesModal.editName"
                type="text"
                :disabled="isReadOnly || propertiesModal.data.path === currentRoot?.virtual_path"
                class="col-span-2 rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-100 outline-none focus:border-sky-500 disabled:opacity-60"
              />
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Location</span>
              <span class="col-span-2 font-mono text-slate-200">{{ propertiesModal.data.location }}</span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Size</span>
              <span class="col-span-2 text-slate-200">
                {{ formatBytes(propertiesModal.data.size_bytes) }} ({{ propertiesModal.data.size_bytes.toLocaleString() }} bytes)
              </span>
            </div>
            <div v-if="propertiesModal.data.is_dir" class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Contains</span>
              <span class="col-span-2 text-slate-200">
                {{ propertiesModal.data.file_count }} Files, {{ propertiesModal.data.folder_count }} Folders
              </span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Date Modified</span>
              <span class="col-span-2 text-slate-300">{{ formatDate(propertiesModal.data.modified_at) }}</span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Date Created</span>
              <span class="col-span-2 text-slate-300">{{ formatDate(propertiesModal.data.created_at) }}</span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Date Accessed</span>
              <span class="col-span-2 text-slate-300">{{ formatDate(propertiesModal.data.accessed_at) }}</span>
            </div>
            <!-- Quota / Capacity Block -->
            <div
              v-if="propertiesModal.data.quota_bytes || propertiesModal.data.volume_free_bytes"
              class="rounded-lg border border-slate-800 bg-slate-950/50 p-3 space-y-2"
              :title="quotaTooltip(propertiesModal.data.quota_used_bytes, propertiesModal.data.quota_bytes, propertiesModal.data.quota_free_bytes, propertiesModal.data.volume_free_bytes)"
            >
              <div class="flex items-center justify-between text-xs">
                <span class="font-medium text-slate-200">
                  {{
                    propertiesModal.data.quota_bytes
                      ? (propertiesModal.data.quota_source === 'user_home_quota'
                        ? 'Home Quota Usage'
                        : propertiesModal.data.quota_source === 'user_quota'
                          ? 'User Share Quota Usage'
                          : 'Shared Folder Quota Usage')
                      : 'Storage Free Space'
                  }}
                </span>
                <span v-if="propertiesModal.data.quota_bytes" class="font-mono text-slate-300">
                  {{ quotaPercent(propertiesModal.data.quota_used_bytes, propertiesModal.data.quota_bytes).toFixed(1) }}% used
                </span>
              </div>
              <template v-if="propertiesModal.data.quota_bytes">
                <div class="h-2.5 w-full overflow-hidden rounded-full bg-slate-800">
                  <div
                    class="h-full transition-all"
                    :class="quotaBarColor(quotaPercent(propertiesModal.data.quota_used_bytes, propertiesModal.data.quota_bytes))"
                    :style="{ width: `${quotaPercent(propertiesModal.data.quota_used_bytes, propertiesModal.data.quota_bytes).toFixed(1)}%` }"
                  />
                </div>
                <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] text-slate-300">
                  <span>Used: <strong>{{ formatBytes(propertiesModal.data.quota_used_bytes ?? 0) }}</strong></span>
                  <span>Remaining: <strong class="text-emerald-400">{{ formatBytes(propertiesModal.data.quota_free_bytes ?? 0) }}</strong></span>
                  <span>Quota: <strong>{{ formatBytes(propertiesModal.data.quota_bytes) }}</strong></span>
                </div>
              </template>
              <div v-else class="text-[11px] text-slate-400">
                No quota limit · Volume free space: <strong class="text-slate-200">{{ formatBytes(propertiesModal.data.volume_free_bytes ?? 0) }}</strong>
              </div>
            </div>
            <div class="grid grid-cols-3 items-center gap-2 border-t border-slate-800 pt-2">
              <span class="text-slate-400">Direct Link</span>
              <div class="col-span-2 flex items-center gap-2">
                <span class="truncate font-mono text-[11px] text-slate-400">{{ propertiesModal.data.access_link }}</span>
                <button
                  type="button"
                  class="shrink-0 rounded border border-slate-700 px-2 py-1 text-[11px] text-sky-400 hover:bg-slate-800"
                  @click="copyAccessLink"
                >
                  <Check v-if="propertiesModal.copiedLink" class="inline h-3 w-3" />
                  <span v-else>Copy</span>
                </button>
              </div>
            </div>
          </template>

          <template v-else>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Owner</span>
              <span class="col-span-2 text-slate-200">{{ propertiesModal.data.owner }}</span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Group</span>
              <span class="col-span-2 text-slate-200">{{ propertiesModal.data.group }}</span>
            </div>
            <div class="grid grid-cols-3 gap-2">
              <span class="text-slate-400">Share Permission</span>
              <span class="col-span-2 text-slate-200">
                {{ propertiesModal.data.permission === 'read_only' ? 'Read Only' : 'Read / Write' }}
              </span>
            </div>
            <div class="grid grid-cols-3 items-center gap-2">
              <span class="text-slate-400">POSIX Mode</span>
              <input
                v-model="propertiesModal.editMode"
                type="text"
                maxlength="4"
                :disabled="isReadOnly"
                placeholder="0755"
                class="col-span-2 w-28 rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-xs text-slate-100 outline-none focus:border-sky-500"
              />
            </div>
            <label
              v-if="propertiesModal.data.is_dir && !isReadOnly"
              class="flex cursor-pointer items-center gap-2 pt-1 text-xs text-slate-300"
            >
              <input v-model="propertiesModal.recursive" type="checkbox" class="rounded" />
              <span>Apply mode recursively to this folder, subfolders, and files</span>
            </label>
          </template>
        </div>

        <div v-if="propertiesModal.error" class="px-5 pb-3">
          <InlineErrorAlert :message="propertiesModal.error" />
        </div>

        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" @click="propertiesModal.open = false">Close</ActionButton>
          <ActionButton
            v-if="!isReadOnly"
            variant="primary"
            size="sm"
            :loading="propertiesModal.saving"
            @click="savePropertiesModal"
          >
            Save
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- Settings Modal (Smart Drag & Drop + Hidden files) -->
    <div
      v-if="showSettingsModal"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-[1px]"
    >
      <div class="w-full max-w-md overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <div class="puq-wizard-header border-b border-slate-800 px-5 py-3.5">
          <h3 class="text-sm font-semibold text-slate-100">File Manager Settings</h3>
        </div>
        <div class="space-y-4 p-5 text-xs">
          <div>
            <div class="mb-2 font-semibold text-slate-200">Smart Drag and Drop Conflict Policy</div>
            <div class="space-y-1.5 text-slate-300">
              <label class="flex cursor-pointer items-center gap-2">
                <input v-model="smartDropPolicy" type="radio" value="ask" />
                <span>Ask me every time</span>
              </label>
              <label class="flex cursor-pointer items-center gap-2">
                <input v-model="smartDropPolicy" type="radio" value="overwrite" />
                <span>Overwrite existing files</span>
              </label>
              <label class="flex cursor-pointer items-center gap-2">
                <input v-model="smartDropPolicy" type="radio" value="skip" />
                <span>Skip conflicting files</span>
              </label>
              <label class="flex cursor-pointer items-center gap-2">
                <input v-model="smartDropPolicy" type="radio" value="keep_both" />
                <span>Keep both files (rename incoming)</span>
              </label>
            </div>
          </div>

          <div class="border-t border-slate-800 pt-3 space-y-2.5">
            <label class="flex cursor-pointer items-center gap-2 text-slate-300">
              <input v-model="showSystemFiles" type="checkbox" class="rounded" />
              <span>Show system folders (#recycle, @eaDir, hidden items)</span>
            </label>
            <div v-if="isAdminUser" class="space-y-1">
              <label class="flex cursor-pointer items-center gap-2 text-amber-300 font-medium">
                <input v-model="showAdminVolumeRoots" type="checkbox" class="rounded" />
                <span>Show volume roots &amp; system @ folders (Advanced Admin Mode)</span>
              </label>
              <p class="pl-5 text-[11px] text-slate-400">
                Shows raw mounted volume roots (/@puq-apps, /@puq-backups, /@puq-docker, /@puq-vms, etc.) so administrators can inspect folder sizes, move, or delete unwanted directories.
              </p>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <ActionButton variant="secondary" size="sm" @click="showSettingsModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" @click="saveSettings">OK</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
