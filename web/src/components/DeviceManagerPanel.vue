<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  AlertTriangle,
  Box,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Cpu,
  Download,
  ExternalLink,
  HardDrive,
  Layers,
  Monitor,
  Network,
  RefreshCw,
  RotateCw,
  Search,
  Server,
  Usb,
  X,
} from 'lucide-vue-next'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  DeviceCategoryGroup,
  DeviceInventoryResponse,
  StorageDiskView,
  SystemDeviceItem,
} from '../desktop/types'

const props = defineProps<{
  storageDisks?: StorageDiskView[]
  isAdmin?: boolean
}>()

const emit = defineEmits<{
  (e: 'open-storage'): void
  (e: 'open-network'): void
  (e: 'open-drivers'): void
}>()

const inventory = ref<DeviceInventoryResponse | null>(null)
const initialLoading = ref(true)
const refreshing = ref(false)
const rescanning = ref(false)
const errMsg = ref<string | null>(null)
const noticeMsg = ref<string | null>(null)
watch(noticeMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Device Manager')
    noticeMsg.value = null
  }
})

const searchQuery = ref('')
const onlyProblems = ref(false)
const expandedCats = ref<Record<string, boolean>>({
  system: true,
  storage_controllers: true,
  disk_drives: true,
  network_adapters: true,
  display_gpu: true,
  usb_devices: true,
  pci_devices: false,
  other_devices: true,
})
const selectedId = ref<string>('')
const copied = ref(false)

function categoryIcon(key: string) {
  switch (key) {
    case 'system':
      return Cpu
    case 'storage_controllers':
      return Server
    case 'disk_drives':
      return HardDrive
    case 'network_adapters':
      return Network
    case 'display_gpu':
      return Monitor
    case 'usb_devices':
      return Usb
    case 'pci_devices':
      return Layers
    default:
      return Box
  }
}

function mergeDiskLiveStatus(dev: SystemDeviceItem): SystemDeviceItem {
  if (dev.category !== 'disk_drives' || !props.storageDisks || props.storageDisks.length === 0) {
    return dev
  }
  const devName = dev.id.replace(/^disk:/, '')
  const matched = props.storageDisks.find(
    (d) => d.name === devName || d.dev_path === dev.slot || (dev.stable_id && d.disk_uuid === dev.stable_id),
  )
  if (!matched) return dev
  const isDeactivated = matched.status.toLowerCase() === 'deactivated'
  return {
    ...dev,
    status: isDeactivated ? 'disabled' : 'working',
    status_label: matched.status || dev.status_label,
    has_problem: isDeactivated,
    problem_reason: isDeactivated
      ? `Drive is deactivated in Storage Manager (${matched.allocation_role || 'Deactivated'}).`
      : undefined,
  }
}

