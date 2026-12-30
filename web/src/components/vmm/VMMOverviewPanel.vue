<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed } from 'vue'
import PuqOccupancyBar from '../ui/PuqOccupancyBar.vue'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Clock,
  Cpu,
  Database,
  HardDrive,
  ListChecks,
  MemoryStick,
  Monitor,
  Network,
  Play,
  Plus,
  RefreshCw,
  Server,
  Upload,
} from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import { formatNFSTypeLabel } from '../../desktop/vmmTypes'
import type { VMDatastore, VMMOverview, VMSettings, VMStatusView } from '../../desktop/vmmTypes'

const props = defineProps<{
  overview: VMMOverview | null
  vms: VMStatusView[]
  datastores: VMDatastore[]
  settings: VMSettings
  activeTaskCount: number
  refreshing?: boolean
  loading?: boolean
  telemetryError?: string
  isAdmin?: boolean
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'navigate', tab: string): void
  (e: 'open-create'): void
  (e: 'open-import'): void
  (e: 'open-tasks'): void
  (e: 'open-vm', vm: VMStatusView): void
}>()

const brokenDatastores = computed(() =>
  props.datastores.filter((d) => d.status === 'crashed' || d.status === 'missing' || d.status === 'read_only'),
)

const cpuAlertPct = computed(() => Number(props.settings.cpu_alert_percent || 90))
const memAlertPct = computed(() => Number(props.settings.mem_alert_percent || 90))

const cpuPct = computed(() => Number(props.overview?.host_cpu_percent || 0))
const memPct = computed(() => Number(props.overview?.host_mem_percent || 0))

const cpuCritical = computed(() => cpuPct.value >= cpuAlertPct.value)
const memCritical = computed(() => memPct.value >= memAlertPct.value)

const totalStorageBytes = computed(() =>
  props.datastores.reduce((acc, d) => acc + (d.total_bytes || 0), 0),
)
const usedStorageBytes = computed(() =>
  props.datastores.reduce((acc, d) => acc + (d.used_bytes || 0), 0),
)

const runningList = computed(() =>
  props.vms.filter((v) => {
    const ps = v.power_state || v.status
    return ps === 'running' || ps === 'paused'
  }),
)

function formatBytes(bytes: number): string {
  const n = Number(bytes || 0)
  if (!n || n <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(n) / Math.log(1024)))
  return `${(n / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function formatBps(bps: number): string {
  return `${formatBytes(bps)}/s`
}

function formatUptime(sec?: number): string {
  const s = Math.max(0, Math.floor(Number(sec || 0)))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ${m % 60}m`
  const d = Math.floor(h / 24)
  return `${d}d ${h % 24}h`
}
</script>

