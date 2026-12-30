<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Info, X } from 'lucide-vue-next'
import type { PoolView, StorageDiskView, VolumeView } from '../desktop/types'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'

const props = defineProps<{
  pool: PoolView | null
  disks: StorageDiskView[]
  poolVolumes: VolumeView[]
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'completed', message: string): void
}>()

type Step = 'type' | 'drives' | 'confirm'

const step = ref<Step>('type')
const targetRAID = ref('')
const selectedDisks = ref<string[]>([])
const autoExpandVolume = ref(true)
const showExcluded = ref(false)
const showEraseConfirm = ref(false)
const loading = ref(false)
const stepErr = ref<string | null>(null)

const RAID_LABELS: Record<string, { title: string; desc: string }> = {
  raid1: { title: 'RAID 1 (Mirror)', desc: 'Converts single-disk Basic pool into a 2+ drive mirrored pool with 1-drive fault tolerance.' },
  raid5: { title: 'RAID 5 (Single Parity)', desc: 'Expands mirror into distributed single parity across 3+ drives, unlocking extra usable capacity.' },
  raid6: { title: 'RAID 6 (Dual Parity)', desc: 'Upgrades single parity to dual parity across 4+ drives, tolerating 2 simultaneous drive failures.' },
  'puq-hr2': { title: 'PUQ-HR2 (Hybrid RAID - 2-Drive Tolerance)', desc: 'Upgrades 1-drive redundancy PUQ-HR1 into 2-drive redundancy PUQ-HR2 across 4+ total drives.' },
}

function mediaClass(mediaType: string): 'FLASH' | 'HDD' | '' {
  const mt = (mediaType || '').trim().toUpperCase()
  if (mt === 'NVME' || mt === 'SSD' || mt === 'USB') return 'FLASH'
  if (mt === 'HDD') return 'HDD'
  return ''
}

const allowedTargets = computed(() => props.pool?.allowed_raid_targets || [])
const poolMediaClass = computed(() => {
  if (!props.pool) return ''
  const firstMember = props.disks.find((d) => props.pool?.disks.includes(d.dev_path))
  return mediaClass(firstMember?.media_type || '')
})
const minSliceBytes = computed(() => {
  if (!props.pool || props.pool.layers.length === 0) return 256 * 1024 * 1024
  return props.pool.layers[0].slice_bytes
})
const minTotalDrivesNeeded = computed(() => {
  switch (targetRAID.value) {
    case 'raid1': return 2
    case 'raid5': return 3
    case 'raid6':
    case 'puq-hr2': return 4
    default: return 2
  }
})
const minAdditionalNeeded = computed(() => {
  const cur = props.pool?.disks.length || 0
  return Math.max(1, minTotalDrivesNeeded.value - cur)
})

const eligibleDrives = computed(() =>
  props.disks.filter(
    (d) =>
      !d.is_boot_usb &&
      !d.read_only &&
      !d.pool_id &&
      d.usb_mode !== 'external' &&
      d.in_system_raid &&
      d.status !== 'Hot Spare' &&
      d.status !== 'Deactivated' &&
      d.status !== 'Not Initialized' &&
      d.status !== 'Initializing' &&
      (!poolMediaClass.value || mediaClass(d.media_type) === poolMediaClass.value) &&
      d.free_data_bytes >= minSliceBytes.value,
  ),
)

const excludedDrives = computed(() => {
  const out: Array<{ disk: StorageDiskView; reason: string }> = []
  for (const d of props.disks) {
    if (d.is_boot_usb) continue
    else if (d.usb_mode === 'external') out.push({ disk: d, reason: 'External USB device' })
    else if (d.read_only) out.push({ disk: d, reason: 'Read-only device' })
    else if (d.status === 'Deactivated') out.push({ disk: d, reason: 'Drive is deactivated' })
    else if (d.status === 'Initializing') out.push({ disk: d, reason: 'Initializing 12 GiB system RAID...' })
    else if (!d.in_system_raid || d.status === 'Not Initialized') out.push({ disk: d, reason: 'Not initialized (initialize 12 GiB system RAID first)' })
    else if (d.status === 'Hot Spare') out.push({ disk: d, reason: d.allocation_role || 'Assigned as Hot Spare' })
    else if (d.pool_id) out.push({ disk: d, reason: d.allocation_role || 'Assigned to pool' })
    else if (poolMediaClass.value && mediaClass(d.media_type) !== poolMediaClass.value) out.push({ disk: d, reason: `Drive class is ${mediaClass(d.media_type) || d.media_type} (pool uses ${poolMediaClass.value})` })
    else if (d.free_data_bytes < minSliceBytes.value) out.push({ disk: d, reason: `Smaller than existing RAID slice (${formatSize(minSliceBytes.value)})` })
  }
  return out
})

