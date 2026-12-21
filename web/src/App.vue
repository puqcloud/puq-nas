<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import InstallerView from './views/InstallerView.vue'
import RecoveryView from './views/RecoveryView.vue'
import Stage1UnlockView from './views/Stage1UnlockView.vue'
import LoginView from './views/LoginView.vue'
import ForcePasswordChangeView from './views/ForcePasswordChangeView.vue'
import DesktopView from './views/DesktopView.vue'
import { useTheme } from './desktop/useTheme'
import type { RuntimeState } from './desktop/types'

useTheme()

const mode = ref<'loading' | 'installer' | 'recovery' | 'runtime' | 'not_found' | 'error'>('loading')
const runtimeState = ref<RuntimeState | null>(null)
const healthHostname = ref<string>('')
const errorText = ref<string | null>(null)
const requestedPath = ref(window.location.pathname)
let startupPollTimer: number | null = null

function clearStartupPoll() {
  if (startupPollTimer !== null) {
    window.clearInterval(startupPollTimer)
    startupPollTimer = null
  }
}

function getSafeAppRedirect(): string | null {
  const raw = new URLSearchParams(window.location.search).get('redirect') || ''
  if (/^\/app\/[a-z][a-z0-9-]{1,48}(\/[^\s]*)?$/.test(raw) && !raw.startsWith('//')) {
    return raw
  }
  return null
}

function maybePerformAppRedirect(): boolean {
  const st = runtimeState.value
  if (!st || st.locked || !st.authenticated || st.must_change_password) {
    return false
  }
  const target = getSafeAppRedirect()
  if (target) {
    window.location.replace(target)
    return true
  }
  return false
}

function isKnownRoute(path: string): boolean {
  return path === '/' || path === '/index.html' || path === '/installer' || path === '/recovery' || path === ''
}

function goHome() {
  window.location.assign('/')
}

async function refreshRuntimeState() {
  const res = await fetch('/api/v1/system/state')
  if (!res.ok) {
    throw new Error(`System state HTTP ${res.status}`)
  }
  runtimeState.value = (await res.json()) as RuntimeState
  maybePerformAppRedirect()
}

async function onStage1Unlocked(nextState?: RuntimeState) {
  if (nextState && nextState.locked === false) {
    runtimeState.value = nextState
  }
  await refreshRuntimeState()
}

async function detectMode() {
  errorText.value = null
  if (!isKnownRoute(requestedPath.value)) {
    mode.value = 'not_found'
    return
  }
  try {
    const res = await fetch('/healthz')
    if (!res.ok) throw new Error(`Healthcheck HTTP ${res.status}`)
    const data = (await res.json()) as { stage: string; hostname?: string }
    if (data.hostname) {
      healthHostname.value = data.hostname
    }
    if (data.stage === 'installer') {
      mode.value = 'installer'
      return
    }
    if (data.stage === 'recovery') {
      mode.value = 'recovery'
      return
    }
    await refreshRuntimeState()
    mode.value = 'runtime'
  } catch (err) {
    errorText.value = err instanceof Error ? err.message : 'Failed to reach PUQ-NAS service'
    mode.value = 'error'
  }
}

watch(
  () => Boolean(runtimeState.value && !runtimeState.value.locked && runtimeState.value.startup_initializing),
  (initializing) => {
    if (initializing) {
      if (startupPollTimer === null) {
        startupPollTimer = window.setInterval(() => {
          void refreshRuntimeState().catch(() => {})
        }, 1500)
      }
    } else {
      clearStartupPoll()
    }
  },
  { immediate: true },
)

watch(
  [mode, () => runtimeState.value?.hostname, healthHostname],
  ([curMode, stateHost, hHost]) => {
    if (curMode === 'installer') {
      document.title = 'PUQ-NAS Installer'
      return
    }
    if (curMode === 'recovery') {
      document.title = 'PUQ-NAS Recovery'
      return
    }
    const host = (stateHost || hHost || '').trim()
    document.title = host ? `${host} · PUQ-NAS` : 'PUQ-NAS'
  },
  { immediate: true },
)

onMounted(detectMode)
onBeforeUnmount(clearStartupPoll)
</script>

<template>
  <InstallerView v-if="mode === 'installer'" />
  <RecoveryView v-else-if="mode === 'recovery'" />
  <template v-else-if="mode === 'runtime' && runtimeState">
    <Stage1UnlockView v-if="runtimeState.locked" :state="runtimeState" @unlocked="onStage1Unlocked" />
    <LoginView v-else-if="!runtimeState.authenticated" :state="runtimeState" @logged-in="refreshRuntimeState" />
    <ForcePasswordChangeView v-else-if="runtimeState.must_change_password" @changed="refreshRuntimeState" />
    <DesktopView v-else :state="runtimeState" @refresh="refreshRuntimeState" />
  </template>
  <main v-else-if="mode === 'not_found'" class="min-h-screen bg-slate-950 text-slate-100 flex items-center justify-center p-6">
    <div class="w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900/80 p-8 text-center space-y-4 shadow-2xl">
      <div class="text-4xl font-bold font-mono text-sky-400">404</div>
      <h1 class="text-lg font-semibold">Page Not Found</h1>
      <p class="text-xs text-slate-400">
        The requested path <span class="font-mono text-slate-200">{{ requestedPath }}</span> does not exist on this PUQ-NAS appliance.
      </p>
      <button
        type="button"
        class="rounded-xl bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500"
        @click="goHome"
      >
        Return to PUQ-NAS
      </button>
    </div>
  </main>
  <main v-else-if="mode === 'error'" class="min-h-screen bg-slate-950 text-rose-200 flex items-center justify-center p-6">
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-6 text-sm">
      {{ errorText }}
    </div>
  </main>
  <main v-else class="min-h-screen bg-slate-950 text-slate-400 flex items-center justify-center p-6 text-sm">
    Connecting to PUQ-NAS...
  </main>
</template>
