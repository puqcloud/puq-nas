<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed } from 'vue'
import { HardDrive, Layers, ShieldCheck, X } from 'lucide-vue-next'
import type { PoolView, StorageDiskView } from '../desktop/types'

const SYSTEM_RESERVE_BYTES = 12 * 1024 * 1024 * 1024
const GIB = 1024 * 1024 * 1024

const props = defineProps<{
  open: boolean
  pool?: PoolView | null
  disks: StorageDiskView[]
  previewDisks?: StorageDiskView[]
  raidType?: string
  poolName?: string
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)} ${units[idx]}`
}

interface TopologyDrive {
  devPath: string
  bay: number
  name: string
  sizeBytes: number
  availBytes: number
  missing: boolean
}

interface TopologyLayer {
  index: number
  mdDev: string
  mdLevel: string
  sliceBytes: number
  usableBytes: number
  parityCount: number
  disks: string[]
}

const activeRaidType = computed(() =>
  (props.pool?.raid_type || props.raidType || 'puq-hr1').toLowerCase(),
)

const activeTitle = computed(() =>
  props.pool?.name || props.poolName || 'Pool RAID Layout Preview',
)

const topologyDrives = computed<TopologyDrive[]>(() => {
  const diskByDev = new Map<string, StorageDiskView>()
  for (const d of props.disks) {
    diskByDev.set(d.dev_path, d)
  }

  let sourcePaths: string[] = []
  if (props.pool) {
    const set = new Set<string>(props.pool.disks || [])
    for (const l of props.pool.layers || []) {
      for (const p of l.partitions || []) {
        const dev = p.replace(/p?\d+$/, '')
        if (dev) set.add(dev)
      }
    }
    sourcePaths = Array.from(set)
  } else if (props.previewDisks) {
    sourcePaths = props.previewDisks.map((d) => d.dev_path)
  }

  const list: TopologyDrive[] = sourcePaths.map((devPath, idx) => {
    const d = diskByDev.get(devPath) || props.previewDisks?.find((x) => x.dev_path === devPath)
    const sizeBytes = d?.size_bytes || 0
    const availBytes = Math.max(0, sizeBytes - SYSTEM_RESERVE_BYTES)
    return {
      devPath,
      bay: d?.bay_number || idx + 1,
      name: d?.name || devPath.replace('/dev/', ''),
      sizeBytes,
      availBytes,
      missing: !d || d.status === 'Deactivated' || d.status === 'Missing',
    }
  })

  // Sort ascending by capacity so horizontal RAID layers form a clean staircase.
  return list.sort((a, b) => {
    if (a.sizeBytes !== b.sizeBytes) return a.sizeBytes - b.sizeBytes
    return a.bay - b.bay
  })
})

function parityCountForLevel(level: string, n: number): number {
  const lvl = level.toLowerCase()
  if (lvl === 'raid1') return Math.max(0, n - 1)
  if (lvl === 'raid5') return n >= 2 ? 1 : 0
  if (lvl === 'raid6') return n >= 3 ? 2 : 0
  if (lvl === 'raid10') return Math.floor(n / 2)
  return 0
}

function usableBytesForLayer(level: string, sliceBytes: number, n: number): number {
  const lvl = level.toLowerCase()
  if (lvl === 'raid1') return sliceBytes
  if (lvl === 'raid5') return sliceBytes * Math.max(0, n - 1)
  if (lvl === 'raid6') return sliceBytes * Math.max(0, n - 2)
  if (lvl === 'raid10') return sliceBytes * Math.floor(n / 2)
  return sliceBytes * n
}

const topologyLayers = computed<TopologyLayer[]>(() => {
  if (props.pool && (props.pool.layers?.length ?? 0) > 0) {
    return props.pool.layers.map((l) => {
      const layerDisks = (l.partitions || []).map((p) => p.replace(/p?\d+$/, ''))
      const n = layerDisks.length || props.pool!.disks.length
      const pCount = parityCountForLevel(l.md_level, n)
      return {
        index: l.index,
        mdDev: l.md_dev || `md${10 + l.index - 1}`,
        mdLevel: l.md_level,
        sliceBytes: l.slice_bytes,
        usableBytes: usableBytesForLayer(l.md_level, l.slice_bytes, n),
        parityCount: pCount,
        disks: layerDisks,
      }
    })
  }

  // Client-side preview matching planner.go tier math.
  const drives = topologyDrives.value
  if (drives.length === 0) return []
  const rt = activeRaidType.value
  const layers: TopologyLayer[] = []

  if (rt === 'puq-hr1') {
    if (drives.length === 1) {
      layers.push({
        index: 1,
        mdDev: 'layer-1',
        mdLevel: 'raid1',
        sliceBytes: drives[0].availBytes,
        usableBytes: drives[0].availBytes,
        parityCount: 0,
        disks: [drives[0].devPath],
      })
      return layers
    }
    const used = new Array<number>(drives.length).fill(0)
    let idx = 1
    while (true) {
      const activeIdx: number[] = []
      let tierMin = 0
      for (let i = 0; i < drives.length; i++) {
        const rem = Math.floor((drives[i].availBytes - used[i]) / (64 * 1024 * 1024)) * (64 * 1024 * 1024)
        if (rem >= GIB) {
          activeIdx.push(i)
          if (tierMin === 0 || rem < tierMin) tierMin = rem
        }
      }
      if (activeIdx.length < 2) break
      const tierDisks = activeIdx.map((i) => {
        used[i] += tierMin
        return drives[i].devPath
      })
      const mdLevel = activeIdx.length >= 3 ? 'raid5' : 'raid1'
      const pCount = parityCountForLevel(mdLevel, activeIdx.length)
      const usable = mdLevel === 'raid5' ? tierMin * (activeIdx.length - 1) : tierMin
      layers.push({
        index: idx++,
        mdDev: `layer-${idx - 1}`,
        mdLevel,
        sliceBytes: tierMin,
        usableBytes: usable,
        parityCount: pCount,
        disks: tierDisks,
      })
    }
    return layers
  }

  if (rt === 'puq-hr2') {
    const used = new Array<number>(drives.length).fill(0)
    let idx = 1
    while (true) {
      const activeIdx: number[] = []
      let tierMin = 0
      for (let i = 0; i < drives.length; i++) {
        const rem = Math.floor((drives[i].availBytes - used[i]) / (64 * 1024 * 1024)) * (64 * 1024 * 1024)
        if (rem >= GIB) {
          activeIdx.push(i)
          if (tierMin === 0 || rem < tierMin) tierMin = rem
        }
      }
      if (activeIdx.length < 4) break
      const tierDisks = activeIdx.map((i) => {
        used[i] += tierMin
        return drives[i].devPath
      })
      layers.push({
        index: idx++,
        mdDev: `layer-${idx - 1}`,
        mdLevel: 'raid6',
        sliceBytes: tierMin,
        usableBytes: tierMin * (activeIdx.length - 2),
        parityCount: 2,
        disks: tierDisks,
      })
    }
    return layers
  }

  // Standard uniform RAID across min drive size.
  const minAvail = Math.min(...drives.map((d) => d.availBytes))
  const n = drives.length
  const pCount = parityCountForLevel(rt, n)
  let usable = minAvail * n
  if (rt === 'raid1') usable = minAvail
  else if (rt === 'raid5') usable = minAvail * Math.max(0, n - 1)
  else if (rt === 'raid6') usable = minAvail * Math.max(0, n - 2)
  else if (rt === 'raid10') usable = minAvail * Math.floor(n / 2)
  layers.push({
    index: 1,
    mdDev: 'layer-1',
    mdLevel: rt,
    sliceBytes: minAvail,
    usableBytes: usable,
    parityCount: pCount,
    disks: drives.map((d) => d.devPath),
  })
  return layers
})

const maxDriveBytes = computed(() =>
  Math.max(SYSTEM_RESERVE_BYTES + GIB, ...topologyDrives.value.map((d) => d.sizeBytes)),
)

const totalUsableBytes = computed(() => {
  if (props.pool) return props.pool.total_usable_bytes
  return topologyLayers.value.reduce((acc, l) => acc + l.usableBytes, 0)
})

const totalRawDataBytes = computed(() =>
  topologyDrives.value.reduce((acc, d) => acc + d.availBytes, 0),
)

const unallocatedByDrive = computed<Record<string, number>>(() => {
  const usedByDev: Record<string, number> = {}
  for (const l of topologyLayers.value) {
    for (const dev of l.disks) {
      usedByDev[dev] = (usedByDev[dev] || 0) + l.sliceBytes
    }
  }
  const out: Record<string, number> = {}
  const MIN_UNALLOCATED_BYTES = 256 * 1024 * 1024
  for (const d of topologyDrives.value) {
    const rem = Math.max(0, d.availBytes - (usedByDev[d.devPath] || 0))
    out[d.devPath] = rem >= MIN_UNALLOCATED_BYTES ? rem : 0
  }
  return out
})

const totalUnallocatedBytes = computed(() =>
  Object.values(unallocatedByDrive.value).reduce((acc, v) => acc + v, 0),
)

const parityOverheadBytes = computed(() => {
  let parity = 0
  for (const l of topologyLayers.value) {
    const totalSlice = l.sliceBytes * l.disks.length
    if (totalSlice > l.usableBytes) parity += totalSlice - l.usableBytes
  }
  return parity
})

const faultToleranceLabel = computed(() => {
  const rt = activeRaidType.value
  if (rt === 'puq-hr2' || rt === 'raid6') return '2 Drives (Dual Parity P+Q)'
  if (rt === 'puq-hr1' || rt === 'raid5' || rt === 'raid1' || rt === 'raid10') return '1 Drive'
  return '0 Drives (No Redundancy)'
})

function layerRoleForDrive(layer: TopologyLayer, devPath: string): 'data' | 'parity' | 'none' {
  const idx = layer.disks.indexOf(devPath)
  if (idx < 0) return 'none'
  const dataCount = Math.max(1, layer.disks.length - layer.parityCount)
  return idx < dataCount ? 'data' : 'parity'
}

function bandHeightPx(bytes: number): number {
  if (bytes <= 0) return 0
  return Math.max(24, Math.round((bytes / maxDriveBytes.value) * 260))
}
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="fixed inset-x-0 top-11 bottom-0 z-[85] flex items-center justify-center bg-slate-950/60 backdrop-blur-[2px] p-2 sm:p-3"
      @click.self="emit('close')"
    >
      <div
        class="relative w-full max-w-none h-full max-h-full flex flex-col rounded-2xl border shadow-2xl overflow-hidden"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
      <!-- Header -->
      <header class="puq-wizard-header flex items-center justify-between px-6 py-4 shrink-0">
        <div class="flex items-center gap-3">
          <div class="flex h-9 w-9 items-center justify-center rounded-xl bg-white/15">
            <Layers class="h-5 w-5 text-white" />
          </div>
          <div>
            <div class="text-[11px] font-medium text-white/80 uppercase tracking-wider">
              Graphical Hybrid RAID Layout
            </div>
            <h3 class="text-base font-semibold leading-tight">
              {{ activeTitle }} · {{ activeRaidType.toUpperCase() }}
            </h3>
          </div>
        </div>
        <button
          type="button"
          class="rounded-lg p-1.5 text-white/80 hover:text-white hover:bg-white/10 cursor-pointer"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </header>

      <!-- Body -->
      <div class="flex-1 overflow-y-auto p-6 space-y-5 text-xs">
        <!-- 4 Summary Cards -->
        <div class="grid grid-cols-2 md:grid-cols-4 gap-3">
          <div class="rounded-xl border p-3.5" style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Usable Data Capacity</div>
            <div class="text-lg font-bold text-emerald-600 mt-0.5">{{ formatBytes(totalUsableBytes) }}</div>
            <div class="text-[10px]" style="color: var(--puq-text-muted);">
              {{ totalRawDataBytes > 0 ? `${Math.round((totalUsableBytes / totalRawDataBytes) * 100)}% of data slices` : '—' }}
            </div>
          </div>
          <div class="rounded-xl border p-3.5" style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Fault Tolerance</div>
            <div class="text-sm font-bold text-sky-600 mt-1 flex items-center gap-1.5">
              <ShieldCheck class="h-4 w-4 shrink-0" />
              <span>{{ faultToleranceLabel }}</span>
            </div>
            <div class="text-[10px] mt-0.5" style="color: var(--puq-text-muted);">
              Across {{ topologyDrives.length }} physical drive(s)
            </div>
          </div>
          <div class="rounded-xl border p-3.5" style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Redundancy / Parity</div>
            <div class="text-lg font-bold text-violet-600 mt-0.5">{{ formatBytes(parityOverheadBytes) }}</div>
            <div class="text-[10px]" style="color: var(--puq-text-muted);">
              + {{ formatBytes(topologyDrives.length * SYSTEM_RESERVE_BYTES) }} system reserve
            </div>
          </div>
          <div class="rounded-xl border p-3.5" style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Unallocated Upper Tail</div>
            <div
              class="text-lg font-bold mt-0.5"
              :class="totalUnallocatedBytes > 0 ? 'text-amber-600' : 'text-slate-500'"
            >
              {{ formatBytes(totalUnallocatedBytes) }}
            </div>
            <div class="text-[10px]" style="color: var(--puq-text-muted);">
              {{ totalUnallocatedBytes > 0 ? 'Needs peer drive(s) of matching size' : '100% of data slices utilized' }}
            </div>
          </div>
        </div>

        <!-- Legend -->
        <div class="flex flex-wrap items-center gap-4 text-[11px] px-1">
          <span class="inline-flex items-center gap-1.5">
            <span class="h-3 w-3 rounded bg-emerald-500/30 border border-emerald-500/60" />
            <span>Usable Data Slice</span>
          </span>
          <span class="inline-flex items-center gap-1.5">
            <span class="h-3 w-3 rounded bg-violet-500/30 border border-violet-500/60" />
            <span>Parity (P / Q) or Mirror Redundancy</span>
          </span>
          <span class="inline-flex items-center gap-1.5">
            <span class="h-3 w-3 rounded bg-sky-500/25 border border-sky-500/50" />
            <span>12 GiB System OS / Swap Reserve</span>
          </span>
          <span class="inline-flex items-center gap-1.5">
            <span class="h-3 w-3 rounded border border-dashed border-amber-500/60 bg-amber-500/10" />
            <span>Unallocated Tail</span>
          </span>
          <span class="inline-flex items-center gap-1.5">
            <span class="h-3 w-3 rounded bg-rose-500/30 border border-rose-500/60" />
            <span>Missing / Failed Slot</span>
          </span>
        </div>

        <!-- Graphical Drive Columns (Bottom-Aligned Proportional Physical Drives) -->
        <div
          class="rounded-2xl border p-4 overflow-x-auto"
          style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
        >
          <div class="flex items-end gap-2.5 min-w-full pb-1">
            <div
              v-for="d in topologyDrives"
              :key="d.devPath"
              class="flex flex-col-reverse items-stretch flex-1 min-w-[88px] max-w-[144px] gap-1"
            >
              <!-- Drive Footer Label -->
              <div
                class="mt-1 rounded-lg border px-2 py-1.5 text-center"
                :class="d.missing ? 'topo-slice-missing' : ''"
                :style="d.missing ? undefined : { backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
              >
                <div class="flex items-center justify-center gap-1 font-semibold text-[11px]">
                  <HardDrive class="h-3 w-3 shrink-0" />
                  <span>Bay {{ d.bay }}</span>
                </div>
                <div class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ d.name }}</div>
                <div class="font-mono text-[10px] font-semibold">
                  {{ d.missing ? 'MISSING' : formatBytes(d.sizeBytes) }}
                </div>
              </div>

              <!-- 12 GiB System OS Slice (Bottom) -->
              <div
                class="topo-slice-system rounded-md border flex flex-col items-center justify-center text-[10px] font-semibold px-1 text-center"
                :style="{ height: `${Math.max(28, bandHeightPx(SYSTEM_RESERVE_BYTES))}px` }"
                title="12 GiB mandatory System OS & Swap RAID1 mirror slice"
              >
                <span>System</span>
                <span class="font-mono text-[9px] opacity-85">12 GiB</span>
              </div>

              <!-- Horizontal RAID Layers (Stacked Bottom-Up) -->
              <template v-for="layer in topologyLayers" :key="`${d.devPath}-L${layer.index}`">
                <div
                  v-if="layerRoleForDrive(layer, d.devPath) !== 'none'"
                  class="rounded-md border flex flex-col items-center justify-center text-[10px] px-1 text-center transition"
                  :style="{ height: `${bandHeightPx(layer.sliceBytes)}px` }"
                  :class="
                    d.missing
                      ? 'topo-slice-missing'
                      : layerRoleForDrive(layer, d.devPath) === 'parity'
                        ? 'topo-slice-parity'
                        : 'topo-slice-data'
                  "
                  :title="`Layer ${layer.index} (${layer.mdDev} · ${layer.mdLevel.toUpperCase()}): ${formatBytes(layer.sliceBytes)}`"
                >
                  <span class="font-semibold leading-tight">
                    L{{ layer.index }} · {{ d.missing ? 'MISSING' : layerRoleForDrive(layer, d.devPath) === 'parity' ? 'Parity' : 'Data' }}
                  </span>
                  <span class="font-mono text-[9px] opacity-90">{{ formatBytes(layer.sliceBytes) }}</span>
                </div>
              </template>

              <!-- Unallocated Upper Tail -->
              <div
                v-if="(unallocatedByDrive[d.devPath] || 0) > 0"
                class="topo-slice-unalloc rounded-md border border-dashed flex flex-col items-center justify-center text-[10px] px-1 text-center"
                :style="{ height: `${bandHeightPx(unallocatedByDrive[d.devPath])}px` }"
                title="Unallocated capacity waiting for additional matching-size drives"
              >
                <span class="font-semibold leading-tight">Unalloc</span>
                <span class="font-mono text-[9px]">{{ formatBytes(unallocatedByDrive[d.devPath]) }}</span>
              </div>
            </div>
          </div>
        </div>

        <!-- Layer Breakdown Table -->
        <div class="space-y-2">
          <h4 class="font-semibold text-xs">How Your Drives Are Combined</h4>
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
            <table class="w-full text-left text-[11px]">
              <thead style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);">
                <tr>
                  <th class="px-3 py-2 font-medium">Layer</th>
                  <th class="px-3 py-2 font-medium">RAID Level</th>
                  <th class="px-3 py-2 font-medium">Member Drives</th>
                  <th class="px-3 py-2 font-medium">Slice / Drive</th>
                  <th class="px-3 py-2 font-medium">Layout</th>
                  <th class="px-3 py-2 font-medium text-right">Usable Capacity</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-for="l in topologyLayers" :key="l.index">
                  <td class="px-3 py-2 font-semibold">Layer {{ l.index }} ({{ l.mdDev }})</td>
                  <td class="px-3 py-2 font-mono uppercase">{{ l.mdLevel }}</td>
                  <td class="px-3 py-2">{{ l.disks.length }} drives</td>
                  <td class="px-3 py-2 font-mono">{{ formatBytes(l.sliceBytes) }}</td>
                  <td class="px-3 py-2">
                    {{ Math.max(1, l.disks.length - l.parityCount) }} Data + {{ l.parityCount }} Redundancy
                  </td>
                  <td class="px-3 py-2 text-right font-mono font-semibold text-emerald-600">
                    {{ formatBytes(l.usableBytes) }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- Logical Stack Footer -->
        <div
          class="rounded-xl border px-4 py-2.5 flex flex-wrap items-center justify-center gap-2 text-[11px] font-medium"
          style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border); color: var(--puq-text-muted);"
        >
          <span>Physical Drives ({{ topologyDrives.length }})</span>
          <span>&rarr;</span>
          <span>MD RAID Layers ({{ topologyLayers.length }})</span>
          <span>&rarr;</span>
          <span>LVM Volume Group</span>
          <span>&rarr;</span>
          <span>LUKS2 Encrypted Vault</span>
          <span>&rarr;</span>
          <span>Btrfs Volumes</span>
        </div>
      </div>

      <!-- Footer -->
      <footer
        class="flex justify-end border-t px-6 py-3.5 shrink-0"
        style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
      >
        <button
          type="button"
          class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
          @click="emit('close')"
        >
          Close
        </button>
      </footer>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.topo-slice-system {
  border-color: rgba(14, 165, 233, 0.55);
  background-color: rgba(14, 165, 233, 0.16);
  color: #0369a1;
}
.topo-slice-data {
  border-color: rgba(16, 185, 129, 0.55);
  background-color: rgba(16, 185, 129, 0.16);
  color: #047857;
}
.topo-slice-parity {
  border-color: rgba(139, 92, 246, 0.55);
  background-color: rgba(139, 92, 246, 0.16);
  color: #6d28d9;
}
.topo-slice-unalloc {
  border-color: rgba(245, 158, 11, 0.6);
  background-color: rgba(245, 158, 11, 0.12);
  color: #b45309;
}
.topo-slice-missing {
  border-color: rgba(244, 63, 94, 0.6);
  background-color: rgba(244, 63, 94, 0.16);
  color: #be123c;
}
:global([data-theme="dark"]) .topo-slice-system {
  color: #7dd3fc;
}
:global([data-theme="dark"]) .topo-slice-data {
  color: #6ee7b7;
}
:global([data-theme="dark"]) .topo-slice-parity {
  color: #ddd6fe;
}
:global([data-theme="dark"]) .topo-slice-unalloc {
  color: #fcd34d;
}
:global([data-theme="dark"]) .topo-slice-missing {
  color: #fda4af;
}
</style>