<template>
  <div class="space-y-4">
    <!-- Top Health & Host Banner -->
    <div
      class="rounded-2xl border p-4 flex flex-wrap items-center justify-between gap-4"
      style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
    >
      <div class="flex items-start gap-3 min-w-0">
        <div
          class="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl"
          :class="overview?.status === 'healthy' ? 'bg-emerald-500/15 text-emerald-400' : 'bg-amber-500/15 text-amber-400'"
        >
          <CheckCircle2 v-if="overview?.status === 'healthy'" class="h-5 w-5" />
          <AlertTriangle v-else class="h-5 w-5" />
        </div>
        <div class="min-w-0 space-y-1">
          <div class="flex flex-wrap items-center gap-2">
            <h3 class="text-sm font-semibold">{{ overview?.hostname || 'Local Hypervisor' }}</h3>
            <span
              class="rounded-full px-2 py-0.5 text-[10px] font-semibold"
              :class="overview?.kvm_ready ? 'bg-emerald-500/15 text-emerald-400' : 'bg-amber-500/15 text-amber-300'"
            >
              {{ overview?.kvm_ready ? 'KVM Hardware Accel' : 'TCG Emulation' }}
            </span>
            <span
              class="rounded-full px-2 py-0.5 text-[10px] font-medium"
              :class="overview?.iommu_ready ? 'bg-sky-500/15 text-sky-300' : 'bg-slate-500/15 text-slate-400'"
            >
              {{ overview?.iommu_ready ? `IOMMU (${overview?.iommu_group_count} groups)` : 'IOMMU Inactive' }}
            </span>
            <span
              v-if="overview?.uptime_sec"
              class="inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[10px]"
              style="background-color: var(--puq-bg-muted); color: var(--puq-text-muted);"
            >
              <Clock class="h-3 w-3" />
              Uptime {{ formatUptime(overview.uptime_sec) }}
            </span>
          </div>
          <p class="text-xs" style="color: var(--puq-text-muted);">
            {{ telemetryError || overview?.message || (loading ? 'Loading hypervisor telemetry...' : 'Hypervisor telemetry ready.') }}
          </p>
          <div v-if="overview?.qemu_version || overview?.kernel_version" class="flex flex-wrap gap-3 text-[11px]" style="color: var(--puq-text-muted);">
            <span v-if="overview?.kernel_version" class="font-mono">Kernel {{ overview.kernel_version }}</span>
            <span v-if="overview?.qemu_version" class="truncate max-w-md font-mono">{{ overview.qemu_version }}</span>
          </div>
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <button
          v-if="isAdmin"
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
          @click="emit('open-create')"
        >
          <Plus class="h-3.5 w-3.5" />
          Create VM
        </button>
        <button
          v-if="isAdmin"
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="emit('open-import')"
        >
          <Upload class="h-3.5 w-3.5" />
          Import VM
        </button>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="emit('open-tasks')"
        >
          <ListChecks class="h-3.5 w-3.5" />
          Tasks
          <span
            v-if="activeTaskCount > 0"
            class="rounded-full bg-[#0077e6] px-1.5 py-0.2 text-[10px] font-bold text-white"
          >
            {{ activeTaskCount }}
          </span>
        </button>
        <button
          type="button"
          :disabled="refreshing"
          class="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 disabled:opacity-50 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          @click="emit('refresh')"
        >
          <PuqLoader v-if="refreshing" variant="spinner" size="xs" />
          <RefreshCw v-else class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>

    <!-- Broken Storage Banner -->
    <div
      v-if="brokenDatastores.length > 0"
      class="rounded-2xl border border-rose-500/40 bg-rose-500/10 p-3.5 text-xs space-y-1.5"
    >
      <div class="flex items-center gap-2 font-semibold text-rose-400">
        <AlertTriangle class="h-4 w-4 shrink-0" />
        <span>Affected VM Storage {{ brokenDatastores.length === 1 ? 'Pool' : 'Pools' }} Crashed or Read-Only</span>
      </div>
      <ul class="space-y-1 text-[11px]" style="color: var(--puq-text-muted);">
        <li v-for="ds in brokenDatastores" :key="ds.id">
          <strong style="color: var(--puq-text);">{{ ds.name }}</strong>
          <span class="uppercase font-mono text-rose-400 ml-1">({{ ds.status }})</span>
          <span v-if="ds.status_reason"> — {{ ds.status_reason }}</span>
        </li>
      </ul>
    </div>

    <!-- 4 Key Metric Cards -->
    <div class="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-3">
      <!-- Virtual Machines Card -->
      <div
        class="rounded-2xl border p-4 space-y-2 cursor-pointer transition hover:border-[#0077e6]/50"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
        @click="emit('navigate', 'vms')"
      >
        <div class="flex items-center justify-between text-xs" style="color: var(--puq-text-muted);">
          <span class="font-medium">Virtual Machines</span>
          <Monitor class="h-4 w-4 text-sky-400" />
        </div>
        <div class="flex items-baseline gap-2">
          <span class="text-2xl font-bold">{{ overview?.total_vms ?? vms.length }}</span>
          <span class="text-[11px]" style="color: var(--puq-text-muted);">
            {{ overview?.running_vms ?? 0 }} running
            <template v-if="(overview?.paused_vms || 0) > 0">· {{ overview?.paused_vms }} paused</template>
            · {{ overview?.stopped_vms ?? 0 }} stopped
          </span>
        </div>
        <div class="text-[11px] flex items-center gap-3 pt-1" style="color: var(--puq-text-muted);">
          <span>Allocated: <strong style="color: var(--puq-text);">{{ overview?.allocated_vcpus ?? 0 }}</strong> vCPU</span>
          <span>RAM: <strong style="color: var(--puq-text);">{{ formatBytes((overview?.allocated_mem_mb || 0) * 1024 * 1024) }}</strong></span>
        </div>
      </div>

      <!-- Local Host Load Card -->
      <div
        class="rounded-2xl border p-4 space-y-2.5"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
      >
        <div class="flex items-center justify-between text-xs" style="color: var(--puq-text-muted);">
          <span class="font-medium">Host Compute & Memory</span>
          <Cpu class="h-4 w-4 text-indigo-400" />
        </div>
        <div class="space-y-1">
          <div class="flex justify-between text-[11px]">
            <span>CPU ({{ overview?.host_cpu_cores || 1 }} cores)</span>
            <span class="font-mono font-semibold" :class="cpuCritical ? 'text-rose-400' : ''">{{ cpuPct.toFixed(1) }}%</span>
          </div>
          <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full transition-all duration-300"
              :class="cpuCritical ? 'bg-rose-500' : 'bg-[#0077e6]'"
              :style="{ width: `${Math.min(100, cpuPct)}%` }"
            />
          </div>
        </div>
        <div class="space-y-1">
          <div class="flex justify-between text-[11px]">
            <span>RAM ({{ Math.round((overview?.host_mem_used_mb || 0) / 1024 * 10) / 10 }} / {{ Math.round((overview?.host_mem_total_mb || 0) / 1024 * 10) / 10 }} GiB)</span>
            <span class="font-mono font-semibold" :class="memCritical ? 'text-rose-400' : ''">{{ memPct.toFixed(1) }}%</span>
          </div>
          <div class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
            <div
              class="h-full transition-all duration-300"
              :class="memCritical ? 'bg-rose-500' : 'bg-emerald-500'"
              :style="{ width: `${Math.min(100, memPct)}%` }"
            />
          </div>
        </div>
      </div>

      <!-- Storage Pools Card -->
      <div
        class="rounded-2xl border p-4 space-y-2 cursor-pointer transition hover:border-[#0077e6]/50"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
        @click="emit('navigate', 'storage')"
      >
        <div class="flex items-center justify-between text-xs" style="color: var(--puq-text-muted);">
          <span class="font-medium">Storage Pools</span>
          <Database class="h-4 w-4 text-emerald-400" />
        </div>
        <div class="flex items-baseline gap-2">
          <span class="text-2xl font-bold">{{ overview?.healthy_stores ?? 0 }}</span>
          <span class="text-[11px]" style="color: var(--puq-text-muted);">of {{ overview?.total_datastores ?? datastores.length }} healthy</span>
        </div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          Used: <strong style="color: var(--puq-text);">{{ formatBytes(usedStorageBytes) }}</strong> / {{ formatBytes(totalStorageBytes) }}
        </div>
      </div>

      <!-- Live Guest I/O Card -->
      <div
        class="rounded-2xl border p-4 space-y-2"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
      >
        <div class="flex items-center justify-between text-xs" style="color: var(--puq-text-muted);">
          <span class="font-medium">Live Guest I/O</span>
          <Activity class="h-4 w-4 text-amber-400" />
        </div>
        <div class="grid grid-cols-2 gap-2 text-[11px]">
          <div class="rounded-lg p-2" style="background-color: var(--puq-bg-muted);">
            <div class="flex items-center gap-1" style="color: var(--puq-text-muted);">
              <HardDrive class="h-3 w-3" /> Disk
            </div>
            <div class="font-mono mt-0.5">R {{ formatBps(overview?.vm_disk_rx_per_sec || 0) }}</div>
            <div class="font-mono">W {{ formatBps(overview?.vm_disk_tx_per_sec || 0) }}</div>
          </div>
          <div class="rounded-lg p-2" style="background-color: var(--puq-bg-muted);">
            <div class="flex items-center gap-1" style="color: var(--puq-text-muted);">
              <Network class="h-3 w-3" /> Network
            </div>
            <div class="font-mono mt-0.5">Rx {{ formatBps(overview?.vm_net_rx_per_sec || 0) }}</div>
            <div class="font-mono">Tx {{ formatBps(overview?.vm_net_tx_per_sec || 0) }}</div>
          </div>
        </div>
      </div>
    </div>

    <!-- Active Guests & Storage Pools -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <!-- Active VMs -->
      <div
        class="rounded-2xl border p-4 space-y-3"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
      >
        <div class="flex items-center justify-between">
          <h4 class="text-xs font-semibold flex items-center gap-2">
            <Play class="h-3.5 w-3.5 text-emerald-400" />
            CPU &amp; Host Monitoring
          </h4>
          <button
            type="button"
            class="text-[11px] text-sky-400 hover:underline cursor-pointer"
            @click="emit('navigate', 'vms')"
          >
            Manage VMs ({{ vms.length }})
          </button>
        </div>
        <div class="grid grid-cols-2 gap-2.5 text-xs">
          <div class="rounded-xl border px-3 py-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Host CPU Load</div>
            <div class="mt-0.5 font-mono text-sm font-semibold">{{ cpuPct.toFixed(1) }}%</div>
            <div class="text-[10px] font-mono" style="color: var(--puq-text-muted);">
              {{ overview?.host_cpu_cores || 0 }} Cores · {{ overview?.allocated_vcpus || 0 }} vCPU assigned
            </div>
          </div>
          <div class="rounded-xl border px-3 py-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Host Memory</div>
            <div class="mt-0.5 font-mono text-sm font-semibold">{{ memPct.toFixed(1) }}%</div>
            <div class="text-[10px] font-mono" style="color: var(--puq-text-muted);">
              {{ formatBytes((overview?.host_mem_used_mb || 0) * 1024 * 1024) }} / {{ formatBytes((overview?.host_mem_total_mb || 0) * 1024 * 1024) }}
            </div>
          </div>
          <div class="rounded-xl border px-3 py-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Guest Disk I/O</div>
            <div class="mt-0.5 font-mono text-xs font-semibold">
              <span class="text-emerald-400">R {{ formatBps(overview?.vm_disk_rx_per_sec || 0) }}</span>
              <span class="mx-1" style="color: var(--puq-text-muted);">·</span>
              <span class="text-sky-400">W {{ formatBps(overview?.vm_disk_tx_per_sec || 0) }}</span>
            </div>
          </div>
          <div class="rounded-xl border px-3 py-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Guest Network I/O</div>
            <div class="mt-0.5 font-mono text-xs font-semibold">
              <span class="text-emerald-400">↓ {{ formatBps(overview?.vm_net_rx_per_sec || 0) }}</span>
              <span class="mx-1" style="color: var(--puq-text-muted);">·</span>
              <span class="text-sky-400">↑ {{ formatBps(overview?.vm_net_tx_per_sec || 0) }}</span>
            </div>
          </div>
        </div>
        <div v-if="runningList.length > 0" class="space-y-1.5 pt-1">
          <div class="text-[11px] font-medium" style="color: var(--puq-text-muted);">Top Active Consumers ({{ runningList.length }} running)</div>
          <div
            v-for="vm in [...runningList].sort((a, b) => (b.host_cpu_percent || 0) - (a.host_cpu_percent || 0)).slice(0, 4)"
            :key="vm.config.uuid"
            class="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-[11px] cursor-pointer hover:border-[#0077e6]/50 transition"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
            @click="emit('open-vm', vm)"
          >
            <span class="font-semibold truncate">{{ vm.config.name }}</span>
            <span class="font-mono shrink-0" style="color: var(--puq-text-muted);">
              CPU {{ (vm.host_cpu_percent || 0).toFixed(1) }}% · RAM {{ formatBytes(vm.host_mem_bytes || 0) }}
            </span>
          </div>
        </div>
        <div v-else class="rounded-xl border border-dashed p-3 text-center text-xs" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
          No active guest consumers.
        </div>
      </div>

      <!-- Datastore Utilization -->
      <div
        class="rounded-2xl border p-4 space-y-3"
        style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
      >
        <div class="flex items-center justify-between">
          <h4 class="text-xs font-semibold flex items-center gap-2">
            <Server class="h-3.5 w-3.5 text-sky-400" />
            Storage Utilization
          </h4>
          <button
            type="button"
            class="text-[11px] text-sky-400 hover:underline cursor-pointer"
            @click="emit('navigate', 'storage')"
          >
            Manage storage
          </button>
        </div>
        <div v-if="datastores.length === 0" class="rounded-xl border border-dashed p-5 text-center text-xs" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
          No VM storage configured.
        </div>
        <div v-else class="space-y-2.5">
          <div
            v-for="ds in datastores"
            :key="ds.id"
            class="rounded-xl border px-3 py-2 text-xs space-y-1.5"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-2 min-w-0">
                <span class="font-semibold truncate">{{ ds.name }}</span>
                <span class="rounded px-1.5 py-0.5 text-[10px] uppercase" style="background-color: var(--puq-bg-elevated); color: var(--puq-text-muted);">{{ formatNFSTypeLabel(ds) }}</span>
              </div>
              <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                <template v-if="(ds.total_bytes || 0) > 0">{{ formatBytes(ds.used_bytes || 0) }} / {{ formatBytes(ds.total_bytes || 0) }}</template>
                <template v-else-if="ds.type === 'pbs'">PBS</template>
                <template v-else>0 B / 0 B</template>
              </span>
            </div>
            <div v-if="(ds.total_bytes || 0) > 0" class="h-1.5 w-full rounded-full overflow-hidden" style="background-color: var(--puq-bg-elevated);">
              <div
                class="h-full bg-[#0077e6]"
                :style="{ width: `${Math.min(100, ((ds.used_bytes || 0) / ds.total_bytes) * 100)}%` }"
              />
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Host CPU Model & NICs -->
    <div
      v-if="overview?.host_cpu_model || overview?.host_lans?.length"
      class="rounded-2xl border p-4 flex flex-wrap items-center justify-between gap-4 text-xs"
      style="background-color: var(--puq-bg-elevated); border-color: var(--puq-border);"
    >
      <div v-if="overview?.host_cpu_model" class="flex items-center gap-2">
        <MemoryStick class="h-4 w-4 text-sky-400 shrink-0" />
        <span style="color: var(--puq-text-muted);">Processor:</span>
        <span class="font-medium">{{ overview.host_cpu_model }}</span>
      </div>
      <div v-if="overview?.host_lans?.length" class="flex flex-wrap items-center gap-3">
        <span v-for="lan in overview.host_lans" :key="lan.name" class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 font-mono text-[11px]" style="background-color: var(--puq-bg-muted);">
          <span class="font-semibold">{{ lan.name }}</span>
          <span class="text-emerald-400">↓ {{ formatBps(lan.rx_bytes_sec) }}</span>
          <span class="text-sky-400">↑ {{ formatBps(lan.tx_bytes_sec) }}</span>
        </span>
      </div>
    </div>
  </div>
</template>
