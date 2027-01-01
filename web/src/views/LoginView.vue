<script setup lang="ts">
import { nextTick, ref } from 'vue'
import { ArrowLeft, ArrowRight, ShieldAlert, User } from 'lucide-vue-next'
import type { RuntimeState } from '../desktop/types'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import InlineErrorAlert from '../components/InlineErrorAlert.vue'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'
import { normalizeTotpCode } from '../utils/validation'

const props = defineProps<{ state: RuntimeState }>()
const emit = defineEmits<{ (e: 'logged-in'): void }>()

const step = ref<'username' | 'password' | 'totp'>('username')
const username = ref('admin')
const password = ref('')
const totpCode = ref('')
const staySignedIn = ref(true)
const trustDevice = ref(false)
const loading = ref(false)
const errorMsg = ref<string | null>(null)
const invalidField = ref<string | null>(null)
const showForgotNote = ref(false)
const passwordInputRef = ref<HTMLInputElement | null>(null)
const totpInputRef = ref<HTMLInputElement | null>(null)

async function goToPasswordStep() {
  errorMsg.value = null
  invalidField.value = null
  if (!username.value.trim()) {
    errorMsg.value = 'Username is required'
    invalidField.value = 'username'
    return
  }
  step.value = 'password'
  await nextTick()
  passwordInputRef.value?.focus()
}

function goBackToUsername() {
  errorMsg.value = null
  invalidField.value = null
  showForgotNote.value = false
  password.value = ''
  totpCode.value = ''
  step.value = 'username'
}

