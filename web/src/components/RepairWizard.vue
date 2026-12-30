<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertTriangle, Info, X } from 'lucide-vue-next'
import type { PoolView, StorageDiskView } from '../desktop/types'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'

const props = defineProps<{
  pool: PoolView | null
  disks: StorageDiskView[]
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'completed', message: string): void
}>()

const step = ref<'drives' | 'confirm'>('drives')
const selectedDisks = ref<string[]>([])
const showExcluded = ref(false)
const showEraseConfirm = ref(false)
const loading = ref(false)
const stepErr = ref<string | null>(null)

function mediaClass(mediaType: string): 'FLASH' | 'HDD' | '' {
  const mt = (mediaType || '').trim().toUpperCase()
  if (mt === 'NVME' || mt === 'SSD' || mt === 'USB') return 'FLASH'
  if (mt === 'HDD') return 'HDD'
  return ''
}

const poolMediaClass = computed(() => {
  if (!props.pool) return ''
  for (const dp of props.pool.disks) {
    const found = props.disks.find((d) => d.dev_path === dp)
    if (found) return mediaClass(found.media_type)
  }
  return ''
})

const maxSelectable = computed(() => Math.max(1, props.pool?.insufficient_drives || 1))
const minRequiredBytes = computed(() => Math.max(256 * 1024 * 1024, props.pool?.min_repair_disk_bytes || 0))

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
      d.free_data_bytes >= minRequiredBytes.value,
  ),
)

const excludedDrives = computed(() => {
  const out: Array<{ disk: StorageDiskView; reason: string }> = []
  for (const d of props.disks) {
    if (d.is_boot_usb) continue
    else if (d.read_only) out.push({ disk: d, reason: 'Read-only device' })
    else if (d.usb_mode === 'external') out.push({ disk: d, reason: 'External USB mode (convert to Internal Storage in HDD/SSD first)' })
    else if (d.status === 'Deactivated') out.push({ disk: d, reason: 'Drive is deactivated (activate in HDD/SSD first)' })
    else if (d.status === 'Initializing') out.push({ disk: d, reason: 'Initializing 12 GiB system RAID...' })
    else if (!d.in_system_raid || d.status === 'Not Initialized') out.push({ disk: d, reason: 'Not initialized (initialize 12 GiB system RAID first)' })
    else if (d.status === 'Hot Spare') out.push({ disk: d, reason: d.allocation_role || 'Assigned as Hot Spare' })
    else if (d.pool_id) out.push({ disk: d, reason: d.allocation_role || 'Assigned to pool' })
    else if (poolMediaClass.value && mediaClass(d.media_type) !== poolMediaClass.value) {
      out.push({ disk: d, reason: `Media class is ${mediaClass(d.media_type) || d.media_type} (pool uses ${poolMediaClass.value})` })
    } else if (d.free_data_bytes < minRequiredBytes.value) {
      out.push({ disk: d, reason: `Smaller than required repair capacity (${formatSize(minRequiredBytes.value)})` })
    }
  }
  return out
})

const hasMixedFlash = computed(() => {
  if (!props.pool || poolMediaClass.value !== 'FLASH') return false
  const types = new Set<string>()
  for (const dp of props.pool.disks) {
    const found = props.disks.find((d) => d.dev_path === dp)
    if (found) types.add(found.media_type.toUpperCase())
  }
  for (const dp of selectedDisks.value) {
    const found = props.disks.find((d) => d.dev_path === dp)
    if (found) types.add(found.media_type.toUpperCase())
  }
  return types.has('NVME') && types.has('SSD')
})

