<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, ref } from 'vue'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Circle,
  Power,
  RotateCcw,
  ShieldAlert,
  Upload,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import PowerStateOverlay from './PowerStateOverlay.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import PuqLoader from './PuqLoader.vue'
import type { PowerPreflight, RuntimeState } from '../desktop/types'

const props = defineProps<{
  state: RuntimeState
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
}>()

const STAGING_STEPS = [
  'Verifying SHA-256 and Boot USB compatibility...',
  'Writing standby slot...',
  'Updating boot.state...',
] as const

const updateFile = ref<File | null>(null)
const preflight = ref<PowerPreflight | null>(null)
const preflightLoading = ref(false)

const showApplyModal = ref(false)
const applyForceAck = ref(false)
const applying = ref(false)
const stagingStepIdx = ref(0)
const stagingElapsed = ref(0)

const showRebootModal = ref(false)
const rebootForceAck = ref(false)
const countdownSec = ref(60)
const rebooting = ref(false)

const stagedVersion = ref<string | null>(null)
const stagedTargetSlot = ref<string | null>(null)

const applyMsg = ref<string | null>(null)
const applyErr = ref<string | null>(null)

const powerOverlayMode = ref<'none' | 'restarting' | 'reconnecting'>('none')
const overlayStatusNote = ref('')
const verifyResult = ref<{
  ok: boolean
  summary: string
  details: string
  poolCount?: number
  storageHealth?: string
} | null>(null)

let stagingTimer: number | null = null
let elapsedTimer: number | null = null
let countdownTimer: number | null = null
let rebootPollTimer: number | null = null

const targetSlot = computed(() => {
  if (props.state.pending_slot) return props.state.pending_slot
  return props.state.running_slot === 'slot-a' ? 'slot-b' : 'slot-a'
})

function fmtFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const mib = bytes / (1024 * 1024)
  if (mib >= 1024) return `${(mib / 1024).toFixed(2)} GiB`
  return `${mib.toFixed(1)} MiB`
}

function formatCountdownMMSS(totalSec: number): string {
  const s = Math.max(0, Math.floor(totalSec))
  const m = Math.floor(s / 60)
  const rem = s % 60
  return `${String(m).padStart(2, '0')}:${String(rem).padStart(2, '0')}`
}

function clearStagingTimers() {
  if (stagingTimer !== null) {
    window.clearInterval(stagingTimer)
    stagingTimer = null
  }
  if (elapsedTimer !== null) {
    window.clearInterval(elapsedTimer)
    elapsedTimer = null
  }
}

function clearAllTimers() {
  clearStagingTimers()
  if (countdownTimer !== null) {
    window.clearInterval(countdownTimer)
    countdownTimer = null
  }
  if (rebootPollTimer !== null) {
    window.clearTimeout(rebootPollTimer)
    rebootPollTimer = null
  }
}

async function fetchPreflight(): Promise<PowerPreflight> {
  preflightLoading.value = true
  try {
    const res = await fetch('/api/v1/system/power/preflight', { cache: 'no-store' })
    const payload = (await res.json()) as PowerPreflight & { error?: string }
    if (!res.ok) throw new Error(payload.error || `Preflight HTTP ${res.status}`)
    preflight.value = payload
    return payload
  } finally {
    preflightLoading.value = false
  }
}

function onUpdateFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  updateFile.value = input.files?.[0] ?? null
  applyMsg.value = null
  applyErr.value = null
  verifyResult.value = null
}

async function openApplyConfirmation() {
  if (!updateFile.value || applying.value || preflightLoading.value) return
  applyErr.value = null
  applyForceAck.value = false
  try {
    await fetchPreflight()
    showApplyModal.value = true
  } catch (err) {
    applyErr.value = err instanceof Error ? err.message : 'Failed to inspect system preflight'
  }
}

