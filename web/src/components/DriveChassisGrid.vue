<script setup lang="ts">
import { computed } from 'vue'
import type { HotSpareView, PoolView, SSDCacheStatus, StorageDiskView } from '../desktop/types'

const props = defineProps<{
  hostname: string
  drives: StorageDiskView[]
  pools: PoolView[]
  caches: SSDCacheStatus[]
  hotSpares: HotSpareView[]
  showOverlays: boolean
}>()

const emit = defineEmits<{
  (e: 'select-drive', drive: StorageDiskView): void
  (e: 'update:showOverlays', value: boolean): void
}>()

interface ResolvedBay {
  disk: StorageDiskView
  idLabel: string
  sizeLabel: string
  typeBusLabel: string
  modelLabel: string
  stateText: string
  roleText: string
  ledClass: string
  ledLabel: string
  statusPillClass: string
  ariaSummary: string
}

const ACTIVE_POOL_STATES = new Set(['repairing', 'rebuilding', 'scrubbing', 'defragmenting', 'expanding', 'syncing', 'resyncing'])
const ACTIVE_CACHE_STATES = new Set(['repairing', 'rebuilding', 'creating', 'removing'])
const ALERT_CACHE_STATES = new Set(['degraded', 'critical', 'offline', 'missing'])

function isFlash(d: StorageDiskView): boolean {
  const mt = (d.media_type || '').toUpperCase()
  return mt === 'SSD' || mt === 'NVME' || mt === 'FLASH' || (d.bus_type || '').toUpperCase() === 'NVME'
}

function formatSize(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const gib = 1024 * 1024 * 1024
  const tib = gib * 1024
  if (bytes >= tib) return `${(bytes / tib).toFixed(1)} TiB`
  if (bytes >= gib) return `${(bytes / gib).toFixed(1)} GiB`
  return `${Math.round(bytes / (1024 * 1024))} MiB`
}

function findPoolForDisk(d: StorageDiskView): PoolView | undefined {
  if (d.pool_id) {
    const byId = props.pools.find((p) => p.id === d.pool_id)
    if (byId) return byId
  }
  return props.pools.find((p) => (p.disks || []).includes(d.dev_path))
}

function findCacheForDisk(d: StorageDiskView): SSDCacheStatus | undefined {
  return props.caches.find((c) => (c.disks || []).includes(d.dev_path))
}

function findHotSpareForDisk(d: StorageDiskView): HotSpareView | undefined {
  return props.hotSpares.find(
    (hs) => hs.disk_dev === d.dev_path || (Boolean(d.disk_uuid) && hs.disk_id === d.disk_uuid),
  )
}

function capitalizeState(raw: string): string {
  if (!raw) return 'Active'
  return raw.charAt(0).toUpperCase() + raw.slice(1)
}