watch(
  () => props.pool,
  (p) => {
    if (p) {
      step.value = 'type'
      targetRAID.value = p.allowed_raid_targets?.[0] || ''
      selectedDisks.value = []
      autoExpandVolume.value = props.poolVolumes.length === 1
      showExcluded.value = false
      showEraseConfirm.value = false
      loading.value = false
      stepErr.value = null
    }
  },
  { immediate: true },
)

function formatSize(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const gib = 1024 * 1024 * 1024
  if (bytes >= gib) return `${(bytes / gib).toFixed(1)} GiB`
  return `${Math.round(bytes / (1024 * 1024))} MiB`
}

function toggleDisk(devPath: string) {
  if (selectedDisks.value.includes(devPath)) {
    selectedDisks.value = selectedDisks.value.filter((p) => p !== devPath)
  } else {
    selectedDisks.value = [...selectedDisks.value, devPath]
  }
}

function goFromTypeToDrives() {
  stepErr.value = null
  if (!targetRAID.value) {
    stepErr.value = 'No supported target RAID conversion is available for this pool.'
    return
  }
  if (selectedDisks.value.length === 0 && eligibleDrives.value.length > 0) {
    selectedDisks.value = eligibleDrives.value.slice(0, minAdditionalNeeded.value).map((d) => d.dev_path)
  }
  step.value = 'drives'
}

function goFromDrivesToConfirm() {
  stepErr.value = null
  const totalAfter = (props.pool?.disks.length || 0) + selectedDisks.value.length
  if (selectedDisks.value.length < 1 || totalAfter < minTotalDrivesNeeded.value) {
    stepErr.value = `Select at least ${minAdditionalNeeded.value} additional ${poolMediaClass.value || ''} drive(s) to reach ${minTotalDrivesNeeded.value} total drives.`
    return
  }
  step.value = 'confirm'
}

