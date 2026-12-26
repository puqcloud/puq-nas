<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { CheckCircle2, KeyRound, Power, ShieldAlert, Upload } from 'lucide-vue-next'
import PowerStateOverlay from '../components/PowerStateOverlay.vue'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'

const passphrase = ref('')
const keyFile = ref<File | null>(null)
const loading = ref(false)
const successMsg = ref<string | null>(null)
const errorMsg = ref<string | null>(null)
const rebooting = ref(false)
const powerOverlayMode = ref<'restarting' | 'reconnecting' | null>(null)
const powerRemainingSec = ref(180)
const powerStatusNote = ref('')
let powerCountdownTimer: number | null = null
let powerHealthTimer: number | null = null

function clearPowerTimers() {
  if (powerCountdownTimer !== null) {
    window.clearInterval(powerCountdownTimer)
    powerCountdownTimer = null
  }
  if (powerHealthTimer !== null) {
    window.clearInterval(powerHealthTimer)
    powerHealthTimer = null
  }
}

async function triggerReboot() {
  if (rebooting.value) return
  rebooting.value = true
  let oldBootID = ''
  try {
    const pre = await fetch('/healthz', { cache: 'no-store' })
    if (pre.ok) {
      const data = (await pre.json()) as { boot_id?: string }
      oldBootID = data.boot_id || ''
    }
  } catch {
    // ignore
  }
  try {
    const res = await fetch('/api/v1/installer/reboot', { method: 'POST' })
    if (!res.ok) {
      rebooting.value = false
      return
    }
  } catch {
    rebooting.value = false
    return
  }

  clearPowerTimers()
  powerOverlayMode.value = 'restarting'
  powerRemainingSec.value = 180
  powerStatusNote.value = 'Rebooting into PUQ-NAS OS...'

  powerCountdownTimer = window.setInterval(() => {
    if (powerRemainingSec.value > 0) {
      powerRemainingSec.value -= 1
    }
  }, 1000)

  let sawOffline = false
  let checking = false
  powerHealthTimer = window.setInterval(async () => {
    if (checking) return
    checking = true
    const ctrl = new AbortController()
    const tid = window.setTimeout(() => ctrl.abort(), 2200)
    try {
      const h = await fetch('/healthz', { cache: 'no-store', signal: ctrl.signal })
      if (!h.ok) {
        sawOffline = true
        return
      }
      const data = (await h.json()) as { boot_id?: string; stage?: string; https_required?: boolean }
      const newBootID = data.boot_id || ''
      const transitioned =
        data.https_required === true ||
        (newBootID !== '' && oldBootID !== '' && newBootID !== oldBootID) ||
        (data.stage !== undefined && data.stage !== 'recovery' && data.stage !== 'installer') ||
        sawOffline
      if (transitioned) {
        clearPowerTimers()
        powerOverlayMode.value = 'reconnecting'
        powerStatusNote.value = 'System online — switching to HTTPS...'
        window.setTimeout(() => {
          window.location.replace(`https://${window.location.host}/`)
        }, 600)
      }
    } catch {
      sawOffline = true
    } finally {
      window.clearTimeout(tid)
      checking = false
    }
  }, 1000)
}

onBeforeUnmount(clearPowerTimers)

function onFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  keyFile.value = input.files?.[0] ?? null
}

async function submitReset() {
  loading.value = true
  successMsg.value = null
  errorMsg.value = null
  try {
    let res: Response
    if (keyFile.value) {
      const fd = new FormData()
      fd.append('keyfile', keyFile.value)
      res = await fetch('/api/v1/recovery/reset-admin-password', { method: 'POST', body: fd })
    } else {
      res = await fetch('/api/v1/recovery/reset-admin-password', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ passphrase: passphrase.value.trim() }),
      })
    }
    const payload = await res.json()
    if (!res.ok) {
      throw new Error((payload as { error?: string }).error || `Recovery HTTP ${res.status}`)
    }
    passphrase.value = ''
    successMsg.value = (payload as { message?: string }).message || 'Admin password reset complete.'
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Password reset failed'
  } finally {
    loading.value = false
  }
}


</script>

<template>
  <main class="min-h-screen bg-slate-950 text-slate-100 flex items-center justify-center p-6">
    <div class="relative w-full max-w-lg rounded-2xl border border-slate-800 bg-slate-900/80 p-8 space-y-6 shadow-2xl overflow-hidden">
      <WindowLoaderOverlay :loading="loading" label="Verifying Master Key & resetting admin password..." />
      <PuqLogo variant="lockup" surface="dark" class="h-10" />
      <div class="flex items-center gap-3.5">
        <div class="rounded-xl bg-rose-500/15 p-3 text-rose-400">
          <ShieldAlert class="h-7 w-7" />
        </div>
        <div>
          <h1 class="text-xl font-semibold tracking-tight">Boot USB Recovery Mode</h1>
          <p class="text-xs text-slate-400">Reset `admin` password using the LUKS2 Master Encryption Key</p>
        </div>
      </div>

      <div v-if="errorMsg" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200">
        {{ errorMsg }}
      </div>

      <div v-if="successMsg" class="space-y-3 rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-4 text-xs text-emerald-200">
        <div class="flex items-center gap-2 font-semibold">
          <CheckCircle2 class="h-4 w-4 shrink-0" />
          <span>{{ successMsg }}</span>
        </div>
        <button
          type="button"
          :disabled="rebooting"
          class="inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3.5 py-2 font-semibold text-white hover:bg-emerald-500"
          @click="triggerReboot"
        >
          <PuqLoader v-if="rebooting" variant="spinner" class="h-3.5 w-3.5" />
          <Power v-else class="h-3.5 w-3.5" />
          {{ rebooting ? 'Rebooting...' : 'Reboot into PUQ-NAS' }}
        </button>
      </div>

      <form class="space-y-4" @submit.prevent="submitReset">
        <div>
          <label class="block text-xs font-medium text-slate-300 mb-1.5">LUKS2 Master Passphrase</label>
          <div class="relative">
            <KeyRound class="h-4 w-4 text-slate-500 absolute left-3 top-2.5" />
            <input
              v-model="passphrase"
              type="password"
              :disabled="loading || keyFile !== null"
              placeholder="XXXXXXXX-XXXXXXXX-..."
              class="w-full rounded-xl border border-slate-700 bg-slate-950 pl-9 pr-3 py-2 text-sm font-mono text-slate-100 focus:border-rose-500 focus:outline-none disabled:opacity-50"
            />
          </div>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-2">
          <div class="flex items-center gap-2 text-xs text-slate-400">
            <Upload class="h-3.5 w-3.5" />
            <span>Or upload saved <span class="font-mono text-slate-300">.key</span> file:</span>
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
          class="w-full inline-flex items-center justify-center gap-2 rounded-xl bg-rose-600 px-4 py-2.5 text-sm font-semibold text-white hover:bg-rose-500 disabled:opacity-40"
        >
          <PuqLoader v-if="loading" variant="spinner" class="h-4 w-4" />
          <span>{{ loading ? 'Verifying Master Key & Resetting Admin...' : 'Reset Admin Password to Default' }}</span>
        </button>
      </form>
    </div>
    <PowerStateOverlay
      v-if="powerOverlayMode"
      :mode="powerOverlayMode"
      hostname="puq-nas"
      :remaining-seconds="powerRemainingSec"
      :status-note="powerStatusNote"
    />
  </main>
</template>