function resolveBay(d: StorageDiskView): ResolvedBay {
  const idLabel = d.bay_number ? `Drive ${d.bay_number} (${d.name})` : d.name
  const sizeLabel = formatSize(d.size_bytes)
  const media = (d.media_type || 'Disk').toUpperCase()
  const bus = (d.bus_type || '').trim()
  const typeBusLabel = bus && bus.toUpperCase() !== media ? `${media} · ${bus}` : media
  const modelLabel = [d.vendor, d.model].map((v) => (v || '').trim()).filter(Boolean).join(' ') || d.dev_path

  const pool = findPoolForDisk(d)
  const cache = findCacheForDisk(d)
  const hotSpare = findHotSpareForDisk(d)

  const poolStateLower = (pool?.state || '').toLowerCase()
  const poolHealthLower = (pool?.health_status || '').toLowerCase()
  const cacheStateLower = (cache?.state || '').toLowerCase()
  const isBusyOp =
    d.status === 'Initializing' ||
    ACTIVE_POOL_STATES.has(poolStateLower) ||
    Boolean(pool?.active_job?.busy) ||
    ACTIVE_CACHE_STATES.has(cacheStateLower) ||
    Boolean(cache?.active_job?.busy)

  let ledClass = 'led-hdd'
  let ledLabel = 'Green steady'
  let stateText = d.status || 'Initialized'
  let roleText = d.allocation_role || 'Available'
  let statusPillClass = 'status-healthy'

  if (d.is_boot_usb) {
    ledClass = 'led-boot'
    ledLabel = 'Ice-blue steady'
    stateText = 'Boot USB (RO)'
    roleText = 'System Boot Medium'
    statusPillClass = 'status-boot'
  } else if (isBusyOp) {
    ledClass = 'led-active'
    ledLabel = 'Blue fast pulse'
    if (d.status === 'Initializing') {
      stateText = 'Initializing'
    } else if (pool?.active_job?.label) {
      stateText = pool.active_job.label
    } else if (ACTIVE_POOL_STATES.has(poolStateLower)) {
      stateText = capitalizeState(poolStateLower)
    } else if (cache?.active_job?.label) {
      stateText = cache.active_job.label
    } else {
      stateText = capitalizeState(cacheStateLower || 'Syncing')
    }
    roleText = pool?.name || (cache ? 'SSD Cache' : 'System RAID')
    statusPillClass = 'status-active'
  } else if (
    d.status === 'Deactivated' ||
    poolHealthLower === 'degraded' ||
    poolHealthLower === 'crashed' ||
    ALERT_CACHE_STATES.has(cacheStateLower)
  ) {
    ledClass = 'led-alert'
    ledLabel = 'Red alert blink'
    stateText = d.status === 'Deactivated' ? 'Deactivated' : 'Degraded'
    roleText = pool?.name || (cache ? 'SSD Cache' : d.allocation_role || 'Needs attention')
    statusPillClass = 'status-alert'
  } else if (d.status === 'Not Initialized') {
    ledClass = 'led-warn'
    ledLabel = 'Amber warning blink'
    stateText = 'Not Initialized'
    roleText = 'Unallocated'
    statusPillClass = 'status-warn'
  } else if (d.status === 'Hot Spare' || hotSpare) {
    ledClass = 'led-hotspare'
    ledLabel = 'Amber slow blink'
    stateText = 'Hot Spare'
    if (hotSpare?.cache_labels?.length && hotSpare?.pool_names?.length) {
      roleText = `Spare (${hotSpare.pool_names.length} pools, ${hotSpare.cache_labels.length} cache)`
    } else if (hotSpare?.cache_labels?.length) {
      roleText = `Hot Spare (${hotSpare.cache_labels[0]})`
    } else if (hotSpare?.pool_names?.length) {
      roleText = `Hot Spare (${hotSpare.pool_names[0]})`
    } else {
      roleText = 'Hot Spare (Global)'
    }
    statusPillClass = 'status-hotspare'
  } else if (d.status === 'SSD Cache' || cache) {
    ledClass = 'led-cache'
    ledLabel = 'Violet/Cyan pulse'
    stateText = 'SSD Cache'
    roleText = cache ? `${cache.mode === 'readwrite' ? 'RW' : 'RO'} Cache (${cache.raid_type || 'cache'})` : 'SSD Cache'
    statusPillClass = 'status-cache'
  } else if (isFlash(d)) {
    ledClass = 'led-flash'
    ledLabel = 'Teal soft breathing'
    stateText = pool ? 'Healthy' : d.status || 'Initialized'
    roleText = pool?.name || 'Available Flash'
    statusPillClass = 'status-flash'
  } else {
    ledClass = 'led-hdd'
    ledLabel = 'Green steady'
    stateText = pool ? 'Healthy' : d.status || 'Initialized'
    roleText = pool?.name || 'Available'
    statusPillClass = 'status-healthy'
  }

  const ariaSummary = `${idLabel} · ${modelLabel} · ${typeBusLabel} · ${sizeLabel} · Status: ${stateText} · Role: ${roleText} · LED: ${ledLabel}`
  return {
    disk: d,
    idLabel,
    sizeLabel,
    typeBusLabel,
    modelLabel,
    stateText,
    roleText,
    ledClass,
    ledLabel,
    statusPillClass,
    ariaSummary,
  }
}

const resolvedBays = computed(() => props.drives.map(resolveBay))

const emptySlotCount = computed(() => {
  const n = props.drives.length
  if (n === 0) return 4
  return (4 - (n % 4)) % 4
})

const totalRows = computed(() => Math.max(1, Math.ceil((props.drives.length + emptySlotCount.value) / 4)))
</script>

