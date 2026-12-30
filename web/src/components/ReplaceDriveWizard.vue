<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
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

type Step = 'source' | 'target' | 'confirm'

const step = ref<Step>('source')
const sourceDisk = ref('')
const targetDisk = ref('')
const showExcluded = ref(false)
const showEraseConfirm = ref(false)
const loading = ref(false)
const stepErr = ref<string | null>(null)

const sourceCandidates = computed(() => {
  if (!props.pool) return []
  const set = new Set(props.pool.disks)
  return props.disks.filter((d) => set.has(d.dev_path))
})

const selectedSourceObj = computed(() =>
  sourceCandidates.value.find((d) => d.dev_path === sourceDisk.value) || null,
)

const requiredSliceBytes = computed(() => {
  if (!props.pool) return 0
  return props.pool.layers.reduce((sum, l) => {
    const hasMember = l.partitions.some((p) => p.startsWith(sourceDisk.value))
    return hasMember ? sum + l.slice_bytes : sum
  }, 0)
})

function mediaClass(mediaType: string): 'FLASH' | 'HDD' | '' {
  const mt = (mediaType || '').trim().toUpperCase()
  if (mt === 'NVME' || mt === 'SSD' || mt === 'USB') return 'FLASH'
  if (mt === 'HDD') return 'HDD'
  return ''
}

const eligibleTargets = computed(() => {
  if (!props.pool) return []
  const srcClass = selectedSourceObj.value ? mediaClass(selectedSourceObj.value.media_type) : ''
  const reqBytes = requiredSliceBytes.value
  return props.disks.filter(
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
      (!srcClass || mediaClass(d.media_type) === srcClass) &&
      d.free_data_bytes >= Math.max(256 * 1024 * 1024, reqBytes),
  )
})

const excludedTargets = computed(() => {
  const srcClass = selectedSourceObj.value ? mediaClass(selectedSourceObj.value.media_type) : ''
  const reqBytes = requiredSliceBytes.value
  const out: Array<{ disk: StorageDiskView; reason: string }> = []
  for (const d of props.disks) {
    if (d.dev_path === sourceDisk.value) continue
    if (d.is_boot_usb) continue
    else if (d.read_only) out.push({ disk: d, reason: 'Read-only device' })
    else if (d.usb_mode === 'external') out.push({ disk: d, reason: 'External USB mode (convert to Internal Storage first)' })
    else if (d.status === 'Deactivated') out.push({ disk: d, reason: 'Drive is deactivated' })
    else if (d.status === 'Initializing') out.push({ disk: d, reason: 'Initializing 12 GiB system RAID...' })
    else if (!d.in_system_raid || d.status === 'Not Initialized') out.push({ disk: d, reason: 'Not initialized (initialize 12 GiB system RAID first)' })
    else if (d.status === 'Hot Spare') out.push({ disk: d, reason: d.allocation_role || 'Assigned as Hot Spare' })
    else if (d.pool_id) out.push({ disk: d, reason: d.allocation_role || 'Assigned to pool' })
    else if (srcClass && mediaClass(d.media_type) !== srcClass) out.push({ disk: d, reason: `Media class is ${mediaClass(d.media_type) || d.media_type} (requires ${srcClass})` })
    else if (d.free_data_bytes < reqBytes) out.push({ disk: d, reason: 'Smaller than required RAID slices' })
  }
  return out
})