async function applyABUpdate() {
  if (!updateFile.value || applying.value) return
  if ((preflight.value?.critical_tasks.length || 0) > 0 && !applyForceAck.value) return

  applying.value = true
  applyErr.value = null
  applyMsg.value = null
  showApplyModal.value = false
  stagingStepIdx.value = 0
  stagingElapsed.value = 0

  elapsedTimer = window.setInterval(() => {
    stagingElapsed.value += 1
  }, 1000)
  stagingTimer = window.setInterval(() => {
    if (stagingStepIdx.value < STAGING_STEPS.length - 1) {
      stagingStepIdx.value += 1
    }
  }, 3000)

  try {
    const fd = new FormData()
    fd.append('image', updateFile.value)
    const res = await fetch('/api/v1/system/update/apply', { method: 'POST', body: fd })
    const payload = (await res.json()) as {
      error?: string
      bundle?: { manifest?: { os_version?: string } }
      state?: RuntimeState
    }
    if (!res.ok) {
      throw new Error(payload.error || `Update HTTP ${res.status}`)
    }
    stagingStepIdx.value = STAGING_STEPS.length - 1
    stagedVersion.value = payload.bundle?.manifest?.os_version || null
    stagedTargetSlot.value = payload.state?.pending_slot || targetSlot.value
    applyMsg.value = `Verified and staged into ${stagedTargetSlot.value}. Reboot required to boot the new OS slot.`
    emit('refresh')
    clearStagingTimers()
    await openRebootConfirmation()
  } catch (err) {
    applyErr.value = err instanceof Error ? err.message : 'Failed to apply update'
  } finally {
    clearStagingTimers()
    applying.value = false
  }
}

async function openRebootConfirmation() {
  if (rebooting.value || preflightLoading.value) return
  applyErr.value = null
  rebootForceAck.value = false
  try {
    const pf = await fetchPreflight()
    showRebootModal.value = true
    countdownSec.value = 60
    if (pf.critical_tasks.length === 0) {
      if (countdownTimer !== null) window.clearInterval(countdownTimer)
      countdownTimer = window.setInterval(() => {
        if (countdownSec.value > 1) {
          countdownSec.value -= 1
        } else {
          void executeReboot()
        }
      }, 1000)
    }
  } catch (err) {
    applyErr.value = err instanceof Error ? err.message : 'Failed to inspect preflight before reboot'
  }
}

function cancelRebootModal() {
  if (countdownTimer !== null) {
    window.clearInterval(countdownTimer)
    countdownTimer = null
  }
  showRebootModal.value = false
}

async function readBootID(): Promise<string> {
  try {
    const res = await fetch('/healthz', { cache: 'no-store' })
    if (!res.ok) return ''
    const payload = (await res.json()) as { boot_id?: string }
    return payload.boot_id || ''
  } catch {
    return ''
  }
}

async function executeReboot() {
  if (rebooting.value) return
  if (countdownTimer !== null) {
    window.clearInterval(countdownTimer)
    countdownTimer = null
  }
  if ((preflight.value?.critical_tasks.length || 0) > 0 && !rebootForceAck.value) return

  const expectedSlot = stagedTargetSlot.value || targetSlot.value
  const oldBootID = await readBootID()
  const force = Boolean(rebootForceAck.value && (preflight.value?.critical_tasks.length || 0) > 0)

  rebooting.value = true
  showRebootModal.value = false
  countdownSec.value = 600
  countdownTimer = window.setInterval(() => {
    if (countdownSec.value > 0) countdownSec.value -= 1
  }, 1000)
  powerOverlayMode.value = 'restarting'
  overlayStatusNote.value = 'Waiting for reboot...'

  try {
    const res = await fetch('/api/v1/system/reboot', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ force }),
    })
    if (!res.ok) {
      const payload = (await res.json()) as { error?: string }
      throw new Error(payload.error || `Reboot HTTP ${res.status}`)
    }
  } catch (err) {
    // Socket drop during reboot is expected; non-network HTTP errors abort overlay.
    if (err instanceof Error && err.message.startsWith('Reboot HTTP')) {
      if (countdownTimer !== null) {
        window.clearInterval(countdownTimer)
        countdownTimer = null
      }
      powerOverlayMode.value = 'none'
      rebooting.value = false
      applyErr.value = err.message
      return
    }
  }

  let sawOffline = false
  const pollReboot = async () => {
    try {
      const res = await fetch('/healthz', { cache: 'no-store' })
      if (!res.ok) throw new Error('offline')
      const hz = (await res.json()) as { boot_id?: string }
      const newBootID = hz.boot_id || ''
      if (oldBootID && newBootID && newBootID !== oldBootID) {
        powerOverlayMode.value = 'reconnecting'
        overlayStatusNote.value = 'Verifying new slot...'
        await verifyPostReboot(expectedSlot)
        return
      }
      if (sawOffline && res.ok) {
        powerOverlayMode.value = 'reconnecting'
        overlayStatusNote.value = 'Verifying new slot...'
        await verifyPostReboot(expectedSlot)
        return
      }
      overlayStatusNote.value = 'Waiting for host shutdown...'
    } catch {
      sawOffline = true
      overlayStatusNote.value = 'Server offline · Reconnecting...'
    }
    rebootPollTimer = window.setTimeout(() => void pollReboot(), 1000)
  }
  rebootPollTimer = window.setTimeout(() => void pollReboot(), 1200)
}