<template>
  <div class="rounded-2xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2.5">
        <h3 class="text-sm font-semibold text-slate-200">Drive Information</h3>
        <span class="rounded-full border border-slate-700 bg-slate-950/80 px-2 py-0.5 text-[11px] font-mono text-slate-400">
          {{ drives.length }} bays &middot; {{ totalRows }} {{ totalRows === 1 ? 'row' : 'rows' }}
        </span>
      </div>
      <label class="flex items-center gap-2 text-xs text-slate-300 cursor-pointer select-none">
        <input
          :checked="showOverlays"
          type="checkbox"
          class="accent-sky-500"
          @change="emit('update:showOverlays', !showOverlays)"
        />
        <span>Show role &amp; pool bindings</span>
      </label>
    </div>

    <!-- Server Chassis Backplane Frame -->
    <div class="drive-chassis-frame rounded-xl border border-slate-800 bg-slate-950/90 p-3 sm:p-4 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2 px-1">
        <span class="text-[11px] font-mono font-semibold text-slate-300">{{ hostname || 'PUQ-NAS' }}</span>
        <span class="text-[10px] font-mono uppercase tracking-wider text-slate-500">4-Bay Horizontal Enclosure</span>
      </div>

      <div class="drive-chassis-shell rounded-xl border-2 border-slate-700 bg-slate-900/95 p-2.5 shadow-inner">
        <div class="drive-chassis-grid">
          <button
            v-for="bay in resolvedBays"
            :key="bay.disk.name"
            type="button"
            class="drive-bay-sled group"
            :class="[bay.statusPillClass]"
            :title="bay.ariaSummary"
            :aria-label="bay.ariaSummary"
            @click="emit('select-drive', bay.disk)"
          >
            <!-- Left Sled Latch + Round LED -->
            <div class="drive-bay-latch" aria-hidden="true">
              <span class="drive-sled-vent" />
              <span class="drive-led" :class="bay.ledClass" />
              <span class="drive-sled-vent" />
            </div>

            <!-- Horizontal Sled Body -->
            <div class="drive-bay-body">
              <div class="drive-bay-row1">
                <span class="drive-bay-id">{{ bay.idLabel }}</span>
                <span class="drive-bay-size">{{ bay.sizeLabel }}</span>
              </div>

              <div class="drive-bay-row2">
                <span class="drive-bay-bus">{{ bay.typeBusLabel }}</span>
                <span class="drive-bay-model">{{ bay.modelLabel }}</span>
              </div>

              <div class="drive-bay-row3">
                <span class="drive-bay-state" :class="bay.statusPillClass">{{ bay.stateText }}</span>
                <span v-if="showOverlays" class="drive-bay-role">{{ bay.roleText }}</span>
              </div>
            </div>
          </button>

          <!-- Muted Filler Bays to Preserve 4-Bay Rack Geometry -->
          <div
            v-for="idx in emptySlotCount"
            :key="`empty-${idx}`"
            class="drive-bay-empty"
            aria-hidden="true"
            title="Empty drive bay"
          >
            <div class="drive-bay-latch drive-bay-latch-empty">
              <span class="drive-led led-empty" />
            </div>
            <div class="drive-bay-body">
              <div class="drive-bay-row1">
                <span class="text-[11px] font-mono text-slate-500">Empty Bay</span>
              </div>
              <div class="text-[10px] text-slate-500">Unpopulated</div>
            </div>
          </div>
        </div>
      </div>

      <!-- LED & Bay Legend -->
      <div class="flex flex-wrap items-center gap-x-5 gap-y-2 pt-1 text-[11px] text-slate-300">
        <div class="flex items-center gap-2"><span class="drive-led led-hdd" /> HDD Healthy</div>
        <div class="flex items-center gap-2"><span class="drive-led led-flash" /> SSD / NVMe</div>
        <div class="flex items-center gap-2"><span class="drive-led led-cache" /> SSD Cache</div>
        <div class="flex items-center gap-2"><span class="drive-led led-hotspare" /> Hot Spare</div>
        <div class="flex items-center gap-2"><span class="drive-led led-active" /> Active Operation</div>
        <div class="flex items-center gap-2"><span class="drive-led led-warn" /> Not Initialized</div>
        <div class="flex items-center gap-2"><span class="drive-led led-alert" /> Degraded / Deactivated</div>
        <div class="flex items-center gap-2"><span class="drive-led led-empty" /> Empty Bay</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.drive-chassis-frame {
  container-type: inline-size;
  container-name: drive-chassis;
}

.drive-chassis-grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 0.55rem;
}

