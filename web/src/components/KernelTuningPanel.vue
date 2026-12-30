<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-4 text-xs">
    <WindowLoaderOverlay
      :loading="(loading && !report) || saving"
      :label="saving ? 'Applying kernel tuning profile...' : 'Loading Performance & Kernel Tuning...'"
    />

    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800 pb-3">
      <div class="min-w-0">
        <h3 class="text-sm font-semibold" style="color: var(--puq-text);">Performance &amp; Kernel Tuning</h3>
        <p class="mt-0.5 text-xs" style="color: var(--puq-text-muted);">
          Select an adaptive Linux kernel profile, network queue steering, and KVM/VFIO virtualization tuning.
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2 shrink-0">
        <ActionButton size="sm" :loading="loading" :disabled="saving || reapplying" @click="loadReport">
          <RefreshCw class="h-3.5 w-3.5" />
          Refresh
        </ActionButton>
        <ActionButton size="sm" :loading="reapplying" :disabled="loading || saving" @click="reapplyProfile">
          Reapply
        </ActionButton>
        <ActionButton size="sm" variant="primary" :loading="saving" :disabled="loading || reapplying" @click="saveAndApply">
          Save &amp; Apply
        </ActionButton>
      </div>
    </div>

    <InlineErrorAlert :message="errorMsg" />
    <div v-if="report && report.mismatch_count > 0" class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-100 space-y-2">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="font-semibold text-amber-300">
          Detected {{ report.mismatch_count }} kernel parameter mismatch(es) overwritten after tuning
        </div>
        <ActionButton size="xs" :loading="reapplying" :disabled="saving" @click="reapplyProfile">
          Reapply Now
        </ActionButton>
      </div>
      <div v-for="m in mismatchedParams" :key="m.path" class="font-mono text-[11px] flex flex-wrap items-center justify-between gap-2 border-t border-amber-500/20 pt-1.5">
        <span>{{ m.path }}: desired={{ m.desired }}, actual={{ m.actual }}</span>
        <span class="rounded bg-amber-500/20 px-1.5 py-0.5 text-amber-200">
          Source: {{ m.overwrite_source || m.note || 'external runtime change' }}
        </span>
      </div>
    </div>

    <div class="space-y-4 max-w-6xl w-full">
    <!-- Hardware Summary Strip -->
    <div v-if="report" class="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-6 gap-3">
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Detected Hardware</div>
        <div class="mt-0.5 font-semibold capitalize">{{ formatProfileName(report.detected_profile) }}</div>
        <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">{{ formatGiB(report.mem_total_bytes) }} RAM · {{ report.num_cpu }} vCPU</div>
      </div>
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Active Profile</div>
        <div class="mt-0.5 font-semibold text-[#0077e6] capitalize">{{ formatProfileName(report.profile) }}</div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Mode: {{ report.configured_mode }}</div>
      </div>
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Dirty Writeback Cache</div>
        <div class="mt-0.5 font-semibold text-sky-400 capitalize">{{ report.effective_writeback || 'balanced' }} ({{ formatMiB(report.dirty_bytes) }})</div>
        <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
          BG: {{ formatMiB(report.dirty_background_bytes) }} · {{ report.writeback_source === 'adaptive' ? 'adaptive' : (report.writeback_mode || 'adaptive') }}
          <span v-if="report.actual_dirty_bytes && report.actual_dirty_bytes !== report.dirty_bytes" class="text-amber-400">
            (actual: {{ formatMiB(report.actual_dirty_bytes) }})
          </span>
        </div>
      </div>
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Process File Limits</div>
        <div class="mt-0.5 font-mono font-semibold">{{ report.rlimit_nofile_soft.toLocaleString() }}</div>
        <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">Hard: {{ report.rlimit_nofile_hard.toLocaleString() }}</div>
      </div>
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">Kernel Parameters</div>
        <div class="mt-0.5 font-semibold text-emerald-400">
          {{ report.applied_count + report.verified_count }} / {{ report.parameters.length }} OK
        </div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          Mismatches: {{ report.mismatch_count }} · Errors: {{ report.error_count }}
        </div>
      </div>
      <div class="rounded-xl border p-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="text-[11px]" style="color: var(--puq-text-muted);">KVM Virtualization</div>
        <div
          class="mt-0.5 font-semibold uppercase"
          :class="report.kvm_status.status === 'ready' ? 'text-emerald-400' : 'text-amber-400'"
        >
          {{ report.kvm_status.status }}
        </div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          CPU: {{ report.kvm_status.cpu_virt_flag || 'none' }} · Nested: {{ report.kvm_status.nested_enabled ? 'Yes' : 'No' }}
        </div>
      </div>
    </div>

    <!-- Profile Selector Cards -->
    <div class="space-y-2.5">
      <div class="font-semibold text-sm">Kernel Performance Profile</div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <button
          v-for="p in PROFILES"
          :key="p.id"
          type="button"
          class="text-left rounded-xl border p-3.5 transition cursor-pointer space-y-1.5"
          :style="selectedMode === p.id
            ? 'border-color: #0077e6; background-color: rgba(0, 119, 230, 0.08);'
            : 'border-color: var(--puq-border); background-color: var(--puq-bg-muted);'"
          @click="selectedMode = p.id"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="font-semibold text-sm">{{ p.title }}</span>
            <span
              class="rounded-full px-2 py-0.5 text-[10px] font-medium"
              :class="selectedMode === p.id ? 'bg-[#0077e6] text-white' : 'bg-slate-700/60 text-slate-300'"
            >
              {{ p.ramTag }}
            </span>
          </div>
          <p class="leading-snug" style="color: var(--puq-text-muted);">{{ p.description }}</p>
          <div class="pt-1 font-mono text-[11px] opacity-85">{{ p.specs }}</div>
        </button>
      </div>
    </div>

    <!-- Writeback / Dirty Cache Policy Selector -->
    <div class="space-y-2.5">
      <div>
        <div class="font-semibold text-sm">Disk Writeback &amp; Dirty Cache Policy (vm.dirty_bytes)</div>
        <p class="mt-0.5 text-[11px]" style="color: var(--puq-text-muted);">
          Controls how much incoming SMB/NFS write data Linux buffers in RAM before flushing to LUKS2 + Btrfs disks. Smaller limits keep copy progress smooth without a pause at 100%; larger limits absorb multi-gigabit bursts.
        </p>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <button
          v-for="w in WRITEBACK_MODES"
          :key="w.id"
          type="button"
          class="text-left rounded-xl border p-3.5 transition cursor-pointer space-y-1.5"
          :style="selectedWriteback === w.id
            ? 'border-color: #0077e6; background-color: rgba(0, 119, 230, 0.08);'
            : 'border-color: var(--puq-border); background-color: var(--puq-bg-muted);'"
          @click="selectedWriteback = w.id"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="font-semibold text-sm">{{ w.title }}</span>
            <span
              class="rounded-full px-2 py-0.5 text-[10px] font-medium"
              :class="selectedWriteback === w.id ? 'bg-[#0077e6] text-white' : 'bg-slate-700/60 text-slate-300'"
            >
              {{ w.tag }}
            </span>
          </div>
          <p class="leading-snug" style="color: var(--puq-text-muted);">{{ w.description }}</p>
          <div class="pt-1 font-mono text-[11px] opacity-85">{{ w.specs }}</div>
        </button>
      </div>
    </div>

    <!-- Subsystem Toggles -->
    <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
      <label
        class="flex items-start gap-3 rounded-xl border p-3.5 cursor-pointer"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
      >
        <input v-model="nicEnabled" type="checkbox" class="mt-0.5 rounded accent-[#0077e6]" />
        <div class="space-y-1">
          <div class="font-semibold">High-Speed NIC Queue, RPS &amp; Ring Buffer Tuning</div>
          <p class="leading-snug" style="color: var(--puq-text-muted);">
            Scales tx_queue_len (2000–10000), enables Receive Packet Steering (RPS/RFS) across CPU cores, and enlarges RX/TX ring buffers via ethtool when supported (1/2.5/10/25GbE).
          </p>
        </div>
      </label>

      <label
        class="flex items-start gap-3 rounded-xl border p-3.5 cursor-pointer"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
      >
        <input v-model="kvmEnabled" type="checkbox" class="mt-0.5 rounded accent-[#0077e6]" />
        <div class="space-y-1">
          <div class="font-semibold">KVM / QEMU / VFIO Hardware Virtualization Readiness</div>
          <p class="leading-snug" style="color: var(--puq-text-muted);">
            Loads kvm, vhost_net, vhost_scsi, vhost_vsock, and vfio-pci kernel modules, enables nested virtualization, sets ignore_msrs=Y, and pre-tunes KSM (idle until VMs run).
          </p>
        </div>
      </label>
    </div>

    <!-- KVM Readiness & NIC Tables -->
    <div v-if="report" class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <div class="rounded-xl border p-3.5 space-y-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="font-semibold">KVM &amp; VFIO Kernel Readiness</div>
        <div class="grid grid-cols-2 gap-y-1.5 gap-x-4 text-[11px]">
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">/dev/kvm:</span><span class="font-mono">{{ report.kvm_status.dev_kvm_present ? 'Ready' : 'Missing' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">/dev/vhost-net:</span><span class="font-mono">{{ report.kvm_status.vhost_net_present ? 'Ready' : 'Missing' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">/dev/vhost-scsi:</span><span class="font-mono">{{ report.kvm_status.vhost_scsi_present ? 'Ready' : 'Missing' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">/dev/vhost-vsock:</span><span class="font-mono">{{ report.kvm_status.vhost_vsock_present ? 'Ready' : 'Missing' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">/dev/vfio/vfio:</span><span class="font-mono">{{ report.kvm_status.vfio_present ? 'Ready' : 'Missing' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">IOMMU Passthrough:</span><span class="font-mono">{{ report.kvm_status.iommu_passthrough ? 'iommu=pt' : 'Off' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">ignore_msrs:</span><span class="font-mono">{{ report.kvm_status.ignore_msrs ? 'Y (Quiet)' : 'N' }}</span></div>
          <div class="flex justify-between"><span style="color: var(--puq-text-muted);">KSM Pre-tuned:</span><span class="font-mono">{{ report.kvm_status.ksm_available ? 'Ready (Idle)' : 'N/A' }}</span></div>
        </div>
        <div v-if="report.kvm_status.loaded_modules?.length" class="pt-1 text-[11px] font-mono" style="color: var(--puq-text-muted);">
          Modules: {{ report.kvm_status.loaded_modules.join(', ') }}
        </div>
      </div>

      <div class="rounded-xl border p-3.5 space-y-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
        <div class="font-semibold">Tuned Network Interfaces</div>
        <div v-if="!report.network_interfaces?.length" class="text-[11px]" style="color: var(--puq-text-muted);">
          No physical or VM network interfaces detected.
        </div>
        <div v-else class="space-y-1.5">
          <div
            v-for="nic in report.network_interfaces"
            :key="nic.interface"
            class="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-[11px]"
            style="border-color: var(--puq-border);"
          >
            <div>
              <span class="font-mono font-semibold">{{ nic.interface }}</span>
              <span v-if="nic.driver" class="ml-1.5 opacity-75">({{ nic.driver }})</span>
              <span v-if="nic.speed_mbps" class="ml-1.5 text-sky-400">{{ nic.speed_mbps }} Mbps</span>
            </div>
            <div class="font-mono" style="color: var(--puq-text-muted);">
              txq={{ nic.tx_queue_len || '-' }} · rxq={{ nic.rx_queues }} · rps=0x{{ nic.rps_mask || '0' }}
              <span v-if="nic.rx_ring_max"> · ring={{ nic.rx_ring_current }}/{{ nic.rx_ring_max }}</span>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Collapsible Parameter Inspector -->
    <div v-if="report" class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
      <button
        type="button"
        class="w-full flex items-center justify-between px-4 py-2.5 font-semibold text-left cursor-pointer"
        style="background-color: var(--puq-bg-muted);"
        @click="showParams = !showParams"
      >
        <span>Live Kernel Parameter Inspector ({{ report.parameters.length }} parameters)</span>
        <span>{{ showParams ? 'Hide' : 'Show' }}</span>
      </button>
      <div v-if="showParams" class="max-h-72 overflow-auto divide-y text-[11px] font-mono" style="border-color: var(--puq-border);">
        <div
          v-for="param in report.parameters"
          :key="param.path"
          class="flex items-center justify-between gap-3 px-4 py-1.5"
        >
          <span class="truncate">{{ param.path }}</span>
          <div class="flex items-center gap-3 shrink-0">
            <span v-if="param.status === 'mismatch' && param.overwrite_source" class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] text-amber-300">
              {{ param.overwrite_source }}
            </span>
            <span style="color: var(--puq-text-muted);">
              <template v-if="param.status === 'mismatch'">{{ param.desired }} &rarr; {{ param.actual || '-' }}</template>
              <template v-else>{{ param.actual || '-' }}</template>
            </span>
            <span
              class="rounded px-1.5 py-0.5 text-[10px] uppercase"
              :class="param.status === 'applied' || param.status === 'verified'
                ? 'bg-emerald-500/15 text-emerald-400'
                : param.status === 'skipped'
                  ? 'bg-slate-700/60 text-slate-300'
                  : 'bg-rose-500/20 text-rose-300'"
            >
              {{ param.status }}
            </span>
          </div>
        </div>
      </div>
    </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import { CheckCircle2, RefreshCw } from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'

interface TunedParamResult {
  category: string
  path: string
  desired: string
  actual: string
  status: string
  note?: string
  overwrite_source?: string
}

interface TunedNICDevice {
  interface: string
  driver?: string
  speed_mbps?: number
  tx_queue_len?: string
  rx_queues: number
  rps_mask?: string
  rx_ring_current?: number
  rx_ring_max?: number
  status: string
}

interface KVMTuningStatus {
  enabled: boolean
  cpu_virt_flag: string
  dev_kvm_present: boolean
  vhost_net_present: boolean
  vhost_scsi_present: boolean
  vhost_vsock_present: boolean
  vfio_present: boolean
  iommu_passthrough: boolean
  nested_enabled: boolean
  ignore_msrs: boolean
  ksm_available: boolean
  loaded_modules?: string[]
  status: string
}

interface KernelTuningReport {
  configured_mode: string
  detected_profile: string
  profile: string
  writeback_mode?: string
  effective_writeback?: string
  writeback_source?: string
  dirty_background_bytes?: number
  dirty_bytes?: number
  actual_dirty_background_bytes?: number
  actual_dirty_bytes?: number
  max_nic_speed_mbps?: number
  nic_optimization_enabled: boolean
  kvm_optimization_enabled: boolean
  mem_total_bytes: number
  num_cpu: number
  rlimit_nofile_soft: number
  rlimit_nofile_hard: number
  applied_count: number
  verified_count: number
  mismatch_count: number
  skipped_count: number
  error_count: number
  parameters: TunedParamResult[]
  network_interfaces: TunedNICDevice[]
  kvm_status: KVMTuningStatus
}

const PROFILES = [
  {
    id: 'auto',
    title: 'Auto (Recommended)',
    ramTag: 'Adaptive',
    description: 'Automatically selects Compact, Standard, or High-Performance based on installed physical RAM.',
    specs: 'Follows hardware memory tier on every Stage 2 unlock',
  },
  {
    id: 'compact',
    title: 'Compact NAS',
    ramTag: '<= 8 GiB RAM',
    description: 'Conservative dirty-writeback limits prevent OOM stalls and keep low-RAM appliances responsive under heavy writes.',
    specs: 'dirty_bytes=256 MiB · min_free=64 MiB · max_map_count=1.04M · conntrack=131k',
  },
  {
    id: 'standard',
    title: 'Standard NAS',
    ramTag: '8–32 GiB RAM',
    description: 'Balanced buffers for multi-user SMB/NFS file sharing, Btrfs scrubs, and Docker application stacks.',
    specs: 'dirty_bytes=512 MiB · min_free=128 MiB · max_map_count=1.04M · conntrack=524k',
  },
  {
    id: 'high_performance',
    title: 'High-Performance & Virtualization',
    ramTag: '32+ GiB RAM',
    description: 'Maximizes file descriptors, inotify watches, conntrack capacity, and ring buffers for 10/25GbE and KVM VMs.',
    specs: 'dirty_bytes=1 GiB · min_free=256 MiB · max_map_count=2.09M · conntrack=1.04M',
  },
]

const WRITEBACK_MODES = [
  {
    id: 'adaptive',
    title: 'Adaptive to Network & Media (Recommended)',
    tag: 'Auto NIC/Disk',
    description: 'Automatically matches dirty writeback buffers to active NIC speed (1GbE -> Smooth 256 MiB, 2.5GbE/HDD -> Balanced 512 MiB, 10GbE+ Flash -> 1 GiB).',
    specs: 'Inspects active LAN link speed (Mbps) & SSD/HDD media',
  },
  {
    id: 'smooth',
    title: 'Smooth Progress / Low-Pause (1GbE SMB & NFS)',
    tag: '64 / 256 MiB',
    description: 'Starts background disk flush after 64 MiB and caps RAM buffering at 256 MiB so large file copies finish smoothly without stalling at 100% on close/fsync.',
    specs: 'dirty_background_bytes=64 MiB · dirty_bytes=256 MiB · expire=10s',
  },
  {
    id: 'balanced',
    title: 'Balanced Multi-User NAS',
    tag: '128 / 512 MiB',
    description: 'Balanced RAM write coalescing for 2.5GbE networks, mixed SSD/HDD arrays, and concurrent Docker/Btrfs workloads.',
    specs: 'dirty_background_bytes=128 MiB · dirty_bytes=512 MiB · expire=15s',
  },
  {
    id: 'throughput',
    title: 'High-Throughput Burst (10/25GbE All-Flash)',
    tag: '256 MiB / 1 GiB',
    description: 'Large 1 GiB RAM dirty cache absorbs multi-gigabit bursts onto fast NVMe/SSD RAID pools.',
    specs: 'dirty_background_bytes=256 MiB · dirty_bytes=1 GiB · expire=15s',
  },
]

const report = ref<KernelTuningReport | null>(null)
const selectedMode = ref('auto')
const selectedWriteback = ref('adaptive')
const nicEnabled = ref(true)
const kvmEnabled = ref(true)
const loading = ref(false)
const saving = ref(false)
const reapplying = ref(false)
const showParams = ref(false)
const errorMsg = ref<string | null>(null)
const successMsg = ref<string | null>(null)
watch(successMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Kernel Tuning')
    successMsg.value = null
  }
})

const mismatchedParams = computed(() =>
  (report.value?.parameters || []).filter((p) => p.status === 'mismatch'),
)

function formatProfileName(p: string): string {
  return (p || 'auto').replace(/_/g, ' ')
}

function formatGiB(bytes: number): string {
  if (!bytes) return '0 GiB'
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GiB`
}

function formatMiB(bytes?: number): string {
  if (!bytes) return '0 MiB'
  if (bytes >= 1024 * 1024 * 1024) {
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(1).replace(/\.0$/, '')} GiB`
  }
  return `${Math.round(bytes / (1024 * 1024))} MiB`
}

async function loadReport() {
  loading.value = true
  errorMsg.value = null
  try {
    const res = await fetch('/api/v1/system/kernel-tuning')
    const data = (await res.json()) as KernelTuningReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    report.value = data
    selectedMode.value = data.configured_mode || 'auto'
    selectedWriteback.value = data.writeback_mode || 'adaptive'
    nicEnabled.value = data.nic_optimization_enabled
    kvmEnabled.value = data.kvm_optimization_enabled
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to load kernel tuning telemetry'
  } finally {
    loading.value = false
  }
}

async function saveAndApply() {
  saving.value = true
  errorMsg.value = null
  successMsg.value = null
  try {
    const res = await fetch('/api/v1/system/kernel-tuning', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        mode: selectedMode.value,
        writeback_mode: selectedWriteback.value,
        nic_optimization_enabled: nicEnabled.value,
        kvm_optimization_enabled: kvmEnabled.value,
      }),
    })
    const data = (await res.json()) as KernelTuningReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    report.value = data
    successMsg.value = `Applied "${formatProfileName(data.profile)}" profile with "${data.effective_writeback || selectedWriteback.value}" writeback (${formatMiB(data.dirty_bytes)} max dirty cache, 0 errors).`
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to apply kernel tuning'
  } finally {
    saving.value = false
  }
}

async function reapplyProfile() {
  reapplying.value = true
  errorMsg.value = null
  successMsg.value = null
  try {
    const res = await fetch('/api/v1/system/kernel-tuning/apply', { method: 'POST' })
    const data = (await res.json()) as KernelTuningReport & { error?: string }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    report.value = data
    successMsg.value = `Reapplied "${formatProfileName(data.profile)}" kernel tuning (${data.mismatch_count} mismatches, ${data.error_count} errors).`
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to reapply kernel tuning'
  } finally {
    reapplying.value = false
  }
}

onMounted(loadReport)
</script>