async function verifyPostReboot(expectedSlot: string) {
  if (countdownTimer !== null) {
    window.clearInterval(countdownTimer)
    countdownTimer = null
  }
  try {
    const stRes = await fetch('/api/v1/system/state', { cache: 'no-store' })
    const st = (await stRes.json()) as RuntimeState
    let poolCount: number | undefined
    let storageHealth: string | undefined
    if (!st.locked && st.authenticated) {
      try {
        const ovRes = await fetch('/api/v1/storage/overview', { cache: 'no-store' })
        if (ovRes.ok) {
          const ov = (await ovRes.json()) as { pools?: unknown[]; health_status?: string }
          poolCount = ov.pools?.length ?? 0
          storageHealth = ov.health_status
        }
      } catch {
        // Ignore if storage service is still warming up.
      }
    }

    const slotMatched = st.running_slot === expectedSlot && st.active_slot === expectedSlot && !st.pending_slot && st.boot_attempts === 0
    const versionMatched = !stagedVersion.value || st.os_version === stagedVersion.value
    if (st.last_rollback_reason || (!st.locked && (!slotMatched || !versionMatched))) {
      verifyResult.value = {
        ok: false,
        summary: st.last_rollback_reason
          ? `A/B slot rolled back automatically: ${st.last_rollback_reason}`
          : `Running slot (${st.running_slot}) or version (${st.os_version}) did not match expected ${expectedSlot}.`,
        details: 'Use Boot USB Recovery Mode or inspect System Logs if rollback persists.',
        poolCount,
        storageHealth,
      }
    } else {
      verifyResult.value = {
        ok: true,
        summary: `Verified ${st.running_slot} (${st.os_version}) after reboot.`,
        details: st.locked
          ? 'Vault is locked in Stage 1 — unlock with Master Key to restore desktop and pools.'
          : 'New OS slot committed cleanly with boot_attempts=0.',
        poolCount,
        storageHealth,
      }
    }
    emit('refresh')
    if (st.locked || !st.authenticated) {
      window.location.reload()
      return
    }
  } catch {
    verifyResult.value = {
      ok: false,
      summary: 'Reconnected after reboot, but failed to read post-reboot state.',
      details: 'Reload the interface or verify Stage 1 unlock status.',
    }
  } finally {
    powerOverlayMode.value = 'none'
    rebooting.value = false
  }
}

onBeforeUnmount(clearAllTimers)
</script>

