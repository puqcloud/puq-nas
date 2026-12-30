<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ArrowRight, Box, CheckCircle2, ChevronDown, ChevronUp, Database, HardDrive, Info, Layers, ShieldCheck, X } from 'lucide-vue-next'
import type { PoolPlan, StorageDiskView } from '../desktop/types'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import PoolTopologyModal from './PoolTopologyModal.vue'

const props = defineProps<{
  open: boolean
  disks: StorageDiskView[]
  existingPoolCount: number
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'created', message: string): void
}>()

type WizardStep = 'intro' | 'property' | 'drives' | 'volume' | 'confirm'

const step = ref<WizardStep>('intro')
const poolName = ref('Storage Pool 1')
const raidType = ref('puq-hr1')
const driveClass = ref<'HDD' | 'FLASH'>('HDD')
const allowDiscards = ref(false)
const selectedDisks = ref<string[]>([])
const showExcluded = ref(false)
const showTopologyPreview = ref(false)
const previewDiskObjects = computed(() =>
  props.disks.filter((d) => selectedDisks.value.includes(d.dev_path)),
)
const createInitialVol = ref(true)
const volName = ref('Volume 1')
const volSizeMiB = ref<number>(0)

const planPreview = ref<PoolPlan | null>(null)
const planLoading = ref(false)
const stepErr = ref<string | null>(null)
const showPoolSummary = ref(true)
const showVolSummary = ref(true)
const showEraseConfirm = ref(false)
const creating = ref(false)

interface RaidMeta {
  label: string
  minDrives: number
  tolerance: string
  summary: string
}

const RAID_META: Record<string, RaidMeta> = {
  'puq-hr1': {
    label: 'PUQ-HR1 (Hybrid RAID)',
    minDrives: 1,
    tolerance: '1 drive (when 2+ drives used)',
    summary: 'Recommended flexible RAID type. Optimizes usable space when combining drives of different capacities while preserving 1-drive redundancy.',
  },
  'puq-hr2': {
    label: 'PUQ-HR2 (Hybrid RAID - 2-Drive Tolerance)',
    minDrives: 4,
    tolerance: '2 drives',
    summary: 'Flexible dual-redundancy RAID type. Optimizes usable space across mixed-capacity drives while tolerating up to two simultaneous drive failures.',
  },
  raid1: {
    label: 'RAID 1 (Mirror)',
    minDrives: 2,
    tolerance: 'Total drives - 1',
    summary: 'Mirrors identical data across drives for high read reliability and instant redundancy.',
  },
  raid5: {
    label: 'RAID 5 (Single Parity)',
    minDrives: 3,
    tolerance: '1 drive',
    summary: 'Distributes parity across 3+ drives for balanced usable capacity, read throughput, and 1-drive fault tolerance.',
  },
  raid6: {
    label: 'RAID 6 (Dual Parity)',
    minDrives: 4,
    tolerance: '2 drives',
    summary: 'Dual distributed parity across 4+ drives, tolerating up to two simultaneous drive failures.',
  },
  raid10: {
    label: 'RAID 10 (Stripe + Mirror)',
    minDrives: 4,
    tolerance: 'Up to 1 drive per mirror pair',
    summary: 'Striped mirrors across an even number of 4+ drives for high random IOPS performance and redundancy.',
  },
  raid0: {
    label: 'RAID 0 (Stripe)',
    minDrives: 2,
    tolerance: '0 (No data protection)',
    summary: 'Combines drives for maximum capacity and throughput without fault tolerance.',
  },
  basic: {
    label: 'Basic (Single Drive)',
    minDrives: 1,
    tolerance: '0 (No data protection)',
    summary: 'Independent single-drive storage pool without RAID parity.',
  },
  jbod: {
    label: 'JBOD (Linear Span)',
    minDrives: 1,
    tolerance: '0 (No data protection)',
    summary: 'Concatenates drives sequentially into one volume pool without parity protection.',
  },
}