async function submitLogin() {
  errorMsg.value = null
  invalidField.value = null
  if (!password.value) {
    errorMsg.value = 'Password is required'
    invalidField.value = 'password'
    return
  }
  if (step.value === 'totp' && normalizeTotpCode(totpCode.value).length !== 6) {
    errorMsg.value = 'Enter the 6-digit authentication code'
    invalidField.value = 'totp_code'
    return
  }
  loading.value = true
  try {
    const res = await fetch('/api/v1/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        username: username.value.trim(),
        password: password.value,
        totp_code: step.value === 'totp' ? normalizeTotpCode(totpCode.value) : '',
        stay_signed_in: staySignedIn.value,
        trust_device: step.value === 'totp' ? trustDevice.value : false,
      }),
    })
    const payload = (await res.json()) as { error?: string; field?: string; two_fa_required?: boolean }
    if (!res.ok) {
      if (payload.two_fa_required) {
        step.value = 'totp'
        totpCode.value = ''
        invalidField.value = null
        errorMsg.value = null
        await nextTick()
        totpInputRef.value?.focus()
        return
      }
      invalidField.value = payload.field || 'password'
      throw new Error(payload.error || `Login HTTP ${res.status}`)
    }
    password.value = ''
    totpCode.value = ''
    emit('logged-in')
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Login failed'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <main class="min-h-screen w-full puq-wallpaper flex items-center justify-center lg:justify-end p-6 lg:pr-24 select-none">
    <div
      class="relative w-full max-w-[380px] rounded-2xl shadow-2xl overflow-visible border transition-colors"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <WindowLoaderOverlay :loading="loading" label="Signing in..." />

      <div class="p-8 space-y-6">
        <div class="space-y-3">
          <PuqLogo variant="lockup" surface="auto" class="h-10" />
          <div class="flex items-center justify-between gap-2 text-xs">
            <span class="font-semibold tracking-tight text-[#0077e6]">{{ props.state.hostname }}</span>
            <span v-if="props.state.os_version" class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
              v{{ props.state.os_version }} &middot; {{ props.state.running_slot }}
            </span>
          </div>
        </div>

        <InlineErrorAlert :message="errorMsg" />

        <div
          v-if="props.state.startup_initializing"
          class="flex items-start gap-2.5 rounded-xl border px-3.5 py-2.5 text-xs leading-relaxed"
          style="background-color: var(--puq-accent-soft); border-color: rgba(0, 119, 230, 0.35); color: var(--puq-text);"
        >
          <PuqLoader variant="wave" class="h-6 w-6 mt-0.5" />
          <div class="min-w-0">
            <div class="font-semibold text-[#0077e6]">System services are starting up...</div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              {{ props.state.startup_phase || 'Initializing encrypted storage pools and background services...' }}
            </div>
          </div>
        </div>

        <!-- Step 1: Username -->
        <form v-if="step === 'username'" class="space-y-6" @submit.prevent="goToPasswordStep">
          <div class="space-y-4">
            <h1 class="text-2xl font-bold tracking-tight">Sign In</h1>
            <div class="relative pr-10">
              <label class="sr-only" for="puq-login-username">Username</label>
              <input
                id="puq-login-username"
                v-model="username"
                type="text"
                autocomplete="username"
                autofocus
                placeholder="Username"
                class="w-full border-b-2 bg-transparent py-2.5 text-sm focus:outline-none transition-colors"
                :class="invalidField === 'username' ? 'border-rose-500' : 'focus:border-[#0077e6]'"
                :style="invalidField !== 'username' ? { borderColor: 'var(--puq-border-strong)' } : undefined"
              />
            </div>
          </div>

          <div class="flex items-center justify-between pt-2">
            <span class="text-[11px]" style="color: var(--puq-text-muted);">
              {{ props.state.startup_initializing ? 'Stage 2 Services Initializing...' : 'Encrypted Stage 2 Ready' }}
            </span>
            <button
              type="submit"
              title="Continue"
              class="-mr-12 flex h-12 w-12 items-center justify-center rounded-full bg-[#0077e6] text-white shadow-lg hover:bg-[#0066cc] transition cursor-pointer"
            >
              <ArrowRight class="h-5 w-5" />
            </button>
          </div>
        </form>

        <!-- Step 2 / 3: Password & Optional 2FA -->
        <form v-else class="space-y-5" @submit.prevent="submitLogin">
          <div class="flex items-center gap-2">
            <button
              type="button"
              title="Change username"
              class="rounded-full p-1 hover:bg-black/5 transition cursor-pointer"
              style="color: var(--puq-text-muted);"
              @click="goBackToUsername"
            >
              <ArrowLeft class="h-4 w-4" />
            </button>
            <div class="flex h-6 w-6 items-center justify-center rounded-full bg-slate-200 text-slate-600">
              <User class="h-3.5 w-3.5" />
            </div>
            <span class="text-sm font-semibold">{{ username }}</span>
          </div>

          <div v-if="step === 'password'" class="space-y-3">
            <h1 class="text-lg font-bold tracking-tight">Enter password</h1>
            <div class="relative pr-10">
              <label class="sr-only" for="puq-login-password">Password</label>
              <input
                id="puq-login-password"
                ref="passwordInputRef"
                v-model="password"
                type="password"
                autocomplete="current-password"
                placeholder="Default initial password: puq-nas"
                class="w-full border-b-2 bg-transparent py-2 text-sm focus:outline-none transition-colors"
                :class="invalidField === 'password' ? 'border-rose-500' : 'focus:border-[#0077e6]'"
                :style="invalidField !== 'password' ? { borderColor: 'var(--puq-border-strong)' } : undefined"
              />
            </div>

            <label class="inline-flex items-center gap-2 text-xs pt-1 cursor-pointer">
              <input v-model="staySignedIn" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span style="color: var(--puq-text-muted);">Stay signed in</span>
            </label>
          </div>

          <div v-else class="space-y-3">
            <h1 class="text-lg font-bold tracking-tight">2-Factor Authentication</h1>
            <p class="text-xs" style="color: var(--puq-text-muted);">
              Enter the 6-digit verification code from your authenticator app.
            </p>
            <div class="relative pr-10">
              <label class="sr-only" for="puq-login-totp">6-digit code</label>
              <input
                id="puq-login-totp"
                ref="totpInputRef"
                v-model="totpCode"
                type="text"
                inputmode="numeric"
                maxlength="7"
                autocomplete="one-time-code"
                placeholder="000000"
                class="w-full border-b-2 bg-transparent py-2 text-base font-mono tracking-[0.28em] focus:outline-none transition-colors"
                :class="invalidField === 'totp_code' ? 'border-rose-500' : 'focus:border-[#0077e6]'"
                :style="invalidField !== 'totp_code' ? { borderColor: 'var(--puq-border-strong)' } : undefined"
              />
            </div>
            <label class="inline-flex items-center gap-2 text-xs pt-1 cursor-pointer">
              <input v-model="trustDevice" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span style="color: var(--puq-text-muted);">Trust this device</span>
            </label>
          </div>

          <div class="flex items-center justify-end">
            <button
              type="submit"
              :disabled="loading"
              title="Sign In"
              class="-mr-12 flex h-12 w-12 items-center justify-center rounded-full bg-[#0077e6] text-white shadow-lg hover:bg-[#0066cc] disabled:opacity-60 transition cursor-pointer"
            >
              <PuqLoader v-if="loading" variant="spinner" class="h-5 w-5" />
              <ArrowRight v-else class="h-5 w-5" />
            </button>
          </div>

          <div class="text-center pt-1">
            <button
              type="button"
              class="text-xs underline cursor-pointer hover:opacity-80"
              style="color: var(--puq-text-muted);"
              @click="showForgotNote = !showForgotNote"
            >
              Forgot your password?
            </button>
          </div>

          <div
            v-if="showForgotNote"
            class="flex items-start gap-2 rounded-xl border p-3 text-[11px] leading-relaxed"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border); color: var(--puq-text-muted);"
          >
            <ShieldAlert class="h-4 w-4 shrink-0 text-[#0077e6] mt-0.5" />
            <span>
              Boot the appliance into <strong>Recovery Mode</strong> from the Read-Only Boot USB and unlock with your master <span class="font-mono">.key</span> file to reset the admin password to <span class="font-mono">puq-nas</span>.
            </span>
          </div>
        </form>
      </div>
    </div>
  </main>
</template>