function matchesSearch(dev: SystemDeviceItem, q: string): boolean {
  if (!q) return true
  const hay = [
    dev.name,
    dev.vendor,
    dev.model,
    dev.bus,
    dev.slot,
    dev.status_label,
    dev.driver.name,
    dev.driver.module,
    dev.hardware_ids.vendor_id,
    dev.hardware_ids.device_id,
    dev.hardware_ids.vendor_id && dev.hardware_ids.device_id
      ? `${dev.hardware_ids.vendor_id}:${dev.hardware_ids.device_id}`
      : '',
    dev.hardware_ids.class_name,
    dev.hardware_ids.modalias,
    dev.by_path,
    dev.stable_id,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase()
  return hay.includes(q)
}

const filteredCategories = computed<DeviceCategoryGroup[]>(() => {
  if (!inventory.value) return []
  const q = searchQuery.value.trim().toLowerCase()
  const out: DeviceCategoryGroup[] = []
  for (const cat of inventory.value.categories) {
    const merged = (cat.devices || []).map(mergeDiskLiveStatus)
    const filtered = merged.filter((d) => {
      if (onlyProblems.value && !d.has_problem) return false
      return matchesSearch(d, q)
    })
    if ((q || onlyProblems.value) && filtered.length === 0) continue
    if (!q && !onlyProblems.value && filtered.length === 0) continue
    const probCount = filtered.filter((d) => d.has_problem).length
    out.push({
      ...cat,
      count: filtered.length,
      problem_count: probCount,
      devices: filtered,
    })
  }
  return out
})

const allVisibleDevices = computed<SystemDeviceItem[]>(() => {
  const list: SystemDeviceItem[] = []
  for (const cat of filteredCategories.value) {
    for (const dev of cat.devices) {
      list.push(dev)
    }
  }
  return list
})

const selectedDevice = computed<SystemDeviceItem | null>(() => {
  const list = allVisibleDevices.value
  if (list.length === 0) return null
  return list.find((d) => d.id === selectedId.value) || list[0]
})

const problemCount = computed(() => {
  if (!inventory.value) return 0
  let count = 0
  for (const cat of inventory.value.categories) {
    for (const dev of cat.devices || []) {
      if (mergeDiskLiveStatus(dev).has_problem) count++
    }
  }
  return count
})

function isCategoryExpanded(key: string): boolean {
  if (searchQuery.value.trim() !== '' || onlyProblems.value) return true
  return expandedCats.value[key] ?? true
}

function toggleCategory(key: string) {
  expandedCats.value[key] = !isCategoryExpanded(key)
}

function expandAll() {
  for (const cat of filteredCategories.value) {
    expandedCats.value[cat.key] = true
  }
}

function collapseAll() {
  for (const cat of filteredCategories.value) {
    expandedCats.value[cat.key] = false
  }
}

function resetFilters() {
  searchQuery.value = ''
  onlyProblems.value = false
}

type TreeNavNode =
  | { kind: 'cat'; key: string }
  | { kind: 'dev'; catKey: string; id: string }

const visibleTreeNodes = computed<TreeNavNode[]>(() => {
  const nodes: TreeNavNode[] = []
  for (const cat of filteredCategories.value) {
    nodes.push({ kind: 'cat', key: cat.key })
    if (isCategoryExpanded(cat.key)) {
      for (const dev of cat.devices) {
        nodes.push({ kind: 'dev', catKey: cat.key, id: dev.id })
      }
    }
  }
  return nodes
})

function handleTreeKeydown(e: KeyboardEvent, current: TreeNavNode) {
  const nodes = visibleTreeNodes.value
  const idx = nodes.findIndex((n) =>
    current.kind === 'cat'
      ? n.kind === 'cat' && n.key === current.key
      : n.kind === 'dev' && n.id === current.id,
  )
  if (idx < 0) return

  if (e.key === 'ArrowDown') {
    e.preventDefault()
    const next = nodes[Math.min(idx + 1, nodes.length - 1)]
    if (next?.kind === 'dev') selectedId.value = next.id
  } else if (e.key === 'ArrowUp') {
    e.preventDefault()
    const prev = nodes[Math.max(idx - 1, 0)]
    if (prev?.kind === 'dev') selectedId.value = prev.id
  } else if (e.key === 'Home') {
    e.preventDefault()
    const firstDev = nodes.find((n): n is Extract<TreeNavNode, { kind: 'dev' }> => n.kind === 'dev')
    if (firstDev) selectedId.value = firstDev.id
  } else if (e.key === 'End') {
    e.preventDefault()
    for (let i = nodes.length - 1; i >= 0; i--) {
      const n = nodes[i]
      if (n.kind === 'dev') {
        selectedId.value = n.id
        break
      }
    }
  } else if (e.key === 'ArrowRight' && current.kind === 'cat') {
    e.preventDefault()
    expandedCats.value[current.key] = true
  } else if (e.key === 'ArrowLeft') {
    e.preventDefault()
    if (current.kind === 'cat') {
      expandedCats.value[current.key] = false
    } else {
      expandedCats.value[current.catKey] = false
    }
  }
}

function statusBadgeClass(dev: SystemDeviceItem): string {
  if (dev.status === 'error' || dev.status === 'init_failed') {
    return 'border-rose-500/40 bg-rose-500/15 text-rose-300'
  }
  if (dev.status === 'optional_available') {
    return 'border-sky-500/40 bg-sky-500/15 text-sky-300'
  }
  if (dev.status === 'no_driver' || dev.status === 'disabled') {
    return 'border-amber-500/40 bg-amber-500/15 text-amber-300'
  }
  return 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
}

function statusDotClass(dev: SystemDeviceItem): string {
  if (dev.status === 'error' || dev.status === 'init_failed') return 'bg-rose-400'
  if (dev.status === 'optional_available') return 'bg-sky-400'
  if (dev.status === 'no_driver' || dev.status === 'disabled') return 'bg-amber-400'
  return 'bg-emerald-400'
}

async function fetchDevices(forceRefresh = false) {
  errMsg.value = null
  if (inventory.value) refreshing.value = true
  try {
    const url = forceRefresh ? '/api/v1/system/devices?refresh=1' : '/api/v1/system/devices'
    const res = await fetch(url, { cache: 'no-store' })
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    }
    inventory.value = payload as DeviceInventoryResponse
    if (!selectedId.value && allVisibleDevices.value.length > 0) {
      selectedId.value = allVisibleDevices.value[0].id
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to inspect system devices'
  } finally {
    initialLoading.value = false
    refreshing.value = false
  }
}

async function rescanHardware() {
  if (!props.isAdmin || rescanning.value) return
  errMsg.value = null
  noticeMsg.value = null
  rescanning.value = true
  try {
    const res = await fetch('/api/v1/system/devices/rescan', { method: 'POST' })
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `HTTP ${res.status}`)
    }
    inventory.value = payload as DeviceInventoryResponse
    noticeMsg.value = `Hardware rescan completed (${inventory.value.total_devices} devices detected).`
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Hardware rescan failed'
  } finally {
    rescanning.value = false
  }
}