watch(
  () => props.pool,
  (p) => {
    if (p) {
      step.value = 'source'
      sourceDisk.value = p.disks[0] || ''
      targetDisk.value = ''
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

function goToTarget() {
  stepErr.value = null
  if (!sourceDisk.value) {
    stepErr.value = 'Select the drive you want to replace.'
    return
  }
  if (!targetDisk.value && eligibleTargets.value.length > 0) {
    targetDisk.value = eligibleTargets.value[0].dev_path
  }
  step.value = 'target'
}

function goToConfirm() {
  stepErr.value = null
  if (!targetDisk.value) {
    stepErr.value = 'Select a free replacement drive.'
    return
  }
  step.value = 'confirm'
}

async function submitReplace() {
  if (!props.pool) return
  showEraseConfirm.value = false
  stepErr.value = null
  loading.value = true
  try {
    const res = await fetch(`/api/v1/storage/pools/${props.pool.id}/replace-drive?async=1`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        source_disk: sourceDisk.value,
        target_disk: targetDisk.value,
      }),
    })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    emit('completed', `Replacing ${sourceDisk.value} with ${targetDisk.value} on ${props.pool.name}.`)
  } catch (err) {
    stepErr.value = err instanceof Error ? err.message : 'Failed to start drive replacement'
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
      <WindowLoaderOverlay :loading="loading" label="Initializing replacement drive & starting online sync..." />

      <header class="puq-wizard-header flex items-start justify-between px-6 py-4 shrink-0">
        <div>
          <div class="text-[11px] text-white/85">Replace Drive Wizard &middot; {{ pool.name }}</div>
          <h3 class="text-lg font-semibold leading-tight mt-0.5">
            {{
              step === 'source'
                ? 'Select a drive to remove from the pool'
                : step === 'target'
                  ? 'Select a replacement drive'
                  : 'Confirm drive replacement'
            }}
          </h3>
        </div>
        <button type="button" class="rounded-lg p-1 text-white/85 hover:bg-white/15 hover:text-white cursor-pointer" @click="emit('close')">
          <X class="h-4 w-4" />
        </button>
      </header>

      <div class="flex-1 overflow-y-auto p-6 space-y-4 text-xs">
        <InlineErrorAlert :message="stepErr" />

        <div v-if="step === 'source'" class="space-y-3">
          <p style="color: var(--puq-text-muted);">
            Select the drive in <strong>{{ pool.name }}</strong> to be replaced. Data will be copied directly onto the replacement drive without degrading RAID redundancy, and the replaced drive will automatically become Deactivated.
          </p>
          <div class="overflow-x-auto rounded-lg border" style="border-color: var(--puq-border);">
            <table class="w-full text-left text-xs">
              <thead class="puq-table-head text-[11px]">
                <tr>
                  <th class="px-3 py-2 w-8" />
                  <th class="px-3 py-2 font-medium">Drive ID</th>
                  <th class="px-3 py-2 font-medium">Model</th>
                  <th class="px-3 py-2 font-medium">Status</th>
                  <th class="px-3 py-2 font-medium text-right">Drive Size</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr
                  v-for="d in sourceCandidates"
                  :key="d.name"
                  class="cursor-pointer transition-colors"
                  :style="sourceDisk === d.dev_path ? { backgroundColor: 'var(--puq-accent-soft)' } : undefined"
                  @click="sourceDisk = d.dev_path"
                >
                  <td class="px-3 py-2"><input type="radio" :checked="sourceDisk === d.dev_path" class="accent-[#0077e6]" /></td>
                  <td class="px-3 py-2 font-medium">Drive {{ d.bay_number }} <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">({{ d.dev_path }})</span></td>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">{{ d.model || 'HARDDISK' }}</td>
                  <td class="px-3 py-2 text-emerald-600 font-medium">{{ d.status }}</td>
                  <td class="px-3 py-2 text-right font-mono">{{ formatSize(d.size_bytes) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div v-else-if="step === 'target'" class="space-y-3">
          <p style="color: var(--puq-text-muted);">
            Select a free <strong>{{ selectedSourceObj?.media_type || '' }}</strong> drive with at least <strong class="text-[#0077e6] font-mono">{{ formatSize(requiredSliceBytes) }}</strong> free data space to replace <span class="font-mono">{{ sourceDisk }}</span>.
          </p>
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
                  v-for="d in eligibleTargets"
                  :key="d.name"
                  class="cursor-pointer transition-colors"
                  :style="targetDisk === d.dev_path ? { backgroundColor: 'var(--puq-accent-soft)' } : undefined"
                  @click="targetDisk = d.dev_path"
                >
                  <td class="px-3 py-2"><input type="radio" :checked="targetDisk === d.dev_path" class="accent-[#0077e6]" /></td>
                  <td class="px-3 py-2 font-medium">Drive {{ d.bay_number }} <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">({{ d.dev_path }})</span></td>
                  <td class="px-3 py-2" style="color: var(--puq-text-muted);">{{ d.model || 'HARDDISK' }}</td>
                  <td class="px-3 py-2">{{ d.bus_type || 'SATA' }} / {{ d.media_type }}</td>
                  <td class="px-3 py-2 text-right font-mono">{{ formatSize(d.size_bytes) }}</td>
                </tr>
                <tr v-if="eligibleTargets.length === 0">
                  <td colspan="5" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">
                    No eligible free replacement drives meet size and drive-class requirements.
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="excludedTargets.length > 0" class="text-[11px]" style="color: var(--puq-text-muted);">
            There are
            <button type="button" class="text-[#0077e6] underline font-medium cursor-pointer" @click="showExcluded = !showExcluded">
              {{ excludedTargets.length }} drive(s)
            </button>
            that do not meet the drive requirements.
          </div>

          <div v-if="showExcluded && excludedTargets.length > 0" class="rounded-xl border p-3 space-y-1 text-[11px]" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div v-for="ex in excludedTargets" :key="ex.disk.name" class="flex justify-between gap-3">
              <span class="font-mono">Drive {{ ex.disk.bay_number }} ({{ ex.disk.dev_path }})</span>
              <span style="color: var(--puq-text-muted);">{{ ex.reason }}</span>
            </div>
          </div>
        </div>

        <div v-else class="space-y-3">
          <div class="rounded-xl border divide-y px-4 py-1" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Storage Pool</span><span class="font-semibold">{{ pool.name }}</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Source Drive (will be Deactivated)</span><span class="font-mono">{{ sourceDisk }}</span></div>
            <div class="flex justify-between py-2"><span style="color: var(--puq-text-muted);">Replacement Drive</span><span class="font-mono text-[#0077e6] font-semibold">{{ targetDisk }}</span></div>
          </div>
        </div>
      </div>

      <footer class="flex justify-end gap-2.5 border-t px-6 py-3.5 shrink-0" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);">
        <template v-if="step === 'source'">
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="emit('close')">Cancel</button>
          <button type="button" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="goToTarget">Next</button>
        </template>
        <template v-else-if="step === 'target'">
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="step = 'source'; stepErr = null">Back</button>
          <button type="button" :disabled="!targetDisk" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] disabled:opacity-40 cursor-pointer" @click="goToConfirm">Next</button>
        </template>
        <template v-else>
          <button type="button" class="rounded-full border px-5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="step = 'target'; stepErr = null">Back</button>
          <button type="button" class="rounded-full bg-[#0077e6] px-6 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="showEraseConfirm = true">Apply</button>
        </template>
      </footer>

      <div v-if="showEraseConfirm" class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4" @click.self="showEraseConfirm = false">
        <div class="w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);">
          <p class="text-xs leading-relaxed">All existing data partitions on the replacement drive <span class="font-mono font-semibold">{{ targetDisk }}</span> will be erased. Continue?</p>
          <div class="flex justify-end gap-2.5">
            <button type="button" class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="showEraseConfirm = false">Cancel</button>
            <button type="button" class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer" @click="submitReplace">OK</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
