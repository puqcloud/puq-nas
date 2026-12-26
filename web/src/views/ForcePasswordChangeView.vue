<script setup lang="ts">
import { ref } from 'vue'
import { KeyRound, ShieldCheck } from 'lucide-vue-next'
import WindowLoaderOverlay from '../components/WindowLoaderOverlay.vue'
import PuqLogo from '../components/PuqLogo.vue'
import PuqLoader from '../components/PuqLoader.vue'

const emit = defineEmits<{ (e: 'changed'): void }>()

const currentPassword = ref('')
const newPassword = ref('')
const confirmPassword = ref('')
const needsTotp = ref(false)
const totpCode = ref('')
const loading = ref(false)
const errorMsg = ref<string | null>(null)

async function submitChange() {
  errorMsg.value = null
  if (newPassword.value.length < 8) {
    errorMsg.value = 'New password must be at least 8 characters long'
    return
  }
  if (newPassword.value === 'puq-nas') {
    errorMsg.value = "New password cannot be the default 'puq-nas'"
    return
  }
  if (newPassword.value !== confirmPassword.value) {
    errorMsg.value = 'Passwords do not match'
    return
  }

  loading.value = true
  try {
    const res = await fetch('/api/v1/auth/change-password', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        current_password: currentPassword.value,
        new_password: newPassword.value,
        totp_code: needsTotp.value ? totpCode.value.replace(/\s+/g, '') : undefined,
      }),
    })
    const payload = (await res.json()) as { error?: string; field?: string }
    if (!res.ok) {
      if (payload.field === 'totp_code') {
        needsTotp.value = true
      }
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
    emit('changed')
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to update password'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <main class="min-h-screen bg-slate-950 text-slate-100 flex items-center justify-center p-6">
    <div class="relative w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900/80 p-8 space-y-6 shadow-2xl overflow-hidden">
      <WindowLoaderOverlay :loading="loading" label="Saving password to encrypted vault..." />
      <PuqLogo variant="lockup" surface="dark" class="h-10" />
      <div class="flex items-center gap-3.5">
        <div class="rounded-xl bg-amber-500/15 p-3 text-amber-400">
          <KeyRound class="h-7 w-7" />
        </div>
        <div>
          <h1 class="text-xl font-semibold tracking-tight">Change Default Password</h1>
          <p class="text-xs text-slate-400">Required on first login before accessing system administration</p>
        </div>
      </div>

      <div v-if="errorMsg" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3 text-xs text-rose-200">
        {{ errorMsg }}
      </div>

      <form class="space-y-4" @submit.prevent="submitChange">
        <div>
          <label class="block text-xs font-medium text-slate-300 mb-1.5">Current Password</label>
          <input
            v-model="currentPassword"
            type="password"
            required
            class="w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-slate-100 focus:border-amber-500 focus:outline-none"
          />
        </div>
        <div>
          <label class="block text-xs font-medium text-slate-300 mb-1.5">New Password (min 8 characters)</label>
          <input
            v-model="newPassword"
            type="password"
            required
            minlength="8"
            class="w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-slate-100 focus:border-amber-500 focus:outline-none"
          />
        </div>
        <div>
          <label class="block text-xs font-medium text-slate-300 mb-1.5">Confirm New Password</label>
          <input
            v-model="confirmPassword"
            type="password"
            required
            minlength="8"
            class="w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-slate-100 focus:border-amber-500 focus:outline-none"
          />
        </div>
        <div v-if="needsTotp">
          <label class="block text-xs font-medium text-slate-300 mb-1.5">2FA Verification Code (6 digits)</label>
          <input
            v-model="totpCode"
            type="text"
            inputmode="numeric"
            maxlength="7"
            required
            placeholder="000000"
            class="w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm font-mono tracking-widest text-slate-100 focus:border-amber-500 focus:outline-none"
          />
        </div>
        <button
          type="submit"
          :disabled="loading"
          class="w-full inline-flex items-center justify-center gap-2 rounded-xl bg-emerald-600 px-4 py-2.5 text-sm font-semibold text-white hover:bg-emerald-500 disabled:opacity-40"
        >
          <PuqLoader v-if="loading" variant="spinner" class="h-4 w-4" />
          <ShieldCheck v-else class="h-4 w-4" />
          {{ loading ? 'Saving to Encrypted Vault...' : 'Save New Password' }}
        </button>
      </form>
    </div>
  </main>
</template>