function downloadReport(format: 'json' | 'txt') {
  window.location.href = `/api/v1/system/devices/export?format=${format}`
}

async function copySelectedDetails() {
  const dev = selectedDevice.value
  if (!dev) return
  const lines = [
    `Device: ${dev.name}`,
    `Category: ${dev.category}`,
    `Status: ${dev.status_label}`,
    `Bus / Slot: ${dev.bus} ${dev.slot}`,
    `Driver: ${dev.driver.name || 'No driver'} (${dev.driver.version || 'N/A'})`,
  ]
  if (dev.driver.module) lines.push(`Kernel Module: ${dev.driver.module}`)
  if (dev.driver.srcversion) lines.push(`SrcVersion: ${dev.driver.srcversion}`)
  if (dev.hardware_ids.vendor_id || dev.hardware_ids.device_id) {
    lines.push(`Vendor:Device: ${dev.hardware_ids.vendor_id || '----'}:${dev.hardware_ids.device_id || '----'}`)
  }
  if (dev.hardware_ids.modalias) lines.push(`Modalias: ${dev.hardware_ids.modalias}`)
  if (dev.sysfs_path) lines.push(`Sysfs Path: ${dev.sysfs_path}`)
  if (dev.by_path) lines.push(`Physical Path: ${dev.by_path}`)
  if (dev.problem_reason) lines.push(`Issue: ${dev.problem_reason}`)
  for (const attr of dev.attributes || []) {
    lines.push(`${attr.label}: ${attr.value}`)
  }

  const text = lines.join('\n')
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
    } else {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.focus()
      ta.select()
      document.execCommand('copy')
      document.body.removeChild(ta)
    }
    copied.value = true
    window.setTimeout(() => {
      copied.value = false
    }, 2000)
  } catch {
    errMsg.value = 'Unable to copy device details to clipboard.'
  }
}

onMounted(() => {
  void fetchDevices(false)
})
</script>