async function submitChangeRAID() {
  if (!props.pool) return
  showEraseConfirm.value = false
  stepErr.value = null
  loading.value = true
  try {
    const res = await fetch(`/api/v1/storage/pools/${props.pool.id}/change-raid?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        target_raid: targetRAID.value,
        add_disks: selectedDisks.value,
        auto_expand_volume: autoExpandVolume.value,
      }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    emit('completed', `Converting ${props.pool.name} to ${targetRAID.value.toUpperCase()} in the background.`)
  } catch (err) {
    stepErr.value = err instanceof Error ? err.message : 'Failed to change RAID type'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div
    v-if="pool"
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4"
    @click.self="!loading && !showEraseConfirm && emit('close')"
  >
    <div
      class="relative w-full max-w-2xl max-h-[88vh] flex flex-col rounded-2xl border shadow-2xl overflow-hidden"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <WindowLoaderOverlay :loading="loading" label="Starting online RAID conversion..." />

      <header class="puq-wizard-header flex items-start justify-between px-6 py-4 shrink-0">
        <div>
          <div class="text-[11px] text-white/85">Change RAID Type &middot; {{ pool.name }}</div>
          <h3 class="text-lg font-semibold leading-tight mt-0.5">
            {{
              step === 'type'
                ? 'Select target RAID type'
                : step === 'drives'
                  ? 'Select additional drives'
                  : 'Confirm RAID conversion'
            }}
          </h3>
        </div>
        <button type="button" class="rounded-lg p-1 text-white/85 hover:bg-white/15 hover:text-white cursor-pointer" @click="emit('close')">
          <X class="h-4 w-4" />
        </button>
      </header>

      <div class="flex-1 overflow-y-auto p-6 space-y-4 text-xs">
        <InlineErrorAlert :message="stepErr" />

        <div v-if="step === 'type'" class="space-y-3">
          <div class="rounded-xl border p-3.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            Current RAID type: <strong class="font-mono text-[#0077e6]">{{ pool.raid_type.toUpperCase() }}</strong> ({{ pool.disks.length }} drives)
          </div>

          <div class="space-y-2">
            <label
              v-for="opt in allowedTargets"
              :key="opt"
              class="flex items-start gap-3 rounded-xl border p-3.5 cursor-pointer transition-colors"
              :style="targetRAID === opt ? { backgroundColor: 'var(--puq-accent-soft)', borderColor: '#0077e6' } : { borderColor: 'var(--puq-border)' }"
            >
              <input v-model="targetRAID" :value="opt" type="radio" class="mt-0.5 accent-[#0077e6]" />
              <div class="space-y-0.5">
                <div class="font-semibold">{{ RAID_LABELS[opt]?.title || opt.toUpperCase() }}</div>
                <div style="color: var(--puq-text-muted);">{{ RAID_LABELS[opt]?.desc }}</div>
              </div>
            </label>
          </div>
        </div>

        <div v-else-if="step === 'drives'" class="space-y-3">
          <div class="flex items-center gap-2 rounded-xl border p-3 text-[11px]" style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.25);">
            <Info class="h-4 w-4 text-[#0077e6] shrink-0" />
            <span>Select at least <strong>{{ minAdditionalNeeded }}</strong> additional {{ poolMediaClass }} drive(s) (&ge; {{ formatSize(minSliceBytes) }}) to convert to <strong>{{ RAID_LABELS[targetRAID]?.title || targetRAID.toUpperCase() }}</strong>.</span>
          </div>

          <div class="overflow-x-auto rounded-lg border" style="border-color: var(--puq-border);">
            <table class="w-full text-left text-xs">
              <thead class="puq-table-head text-[11px]">
                <tr>
                  <th class="px-3 py-2 w-8" />
                  <th class="px-3 py-2 font-medium">Drive ID</th>
                  <th class="px-3 py-2 font-medium">Model</th>
                  <th class="px-3 py-2 font-medium">Type</th>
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
                  <td class="px-3 py-2"><input type="checkbox" :checked="selectedDisks.includes(d.dev_path)" class="accent-[#0077e6]" /></td>
                  <td class="px-3 py-2 font-medium">Drive {{ d.bay_number }} <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">({{ d.dev_path }})</span></td>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">{{ d.model || 'HARDDISK' }}</td>
                  <td class="px-3 py-2">{{ d.bus_type || 'SATA' }} / {{ d.media_type }}</td>
                  <td class="px-3 py-2 text-right font-mono">{{ formatSize(d.size_bytes) }}</td>
                </tr>
                <tr v-if="eligibleDrives.length === 0">
                  <td colspan="5" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">No eligible additional drives available.</td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="excludedDrives.length > 0" class="text-[11px]" style="color: var(--puq-text-muted);">
            There are
            <button type="button" class="text-[#0077e6] underline font-medium cursor-pointer" @click="showExcluded = !showExcluded">
              {{ excludedDrives.length }} drive(s)
            </button>
            that do not meet the drive requirements.
          </div>

          <div v-if="showExcluded && excludedDrives.length > 0" class="rounded-xl border p-3 space-y-1 text-[11px]" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div v-for="ex in excludedDrives" :key="ex.disk.name" class="flex justify-between gap-3">
              <span class="font-mono">Drive {{ ex.disk.bay_number }} ({{ ex.disk.dev_path }})</span>
              <span style="color: var(--puq-text-muted);">{{ ex.reason }}</span>
            </div>
          </div>

          <label v-if="poolVolumes.length === 1" class="flex items-center gap-2 pt-1 cursor-pointer">
            <input v-model="autoExpandVolume" type="checkbox" class="accent-[#0077e6]" />
            <span>Automatically expand <strong>{{ poolVolumes[0].name }}</strong> to maximum capacity after reshape</span>
          </label>
        </div>

        <div v-else class="space-y-3">
          <div class="rounded-xl border divide-y px-4 py-1" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Storage Pool</span><span class="font-semibold">{{ pool.name }}</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">RAID Conversion</span><span class="font-mono font-semibold text-[#0077e6]">{{ pool.raid_type.toUpperCase() }} &rarr; {{ targetRAID.toUpperCase() }}</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Additional Drives</span><span class="font-mono">{{ selectedDisks.join(', ') }}</span></div>
            <div v-if="poolVolumes.length === 1" class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Auto-expand {{ poolVolumes[0].name }}</span><span>{{ autoExpandVolume ? 'Yes (128 MiB DRBD reserve kept)' : 'No' }}</span></div>
          </div>
        </div>
      </div>

      <footer class="flex justify-end gap-2.5 border-t px-6 py-3.5 shrink-0" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);">
        <template v-if="step === 'type'">
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="emit('close')">Cancel</button>
          <button type="button" :disabled="!targetRAID" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-40 cursor-pointer" @click="goFromTypeToDrives">Next</button>
        </template>
        <template v-else-if="step === 'drives'">
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="step = 'type'; stepErr = null">Back</button>
          <button type="button" :disabled="selectedDisks.length === 0" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-40 cursor-pointer" @click="goFromDrivesToConfirm">Next</button>
        </template>
        <template v-else>
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="step = 'drives'; stepErr = null">Back</button>
          <button type="button" class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="showEraseConfirm = true">Apply</button>
        </template>
      </footer>

      <div v-if="showEraseConfirm" class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4" @click.self="showEraseConfirm = false">
        <div class="w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
          <p class="text-xs leading-relaxed">All existing data on the newly added drive(s) will be erased. Pool data will remain online during RAID conversion. Continue?</p>
          <div class="flex justify-end gap-2.5">
            <button type="button" class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="showEraseConfirm = false">Cancel</button>
            <button type="button" class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer" @click="submitChangeRAID">OK</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
