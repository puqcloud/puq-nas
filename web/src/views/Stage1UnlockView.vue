<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { Check, Circle, KeyRound, Lock, ShieldAlert, Unlock, Upload } from 'lucide-vue-next'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'
import type { RuntimeState } from '../desktop/types'

const props = defineProps<{ state: RuntimeState }>()
const emit = defineEmits<{ (e: 'unlocked', nextState?: RuntimeState): void }>()

const UNLOCK_STAGES = [
  'Deriving key (Argon2id)...',
  'Decrypting vault.luks...',
  'Activating encrypted swap (md1)...',
  'Starting Stage 2 services...',
] as const

const passphrase = ref('')
const keyFile = ref<File | null>(null)
const loading = ref(false)
const errorMsg = ref<string | null>(null)
const elapsedSec = ref(0)
const stageIndex = ref(0)

let elapsedTimer: number | null = null
let stageTimer: number | null = null

const formattedElapsed = computed(() => {
  const m = Math.floor(elapsedSec.value / 60)
  const s = elapsedSec.value % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
})

function clearTimers() {
  if (elapsedTimer !== null) {
    window.clearInterval(elapsedTimer)
    elapsedTimer = null
  }
  if (stageTimer !== null) {
    window.clearInterval(stageTimer)
    stageTimer = null
  }
}

function startTimers() {
  clearTimers()
  elapsedSec.value = 0
  stageIndex.value = 0
  elapsedTimer = window.setInterval(() => {
    elapsedSec.value += 1
  }, 1000)
  stageTimer = window.setInterval(() => {
    if (stageIndex.value < UNLOCK_STAGES.length - 1) {
      stageIndex.value += 1
    }
  }, 2500)
}

function onFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  keyFile.value = input.files?.[0] ?? null
}