<template>
  <div class="puq-themed-surface relative flex-1 min-h-full p-4 md:p-5 space-y-4">
    <WindowLoaderOverlay :loading="initialLoading" label="Scanning hardware & drivers..." />

    <!-- Header -->
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <div class="flex flex-wrap items-center gap-2">
          <h2 class="text-base font-semibold text-slate-100">Device Manager</h2>
          <span
            v-if="inventory && problemCount > 0"
            class="inline-flex items-center gap-1 rounded-full border border-amber-500/40 bg-amber-500/15 px-2.5 py-0.5 text-[11px] font-medium text-amber-300"
          >
            <AlertTriangle class="w-3.5 h-3.5" />
            {{ problemCount }} with problems
          </span>
          <span
            v-else-if="inventory"
            class="inline-flex items-center gap-1 rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-0.5 text-[11px] font-medium text-emerald-300"
          >
            <CheckCircle2 class="w-3.5 h-3.5" />
            All devices working properly
          </span>
        </div>
        <p class="text-xs text-slate-400 mt-0.5">
          <template v-if="inventory">
            {{ inventory.total_devices }} devices · {{ inventory.drivers_loaded }} loaded kernel modules · {{ inventory.kernel_release }} ({{ inventory.arch }})
          </template>
          <template v-else>
            Read-only hardware, bus, and kernel driver inspector
          </template>
        </p>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          :disabled="refreshing || rescanning"
          class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
          @click="fetchDevices(true)"
        >
          <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': refreshing }" />
          Refresh
        </button>
        <button
          v-if="isAdmin"
          type="button"
          :disabled="rescanning || refreshing"
          class="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25 disabled:opacity-50"
          @click="rescanHardware"
        >
          <RotateCw class="w-3.5 h-3.5" :class="{ 'animate-spin': rescanning }" />
          Rescan Hardware
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700"
          @click="downloadReport('json')"
        >
          <Download class="w-3.5 h-3.5" />
          Export JSON
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700"
          @click="downloadReport('txt')"
        >
          <Download class="w-3.5 h-3.5" />
          Export TXT
        </button>
      </div>
    </div>

    <InlineErrorAlert v-if="errMsg" :message="errMsg" />

    <!-- Filter & Tree Controls -->
    <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/50 p-3">
      <div class="relative flex-1 min-w-[220px]">
        <Search class="w-3.5 h-3.5 text-slate-500 absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
        <input
          v-model="searchQuery"
          type="text"
          placeholder="Filter by name, model, driver, vendor:device, bus/slot..."
          class="w-full rounded-lg border border-slate-700 bg-slate-900/90 pl-8 pr-8 py-1.5 text-xs text-slate-100 placeholder-slate-500 focus:border-sky-500 focus:outline-none"
        />
        <button
          v-if="searchQuery"
          type="button"
          class="absolute right-2.5 top-1/2 -translate-y-1/2 text-slate-400 hover:text-slate-200"
          aria-label="Clear filter"
          @click="searchQuery = ''"
        >
          <X class="w-3.5 h-3.5" />
        </button>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          :class="
            onlyProblems
              ? 'border-amber-500/50 bg-amber-500/20 text-amber-200'
              : 'border-slate-700 bg-slate-900/70 text-slate-300 hover:bg-slate-800'
          "
          class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium"
          @click="onlyProblems = !onlyProblems"
        >
          <AlertTriangle class="w-3.5 h-3.5" />
          Show only problems
          <span
            v-if="problemCount > 0"
            class="rounded-full bg-amber-500/25 px-1.5 py-0.2 text-[10px] font-semibold text-amber-200"
          >
            {{ problemCount }}
          </span>
        </button>
        <button
          type="button"
          class="rounded-lg border border-slate-700 bg-slate-900/70 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
          @click="expandAll"
        >
          Expand All
        </button>
        <button
          type="button"
          class="rounded-lg border border-slate-700 bg-slate-900/70 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
          @click="collapseAll"
        >
          Collapse All
        </button>
      </div>
    </div>

    <!-- Split Tree & Details -->
    <div v-if="filteredCategories.length === 0 && !initialLoading" class="rounded-xl border border-slate-800 bg-slate-950/50 p-8 text-center space-y-2">
      <div class="text-sm font-medium text-slate-200">No devices match the current filter.</div>
      <p class="text-xs text-slate-400">Try clearing the search query or disabling the problems-only filter.</p>
      <button
        type="button"
        class="mt-2 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs text-slate-200 hover:bg-slate-700"
        @click="resetFilters"
      >
        Reset Filters
      </button>
    </div>

    <div v-else class="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start">
      <!-- Left Hardware Tree -->
      <div
        role="tree"
        aria-label="Hardware devices tree"
        class="xl:col-span-5 rounded-xl border border-slate-800 bg-slate-950/50 divide-y divide-slate-800/70 overflow-hidden"
      >
        <div v-for="cat in filteredCategories" :key="cat.key" class="select-none">
          <button
            type="button"
            role="treeitem"
            :aria-expanded="isCategoryExpanded(cat.key)"
            class="w-full flex items-center justify-between gap-2 px-3 py-2.5 text-left hover:bg-slate-900/70 focus:outline-none focus:bg-slate-900/80"
            @click="toggleCategory(cat.key)"
            @keydown="handleTreeKeydown($event, { kind: 'cat', key: cat.key })"
          >
            <div class="flex items-center gap-2 min-w-0">
              <ChevronDown v-if="isCategoryExpanded(cat.key)" class="w-3.5 h-3.5 text-slate-400 shrink-0" />
              <ChevronRight v-else class="w-3.5 h-3.5 text-slate-400 shrink-0" />
              <component :is="categoryIcon(cat.key)" class="w-4 h-4 text-sky-400 shrink-0" />
              <span class="text-xs font-semibold text-slate-200 truncate">{{ cat.label }}</span>
            </div>
            <div class="flex items-center gap-1.5 shrink-0">
              <span
                v-if="cat.problem_count > 0"
                class="rounded-full border border-amber-500/40 bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300"
              >
                {{ cat.problem_count }} issue{{ cat.problem_count === 1 ? '' : 's' }}
              </span>
              <span class="rounded-full bg-slate-800 px-2 py-0.5 text-[10px] font-medium text-slate-400">
                {{ cat.count }}
              </span>
            </div>
          </button>

          <div v-if="isCategoryExpanded(cat.key)" role="group" class="bg-slate-950/30 border-t border-slate-800/50 divide-y divide-slate-800/40">
            <button
              v-for="dev in cat.devices"
              :key="dev.id"
              type="button"
              role="treeitem"
              :aria-selected="selectedDevice?.id === dev.id"
              :class="
                selectedDevice?.id === dev.id
                  ? 'bg-sky-500/15 border-l-2 border-l-sky-400'
                  : 'hover:bg-slate-900/50 border-l-2 border-l-transparent'
              "
              class="w-full px-3 py-2 pl-7 text-left transition-colors focus:outline-none focus:bg-sky-500/15"
              @click="selectedId = dev.id"
              @keydown="handleTreeKeydown($event, { kind: 'dev', catKey: cat.key, id: dev.id })"
            >
              <div class="flex items-start justify-between gap-2">
                <div class="flex items-start gap-2 min-w-0">
                  <span :class="statusDotClass(dev)" class="w-2 h-2 rounded-full mt-1.5 shrink-0" />
                  <div class="min-w-0">
                    <div class="text-xs font-medium text-slate-100 truncate">{{ dev.name }}</div>
                    <div class="flex flex-wrap items-center gap-1.5 mt-0.5 text-[11px] text-slate-400">
                      <span class="font-mono">{{ dev.slot }}</span>
                      <span>·</span>
                      <span
                        :class="dev.driver.name ? 'text-sky-300/90' : 'text-amber-300 font-medium'"
                      >
                        {{ dev.driver.name || 'No driver' }}
                      </span>
                    </div>
                  </div>
                </div>
                <span
                  :class="statusBadgeClass(dev)"
                  class="shrink-0 rounded-full border px-1.5 py-0.5 text-[10px] font-medium"
                >
                  {{ dev.status_label }}
                </span>
              </div>
            </button>
          </div>
        </div>
      </div>

      <!-- Right Device Details -->
      <div v-if="selectedDevice" class="xl:col-span-7 rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-4">
        <!-- Device Header -->
        <div class="flex flex-wrap items-start justify-between gap-3 pb-3 border-b border-slate-800">
          <div class="flex items-start gap-3 min-w-0">
            <div class="p-2 rounded-lg bg-sky-500/15 border border-sky-500/30 text-sky-400 shrink-0">
              <component :is="categoryIcon(selectedDevice.category)" class="w-5 h-5" />
            </div>
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <h3 class="text-sm font-semibold text-slate-100 break-words">{{ selectedDevice.name }}</h3>
                <span
                  :class="statusBadgeClass(selectedDevice)"
                  class="rounded-full border px-2 py-0.5 text-[10px] font-semibold"
                >
                  {{ selectedDevice.status_label }}
                </span>
              </div>
              <div class="text-xs text-slate-400 mt-0.5">
                {{ selectedDevice.bus }} · <span class="font-mono">{{ selectedDevice.slot }}</span>
                <template v-if="selectedDevice.vendor"> · {{ selectedDevice.vendor }}</template>
              </div>
            </div>
          </div>

          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 shrink-0"
            @click="copySelectedDetails"
          >
            <Check v-if="copied" class="w-3.5 h-3.5 text-emerald-400" />
            <Copy v-else class="w-3.5 h-3.5" />
            {{ copied ? 'Copied' : 'Copy Details' }}
          </button>
        </div>

        <!-- Problem Callout -->
        <div
          v-if="selectedDevice.has_problem"
          class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 space-y-1 text-xs"
        >
          <div class="flex items-center gap-1.5 font-semibold text-amber-300">
            <AlertTriangle class="w-4 h-4 shrink-0" />
            Device Attention Required
          </div>
          <p class="text-amber-200/90 leading-relaxed">
            {{ selectedDevice.problem_reason || 'Device has no active driver or is disabled.' }}
          </p>
          <div
            v-if="selectedDevice.hardware_ids.vendor_id || selectedDevice.hardware_ids.modalias"
            class="pt-1 font-mono text-[11px] text-amber-300/90 break-all"
          >
            <span v-if="selectedDevice.hardware_ids.vendor_id">
              ID {{ selectedDevice.hardware_ids.vendor_id }}:{{ selectedDevice.hardware_ids.device_id }}
            </span>
            <span v-if="selectedDevice.hardware_ids.modalias" class="block mt-0.5">
              Modalias: {{ selectedDevice.hardware_ids.modalias }}
            </span>
          </div>
        </div>

        <!-- Driver Section -->
        <div class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 space-y-2">
          <div class="text-xs font-semibold uppercase tracking-wide text-slate-400">Driver & Kernel Module</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2 text-xs">
            <div>
              <div class="text-slate-500">Driver</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.driver.name || 'No driver' }}</div>
            </div>
            <div>
              <div class="text-slate-500">Kernel Module</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.driver.module || '—' }}</div>
            </div>
            <div>
              <div class="text-slate-500">Version</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.driver.version || 'N/A' }}</div>
            </div>
            <div>
              <div class="text-slate-500">Origin / State</div>
              <div class="text-slate-200">
                {{ selectedDevice.driver.origin || '—' }}
                <template v-if="selectedDevice.driver.state"> ({{ selectedDevice.driver.state }})</template>
              </div>
            </div>
            <div v-if="selectedDevice.driver.srcversion" class="sm:col-span-2">
              <div class="text-slate-500">Source Version</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.driver.srcversion }}</div>
            </div>
            <div v-if="selectedDevice.driver.sysfs_driver_path" class="sm:col-span-2">
              <div class="text-slate-500">Sysfs Driver Path</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.driver.sysfs_driver_path }}</div>
            </div>
          </div>

          <div v-if="selectedDevice.driver.parameters && Object.keys(selectedDevice.driver.parameters).length > 0" class="pt-2 border-t border-slate-800/70">
            <div class="text-[11px] text-slate-500 mb-1">Module Parameters</div>
            <div class="flex flex-wrap gap-1.5">
              <span
                v-for="(pval, pkey) in selectedDevice.driver.parameters"
                :key="pkey"
                class="rounded border border-slate-700 bg-slate-950/70 px-2 py-0.5 font-mono text-[11px] text-slate-300"
              >
                {{ pkey }}={{ pval }}
              </span>
            </div>
          </div>
        </div>

        <!-- Hardware IDs Section -->
        <div
          v-if="
            selectedDevice.hardware_ids.vendor_id ||
            selectedDevice.hardware_ids.device_id ||
            selectedDevice.hardware_ids.class_id ||
            selectedDevice.hardware_ids.modalias
          "
          class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 space-y-2"
        >
          <div class="text-xs font-semibold uppercase tracking-wide text-slate-400">Hardware IDs</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2 text-xs">
            <div v-if="selectedDevice.hardware_ids.vendor_id">
              <div class="text-slate-500">Vendor</div>
              <div class="text-slate-200">
                <span class="font-mono">{{ selectedDevice.hardware_ids.vendor_id }}</span>
                <template v-if="selectedDevice.hardware_ids.vendor_name"> — {{ selectedDevice.hardware_ids.vendor_name }}</template>
              </div>
            </div>
            <div v-if="selectedDevice.hardware_ids.device_id">
              <div class="text-slate-500">Device</div>
              <div class="text-slate-200">
                <span class="font-mono">{{ selectedDevice.hardware_ids.device_id }}</span>
                <template v-if="selectedDevice.hardware_ids.device_name"> — {{ selectedDevice.hardware_ids.device_name }}</template>
              </div>
            </div>
            <div v-if="selectedDevice.hardware_ids.subsystem_vendor_id || selectedDevice.hardware_ids.subsystem_device_id">
              <div class="text-slate-500">Subsystem</div>
              <div class="text-slate-200">
                <span class="font-mono">
                  {{ selectedDevice.hardware_ids.subsystem_vendor_id }}:{{ selectedDevice.hardware_ids.subsystem_device_id }}
                </span>
                <template v-if="selectedDevice.hardware_ids.subsystem_name"> — {{ selectedDevice.hardware_ids.subsystem_name }}</template>
              </div>
            </div>
            <div v-if="selectedDevice.hardware_ids.class_id">
              <div class="text-slate-500">Device Class</div>
              <div class="text-slate-200">
                <span class="font-mono">{{ selectedDevice.hardware_ids.class_id }}</span>
                <template v-if="selectedDevice.hardware_ids.class_name"> — {{ selectedDevice.hardware_ids.class_name }}</template>
              </div>
            </div>
            <div v-if="selectedDevice.hardware_ids.revision">
              <div class="text-slate-500">Revision</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.hardware_ids.revision }}</div>
            </div>
            <div v-if="selectedDevice.hardware_ids.modalias" class="sm:col-span-2">
              <div class="text-slate-500">Modalias</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.hardware_ids.modalias }}</div>
            </div>
          </div>
        </div>

        <!-- Bus & Location -->
        <div class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 space-y-2">
          <div class="text-xs font-semibold uppercase tracking-wide text-slate-400">Bus & Location</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2 text-xs">
            <div>
              <div class="text-slate-500">Bus</div>
              <div class="text-slate-200">{{ selectedDevice.bus }}</div>
            </div>
            <div>
              <div class="text-slate-500">Slot / Address</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.slot }}</div>
            </div>
            <div v-if="selectedDevice.by_path" class="sm:col-span-2">
              <div class="text-slate-500">Physical Path (by-path)</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.by_path }}</div>
            </div>
            <div v-if="selectedDevice.stable_id" class="sm:col-span-2">
              <div class="text-slate-500">Stable Disk ID</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.stable_id }}</div>
            </div>
            <div v-if="selectedDevice.sysfs_path" class="sm:col-span-2">
              <div class="text-slate-500">Sysfs Path</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">{{ selectedDevice.sysfs_path }}</div>
            </div>
          </div>
        </div>

        <!-- Resources & Link -->
        <div
          v-if="
            selectedDevice.resources.irq ||
            selectedDevice.resources.numa_node ||
            selectedDevice.resources.iommu_group ||
            selectedDevice.resources.pcie_current_speed ||
            selectedDevice.resources.usb_speed ||
            (selectedDevice.resources.io_ports && selectedDevice.resources.io_ports.length > 0) ||
            (selectedDevice.resources.memory_regions && selectedDevice.resources.memory_regions.length > 0)
          "
          class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 space-y-2"
        >
          <div class="text-xs font-semibold uppercase tracking-wide text-slate-400">Resources & Link</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2 text-xs">
            <div v-if="selectedDevice.resources.irq">
              <div class="text-slate-500">IRQ</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.resources.irq }}</div>
            </div>
            <div v-if="selectedDevice.resources.numa_node">
              <div class="text-slate-500">NUMA Node</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.resources.numa_node }}</div>
            </div>
            <div v-if="selectedDevice.resources.iommu_group">
              <div class="text-slate-500">IOMMU Group</div>
              <div class="font-mono text-slate-200">{{ selectedDevice.resources.iommu_group }}</div>
            </div>
            <div v-if="selectedDevice.resources.pcie_current_speed">
              <div class="text-slate-500">PCIe Link</div>
              <div class="font-mono text-slate-200">
                {{ selectedDevice.resources.pcie_current_speed }}
                <template v-if="selectedDevice.resources.pcie_current_width">
                  (x{{ selectedDevice.resources.pcie_current_width }})
                </template>
                <template v-if="selectedDevice.resources.pcie_max_speed">
                  · Max {{ selectedDevice.resources.pcie_max_speed }}
                  <template v-if="selectedDevice.resources.pcie_max_width"> x{{ selectedDevice.resources.pcie_max_width }}</template>
                </template>
              </div>
            </div>
            <div v-if="selectedDevice.resources.usb_speed">
              <div class="text-slate-500">USB Speed</div>
              <div class="font-mono text-slate-200">
                {{ selectedDevice.resources.usb_speed }}
                <template v-if="selectedDevice.resources.usb_version"> (USB {{ selectedDevice.resources.usb_version }})</template>
              </div>
            </div>
            <div v-if="selectedDevice.resources.io_ports && selectedDevice.resources.io_ports.length > 0" class="sm:col-span-2">
              <div class="text-slate-500">I/O Ports</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">
                {{ selectedDevice.resources.io_ports.join(', ') }}
              </div>
            </div>
            <div v-if="selectedDevice.resources.memory_regions && selectedDevice.resources.memory_regions.length > 0" class="sm:col-span-2">
              <div class="text-slate-500">Memory Regions</div>
              <div class="font-mono text-[11px] text-slate-300 break-all">
                {{ selectedDevice.resources.memory_regions.join(', ') }}
              </div>
            </div>
          </div>
        </div>

        <!-- Attributes -->
        <div
          v-if="selectedDevice.attributes && selectedDevice.attributes.length > 0"
          class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 space-y-2"
        >
          <div class="text-xs font-semibold uppercase tracking-wide text-slate-400">Device Specifications</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2 text-xs">
            <div v-for="attr in selectedDevice.attributes" :key="attr.label">
              <div class="text-slate-500">{{ attr.label }}</div>
              <div class="text-slate-200 break-all">{{ attr.value }}</div>
            </div>
          </div>
        </div>

        <!-- Related -->
        <div
          v-if="selectedDevice.related || selectedDevice.category === 'display_gpu' || selectedDevice.status === 'no_driver'"
          class="rounded-lg border border-slate-800 bg-slate-900/50 p-3 flex flex-wrap items-center justify-between gap-2 text-xs"
        >
          <div>
            <div class="font-semibold text-slate-300">Related</div>
            <p v-if="selectedDevice.related?.note" class="text-slate-400 mt-0.5">
              {{ selectedDevice.related.note }}
            </p>
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <button
              v-if="selectedDevice.related?.app_id === 'storage-manager'"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
              @click="emit('open-storage')"
            >
              {{ selectedDevice.related.label || 'Open in Storage Manager' }}
              <ExternalLink class="w-3.5 h-3.5" />
            </button>
            <button
              v-else-if="selectedDevice.related?.app_id === 'control-panel' && selectedDevice.related?.section === 'network'"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
              @click="emit('open-network')"
            >
              {{ selectedDevice.related.label || 'Open Network Settings' }}
              <ExternalLink class="w-3.5 h-3.5" />
            </button>
            <button
              v-if="selectedDevice.category === 'display_gpu' || selectedDevice.status === 'no_driver'"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/15 px-3 py-1.5 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
              @click="emit('open-drivers')"
            >
              Open Driver Manager
              <ExternalLink class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