watch(
  () => props.pool,
  (p) => {
    if (p) {
      step.value = 'drives'
      selectedDisks.value = eligibleDrives.value.slice(0, maxSelectable.value).map((d) => d.dev_path)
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
  } else if (selectedDisks.value.length < maxSelectable.value) {
    selectedDisks.value = [...selectedDisks.value, devPath]
  } else {
    selectedDisks.value = [...selectedDisks.value.slice(1), devPath]
  }
}

function goConfirm() {
  stepErr.value = null
  if (selectedDisks.value.length === 0 || selectedDisks.value.length > maxSelectable.value) {
    stepErr.value = `Select between 1 and ${maxSelectable.value} eligible drive(s) to repair ${props.pool?.name || 'pool'}.`
    return
  }
  step.value = 'confirm'
}

async function submitRepair() {
  if (!props.pool) return
  showEraseConfirm.value = false
  stepErr.value = null
  loading.value = true
  try {
    const res = await fetch(`/api/v1/storage/pools/${encodeURIComponent(props.pool.id)}/repair?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ disks: selectedDisks.value }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    emit('completed', `Started repairing ${props.pool.name} with ${selectedDisks.value.join(', ')}.`)
  } catch (err) {
    stepErr.value = err instanceof Error ? err.message : 'Failed to start pool repair'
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
      <WindowLoaderOverlay :loading="loading" label="Initializing replacement drive(s) & starting RAID rebuild..." />

      <header class="puq-wizard-header flex items-start justify-between px-6 py-4 shrink-0">
        <div>
          <div class="text-[11px] text-white/85">Repair Storage Pool &middot; {{ pool.name }}</div>
          <h3 class="text-lg font-semibold leading-tight mt-0.5">
            {{ step === 'drives' ? 'Select drives to repair this storage pool' : 'Confirm settings' }}
          </h3>
        </div>
        <button type="button" class="rounded-lg p-1 text-white/85 hover:bg-white/15 hover:text-white cursor-pointer" @click="emit('close')">
          <X class="h-4 w-4" />
        </button>
      </header>

      <div class="flex-1 overflow-y-auto p-6 space-y-4 text-xs">
        <InlineErrorAlert :message="stepErr" />

        <div v-if="step === 'drives'" class="space-y-3">
          <div class="rounded-xl border border-rose-500/35 bg-rose-500/10 p-3 flex items-start gap-2.5">
            <AlertTriangle class="h-4 w-4 text-rose-500 shrink-0 mt-0.5" />
            <div class="space-y-0.5">
              <div class="font-semibold text-rose-600">Insufficient number of drives: {{ maxSelectable }}</div>
              <div style="color: var(--puq-text-muted);">
                Select up to <strong>{{ maxSelectable }}</strong> healthy drive(s) with at least
                <strong class="font-mono">{{ formatSize(minRequiredBytes) }}</strong> free capacity to restore redundancy.
              </div>
            </div>
          </div>

          <div
            v-if="hasMixedFlash"
            class="rounded-xl border p-3 flex items-start gap-2 text-[11px]"
            style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.25);"
          >
            <Info class="h-4 w-4 text-[#0077e6] shrink-0 mt-0.5" />
            <span>Mixing NVMe and SATA/SAS SSDs in the same pool aligns pool throughput to the slower SSD class.</span>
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
                    No eligible free drives meet size, initialization, and media requirements. Activate/Initialize a drive in HDD/SSD first.
                  </td>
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
        </div>

        <div v-else class="space-y-3">
          <div class="rounded-xl border divide-y px-4 py-1" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Storage Pool</span><span class="font-semibold">{{ pool.name }} ({{ pool.raid_type.toUpperCase() }})</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Selected Repair Drives</span><span class="font-mono text-[#0077e6]">{{ selectedDisks.join(', ') }}</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Rebuild Mode</span><span>Online RAID resync / reconstruction (Pool remains accessible)</span></div>
          </div>
          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Note: Pool health status remains <strong>Degraded</strong> until RAID rebuild reaches 100%.
          </p>
        </div>
      </div>

      <footer class="flex justify-end gap-2.5 border-t px-6 py-3.5 shrink-0" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);">
        <template v-if="step === 'drives'">
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="emit('close')">Cancel</button>
          <button type="button" :disabled="selectedDisks.length === 0" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-40 cursor-pointer" @click="goConfirm">Next</button>
        </template>
        <template v-else>
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="step = 'drives'; stepErr = null">Back</button>
          <button type="button" class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="showEraseConfirm = true">Apply</button>
        </template>
      </footer>

      <div v-if="showEraseConfirm" class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4" @click.self="showEraseConfirm = false">
        <div class="w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
          <p class="text-xs leading-relaxed">All existing data on the selected replacement drive(s) will be erased during repair. Continue?</p>
          <div class="flex justify-end gap-2.5">
            <button type="button" class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="showEraseConfirm = false">Cancel</button>
            <button type="button" class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer" @click="submitRepair">OK</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