<template>
  <div class="relative space-y-4">
    <PowerStateOverlay
      v-if="powerOverlayMode !== 'none'"
      :mode="powerOverlayMode"
      :hostname="props.state.hostname || 'puq-nas'"
      :remaining-seconds="countdownSec"
      :status-note="overlayStatusNote"
      @check-now="void verifyPostReboot(stagedTargetSlot || targetSlot)"
    />

    <!-- Staging Progress Overlay -->
    <Teleport to="body">
      <div
        v-if="applying"
        data-no-modal-drag="true"
        class="fixed inset-0 z-[9990] pointer-events-auto flex items-center justify-center bg-slate-950/85 backdrop-blur-sm p-6"
      >
      <div class="relative w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-6 space-y-4 shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="true" label="Staging A/B OS Update..." />
        <div class="flex items-center justify-between text-xs font-mono text-slate-400">
          <span>Target: {{ stagedTargetSlot || targetSlot }}</span>
          <span>Elapsed: {{ stagingElapsed }}s</span>
        </div>
        <div class="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 p-4 text-xs">
          <div
            v-for="(label, idx) in STAGING_STEPS"
            :key="label"
            class="flex items-center gap-2.5"
            :class="idx <= stagingStepIdx ? 'text-slate-100' : 'text-slate-500'"
          >
            <Check v-if="idx < stagingStepIdx" class="h-3.5 w-3.5 shrink-0 text-emerald-400" />
            <PuqLoader v-else-if="idx === stagingStepIdx" variant="spinner" class="h-4 w-4" />
            <Circle v-else class="h-3.5 w-3.5 shrink-0 text-slate-600" />
            <span>{{ label }}</span>
          </div>
        </div>
      </div>
      </div>
    </Teleport>

    <!-- Main Update Card -->
    <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="text-sm font-medium text-slate-200">Manual A/B System Update (.puqos)</div>
        <div class="text-[11px] font-mono text-slate-400">
          Active: {{ props.state.running_slot }} ({{ props.state.os_version }}) &rarr; Standby: {{ targetSlot }}
        </div>
      </div>
      <p class="text-xs text-slate-400">
        Selecting a bundle never starts writing automatically. Preflight checks and explicit confirmation run before staging and again before rebooting.
      </p>

      <InlineErrorAlert :message="applyErr" />

      <!-- Post-reboot Verification Summary -->
      <div
        v-if="verifyResult"
        class="rounded-xl border p-3 text-xs space-y-1"
        :class="verifyResult.ok ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-200' : 'border-rose-500/40 bg-rose-500/10 text-rose-200'"
      >
        <div class="font-semibold flex items-center gap-2">
          <CheckCircle2 v-if="verifyResult.ok" class="h-4 w-4 shrink-0" />
          <ShieldAlert v-else class="h-4 w-4 shrink-0" />
          <span>{{ verifyResult.summary }}</span>
        </div>
        <div class="opacity-90">{{ verifyResult.details }}</div>
        <div v-if="verifyResult.poolCount !== undefined" class="font-mono text-[11px]">
          Storage verification: {{ verifyResult.poolCount }} pool(s) intact · health={{ verifyResult.storageHealth || 'unknown' }}
        </div>
      </div>

      <!-- Pending Slot Recovery Banner -->
      <div
        v-if="props.state.pending_slot"
        class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200"
      >
        <div class="flex items-center gap-2">
          <RotateCcw class="h-4 w-4 shrink-0 text-amber-400" />
          <span>
            Update is staged in <strong class="font-mono">{{ props.state.pending_slot }}</strong><template v-if="props.state.pending_version"> (<strong class="font-mono">v{{ props.state.pending_version }}</strong>)</template>. Reboot when ready to boot and verify the new slot.
          </span>
        </div>
        <ActionButton size="xs" variant="primary" :loading="preflightLoading" @click="openRebootConfirmation">
          <Power class="h-3.5 w-3.5" />
          Reboot to {{ props.state.pending_slot }}<template v-if="props.state.pending_version"> (v{{ props.state.pending_version }})</template>
        </ActionButton>
      </div>

      <div v-if="applyMsg && !props.state.pending_slot" class="mb-1 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-emerald-500/40 bg-emerald-500/10 p-3 text-xs text-emerald-200">
        <span class="flex items-center gap-2"><CheckCircle2 class="h-4 w-4 shrink-0" />{{ applyMsg }}</span>
      </div>

      <div class="flex flex-wrap items-center gap-3 pt-0.5">
        <input
          type="file"
          accept=".puqos"
          :disabled="applying"
          class="text-xs text-slate-300 file:mr-3 file:rounded-lg file:border-0 file:bg-slate-800 file:px-3 file:py-1.5 file:text-xs file:font-medium file:text-slate-200 hover:file:bg-slate-700"
          @change="onUpdateFileChange"
        />
        <span v-if="updateFile" class="text-[11px] font-mono text-slate-400">
          {{ updateFile.name }} ({{ fmtFileSize(updateFile.size) }})
        </span>
        <ActionButton
          variant="primary"
          :disabled="!updateFile || applying || rebooting"
          :loading="preflightLoading"
          @click="openApplyConfirmation"
        >
          <Upload class="h-3.5 w-3.5" />
          Upload &amp; Stage A/B Update
        </ActionButton>
      </div>
    </div>

    <!-- Modal 1: Confirm A/B Update -->
    <div v-if="showApplyModal && updateFile" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="showApplyModal = false">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-slate-100">Apply A/B system update?</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="showApplyModal = false"><X class="h-4 w-4" /></button>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3.5 space-y-1.5 text-xs">
          <div class="flex justify-between gap-3"><span class="text-slate-400">Bundle file</span><span class="font-mono text-slate-100 truncate">{{ updateFile.name }}</span></div>
          <div class="flex justify-between gap-3"><span class="text-slate-400">Size</span><span class="font-mono text-slate-200">{{ fmtFileSize(updateFile.size) }}</span></div>
          <div class="flex justify-between gap-3"><span class="text-slate-400">Current OS</span><span class="font-mono text-slate-200">{{ props.state.os_version }} ({{ props.state.running_slot }})</span></div>
          <div class="flex justify-between gap-3"><span class="text-slate-400">Target slot</span><span class="font-mono text-sky-300">{{ targetSlot }}</span></div>
        </div>

        <p class="text-xs text-slate-300 leading-relaxed">
          The update writes atomically into the standby slot. Your encrypted vault and storage pools are preserved, and a reboot will be required afterward.
        </p>

        <div v-if="preflight && (preflight.critical_tasks.length > 0 || preflight.warning_tasks.length > 0)" class="space-y-2">
          <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">Storage preflight</div>
          <div v-for="task in preflight.critical_tasks" :key="`crit-${task.operation}-${task.target}`" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200 flex justify-between gap-2">
            <span><strong class="uppercase">Critical:</strong> {{ task.label }} ({{ task.target }})</span>
            <span v-if="task.percent > 0" class="font-mono">{{ task.percent.toFixed(1) }}%</span>
          </div>
          <div v-for="task in preflight.warning_tasks" :key="`warn-${task.operation}-${task.target}`" class="rounded-lg border border-amber-500/40 bg-amber-500/10 p-2.5 text-xs text-amber-200 flex justify-between gap-2">
            <span><strong class="uppercase">Warning:</strong> {{ task.label }} ({{ task.target }})</span>
            <span v-if="task.percent > 0" class="font-mono">{{ task.percent.toFixed(1) }}%</span>
          </div>
          <label v-if="preflight.critical_tasks.length > 0" class="flex items-start gap-2 text-xs text-rose-200 cursor-pointer pt-1">
            <input v-model="applyForceAck" type="checkbox" class="mt-0.5" />
            <span>I understand critical storage operations are running and want to proceed anyway.</span>
          </label>
        </div>

        <div class="flex justify-end gap-2">
          <ActionButton @click="showApplyModal = false">Cancel</ActionButton>
          <ActionButton
            variant="primary"
            :disabled="(preflight?.critical_tasks.length || 0) > 0 && !applyForceAck"
            @click="applyABUpdate"
          >
            Apply Update
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- Modal 2: Reboot Countdown & Pre-Reboot Preflight -->
    <div v-if="showRebootModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 backdrop-blur-sm p-4" @click.self="cancelRebootModal">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-slate-100">Reboot to {{ stagedTargetSlot || targetSlot }}?</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="cancelRebootModal"><X class="h-4 w-4" /></button>
        </div>

        <p class="text-xs text-slate-300 leading-relaxed">
          The system will restart and verify the new OS slot. Do not power off the server during reboot and verification.
        </p>

        <div v-if="(preflight?.critical_tasks.length || 0) === 0" class="rounded-xl border border-sky-500/40 bg-sky-500/10 p-3 text-center font-mono text-sm text-sky-200">
          Rebooting in {{ formatCountdownMMSS(countdownSec) }}
        </div>

        <div v-if="preflight && (preflight.critical_tasks.length > 0 || preflight.warning_tasks.length > 0)" class="space-y-2">
          <div class="text-[11px] font-semibold uppercase tracking-wider text-slate-400">Live storage preflight</div>
          <div v-for="task in preflight.critical_tasks" :key="`rcrit-${task.operation}-${task.target}`" class="rounded-lg border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200 flex items-start gap-2">
            <AlertTriangle class="h-4 w-4 shrink-0 text-rose-400 mt-0.5" />
            <span><strong>Critical:</strong> {{ task.label }} ({{ task.target }})</span>
          </div>
          <div v-for="task in preflight.warning_tasks" :key="`rwarn-${task.operation}-${task.target}`" class="rounded-lg border border-amber-500/40 bg-amber-500/10 p-2.5 text-xs text-amber-200 flex justify-between gap-2">
            <span><strong>Warning:</strong> {{ task.label }} ({{ task.target }})</span>
            <span v-if="task.percent > 0" class="font-mono">{{ task.percent.toFixed(1) }}%</span>
          </div>
          <label v-if="preflight.critical_tasks.length > 0" class="flex items-start gap-2 text-xs text-rose-200 cursor-pointer pt-1">
            <input v-model="rebootForceAck" type="checkbox" class="mt-0.5" />
            <span>I understand critical storage operations are running and want to force reboot anyway.</span>
          </label>
        </div>

        <div class="flex justify-end gap-2">
          <ActionButton @click="cancelRebootModal">Cancel</ActionButton>
          <ActionButton
            variant="primary"
            :disabled="(preflight?.critical_tasks.length || 0) > 0 && !rebootForceAck"
            @click="executeReboot"
          >
            <Power class="h-3.5 w-3.5" />
            Reboot Now
          </ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