function mediaClass(mediaType: string): 'FLASH' | 'HDD' {
  const mt = (mediaType || '').trim().toUpperCase()
  return mt === 'NVME' || mt === 'SSD' || mt === 'USB' ? 'FLASH' : 'HDD'
}

function isDiskEligibleFree(d: StorageDiskView): boolean {
  return (
    !d.is_boot_usb &&
    !d.read_only &&
    !d.pool_id &&
    d.usb_mode !== 'external' &&
    d.in_system_raid &&
    d.status !== 'Hot Spare' &&
    d.status !== 'Deactivated' &&
    d.status !== 'Not Initialized' &&
    d.status !== 'Initializing' &&
    d.free_data_bytes >= 256 * 1024 * 1024
  )
}

const freeHDDs = computed(() =>
  props.disks.filter((d) => isDiskEligibleFree(d) && mediaClass(d.media_type) === 'HDD'),
)
const freeSSDs = computed(() =>
  props.disks.filter((d) => isDiskEligibleFree(d) && mediaClass(d.media_type) === 'FLASH'),
)

const eligibleDrives = computed(() => (driveClass.value === 'FLASH' ? freeSSDs.value : freeHDDs.value))

const hasMixedFlashSelected = computed(() => {
  if (driveClass.value !== 'FLASH') return false
  const types = new Set(
    eligibleDrives.value
      .filter((d) => selectedDisks.value.includes(d.dev_path))
      .map((d) => d.media_type.toUpperCase()),
  )
  return types.has('NVME') && types.has('SSD')
})

const excludedDrives = computed(() => {
  const out: Array<{ disk: StorageDiskView; reason: string }> = []
  for (const d of props.disks) {
    if (d.is_boot_usb) {
      continue
    } else if (d.read_only) {
      out.push({ disk: d, reason: 'Read-only device' })
    } else if (d.usb_mode === 'external') {
      out.push({ disk: d, reason: 'USB drive in External Device mode (convert to Internal Storage in HDD/SSD first)' })
    } else if (d.status === 'Deactivated') {
      out.push({ disk: d, reason: 'Drive is deactivated' })
    } else if (d.status === 'Initializing') {
      out.push({ disk: d, reason: 'Initializing 12 GiB system RAID...' })
    } else if (!d.in_system_raid || d.status === 'Not Initialized') {
      out.push({ disk: d, reason: 'Not initialized (initialize 12 GiB system RAID in HDD/SSD first)' })
    } else if (d.status === 'Hot Spare') {
      out.push({ disk: d, reason: d.allocation_role || 'Assigned as Hot Spare' })
    } else if (d.pool_id) {
      out.push({ disk: d, reason: d.allocation_role || 'Assigned to storage pool' })
    } else if (d.free_data_bytes < 256 * 1024 * 1024) {
      out.push({ disk: d, reason: 'Insufficient free capacity after 12 GiB system reserve' })
    } else if (mediaClass(d.media_type) !== driveClass.value) {
      out.push({ disk: d, reason: `Drive class is ${mediaClass(d.media_type)} (selected ${driveClass.value})` })
    }
  }
  return out
})

const selectedMeta = computed(() => RAID_META[raidType.value] || RAID_META['puq-hr1'])

const maxVolumeMiB = computed(() => {
  if (!planPreview.value || planPreview.value.max_volume_bytes === 0) return 0
  return Math.floor(planPreview.value.max_volume_bytes / (1024 * 1024))
})

const allEligibleSelected = computed(
  () => eligibleDrives.value.length > 0 && eligibleDrives.value.every((d) => selectedDisks.value.includes(d.dev_path)),
)

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      step.value = 'intro'
      poolName.value = `Storage Pool ${props.existingPoolCount + 1}`
      raidType.value = 'puq-hr1'
      driveClass.value = freeHDDs.value.length > 0 ? 'HDD' : 'FLASH'
      selectedDisks.value = []
      showExcluded.value = false
      createInitialVol.value = true
      volName.value = 'Volume 1'
      volSizeMiB.value = 0
      planPreview.value = null
      stepErr.value = null
      showPoolSummary.value = true
      showVolSummary.value = true
      showEraseConfirm.value = false
      creating.value = false
    }
  },
)