.drive-bay-sled,
.drive-bay-empty {
  display: flex;
  align-items: stretch;
  gap: 0.55rem;
  min-width: 0;
  min-height: 60px;
  border-radius: 0.55rem;
  border: 1px solid var(--puq-border-strong, #334155);
  background: var(--puq-bg-card, rgba(15, 23, 42, 0.92));
  color: var(--puq-text, #f1f5f9);
  padding: 0.5rem 0.65rem 0.5rem 0.45rem;
  text-align: left;
  transition: border-color 0.15s ease, transform 0.15s ease, background-color 0.15s ease;
}

.drive-bay-sled {
  cursor: pointer;
}

.drive-bay-sled:hover {
  border-color: var(--puq-accent, #0ea5e9);
  transform: translateY(-1px);
}

.drive-bay-sled:focus-visible {
  outline: 2px solid var(--puq-accent, #0ea5e9);
  outline-offset: 2px;
}

.drive-bay-empty {
  display: none;
  opacity: 0.55;
  border-style: dashed;
  cursor: default;
}

.drive-bay-latch {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: space-between;
  width: 22px;
  flex-shrink: 0;
  border-radius: 0.35rem;
  border: 1px solid var(--puq-border, #1e293b);
  background: var(--puq-bg-muted, #1e293b);
  padding: 5px 3px;
}

.drive-bay-latch-empty {
  justify-content: center;
}

.drive-sled-vent {
  width: 10px;
  height: 2px;
  border-radius: 999px;
  background: var(--puq-border-strong, #475569);
  opacity: 0.65;
}

.drive-bay-body {
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 0.2rem;
  min-width: 0;
  flex: 1;
}

.drive-bay-row1,
.drive-bay-row2,
.drive-bay-row3 {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.4rem;
  min-width: 0;
}

.drive-bay-id {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 0.75rem;
  font-weight: 700;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.drive-bay-size {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 0.7rem;
  font-weight: 600;
  color: var(--puq-text-muted, #94a3b8);
  white-space: nowrap;
  flex-shrink: 0;
}

.drive-bay-bus {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 0.625rem;
  font-weight: 600;
  text-transform: uppercase;
  color: var(--puq-text-muted, #94a3b8);
  white-space: nowrap;
  flex-shrink: 0;
}

.drive-bay-model {
  font-size: 0.65rem;
  color: var(--puq-text-subtle, #64748b);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.drive-bay-state {
  border-radius: 0.25rem;
  padding: 1px 6px;
  font-size: 0.625rem;
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
}

.drive-bay-role {
  font-size: 0.65rem;
  color: var(--puq-text-muted, #94a3b8);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* Status tint accents */
.drive-bay-sled.status-alert {
  border-color: rgba(244, 63, 94, 0.55);
}
.drive-bay-sled.status-active {
  border-color: rgba(14, 165, 233, 0.65);
}
.drive-bay-state.status-healthy {
  background: rgba(16, 185, 129, 0.16);
  color: #34d399;
}
.drive-bay-state.status-flash {
  background: rgba(20, 184, 166, 0.16);
  color: #2dd4bf;
}
.drive-bay-state.status-cache {
  background: rgba(139, 92, 246, 0.18);
  color: #c4b5fd;
}
.drive-bay-state.status-hotspare,
.drive-bay-state.status-warn {
  background: rgba(245, 158, 11, 0.18);
  color: #fbbf24;
}
.drive-bay-state.status-active {
  background: rgba(14, 165, 233, 0.2);
  color: #38bdf8;
}
.drive-bay-state.status-alert {
  background: rgba(244, 63, 94, 0.2);
  color: #fda4af;
}
.drive-bay-state.status-boot {
  background: rgba(148, 163, 184, 0.2);
  color: #cbd5e1;
}

:global([data-theme="light"]) .drive-bay-state.status-healthy {
  background: #dcfce7;
  color: #15803d;
}
:global([data-theme="light"]) .drive-bay-state.status-flash {
  background: #ccfbf1;
  color: #0f766e;
}
:global([data-theme="light"]) .drive-bay-state.status-cache {
  background: #ede9fe;
  color: #6d28d9;
}
:global([data-theme="light"]) .drive-bay-state.status-hotspare,
:global([data-theme="light"]) .drive-bay-state.status-warn {
  background: #fef3c7;
  color: #b45309;
}
:global([data-theme="light"]) .drive-bay-state.status-active {
  background: #e0f2fe;
  color: #0369a1;
}
:global([data-theme="light"]) .drive-bay-state.status-alert {
  background: #fee2e2;
  color: #b91c1c;
}

/* Round LED indicators */
.drive-led {
  display: inline-block;
  width: 10px;
  height: 10px;
  border-radius: 9999px;
  flex-shrink: 0;
}

.led-hdd {
  background-color: #22c55e;
  box-shadow: 0 0 0 2px rgba(34, 197, 94, 0.22), 0 0 7px rgba(34, 197, 94, 0.75);
}

.led-flash {
  background-color: #14b8a6;
  box-shadow: 0 0 0 2px rgba(20, 184, 166, 0.22), 0 0 8px rgba(45, 212, 191, 0.8);
  animation: puqLedBreathe 2.6s ease-in-out infinite;
}

.led-cache {
  background-color: #a855f7;
  box-shadow: 0 0 0 2px rgba(168, 85, 247, 0.25), 0 0 8px rgba(56, 189, 248, 0.85);
  animation: puqLedCachePulse 1.9s ease-in-out infinite;
}

.led-hotspare {
  background-color: #f59e0b;
  box-shadow: 0 0 0 2px rgba(245, 158, 11, 0.22), 0 0 7px rgba(245, 158, 11, 0.75);
  animation: puqLedSlowBlink 2.4s ease-in-out infinite;
}

.led-active {
  background-color: #38bdf8;
  box-shadow: 0 0 0 2px rgba(56, 189, 248, 0.28), 0 0 9px rgba(14, 165, 233, 0.95);
  animation: puqLedFastPulse 0.85s ease-in-out infinite;
}

.led-warn {
  background-color: #f59e0b;
  box-shadow: 0 0 0 2px rgba(245, 158, 11, 0.22), 0 0 7px rgba(245, 158, 11, 0.8);
  animation: puqLedWarnBlink 1.5s steps(2, start) infinite;
}

.led-alert {
  background-color: #ef4444;
  box-shadow: 0 0 0 2px rgba(239, 68, 68, 0.28), 0 0 9px rgba(239, 68, 68, 0.9);
  animation: puqLedAlertBlink 1.1s ease-in-out infinite;
}

.led-boot {
  background-color: #e0f2fe;
  box-shadow: 0 0 0 2px rgba(186, 230, 253, 0.3), 0 0 7px rgba(125, 211, 252, 0.8);
}

.led-empty {
  background-color: #475569;
  opacity: 0.55;
}

@keyframes puqLedBreathe {
  0%, 100% {
    opacity: 1;
    transform: scale(1);
  }
  50% {
    opacity: 0.65;
    transform: scale(0.92);
  }
}

@keyframes puqLedCachePulse {
  0%, 100% {
    background-color: #a855f7;
    box-shadow: 0 0 0 2px rgba(168, 85, 247, 0.25), 0 0 8px rgba(168, 85, 247, 0.85);
  }
  50% {
    background-color: #2dd4bf;
    box-shadow: 0 0 0 3px rgba(45, 212, 191, 0.3), 0 0 9px rgba(45, 212, 191, 0.9);
  }
}

@keyframes puqLedSlowBlink {
  0%, 100% {
    opacity: 1;
  }
  50% {
    opacity: 0.35;
  }
}

@keyframes puqLedFastPulse {
  0%, 100% {
    opacity: 1;
    transform: scale(1.06);
  }
  50% {
    opacity: 0.3;
    transform: scale(0.88);
  }
}

@keyframes puqLedWarnBlink {
  0%, 100% {
    opacity: 1;
  }
  50% {
    opacity: 0.35;
  }
}

@keyframes puqLedAlertBlink {
  0%, 100% {
    opacity: 1;
  }
  50% {
    opacity: 0.28;
  }
}

/* Narrow / Tablet 4-in-row compressed mode before collapsing to 1 column */
@container drive-chassis (min-width: 460px) {
  .drive-chassis-grid {
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 0.4rem;
  }

  .drive-bay-empty {
    display: flex;
  }

  .drive-bay-sled,
  .drive-bay-empty {
    padding: 0.4rem 0.45rem 0.4rem 0.35rem;
    gap: 0.35rem;
    min-height: 54px;
  }

  .drive-bay-latch {
    width: 16px;
    padding: 4px 2px;
  }

  .drive-bay-id {
    font-size: 0.68rem;
  }

  .drive-bay-size {
    font-size: 0.64rem;
  }

  .drive-bay-model {
    display: none;
  }
}

/* Full Desktop 4-across horizontal server chassis */
@container drive-chassis (min-width: 680px) {
  .drive-chassis-grid {
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 0.55rem;
  }

  .drive-bay-sled,
  .drive-bay-empty {
    padding: 0.5rem 0.65rem 0.5rem 0.45rem;
    gap: 0.55rem;
    min-height: 62px;
  }

  .drive-bay-latch {
    width: 22px;
    padding: 5px 3px;
  }

  .drive-bay-id {
    font-size: 0.75rem;
  }

  .drive-bay-size {
    font-size: 0.7rem;
  }

  .drive-bay-model {
    display: inline;
  }
}

@media (prefers-reduced-motion: reduce) {
  .drive-led {
    animation: none !important;
  }
}
</style>