async function submitUnlock() {
  if (loading.value) return
  const trimmedPass = passphrase.value.trim()
  const selectedKeyFile = keyFile.value
  if (!trimmedPass && !selectedKeyFile) return

  // Clear secret inputs immediately so passphrases do not linger in reactive state/DOM.
  passphrase.value = ''
  loading.value = true
  errorMsg.value = null
  startTimers()
  try {
    let res: Response
    if (selectedKeyFile) {
      const fd = new FormData()
      fd.append('keyfile', selectedKeyFile)
      res = await fetch('/api/v1/stage1/unlock', { method: 'POST', body: fd })
    } else {
      res = await fetch('/api/v1/stage1/unlock', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ passphrase: trimmedPass }),
      })
    }
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Unlock HTTP ${res.status}`)
    }
    stageIndex.value = UNLOCK_STAGES.length - 1
    clearTimers()
    emit('unlocked', payload as RuntimeState)
  } catch (err) {
    clearTimers()
    loading.value = false
    errorMsg.value = err instanceof Error ? err.message : 'Failed to unlock LUKS2 vault'
  }
}

onBeforeUnmount(clearTimers)
</script>

<template>
  <main class="min-h-screen bg-slate-950 text-slate-100 flex items-center justify-center p-6">
    <!-- Full-screen Stage 1 Unlock Progress Overlay -->
    <div
      v-if="loading"
      data-no-modal-drag="true"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/90 backdrop-blur-md p-6 select-none"
    >
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-7 space-y-5 shadow-2xl">
        <PuqLogo variant="lockup" surface="dark" class="h-9" />
        <div class="flex items-center justify-between gap-3">
          <div class="flex items-center gap-3">
            <PuqLoader variant="float" class="h-12 w-12" />
            <div>
              <h2 class="text-base font-semibold text-slate-100">Unlocking System Vault</h2>
              <p class="text-[11px] font-mono text-slate-400">Elapsed: {{ formattedElapsed }}</p>
            </div>
          </div>
          <Lock class="h-4 w-4 text-slate-500" />
        </div>

        <div class="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 p-4 text-xs">
          <div
            v-for="(label, idx) in UNLOCK_STAGES"
            :key="label"
            class="flex items-center gap-2.5"
            :class="idx <= stageIndex ? 'text-slate-100' : 'text-slate-500'"
          >
            <Check v-if="idx < stageIndex" class="h-3.5 w-3.5 shrink-0 text-emerald-400" />
            <PuqLoader v-else-if="idx === stageIndex" variant="spinner" class="h-4 w-4" />
            <Circle v-else class="h-3.5 w-3.5 shrink-0 text-slate-600" />
            <span>{{ label }}</span>
          </div>
        </div>

        <p class="text-[11px] text-slate-400 leading-relaxed">
          Unlocking may take longer as the encrypted vault grows or during Argon2id key derivation. Do not power off the server.
        </p>
      </div>
    </div>
    <div class="w-full max-w-lg rounded-2xl border border-slate-800 bg-slate-900/80 p-8 space-y-6 shadow-2xl">
      <div class="flex items-center justify-between gap-3 border-b border-slate-800/80 pb-4">
        <PuqLogo variant="lockup" surface="dark" class="h-10" />
        <span class="rounded-full border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-amber-300">
          Stage 1 Locked
        </span>
      </div>
      <div class="flex items-center gap-3.5">
        <div class="rounded-xl bg-amber-500/15 p-3 text-amber-400">
          <Lock class="h-7 w-7" />
        </div>
        <div>
          <h1 class="text-xl font-semibold tracking-tight">System Vault Locked</h1>
          <p class="text-xs text-slate-400 font-mono">
            {{ props.state.hostname }} &middot; {{ props.state.node_id || 'no-node-id' }}
          </p>
        </div>
      </div>

      <div class="grid grid-cols-2 gap-3 rounded-xl border border-slate-800 bg-slate-950/70 p-4 text-xs">
        <div>
          <span class="text-slate-400 block">OS Version</span>
          <span class="font-mono text-slate-200">{{ props.state.os_version }}</span>
        </div>
        <div>
          <span class="text-slate-400 block">Boot Slot</span>
          <span class="font-mono text-sky-300">{{ props.state.running_slot }}</span>
        </div>
        <div>
          <span class="text-slate-400 block">Boot USB</span>
          <span class="font-mono text-slate-200">{{ props.state.boot_version }}</span>
        </div>
        <div>
          <span class="text-slate-400 block">System RAID (md0)</span>
          <span class="font-mono text-emerald-300">{{ props.state.md0_ro ? 'Read-Only' : 'Mounted' }}</span>
        </div>
      </div>

      <div
        v-if="props.state.last_rollback_reason"
        class="flex items-start gap-2.5 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-200"
      >
        <ShieldAlert class="h-4 w-4 shrink-0 mt-0.5" />
        <span>Previous A/B slot rolled back automatically: {{ props.state.last_rollback_reason }}</span>
      </div>

      <div v-if="errorMsg" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200">
        {{ errorMsg }}
      </div>

      <form class="space-y-4" @submit.prevent="submitUnlock">
        <div>
          <label class="block text-xs font-medium text-slate-300 mb-1.5">Master Encryption Passphrase</label>
          <div class="relative">
            <KeyRound class="h-4 w-4 text-slate-500 absolute left-3 top-2.5" />
            <input
              v-model="passphrase"
              type="password"
              autocomplete="off"
              :disabled="loading || keyFile !== null"
              placeholder="XXXXXXXX-XXXXXXXX-..."
              class="w-full rounded-xl border border-slate-700 bg-slate-950 pl-9 pr-3 py-2 text-sm font-mono text-slate-100 focus:border-amber-500 focus:outline-none disabled:opacity-50"
            />
          </div>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-2">
          <div class="flex items-center gap-2 text-xs text-slate-400">
            <Upload class="h-3.5 w-3.5" />
            <span>Or upload saved <span class="font-mono text-slate-300">.key</span> recovery file:</span>
          </div>
          <input
            type="file"
            accept=".key,.txt"
            :disabled="loading"
            class="text-xs text-slate-300 file:mr-3 file:rounded-lg file:border-0 file:bg-slate-800 file:px-3 file:py-1 file:text-xs file:text-slate-200 hover:file:bg-slate-700"
            @change="onFileChange"
          />
        </div>

        <button
          type="submit"
          :disabled="loading || (!passphrase.trim() && !keyFile)"
          class="w-full inline-flex items-center justify-center gap-2 rounded-xl bg-amber-600 px-4 py-2.5 text-sm font-semibold text-white hover:bg-amber-500 disabled:opacity-40"
        >
          <PuqLoader v-if="loading" variant="spinner" class="h-4 w-4" />
          <Unlock v-else class="h-4 w-4" />
          {{ loading ? 'Decrypting Vault & Activating Swap...' : 'Unlock System & Start Stage 2' }}
        </button>
      </form>
    </div>
  </main>
</template>