function formatSize(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[idx]}`
}

function enterDrivesStep() {
  stepErr.value = null
  const availPaths = new Set(eligibleDrives.value.map((d) => d.dev_path))
  selectedDisks.value = selectedDisks.value.filter((p) => availPaths.has(p))
  if (selectedDisks.value.length === 0 && eligibleDrives.value.length > 0) {
    const need = Math.min(eligibleDrives.value.length, Math.max(2, selectedMeta.value.minDrives))
    selectedDisks.value = eligibleDrives.value.slice(0, need).map((d) => d.dev_path)
  }
  step.value = 'drives'
  void recalculatePlan()
}

function toggleSelectAll() {
  if (allEligibleSelected.value) {
    selectedDisks.value = []
  } else {
    selectedDisks.value = eligibleDrives.value.map((d) => d.dev_path)
  }
  void recalculatePlan()
}

function toggleDisk(devPath: string) {
  if (selectedDisks.value.includes(devPath)) {
    selectedDisks.value = selectedDisks.value.filter((p) => p !== devPath)
  } else {
    selectedDisks.value = [...selectedDisks.value, devPath]
  }
  void recalculatePlan()
}

async function recalculatePlan() {
  stepErr.value = null
  planPreview.value = null
  if (selectedDisks.value.length === 0) return
  planLoading.value = true
  try {
    const res = await fetch('/api/v1/storage/plan', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ raid_type: raidType.value, disks: selectedDisks.value }),
    })
    const payload = (await res.json()) as PoolPlan & { error?: string }
    if (!res.ok) {
      stepErr.value = payload.error || `Plan check HTTP ${res.status}`
      return
    }
    planPreview.value = payload
  } catch (err) {
    stepErr.value = err instanceof Error ? err.message : 'Failed to calculate pool capacity'
  } finally {
    planLoading.value = false
  }
}

async function goFromDrivesToVolume() {
  stepErr.value = null
  if (selectedDisks.value.length < selectedMeta.value.minDrives) {
    stepErr.value = `Please select at least ${selectedMeta.value.minDrives} ${driveClass.value} drive(s) for ${selectedMeta.value.label}.`
    return
  }
  if (!planPreview.value) {
    await recalculatePlan()
  }
  if (!planPreview.value || stepErr.value) return
  if (volSizeMiB.value <= 0 || volSizeMiB.value > maxVolumeMiB.value) {
    volSizeMiB.value = maxVolumeMiB.value
  }
  step.value = 'volume'
}

function goFromVolumeToConfirm() {
  stepErr.value = null
  if (createInitialVol.value && !volName.value.trim()) {
    stepErr.value = 'Volume name is required.'
    return
  }
  if (createInitialVol.value && (volSizeMiB.value <= 0 || volSizeMiB.value > maxVolumeMiB.value)) {
    stepErr.value = `Allocated size must be between 1 MiB and ${maxVolumeMiB.value} MiB.`
    return
  }
  step.value = 'confirm'
}

function setMaxVolumeSize() {
  volSizeMiB.value = maxVolumeMiB.value
}

async function executeCreatePool() {
  showEraseConfirm.value = false
  stepErr.value = null
  creating.value = true
  try {
    const res = await fetch('/api/v1/storage/pools?async=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: poolName.value.trim() || `Storage Pool ${props.existingPoolCount + 1}`,
        raid_type: raidType.value,
        allow_discards: driveClass.value === 'FLASH' ? allowDiscards.value : false,
        disks: selectedDisks.value,
        create_initial_volume: createInitialVol.value,
        volume_name: volName.value.trim() || 'Volume 1',
        volume_size_mib: createInitialVol.value
          ? volSizeMiB.value >= maxVolumeMiB.value
            ? 0
            : Number(volSizeMiB.value) || 0
          : 0,
      }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) {
      throw new Error(payload.error || `Pool creation failed (HTTP ${res.status})`)
    }
    emit(
      'created',
      res.status === 202
        ? `Storage Pool "${poolName.value.trim()}" creation queued in background.`
        : `Storage Pool "${poolName.value.trim()}" created cleanly.`,
    )
  } catch (err) {
    stepErr.value = err instanceof Error ? err.message : 'Failed to create storage pool'
  } finally {
    creating.value = false
  }
}
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4"
    @click.self="!creating && !showEraseConfirm && emit('close')"
  >
    <div
      class="relative w-full max-w-2xl max-h-[90vh] flex flex-col rounded-2xl border shadow-2xl overflow-hidden"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <WindowLoaderOverlay :loading="creating" label="Creating storage pool & formatting LUKS2 + Btrfs..." />

      <!-- Bright Blue Wizard Header -->
      <header class="puq-wizard-header flex items-start justify-between px-6 py-4 shrink-0">
        <div>
          <div class="text-[11px] font-medium text-white/85">Storage Creation Wizard</div>
          <h3 class="text-lg font-semibold leading-tight mt-0.5">
            {{
              step === 'intro'
                ? 'Start to create storage pools and volumes'
                : step === 'property'
                  ? 'Configure storage pool property'
                  : step === 'drives'
                    ? 'Select drives'
                    : step === 'volume'
                      ? 'Allocate volume capacity'
                      : 'Confirm settings'
            }}
          </h3>
        </div>
        <button
          type="button"
          class="rounded-lg p-1 text-white/85 hover:bg-white/15 hover:text-white cursor-pointer"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </header>

      <!-- Wizard Body -->
      <div class="flex-1 overflow-y-auto p-6 space-y-4 text-xs">
        <InlineErrorAlert :message="stepErr" />

        <!-- STEP 1: INTRO -->
        <div v-if="step === 'intro'" class="space-y-6 py-2">
          <div
            class="flex items-center justify-center gap-4 rounded-xl border p-6"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
          >
            <div class="flex flex-col items-center gap-2">
              <div class="flex h-14 w-14 items-center justify-center rounded-xl border bg-white text-[#0077e6] shadow-sm" style="border-color: var(--puq-border);">
                <HardDrive class="h-7 w-7" />
              </div>
              <span class="rounded-full bg-white px-3 py-0.5 text-[11px] font-medium border shadow-sm" style="border-color: var(--puq-border); color: #0f172a;">Drive</span>
            </div>
            <ArrowRight class="h-5 w-5 text-[#0077e6]" />
            <div class="flex flex-col items-center gap-2">
              <div class="flex h-14 w-14 items-center justify-center rounded-xl border bg-white text-[#0077e6] shadow-sm" style="border-color: var(--puq-border);">
                <Database class="h-7 w-7" />
              </div>
              <span class="rounded-full bg-white px-3 py-0.5 text-[11px] font-medium border shadow-sm" style="border-color: var(--puq-border); color: #0f172a;">Storage Pool</span>
            </div>
            <ArrowRight class="h-5 w-5 text-[#0077e6]" />
            <div class="flex flex-col items-center gap-2">
              <div class="flex h-14 w-14 items-center justify-center rounded-xl bg-[#0077e6] text-white shadow-sm">
                <Box class="h-7 w-7" />
              </div>
              <span class="rounded-full bg-[#0077e6] px-3 py-0.5 text-[11px] font-medium text-white shadow-sm">Volume (LUKS2 + Btrfs)</span>
            </div>
          </div>

          <p class="leading-relaxed text-center max-w-xl mx-auto" style="color: var(--puq-text-muted);">
            A storage pool aggregates physical drives of the same media class using RAID protection, while encrypted LUKS2 + Btrfs volumes are provisioned inside the pool to store shared folders, snapshots, and application data (keeping a 128 MiB HA DRBD metadata reserve).
          </p>
        </div>

        <!-- STEP 2: PROPERTY -->
        <div v-else-if="step === 'property'" class="space-y-4">
          <p style="color: var(--puq-text-muted);">
            RAID aggregates multiple drives into a storage pool. Different RAID types offer different levels of performance, usable capacity, and fault tolerance.
          </p>

          <div class="grid grid-cols-1 sm:grid-cols-[160px_1fr] items-center gap-2">
            <label class="font-medium">RAID type:</label>
            <select
              v-model="raidType"
              class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);"
            >
              <option value="puq-hr1">PUQ-HR1 (Hybrid RAID)</option>
              <option value="puq-hr2">PUQ-HR2 (Hybrid RAID, 2-Drive Tolerance)</option>
              <option value="raid1">RAID 1 (Mirror)</option>
              <option value="raid5">RAID 5 (Single Parity)</option>
              <option value="raid6">RAID 6 (Dual Parity)</option>
              <option value="raid10">RAID 10 (Stripe + Mirror)</option>
              <option value="raid0">RAID 0 (Stripe)</option>
              <option value="basic">Basic (1 Disk)</option>
              <option value="jbod">JBOD (Linear Span)</option>
            </select>
          </div>

          <!-- Dynamic RAID Characteristics Box -->
          <div
            class="rounded-xl border p-3.5 space-y-1.5"
            style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.25);"
          >
            <div class="flex items-center gap-1.5 font-semibold text-[#0077e6]">
              <Info class="h-3.5 w-3.5" />
              <span>{{ selectedMeta.label }}</span>
            </div>
            <ul class="list-disc pl-5 space-y-0.5 text-[11px]">
              <li>Minimum number of drives: <strong class="text-[#0077e6]">{{ selectedMeta.minDrives }}</strong></li>
              <li>Drive fault tolerance: <strong class="text-[#0077e6]">{{ selectedMeta.tolerance }}</strong></li>
            </ul>
            <p class="text-[11px] leading-snug" style="color: var(--puq-text-muted);">
              {{ selectedMeta.summary }}
            </p>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-[160px_1fr] items-center gap-2">
            <label class="font-medium">Drive type:</label>
            <select
              v-model="driveClass"
              class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);"
            >
              <option value="HDD">HDD (SATA, SAS, USB) (Number of drives: {{ freeHDDs.length }})</option>
              <option value="FLASH">SSD / NVMe / Flash (SATA, SAS, USB) (Number of drives: {{ freeSSDs.length }})</option>
            </select>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-[160px_1fr] items-center gap-2">
            <label class="font-medium">Storage pool name:</label>
            <input
              v-model="poolName"
              type="text"
              class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);"
            />
          </div>

          <div
            v-if="driveClass === 'FLASH'"
            class="rounded-xl border p-3 text-xs space-y-1.5"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
          >
            <label class="flex items-start gap-2.5 cursor-pointer font-medium">
              <input v-model="allowDiscards" type="checkbox" class="mt-0.5 rounded accent-[#0077e6]" />
              <span>Allow TRIM / Discard passthrough on encrypted SSD pool (LUKS2 --allow-discards)</span>
            </label>
            <p class="pl-6 leading-snug" style="color: var(--puq-text-muted);">
              Enables asynchronous Btrfs TRIM (discard=async) through LUKS2 to sustain SSD write speed and wear-leveling. Note: TRIM reveals which physical flash blocks are unallocated.
            </p>
          </div>
        </div>

        <!-- STEP 3: SELECT DRIVES -->
        <div v-else-if="step === 'drives'" class="space-y-3">
          <div style="color: var(--puq-text-muted);">
            Please select at least <strong class="text-[#0077e6]">{{ selectedMeta.minDrives }}</strong> drive(s) to create a storage pool with <strong>{{ selectedMeta.label }}</strong> ({{ driveClass === 'FLASH' ? 'SSD / NVMe / Flash' : 'HDD' }}).
          </div>

          <div
            v-if="hasMixedFlashSelected"
            class="rounded-xl border p-3 flex items-start gap-2 text-[11px]"
            style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.25);"
          >
            <Info class="h-4 w-4 text-[#0077e6] shrink-0 mt-0.5" />
            <span>Mixing NVMe and SATA/SAS SSDs in a single Flash pool aligns pool throughput to the slower SSD class.</span>
          </div>

          <div class="overflow-x-auto rounded-lg border" style="border-color: var(--puq-border);">
            <table class="w-full text-left text-xs">
              <thead class="puq-table-head text-[11px]">
                <tr>
                  <th class="px-3 py-2 w-8">
                    <input
                      type="checkbox"
                      :checked="allEligibleSelected"
                      :disabled="eligibleDrives.length === 0"
                      class="accent-[#0077e6]"
                      @change="toggleSelectAll"
                    />
                  </th>
                  <th class="px-3 py-2 font-medium">Drive ID</th>
                  <th class="px-3 py-2 font-medium">Model</th>
                  <th class="px-3 py-2 font-medium">Drive type</th>
                  <th class="px-3 py-2 font-medium text-right">Drive Size</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr
                  v-for="d in eligibleDrives"
                  :key="d.name"
                  class="cursor-pointer transition-colors"
                  :style="selectedDisks.includes(d.dev_path) ? { backgroundColor: 'var(--puq-accent-soft)' } : undefined"
                  @click="toggleDisk(d.dev_path)"
                >
                  <td class="px-3 py-2">
                    <input type="checkbox" :checked="selectedDisks.includes(d.dev_path)" class="accent-[#0077e6]" />
                  </td>
                  <td class="px-3 py-2 font-medium">
                    Drive {{ d.bay_number }} <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">({{ d.dev_path }})</span>
                  </td>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">{{ d.model || 'HARDDISK' }}</td>
                  <td class="px-3 py-2">{{ d.bus_type || 'SATA' }} / {{ d.media_type }}</td>
                  <td class="px-3 py-2 text-right font-mono">{{ formatSize(d.size_bytes) }}</td>
                </tr>
                <tr v-if="eligibleDrives.length === 0">
                  <td colspan="5" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">
                    No free {{ driveClass === 'FLASH' ? 'SSD / NVMe' : 'HDD' }} drives available. Go back to switch drive type or check HDD/SSD status.
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-2 pt-1 text-[11px]">
            <div>
              <span v-if="excludedDrives.length > 0" style="color: var(--puq-text-muted);">
                There are
                <button
                  type="button"
                  class="text-[#0077e6] underline font-medium cursor-pointer"
                  @click="showExcluded = !showExcluded"
                >
                  {{ excludedDrives.length }} drive(s)
                </button>
                that do not meet the drive requirements.
              </span>
            </div>
            <div>
              <span style="color: var(--puq-text-muted);">Estimated capacity: </span>
              <strong v-if="planLoading" class="text-[#0077e6]">Calculating...</strong>
              <strong v-else-if="planPreview" class="text-[#0077e6] font-mono">{{ formatSize(planPreview.total_usable_bytes) }}</strong>
              <strong v-else class="font-mono">-</strong>
            </div>
          </div>

          <div
            v-if="showExcluded && excludedDrives.length > 0"
            class="rounded-xl border p-3 space-y-1 text-[11px]"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
          >
            <div class="font-semibold">Excluded Drives</div>
            <div v-for="ex in excludedDrives" :key="ex.disk.name" class="flex justify-between gap-3">
              <span class="font-mono">Drive {{ ex.disk.bay_number }} ({{ ex.disk.dev_path }})</span>
              <span style="color: var(--puq-text-muted);">{{ ex.reason }}</span>
            </div>
          </div>
        </div>

        <!-- STEP 4: ALLOCATE VOLUME CAPACITY -->
        <div v-else-if="step === 'volume'" class="space-y-4">
          <div class="grid grid-cols-1 sm:grid-cols-[180px_1fr] gap-y-2 gap-x-4">
            <div style="color: var(--puq-text-muted);">Storage Pool:</div>
            <div class="font-semibold">{{ poolName }} ({{ selectedMeta.label }})</div>

            <div style="color: var(--puq-text-muted);">Total pool capacity:</div>
            <div class="font-mono">{{ formatSize(planPreview?.total_usable_bytes || 0) }}</div>

            <div style="color: var(--puq-text-muted);">Available volume capacity:</div>
            <div class="font-mono text-[#0077e6] font-semibold">
              {{ formatSize(planPreview?.max_volume_bytes || 0) }} ({{ maxVolumeMiB }} MiB)
            </div>
          </div>

          <label class="flex items-center gap-2 pt-1 cursor-pointer">
            <input v-model="createInitialVol" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span class="font-medium">Create initial encrypted LUKS2 + Btrfs volume now</span>
          </label>

          <div v-if="createInitialVol" class="space-y-3 border-t pt-3" style="border-color: var(--puq-border);">
            <div class="grid grid-cols-1 sm:grid-cols-[180px_1fr] items-center gap-2">
              <label class="font-medium">Volume name:</label>
              <input
                v-model="volName"
                type="text"
                class="w-full rounded-lg border px-3 py-2 focus:border-[#0077e6] focus:outline-none"
                style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);"
              />
            </div>

            <div class="grid grid-cols-1 sm:grid-cols-[180px_1fr] items-center gap-2">
              <label class="font-medium">Modify allocated size (MiB):</label>
              <div class="flex items-center gap-2">
                <input
                  v-model.number="volSizeMiB"
                  type="number"
                  min="1"
                  :max="maxVolumeMiB"
                  class="flex-1 rounded-lg border px-3 py-2 font-mono focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);"
                />
                <button
                  type="button"
                  class="rounded-lg border px-3 py-2 font-medium hover:bg-black/5 cursor-pointer"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                  @click="setMaxVolumeSize"
                >
                  Max
                </button>
              </div>
            </div>

            <div class="flex items-center gap-2 rounded-lg border px-3 py-2 text-[11px]" style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.25);">
              <ShieldCheck class="h-4 w-4 text-emerald-600 shrink-0" />
              <span>File system: <strong>Btrfs</strong> &middot; Encryption: <strong>LUKS2 (Mandatory)</strong></span>
            </div>
          </div>
        </div>

        <!-- STEP 5: CONFIRM SETTINGS -->
        <div v-else class="space-y-4">
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
            <button
              type="button"
              class="w-full flex items-center justify-between px-4 py-2.5 font-semibold text-left cursor-pointer"
              style="background-color: var(--puq-bg-muted);"
              @click="showPoolSummary = !showPoolSummary"
            >
              <span>Storage Pool</span>
              <ChevronUp v-if="showPoolSummary" class="h-4 w-4" />
              <ChevronDown v-else class="h-4 w-4" />
            </button>
            <div v-if="showPoolSummary" class="divide-y px-4 py-1 text-xs" style="border-color: var(--puq-border);">
              <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Name</span><span class="font-medium">{{ poolName }}</span></div>
              <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">RAID type</span><span class="font-medium">{{ selectedMeta.label }}</span></div>
              <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Drive type</span><span>{{ driveClass === 'FLASH' ? 'SSD / NVMe / Flash (SATA, SAS, USB)' : 'HDD (SATA, SAS, USB)' }}</span></div>
              <div v-if="driveClass === 'FLASH'" class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">LUKS2 TRIM / Discard</span><span class="font-medium">{{ allowDiscards ? 'Enabled (discard=async)' : 'Disabled' }}</span></div>
              <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Selected drives</span><span class="font-mono">{{ selectedDisks.join(', ') }}</span></div>
              <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Estimated capacity</span><span class="font-mono text-[#0077e6] font-semibold">{{ formatSize(planPreview?.total_usable_bytes || 0) }}</span></div>
            </div>
          </div>

          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
            <button
              type="button"
              class="w-full flex items-center justify-between px-4 py-2.5 font-semibold text-left cursor-pointer"
              style="background-color: var(--puq-bg-muted);"
              @click="showVolSummary = !showVolSummary"
            >
              <span>Volume</span>
              <ChevronUp v-if="showVolSummary" class="h-4 w-4" />
              <ChevronDown v-else class="h-4 w-4" />
            </button>
            <div v-if="showVolSummary" class="divide-y px-4 py-1 text-xs" style="border-color: var(--puq-border);">
              <template v-if="createInitialVol">
                <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Volume name</span><span class="font-medium">{{ volName }}</span></div>
                <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Allocated capacity</span><span class="font-mono">{{ formatSize(volSizeMiB * 1024 * 1024) }}</span></div>
                <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">File system</span><span>Btrfs</span></div>
                <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Encryption</span><span class="text-emerald-600 font-medium inline-flex items-center gap-1"><CheckCircle2 class="h-3.5 w-3.5" /> LUKS2 (Mandatory)</span></div>
              </template>
              <div v-else class="py-3" style="color: var(--puq-text-muted);">No initial volume will be created (you can create one later).</div>
            </div>
          </div>
        </div>
      </div>

      <!-- Footer -->
      <footer
        class="flex items-center justify-end gap-2.5 border-t px-6 py-3.5 shrink-0"
        style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
      >
        <template v-if="step === 'intro'">
          <button
            type="button"
            class="mx-auto rounded-full bg-[#0077e6] px-7 py-2 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="step = 'property'"
          >
            Start
          </button>
        </template>
        <template v-else-if="step === 'property'">
          <button
            type="button"
            class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="step = 'intro'"
          >
            Back
          </button>
          <button
            type="button"
            class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="enterDrivesStep"
          >
            Next
          </button>
        </template>
        <template v-else-if="step === 'drives'">
          <button
            type="button"
            class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="step = 'property'; stepErr = null"
          >
            Back
          </button>
          <button
            type="button"
            :disabled="planLoading || selectedDisks.length < selectedMeta.minDrives"
            class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-40 cursor-pointer"
            @click="goFromDrivesToVolume"
          >
            Next
          </button>
        </template>
        <template v-else-if="step === 'volume'">
          <button
            type="button"
            class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="step = 'drives'; stepErr = null"
          >
            Back
          </button>
          <button
            type="button"
            class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="goFromVolumeToConfirm"
          >
            Next
          </button>
        </template>
        <template v-else>
          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-full border border-sky-500/40 bg-sky-500/10 px-4 py-1.5 text-xs font-semibold text-sky-400 hover:bg-sky-500/20 cursor-pointer"
            @click="showTopologyPreview = true"
          >
            <Layers class="h-3.5 w-3.5" />
            Preview RAID Layout
          </button>
          <button
            type="button"
            class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="step = 'volume'; stepErr = null"
          >
            Back
          </button>
          <button
            type="button"
            class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="showEraseConfirm = true"
          >
            Apply
          </button>
        </template>
      </footer>

      <!-- Nested Erase Confirmation Dialog -->
      <div
        v-if="showEraseConfirm"
        class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4"
        @click.self="showEraseConfirm = false"
      >
        <div
          class="w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4"
          style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
        >
          <p class="text-xs leading-relaxed">
            All data on the selected drive(s) will be erased. Are you sure you want to continue?
          </p>
          <div class="flex justify-end gap-2.5">
            <button
              type="button"
              class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
              style="border-color: var(--puq-border-strong);"
              @click="showEraseConfirm = false"
            >
              Cancel
            </button>
            <button
              type="button"
              class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer"
              @click="executeCreatePool"
            >
              OK
            </button>
          </div>
        </div>
      </div>

      <PoolTopologyModal
        :open="showTopologyPreview"
        :disks="disks"
        :preview-disks="previewDiskObjects"
        :raid-type="raidType"
        :pool-name="poolName.trim() || `Storage Pool ${existingPoolCount + 1}`"
        @close="showTopologyPreview = false"
      />
    </div>
  </div>
</template>
