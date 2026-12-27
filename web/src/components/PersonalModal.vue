<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  Check,
  CheckCircle2,
  ChevronRight,
  Copy,
  HardDrive,
  Info,
  KeyRound,
  Mail,
  Monitor,
  Moon,
  Plus,
  RotateCcw,
  Shield,
  ShieldCheck,
  Sun,
  Trash2,
  Upload,
  User,
  X,
} from 'lucide-vue-next'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import ActionButton from './ActionButton.vue'
import { isValidEmail, normalizeTotpCode } from '../utils/validation'
import { generateQRCodeDataURL } from '../utils/qrcode'
import type { ThemeMode } from '../desktop/useTheme'
import type {
  PersonalEmailAccount,
  PersonalProfileResponse,
  PersonalQuotaRow,
  SSHKeyRecord,
  UserPreferences,
} from '../desktop/types'

export type PersonalTabId = 'account' | 'security' | 'ssh_keys' | 'display' | 'email' | 'quota' | 'others'

const props = defineProps<{
  open: boolean
  initialTab?: PersonalTabId
  username: string
  theme: ThemeMode
  shortcutCount: number
  onSaveTheme: (next: ThemeMode) => Promise<void>
  onSavePreferences: (prefs: Partial<UserPreferences>) => Promise<void>
  onResetShortcuts: () => Promise<void>
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const activeTab = ref<PersonalTabId>('account')
const loading = ref(false)
const saving = ref(false)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)
watch(okMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Personal')
    okMsg.value = null
  }
})

const personalData = ref<PersonalProfileResponse | null>(null)
const quotaRows = ref<PersonalQuotaRow[]>([])
const quotaLoading = ref(false)
const personalSSHKeys = ref<SSHKeyRecord[]>([])
const personalSSHAllowed = ref(true)
const personalSSHManageEnabled = ref(true)
const personalSSHLoading = ref(false)
const newSSHKeyLabel = ref('')
const newSSHKeyText = ref('')
const addingSSHKey = ref(false)

async function loadPersonalSSHKeys() {
  personalSSHLoading.value = true
  try {
    const res = await fetch('/api/v1/personal/ssh-keys', { cache: 'no-store' })
    if (res.ok) {
      const payload = (await res.json()) as { keys?: SSHKeyRecord[]; ssh_allowed?: boolean; manage_enabled?: boolean }
      personalSSHKeys.value = payload.keys || []
      personalSSHAllowed.value = payload.ssh_allowed !== false
      personalSSHManageEnabled.value = payload.manage_enabled !== false
    }
  } catch {
    // Ignore transient failure.
  } finally {
    personalSSHLoading.value = false
  }
}

async function addPersonalSSHKey() {
  if (!newSSHKeyText.value.trim()) return
  addingSSHKey.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/personal/ssh-keys', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ label: newSSHKeyLabel.value.trim(), public_key: newSSHKeyText.value.trim() }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    newSSHKeyLabel.value = ''
    newSSHKeyText.value = ''
    okMsg.value = 'SSH key added cleanly.'
    await loadPersonalSSHKeys()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to add SSH key'
  } finally {
    addingSSHKey.value = false
  }
}

async function deletePersonalSSHKey(id: string) {
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch(`/api/v1/personal/ssh-keys/${encodeURIComponent(id)}`, { method: 'DELETE' })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    okMsg.value = 'SSH key removed.'
    await loadPersonalSSHKeys()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to remove SSH key'
  }
}

function onPersonalPubFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  const f = input.files?.[0]
  if (!f) return
  void f.text().then((txt) => {
    newSSHKeyText.value = txt.trim()
    if (!newSSHKeyLabel.value.trim()) {
      newSSHKeyLabel.value = f.name.replace(/\.pub$/i, '')
    }
  })
}

// Editable Account fields
const draftDescription = ref('')
const draftEmail = ref('')

// Editable Preferences fields
const draftPrefs = ref<UserPreferences>({
  theme: 'light',
  desktop_shortcuts: [],
  enabled_widgets: { users: true, storage: true, health: true, resources: true, thermal: true },
  show_widgets: true,
  display_language: 'system',
  date_format: 'system',
  time_format: 'system',
  main_menu_style: 'fullscreen',
  desktop_icon_size: 'normal',
  icon_text_color: '#ffffff',
  custom_background: false,
  background_preset: 'default',
  background_fit: 'fill',
  background_image_data: '',
  email_accounts: [],
  resume_previous_session: false,
  taskbar_instant_preview: true,
  desktop_keyboard_shortcuts: true,
  disable_accessibility: false,
  browser_notifications: false,
})

// Sub-dialogs
const subModal = ref<'password' | 'login_history' | 'activity' | '2fa' | 'add_email' | null>(null)
const subSaving = ref(false)
const subErr = ref<string | null>(null)

// Change Password form
const curPass = ref('')
const newPass = ref('')
const confirmPass = ref('')
const pwTotpCode = ref('')

// 2FA setup/disable form
const totpSetup = ref<{ secret: string; otpauth_url: string } | null>(null)
const totpQrDataUrl = ref('')
const totpSecretCopied = ref(false)
const totpCode = ref('')
const disable2FAPass = ref('')
const emailInvalid = ref(false)

// Add Email Account form
const newEmailForm = ref<PersonalEmailAccount>({
  id: '',
  email: '',
  sender_name: '',
  provider: 'Custom SMTP',
  smtp_host: '',
  smtp_port: 587,
  use_tls: true,
})

const bgInputRef = ref<HTMLInputElement | null>(null)

const BG_PRESETS = [
  { id: 'default', label: 'PUQ-NAS Nebula (Default)', css: 'linear-gradient(135deg, #0b1426 0%, #172542 48%, #0d1b33 100%)' },
  { id: 'puq', label: 'PUQ-NAS Brand Obsidian', css: 'radial-gradient(ellipse 65% 55% at 50% 48%, rgba(116, 38, 204, 0.28), transparent 68%), linear-gradient(135deg, #050814 0%, #0f172a 50%, #090d1f 100%)' },
  { id: 'ocean', label: 'Ocean Horizon', css: 'linear-gradient(135deg, #082f49 0%, #0369a1 52%, #0f172a 100%)' },
  { id: 'aurora', label: 'Northern Aurora', css: 'linear-gradient(135deg, #064e3b 0%, #0e7490 50%, #1e1b4b 100%)' },
  { id: 'slate', label: 'Minimal Slate', css: 'linear-gradient(135deg, #0f172a 0%, #1e293b 55%, #334155 100%)' },
  { id: 'sunset', label: 'Alpine Sunset', css: 'linear-gradient(135deg, #3b0764 0%, #9a3412 52%, #1e293b 100%)' },
]

const bgPreviewStyle = computed(() => {
  if (draftPrefs.value.custom_background && draftPrefs.value.background_preset === 'custom' && draftPrefs.value.background_image_data) {
    return {
      backgroundImage: `url("${draftPrefs.value.background_image_data}")`,
      backgroundSize: draftPrefs.value.background_fit === 'fit' ? 'contain' : 'cover',
      backgroundPosition: 'center',
      backgroundRepeat: draftPrefs.value.background_fit === 'tile' ? 'repeat' : 'no-repeat',
    }
  }
  const preset = BG_PRESETS.find((p) => p.id === (draftPrefs.value.background_preset || 'default')) || BG_PRESETS[0]
  return { background: preset.css }
})

const systemDateLabel = computed(() => {
  const f = personalData.value?.system_regional.date_format || 'MM/dd/YYYY'
  return `${f} (System setting)`
})
const systemTimeLabel = computed(() => {
  const f = personalData.value?.system_regional.time_format === '12h' ? '12-hour time' : '24-hour time'
  return `${f} (System setting)`
})

watch(
  () => props.open,
  async (isOpen) => {
    if (!isOpen) {
      subModal.value = null
      return
    }
    activeTab.value = props.initialTab || 'account'
    errMsg.value = null
    okMsg.value = null
    subModal.value = null
    await loadAll()
  },
  { immediate: true },
)

watch(
  () => props.initialTab,
  (tab) => {
    if (tab && props.open) {
      activeTab.value = tab
      errMsg.value = null
      okMsg.value = null
    }
  },
)

watch(activeTab, (tab) => {
  if (!props.open) return
  if (tab === 'quota' && quotaRows.value.length === 0) {
    void loadQuota()
  } else if (tab === 'ssh_keys') {
    void loadPersonalSSHKeys()
  }
})

async function loadAll() {
  loading.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/user/personal', { cache: 'no-store' })
    const body = (await res.json()) as PersonalProfileResponse & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    personalData.value = body
    draftDescription.value = body.profile.description || ''
    draftEmail.value = body.profile.email || ''
    draftPrefs.value = {
      ...draftPrefs.value,
      ...body.preferences,
      email_accounts: [...(body.preferences?.email_accounts || [])],
      desktop_shortcuts: [...(body.preferences?.desktop_shortcuts || [])],
      enabled_widgets: {
        users: body.preferences?.enabled_widgets?.users ?? true,
        storage: body.preferences?.enabled_widgets?.storage ?? true,
        health: body.preferences?.enabled_widgets?.health ?? true,
        resources: body.preferences?.enabled_widgets?.resources ?? true,
        thermal: body.preferences?.enabled_widgets?.thermal ?? true,
      },
    }
    if (activeTab.value === 'quota') {
      await loadQuota()
    } else if (activeTab.value === 'ssh_keys') {
      await loadPersonalSSHKeys()
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load personal settings'
  } finally {
    loading.value = false
  }
}

async function loadQuota() {
  quotaLoading.value = true
  try {
    const res = await fetch('/api/v1/storage/personal/quota', { cache: 'no-store' })
    if (res.ok) {
      const data = (await res.json()) as { rows?: PersonalQuotaRow[] }
      quotaRows.value = data.rows || []
    }
  } catch {
    // Keep table empty on error
  } finally {
    quotaLoading.value = false
  }
}

function formatCapacity(bytes: number): string {
  if (!bytes || bytes <= 0) return '0.000 MB'
  const gb = 1024 ** 3
  const mb = 1024 ** 2
  if (bytes >= gb) return `${(bytes / gb).toFixed(2)} GB`
  return `${(bytes / mb).toFixed(3)} MB`
}

function formatLastChanged(iso?: string): string {
  if (!iso) return 'Not recorded'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleDateString()
}

async function pickTheme(next: ThemeMode) {
  if (saving.value) return
  draftPrefs.value.theme = next
  errMsg.value = null
  okMsg.value = null
  saving.value = true
  try {
    await props.onSaveTheme(next)
    okMsg.value = `Theme switched to ${next === 'light' ? 'Light' : 'Dark'}.`
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to save theme preference'
  } finally {
    saving.value = false
  }
}

async function handleResetShortcuts() {
  if (saving.value) return
  errMsg.value = null
  okMsg.value = null
  saving.value = true
  try {
    await props.onResetShortcuts()
    okMsg.value = 'Desktop shortcuts reset to allowed default.'
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to reset desktop shortcuts'
  } finally {
    saving.value = false
  }
}

function handleWallpaperSelect(evt: Event) {
  const input = evt.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (file.size > 1400 * 1024) {
    errMsg.value = 'Wallpaper image must be under 1.4 MiB'
    return
  }
  const reader = new FileReader()
  reader.onload = () => {
    if (typeof reader.result === 'string') {
      draftPrefs.value.custom_background = true
      draftPrefs.value.background_preset = 'custom'
      draftPrefs.value.background_image_data = reader.result
    }
  }
  reader.readAsDataURL(file)
}

async function applyAll() {
  if (saving.value) return
  errMsg.value = null
  okMsg.value = null
  emailInvalid.value = false
  const trimmedEmail = draftEmail.value.trim()
  if (trimmedEmail !== '' && !isValidEmail(trimmedEmail)) {
    emailInvalid.value = true
    activeTab.value = 'account'
    errMsg.value = 'Please enter a valid email address (for example: name@example.com).'
    return
  }
  saving.value = true
  try {
    const accRes = await fetch('/api/v1/user/personal/account', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        description: draftDescription.value,
        email: trimmedEmail,
      }),
    })
    const accBody = (await accRes.json()) as { error?: string }
    if (!accRes.ok) throw new Error(accBody.error || `HTTP ${accRes.status}`)

    await props.onSavePreferences({
      theme: draftPrefs.value.theme,
      display_language: draftPrefs.value.display_language,
      date_format: draftPrefs.value.date_format,
      time_format: draftPrefs.value.time_format,
      main_menu_style: draftPrefs.value.main_menu_style,
      desktop_icon_size: draftPrefs.value.desktop_icon_size,
      icon_text_color: draftPrefs.value.icon_text_color,
      custom_background: draftPrefs.value.custom_background,
      background_preset: draftPrefs.value.background_preset,
      background_fit: draftPrefs.value.background_fit,
      background_image_data: draftPrefs.value.background_preset === 'custom' ? draftPrefs.value.background_image_data : '',
      email_accounts: draftPrefs.value.email_accounts,
      resume_previous_session: draftPrefs.value.resume_previous_session,
      taskbar_instant_preview: draftPrefs.value.taskbar_instant_preview,
      desktop_keyboard_shortcuts: draftPrefs.value.desktop_keyboard_shortcuts,
      disable_accessibility: draftPrefs.value.disable_accessibility,
      browser_notifications: draftPrefs.value.browser_notifications,
    })

    if (draftPrefs.value.browser_notifications && typeof Notification !== 'undefined' && Notification.permission === 'default') {
      void Notification.requestPermission().catch(() => {})
    }

    okMsg.value = 'Personal settings saved and applied.'
    await loadAll()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to save personal settings'
  } finally {
    saving.value = false
  }
}

function openSubModal(kind: typeof subModal.value) {
  subErr.value = null
  subSaving.value = false
  curPass.value = ''
  newPass.value = ''
  confirmPass.value = ''
  pwTotpCode.value = ''
  totpSetup.value = null
  totpQrDataUrl.value = ''
  totpSecretCopied.value = false
  totpCode.value = ''
  disable2FAPass.value = ''
  subModal.value = kind
}

async function open2FAModal() {
  openSubModal('2fa')
  if (!personalData.value?.profile.two_fa_enabled) {
    subSaving.value = true
    try {
      const res = await fetch('/api/v1/user/personal/2fa/setup', { method: 'POST' })
      const body = (await res.json()) as { secret?: string; otpauth_url?: string; error?: string }
      if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
      totpSetup.value = { secret: body.secret || '', otpauth_url: body.otpauth_url || '' }
      if (totpSetup.value.otpauth_url) {
        totpQrDataUrl.value = await generateQRCodeDataURL(totpSetup.value.otpauth_url)
      }
    } catch (err) {
      subErr.value = err instanceof Error ? err.message : 'Failed to initialize 2FA setup'
    } finally {
      subSaving.value = false
    }
  }
}

async function copyTotpSecret() {
  if (!totpSetup.value?.secret || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(totpSetup.value.secret)
    totpSecretCopied.value = true
    setTimeout(() => {
      totpSecretCopied.value = false
    }, 2000)
  } catch {
    // Ignore clipboard failure
  }
}

async function submitPassword() {
  subErr.value = null
  if (!curPass.value) {
    subErr.value = 'Current password is required'
    return
  }
  if (newPass.value.length < 8) {
    subErr.value = 'New password must be at least 8 characters long'
    return
  }
  if (newPass.value !== confirmPass.value) {
    subErr.value = 'Passwords do not match'
    return
  }
  const normalizedPwTotp = normalizeTotpCode(pwTotpCode.value)
  if (personalData.value?.profile.two_fa_enabled && normalizedPwTotp.length !== 6) {
    subErr.value = 'Enter the 6-digit 2FA verification code'
    return
  }
  subSaving.value = true
  try {
    const res = await fetch('/api/v1/auth/change-password', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        current_password: curPass.value,
        new_password: newPass.value,
        totp_code: normalizedPwTotp || undefined,
      }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    subModal.value = null
    okMsg.value = 'Password updated inside encrypted vault.luks.'
    await loadAll()
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Failed to change password'
  } finally {
    subSaving.value = false
  }
}

async function submitVerify2FA() {
  subErr.value = null
  const normalized = normalizeTotpCode(totpCode.value)
  if (normalized.length !== 6) {
    subErr.value = 'Enter the 6-digit verification code from your authenticator app'
    return
  }
  subSaving.value = true
  try {
    const res = await fetch('/api/v1/user/personal/2fa/verify', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code: normalized }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    subModal.value = null
    okMsg.value = '2-Factor Authentication enabled.'
    await loadAll()
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Invalid verification code'
  } finally {
    subSaving.value = false
  }
}

async function submitDisable2FA() {
  subErr.value = null
  subSaving.value = true
  try {
    const res = await fetch('/api/v1/user/personal/2fa/disable', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ current_password: disable2FAPass.value }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    subModal.value = null
    okMsg.value = '2-Factor Authentication disabled.'
    await loadAll()
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Failed to disable 2FA'
  } finally {
    subSaving.value = false
  }
}

async function revokeOwnSession(id: string) {
  subErr.value = null
  subSaving.value = true
  try {
    const res = await fetch(`/api/v1/auth/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    await loadAll()
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Failed to disconnect session'
  } finally {
    subSaving.value = false
  }
}

async function revokeOtherOwnSessions() {
  subErr.value = null
  subSaving.value = true
  try {
    const res = await fetch('/api/v1/user/personal/sessions/revoke-others', { method: 'POST' })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    await loadAll()
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Failed to disconnect other sessions'
  } finally {
    subSaving.value = false
  }
}

async function signOutAllOwnSessions() {
  subErr.value = null
  subSaving.value = true
  try {
    await fetch('/api/v1/user/personal/sessions/revoke-others', { method: 'POST' })
    await fetch('/api/v1/auth/logout', { method: 'POST' })
    window.location.assign('/')
  } catch (err) {
    subErr.value = err instanceof Error ? err.message : 'Failed to sign out'
  } finally {
    subSaving.value = false
  }
}

function submitAddEmail() {
  subErr.value = null
  const email = (newEmailForm.value.email || '').trim()
  if (!isValidEmail(email)) {
    subErr.value = 'Please enter a valid email address (for example: user@example.com).'
    return
  }
  const list = [...(draftPrefs.value.email_accounts || [])]
  list.push({
    ...newEmailForm.value,
    id: `${email}-${Date.now()}`,
    email,
  })
  draftPrefs.value.email_accounts = list
  newEmailForm.value = { id: '', email: '', sender_name: '', provider: 'Custom SMTP', smtp_host: '', smtp_port: 587, use_tls: true }
  subModal.value = null
}

function removeEmailAccount(id: string) {
  draftPrefs.value.email_accounts = (draftPrefs.value.email_accounts || []).filter((a) => a.id !== id)
}
</script>

<template>
  <div
    v-if="open"
    class="relative flex h-full w-full flex-col overflow-hidden"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Applying settings...' : 'Loading personal profile...'" />

    <!-- Profile Banner -->
    <div
      class="flex items-center justify-between border-b px-5 py-2.5 shrink-0"
      style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
    >
      <div class="flex items-center gap-2.5">
        <div class="flex h-7 w-7 items-center justify-center rounded-full bg-[#e8f3ff] text-[#0077e6]">
          <User class="h-4 w-4" />
        </div>
        <div class="flex items-baseline gap-2">
          <span class="text-xs font-semibold">Signed in as</span>
          <span class="text-xs font-mono text-[#0077e6]">{{ username }}</span>
        </div>
      </div>
      <span class="text-[11px]" style="color: var(--puq-text-muted);">Account &amp; Workspace Preferences</span>
    </div>

      <!-- 6-Tab Navigation (ref-076..081) -->
      <div class="flex flex-wrap border-b px-5 gap-6 text-xs font-medium shrink-0" style="border-color: var(--puq-border);">
        <button
          v-for="tab in ([
            { id: 'account', label: 'Account' },
            { id: 'security', label: 'Security' },
            { id: 'ssh_keys', label: 'SSH Keys' },
            { id: 'display', label: 'Display Preferences' },
            { id: 'email', label: 'Email Delivery' },
            { id: 'quota', label: 'Quota' },
            { id: 'others', label: 'Others' },
          ] as const)"
          :key="tab.id"
          type="button"
          class="py-2.5 border-b-2 transition cursor-pointer whitespace-nowrap"
          :class="activeTab === tab.id ? 'border-[#0077e6] text-[#0077e6] font-semibold' : 'border-transparent'"
          :style="activeTab !== tab.id ? { color: 'var(--puq-text-muted)' } : undefined"
          @click="activeTab = tab.id; errMsg = null; okMsg = null"
        >
          {{ tab.label }}
        </button>
      </div>

      <!-- Tab Content -->
      <div class="flex-1 min-h-0 overflow-y-auto p-6 space-y-4 text-xs">
        <InlineErrorAlert :message="errMsg" />

        <!-- TAB 1: ACCOUNT (ref-076) -->
        <div v-if="activeTab === 'account'" class="max-w-lg space-y-4">
          <div class="grid grid-cols-[140px_1fr] items-center gap-4">
            <span style="color: var(--puq-text-muted);">Name:</span>
            <span class="font-mono font-semibold">{{ personalData?.profile.username || username }}</span>
          </div>

          <div class="grid grid-cols-[140px_1fr] items-center gap-4">
            <label for="personal-desc" style="color: var(--puq-text-muted);">Description:</label>
            <input
              id="personal-desc"
              v-model="draftDescription"
              type="text"
              class="w-full rounded-lg border px-3 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
            />
          </div>

          <div class="grid grid-cols-[140px_1fr] items-center gap-4">
            <label for="personal-email" style="color: var(--puq-text-muted);">Email:</label>
            <div class="flex items-center gap-2">
              <input
                id="personal-email"
                v-model="draftEmail"
                type="email"
                placeholder="name@example.com"
                class="w-full rounded-lg border px-3 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
                :class="emailInvalid ? 'border-rose-500' : ''"
                :style="emailInvalid ? { backgroundColor: 'var(--puq-bg-muted)' } : { backgroundColor: 'var(--puq-bg-muted)', borderColor: 'var(--puq-border-strong)' }"
                @input="emailInvalid = false"
              />
              <span title="Used for personal notifications and recovery prompts." class="text-[#0077e6] shrink-0">
                <Info class="h-4 w-4" />
              </span>
            </div>
          </div>

          <div class="grid grid-cols-[140px_1fr] items-center gap-4">
            <label for="personal-lang" style="color: var(--puq-text-muted);">Display language:</label>
            <select
              id="personal-lang"
              v-model="draftPrefs.display_language"
              class="w-full rounded-lg border px-3 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
            >
              <option value="system">System setting (English)</option>
              <option value="en">English</option>
            </select>
          </div>

          <div class="grid grid-cols-[140px_1fr] items-start gap-4 pt-1">
            <span class="pt-1" style="color: var(--puq-text-muted);">Password:</span>
            <div class="space-y-2.5">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="tracking-widest font-mono text-sm">&bull;&bull;&bull;&bull;&bull;&bull;&bull;&bull;</span>
                <span class="text-[11px]" style="color: var(--puq-text-muted);">
                  (Last changed: {{ formatLastChanged(personalData?.profile.password_changed_at) }})
                </span>
              </div>
              <div>
                <button
                  type="button"
                  :disabled="personalData?.profile.disallow_password_change"
                  class="rounded-md border px-3.5 py-1.5 text-xs font-medium hover:bg-black/5 disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer transition"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                  @click="openSubModal('password')"
                >
                  Change Password
                </button>
                <p v-if="personalData?.profile.disallow_password_change" class="text-[11px] text-amber-600 pt-1">
                  Password changes are restricted by administrator policy.
                </p>
              </div>
            </div>
          </div>
        </div>

        <!-- TAB 2: SECURITY (ref-077) -->
        <div v-else-if="activeTab === 'security'" class="space-y-5">
          <div class="space-y-2.5">
            <p class="text-xs" style="color: var(--puq-text-muted);">
              View your account activity, including current connections and login history.
            </p>
            <div class="flex items-center gap-2.5">
              <button
                type="button"
                class="rounded-md border px-3.5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer transition"
                style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                @click="openSubModal('login_history')"
              >
                Login History
              </button>
              <button
                type="button"
                class="rounded-md border px-3.5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer transition"
                style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                @click="openSubModal('activity')"
              >
                Account Activity
              </button>
            </div>
          </div>

          <div class="border-t pt-4 space-y-3" style="border-color: var(--puq-border);">
            <h4 class="text-xs font-semibold text-[#0077e6]">Sign-in Method</h4>
            <p class="text-[11px]" style="color: var(--puq-text-muted);">
              Enhance account sign-in experience and strengthen your account security using single-factor and two-factor authentication.
            </p>

            <div class="rounded-xl border divide-y overflow-hidden" style="border-color: var(--puq-border-strong);">
              <button
                type="button"
                class="w-full flex items-center justify-between gap-4 p-4 text-left hover:bg-black/5 transition cursor-pointer"
                @click="!personalData?.profile.disallow_password_change && openSubModal('password')"
              >
                <div class="flex items-start gap-3">
                  <CheckCircle2 class="h-4 w-4 text-[#0077e6] shrink-0 mt-0.5" />
                  <div class="space-y-1">
                    <div class="font-semibold">Single-Factor Authentication</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">
                      Sign in to PUQ-NAS using your encrypted account password.
                    </div>
                    <div class="text-[11px]">Sign-in method: <strong>Enter password</strong></div>
                  </div>
                </div>
                <ChevronRight class="h-4 w-4 shrink-0" style="color: var(--puq-text-muted);" />
              </button>

              <button
                type="button"
                class="w-full flex items-center justify-between gap-4 p-4 text-left hover:bg-black/5 transition cursor-pointer"
                @click="open2FAModal"
              >
                <div class="flex items-start gap-3">
                  <ShieldCheck
                    class="h-4 w-4 shrink-0 mt-0.5"
                    :class="personalData?.profile.two_fa_enabled ? 'text-emerald-500' : 'text-slate-400'"
                  />
                  <div class="space-y-1">
                    <div class="flex items-center gap-2">
                      <span class="font-semibold">2-Factor Authentication</span>
                      <span
                        class="rounded-full px-2 py-0.5 text-[10px] font-semibold"
                        :class="personalData?.profile.two_fa_enabled ? 'bg-emerald-500/15 text-emerald-600' : 'bg-slate-500/15 text-slate-500'"
                      >
                        {{ personalData?.profile.two_fa_enabled ? 'Enabled' : 'Disabled' }}
                      </span>
                    </div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">
                      Add an extra layer of security with an authenticator app (TOTP).
                    </div>
                  </div>
                </div>
                <ChevronRight class="h-4 w-4 shrink-0" style="color: var(--puq-text-muted);" />
              </button>
            </div>
          </div>
        </div>

        <!-- TAB 3: DISPLAY PREFERENCES (ref-078 + Light/Dark theme picker) -->
        <div v-else-if="activeTab === 'display'" class="space-y-5">
          <!-- Interface Theme -->
          <div class="space-y-2">
            <h4 class="text-xs font-semibold text-[#0077e6]">Interface Theme</h4>
            <div class="grid grid-cols-2 gap-3 max-w-md">
              <button
                type="button"
                class="flex items-center gap-3 rounded-xl border p-2.5 text-left transition cursor-pointer"
                :class="theme === 'light' ? 'border-[#0077e6] ring-2 ring-[#0077e6]/20 bg-[#e8f3ff]/40' : ''"
                :style="theme !== 'light' ? { borderColor: 'var(--puq-border-strong)' } : undefined"
                @click="pickTheme('light')"
              >
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-slate-200 bg-white text-[#0077e6]">
                  <Sun class="h-4 w-4" />
                </div>
                <div>
                  <div class="text-xs font-semibold">Light (Default)</div>
                  <div class="text-[10px]" style="color: var(--puq-text-muted);">Clean white surface</div>
                </div>
              </button>

              <button
                type="button"
                class="flex items-center gap-3 rounded-xl border p-2.5 text-left transition cursor-pointer"
                :class="theme === 'dark' ? 'border-[#0077e6] ring-2 ring-[#0077e6]/20 bg-[#e8f3ff]/10' : ''"
                :style="theme !== 'dark' ? { borderColor: 'var(--puq-border-strong)' } : undefined"
                @click="pickTheme('dark')"
              >
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-slate-700 bg-slate-900 text-sky-400">
                  <Moon class="h-4 w-4" />
                </div>
                <div>
                  <div class="text-xs font-semibold">Dark</div>
                  <div class="text-[10px]" style="color: var(--puq-text-muted);">Low-glare dark workspace</div>
                </div>
              </button>
            </div>
          </div>

          <!-- Date & Time Format -->
          <div class="border-t pt-4 space-y-3" style="border-color: var(--puq-border);">
            <h4 class="text-xs font-semibold text-[#0077e6]">Date &amp; Time Format</h4>
            <div class="max-w-md space-y-2.5">
              <div class="grid grid-cols-[150px_1fr] items-center gap-3">
                <span style="color: var(--puq-text-muted);">Date format:</span>
                <select
                  v-model="draftPrefs.date_format"
                  class="rounded-lg border px-2.5 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                >
                  <option value="system">{{ systemDateLabel }}</option>
                  <option value="YYYY/MM/DD">YYYY/MM/DD</option>
                  <option value="DD/MM/YYYY">DD/MM/YYYY</option>
                  <option value="MM/DD/YYYY">MM/DD/YYYY</option>
                  <option value="YYYY-MM-DD">YYYY-MM-DD</option>
                </select>
              </div>
              <div class="grid grid-cols-[150px_1fr] items-center gap-3">
                <span style="color: var(--puq-text-muted);">Time format:</span>
                <select
                  v-model="draftPrefs.time_format"
                  class="rounded-lg border px-2.5 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                >
                  <option value="system">{{ systemTimeLabel }}</option>
                  <option value="24h">24-hour time</option>
                  <option value="12h">12-hour time</option>
                </select>
              </div>
            </div>
          </div>

          <!-- Desktop -->
          <div class="border-t pt-4 space-y-3" style="border-color: var(--puq-border);">
            <h4 class="text-xs font-semibold text-[#0077e6]">Desktop</h4>
            <div class="max-w-lg space-y-2.5">
              <div class="grid grid-cols-[150px_1fr] items-center gap-3">
                <span style="color: var(--puq-text-muted);">Main menu style:</span>
                <select
                  v-model="draftPrefs.main_menu_style"
                  class="rounded-lg border px-2.5 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                >
                  <option value="fullscreen">Fullscreen</option>
                  <option value="compact">Compact launcher</option>
                </select>
              </div>
              <div class="grid grid-cols-[150px_1fr] items-center gap-3">
                <span style="color: var(--puq-text-muted);">Desktop icon size:</span>
                <select
                  v-model="draftPrefs.desktop_icon_size"
                  class="rounded-lg border px-2.5 py-1.5 text-xs focus:border-[#0077e6] focus:outline-none"
                  style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                >
                  <option value="normal">Normal (64x64)</option>
                  <option value="small">Small (48x48)</option>
                </select>
              </div>
              <div class="grid grid-cols-[150px_1fr] items-center gap-3">
                <span style="color: var(--puq-text-muted);">Text color:</span>
                <div class="flex items-center gap-2">
                  <input
                    v-model="draftPrefs.icon_text_color"
                    type="color"
                    class="h-7 w-9 rounded border cursor-pointer bg-transparent"
                    style="border-color: var(--puq-border-strong);"
                  />
                  <span class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ draftPrefs.icon_text_color }}</span>
                </div>
              </div>

              <label class="inline-flex items-center gap-2 pt-1 cursor-pointer">
                <input v-model="draftPrefs.custom_background" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Customize background</span>
              </label>

              <div class="flex items-start gap-4 pt-1">
                <div
                  class="h-24 w-40 rounded-lg border shrink-0 shadow-inner"
                  :style="{ ...bgPreviewStyle, borderColor: 'var(--puq-border-strong)' }"
                />
                <div class="flex-1 space-y-2">
                  <select
                    v-model="draftPrefs.background_preset"
                    :disabled="!draftPrefs.custom_background"
                    class="w-full rounded-lg border px-2.5 py-1.5 text-xs disabled:opacity-50"
                    style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                  >
                    <option v-for="p in BG_PRESETS" :key="p.id" :value="p.id">{{ p.label }}</option>
                    <option value="custom">Uploaded Image</option>
                  </select>
                  <div class="flex items-center gap-2">
                    <input ref="bgInputRef" type="file" accept="image/*" class="hidden" @change="handleWallpaperSelect" />
                    <button
                      type="button"
                      :disabled="!draftPrefs.custom_background"
                      class="inline-flex items-center gap-1.5 rounded-md border px-3 py-1 text-xs font-medium hover:bg-black/5 disabled:opacity-50 cursor-pointer"
                      style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                      @click="bgInputRef?.click()"
                    >
                      <Upload class="h-3 w-3" />
                      <span>Select image</span>
                    </button>
                    <select
                      v-model="draftPrefs.background_fit"
                      :disabled="!draftPrefs.custom_background"
                      class="rounded-lg border px-2.5 py-1 text-xs disabled:opacity-50"
                      style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
                    >
                      <option value="fill">Fill</option>
                      <option value="fit">Fit</option>
                      <option value="stretch">Stretch</option>
                      <option value="center">Center</option>
                      <option value="tile">Tile</option>
                    </select>
                  </div>
                </div>
              </div>

              <div class="flex items-center justify-between pt-2">
                <span class="text-[11px]" style="color: var(--puq-text-muted);">
                  Desktop shortcuts active: {{ shortcutCount }}
                </span>
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[11px] font-medium hover:bg-black/5 cursor-pointer"
                  style="border-color: var(--puq-border-strong);"
                  @click="handleResetShortcuts"
                >
                  <RotateCcw class="h-3 w-3" />
                  <span>Reset Shortcuts</span>
                </button>
              </div>
            </div>
          </div>
        </div>

        <!-- TAB 4: EMAIL DELIVERY (ref-079) -->
        <div v-else-if="activeTab === 'email'" class="space-y-4">
          <p class="text-xs leading-relaxed" style="color: var(--puq-text-muted);">
            Add email accounts to your profile for sending files as attachments in File Manager or notifications in PUQ Apps.
          </p>
          <div>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-md border px-3.5 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer transition"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
              @click="openSubModal('add_email')"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Add</span>
            </button>
          </div>

          <div v-if="(draftPrefs.email_accounts?.length ?? 0) > 0" class="rounded-xl border divide-y overflow-hidden" style="border-color: var(--puq-border-strong);">
            <div
              v-for="acct in draftPrefs.email_accounts"
              :key="acct.id"
              class="flex items-center justify-between gap-3 px-4 py-2.5"
            >
              <div class="flex items-center gap-2.5 min-w-0">
                <Mail class="h-4 w-4 text-[#0077e6] shrink-0" />
                <div class="min-w-0">
                  <div class="font-medium truncate">{{ acct.email }}</div>
                  <div class="text-[11px] truncate" style="color: var(--puq-text-muted);">
                    {{ acct.sender_name || username }} &middot; {{ acct.smtp_host || 'Default relay' }}:{{ acct.smtp_port || 587 }}
                  </div>
                </div>
              </div>
              <button
                type="button"
                title="Remove account"
                class="rounded p-1 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                @click="removeEmailAccount(acct.id)"
              >
                <Trash2 class="h-3.5 w-3.5" />
              </button>
            </div>
          </div>
          <div v-else class="rounded-xl border border-dashed p-6 text-center text-[11px]" style="border-color: var(--puq-border-strong); color: var(--puq-text-muted);">
            No personal email accounts configured yet. Click Add to configure an account, then click Apply to save.
          </div>
        </div>

        <!-- TAB 5: QUOTA (ref-080) -->
        <div v-else-if="activeTab === 'quota'" class="space-y-3">
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border-strong);">
            <table class="w-full text-left border-collapse">
              <thead class="puq-table-head text-[11px]">
                <tr>
                  <th class="px-3.5 py-2 font-semibold">Volume / Shared Folder</th>
                  <th class="px-3.5 py-2 font-semibold">Shared Folder Quota</th>
                  <th class="px-3.5 py-2 font-semibold">Shared Folder Size</th>
                  <th class="px-3.5 py-2 font-semibold">User Quota</th>
                  <th class="px-3.5 py-2 font-semibold">Used Capacity</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-if="quotaLoading">
                  <td colspan="5" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">Loading quota summary...</td>
                </tr>
                <tr v-else-if="quotaRows.length === 0">
                  <td colspan="5" class="px-4 py-6 text-center" style="color: var(--puq-text-muted);">No accessible shared folders or quota records found for this user.</td>
                </tr>
                <tr v-for="(row, idx) in quotaRows" :key="idx" class="hover:bg-black/5">
                  <td class="px-3.5 py-2 font-medium flex items-center gap-2">
                    <HardDrive class="h-3.5 w-3.5 text-[#0077e6] shrink-0" />
                    <span>{{ row.volume_name || row.volume_id }} / {{ row.share_name }}</span>
                  </td>
                  <td class="px-3.5 py-2 font-mono">{{ row.folder_quota_bytes > 0 ? formatCapacity(row.folder_quota_bytes) : 'No Limit' }}</td>
                  <td class="px-3.5 py-2 font-mono">{{ formatCapacity(row.folder_used_bytes) }}</td>
                  <td class="px-3.5 py-2 font-mono">{{ row.user_quota_bytes > 0 ? formatCapacity(row.user_quota_bytes) : 'No Limit' }}</td>
                  <td class="px-3.5 py-2 font-mono">{{ formatCapacity(row.user_used_bytes) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- TAB: SSH KEYS (TASK-051) -->
        <div v-else-if="activeTab === 'ssh_keys'" class="space-y-4">
          <div v-if="!personalSSHAllowed || !personalSSHManageEnabled" class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-800 dark:text-amber-200">
            {{ !personalSSHManageEnabled ? 'Personal SSH key management is disabled by the system administrator.' : 'SSH access is not enabled for your account.' }}
          </div>
          <template v-else>
            <div class="rounded-xl border p-4 space-y-3" style="border-color: var(--puq-border-strong);">
              <div class="font-semibold">Add Public SSH Key</div>
              <div class="grid gap-2 sm:grid-cols-2">
                <input v-model="newSSHKeyLabel" type="text" placeholder="Label (e.g. Work Laptop)" class="rounded-lg border px-3 py-1.5 text-xs bg-transparent" style="border-color: var(--puq-border-strong);" />
                <input type="file" accept=".pub" class="text-[11px]" @change="onPersonalPubFileChange" />
              </div>
              <textarea v-model="newSSHKeyText" rows="2" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA..." class="w-full rounded-lg border px-3 py-2 font-mono text-[11px] bg-transparent" style="border-color: var(--puq-border-strong);" />
              <div class="flex justify-end">
                <ActionButton size="xs" variant="primary" :loading="addingSSHKey" :disabled="!newSSHKeyText.trim()" @click="addPersonalSSHKey()">Add SSH Key</ActionButton>
              </div>
            </div>
            <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border-strong);">
              <table class="w-full text-left border-collapse text-xs">
                <thead class="puq-table-head text-[11px]">
                  <tr>
                    <th class="px-3.5 py-2 font-semibold">Label</th>
                    <th class="px-3.5 py-2 font-semibold">Type</th>
                    <th class="px-3.5 py-2 font-semibold">SHA256 Fingerprint</th>
                    <th class="px-3.5 py-2 font-semibold text-right">Action</th>
                  </tr>
                </thead>
                <tbody class="divide-y" style="border-color: var(--puq-border);">
                  <tr v-if="personalSSHLoading"><td colspan="4" class="px-4 py-4 text-center" style="color: var(--puq-text-muted);">Loading SSH keys...</td></tr>
                  <tr v-else-if="personalSSHKeys.length === 0"><td colspan="4" class="px-4 py-4 text-center" style="color: var(--puq-text-muted);">No personal SSH keys added yet.</td></tr>
                  <tr v-for="k in personalSSHKeys" :key="k.id">
                    <td class="px-3.5 py-2 font-medium">{{ k.label }}</td>
                    <td class="px-3.5 py-2 font-mono">{{ k.key_type }}</td>
                    <td class="px-3.5 py-2 font-mono text-[11px]">{{ k.fingerprint }}</td>
                    <td class="px-3.5 py-2 text-right">
                      <ActionButton size="xs" variant="danger" @click="deletePersonalSSHKey(k.id)">Delete</ActionButton>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
        </div>

        <!-- TAB 6: OTHERS (ref-081) -->
        <div v-else class="space-y-3.5 pt-1">
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="draftPrefs.resume_previous_session" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span>Resume PUQ-NAS to my previous logout status when signed in</span>
          </label>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="draftPrefs.taskbar_instant_preview" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span>Enable instant preview on taskbar</span>
          </label>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="draftPrefs.desktop_keyboard_shortcuts" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span>Enable desktop keyboard shortcuts</span>
          </label>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="draftPrefs.disable_accessibility" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span>Disable accessibility (no auditory cues available)</span>
          </label>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="draftPrefs.browser_notifications" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
            <span>Enable browser desktop notifications</span>
          </label>
        </div>
      </div>

      <!-- Footer Cancel / Apply -->
      <div
        class="flex items-center justify-end gap-2.5 border-t px-5 py-3 shrink-0"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);"
      >
        <button
          type="button"
          class="rounded-md border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
          style="border-color: var(--puq-border-strong);"
          @click="emit('close')"
        >
          Cancel
        </button>
        <button
          type="button"
          class="rounded-md bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] transition cursor-pointer"
          @click="applyAll"
        >
          Apply
        </button>
      </div>

      <!-- SUB-MODALS (Change Password / Login History / Account Activity / 2FA / Add Email) -->
      <div
        v-if="subModal"
        class="fixed inset-0 z-[85] flex items-center justify-center bg-slate-950/35 p-4"
        @click.self="!subSaving && (subModal = null)"
      >
        <div
          class="relative w-full max-w-md rounded-xl border p-5 shadow-2xl space-y-3.5 text-xs"
          style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
        >
          <WindowLoaderOverlay :loading="subSaving" label="Processing..." />
          <div class="flex items-center justify-between border-b pb-2.5" style="border-color: var(--puq-border);">
            <h4 class="font-semibold text-sm flex items-center gap-2">
              <KeyRound v-if="subModal === 'password'" class="h-4 w-4 text-[#0077e6]" />
              <Shield v-else-if="subModal === '2fa'" class="h-4 w-4 text-[#0077e6]" />
              <Monitor v-else-if="subModal === 'activity' || subModal === 'login_history'" class="h-4 w-4 text-[#0077e6]" />
              <Mail v-else class="h-4 w-4 text-[#0077e6]" />
              <span>
                {{
                  subModal === 'password'
                    ? 'Change Password'
                    : subModal === 'login_history'
                      ? 'Login History'
                      : subModal === 'activity'
                        ? 'Account Activity (Current Sessions)'
                        : subModal === '2fa'
                          ? '2-Factor Authentication'
                          : 'Add Email Account'
                }}
              </span>
            </h4>
            <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="subModal = null">
              <X class="h-4 w-4" />
            </button>
          </div>

          <InlineErrorAlert :message="subErr" />

          <!-- Change Password Sub-Dialog -->
          <form v-if="subModal === 'password'" class="space-y-3" @submit.prevent="submitPassword">
            <label class="block space-y-1">
              <span>Current password</span>
              <input v-model="curPass" type="password" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <label class="block space-y-1">
              <span>New password</span>
              <input v-model="newPass" type="password" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <label class="block space-y-1">
              <span>Confirm new password</span>
              <input v-model="confirmPass" type="password" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <label v-if="personalData?.profile.two_fa_enabled" class="block space-y-1">
              <span>2FA verification code (6 digits)</span>
              <input v-model="pwTotpCode" type="text" inputmode="numeric" maxlength="7" placeholder="000000" class="w-full rounded-lg border px-3 py-1.5 font-mono tracking-widest" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <div class="flex justify-end gap-2 pt-2">
              <button type="button" class="rounded-md border px-3.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Cancel</button>
              <button type="submit" class="rounded-md bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer">Save</button>
            </div>
          </form>

          <!-- Login History Sub-Dialog -->
          <div v-else-if="subModal === 'login_history'" class="space-y-3">
            <div class="max-h-64 overflow-y-auto rounded-lg border divide-y" style="border-color: var(--puq-border-strong);">
              <div
                v-for="(item, idx) in personalData?.login_history || []"
                :key="idx"
                class="px-3 py-2 flex items-center justify-between gap-2"
              >
                <div class="min-w-0">
                  <div class="font-medium truncate">{{ item.client_ip }} &middot; {{ item.protocol }}</div>
                  <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ item.timestamp }}</div>
                </div>
                <span :class="item.success ? 'text-emerald-600' : 'text-rose-500'" class="font-semibold shrink-0">
                  {{ item.success ? 'Success' : 'Failed' }}
                </span>
              </div>
              <div v-if="(personalData?.login_history?.length ?? 0) === 0" class="p-4 text-center" style="color: var(--puq-text-muted);">
                No recent login events recorded in this boot session.
              </div>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <button
                  v-if="(personalData?.active_sessions || []).some((s) => !s.is_current)"
                  type="button"
                  class="rounded-md border border-rose-500/40 px-3 py-1.5 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                  @click="revokeOtherOwnSessions"
                >
                  Sign Out Other Sessions
                </button>
                <button
                  type="button"
                  class="rounded-md border border-rose-500/40 px-3 py-1.5 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                  @click="signOutAllOwnSessions"
                >
                  Sign Out All
                </button>
              </div>
              <button type="button" class="rounded-md border px-4 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Close</button>
            </div>
          </div>

          <!-- Account Activity Sub-Dialog -->
          <div v-else-if="subModal === 'activity'" class="space-y-3">
            <div class="max-h-64 overflow-y-auto rounded-lg border divide-y" style="border-color: var(--puq-border-strong);">
              <div
                v-for="s in personalData?.active_sessions || []"
                :key="s.id"
                class="px-3 py-2 flex items-center justify-between gap-2"
              >
                <div class="min-w-0">
                  <div class="font-medium truncate">{{ s.client_ip }} ({{ s.protocol }})</div>
                  <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ s.connected_at }}</div>
                </div>
                <span v-if="s.is_current" class="text-[11px] font-mono text-[#0077e6]">Current</span>
                <button
                  v-else
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                  @click="revokeOwnSession(s.id)"
                >
                  Sign Out
                </button>
              </div>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <button
                  v-if="(personalData?.active_sessions || []).some((s) => !s.is_current)"
                  type="button"
                  class="rounded-md border border-rose-500/40 px-3 py-1.5 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                  @click="revokeOtherOwnSessions"
                >
                  Sign Out Other Sessions
                </button>
                <button
                  type="button"
                  class="rounded-md border border-rose-500/40 px-3 py-1.5 text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                  @click="signOutAllOwnSessions"
                >
                  Sign Out All
                </button>
              </div>
              <button type="button" class="rounded-md border px-4 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Close</button>
            </div>
          </div>

          <!-- 2FA Sub-Dialog -->
          <div v-else-if="subModal === '2fa'" class="space-y-3">
            <template v-if="personalData?.profile.two_fa_enabled">
              <p style="color: var(--puq-text-muted);">
                2-Factor Authentication is currently enabled. Enter your current password to disable it.
              </p>
              <input v-model="disable2FAPass" type="password" placeholder="Current password" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
              <div class="flex justify-end gap-2">
                <button type="button" class="rounded-md border px-3.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Cancel</button>
                <button type="button" class="rounded-md bg-rose-600 px-4 py-1.5 text-white font-semibold cursor-pointer" @click="submitDisable2FA">Disable 2FA</button>
              </div>
            </template>
            <template v-else>
              <p style="color: var(--puq-text-muted);">
                Scan this QR code with your authenticator app (or enter the secret key manually), then enter the 6-digit verification code:
              </p>
              <div v-if="totpSetup" class="flex flex-col sm:flex-row items-center gap-4 rounded-xl border p-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);">
                <div v-if="totpQrDataUrl" class="shrink-0 rounded-xl border border-slate-200 bg-white p-2 shadow-sm">
                  <img :src="totpQrDataUrl" alt="TOTP QR Code" class="h-36 w-36 block" />
                </div>
                <div class="min-w-0 flex-1 space-y-2 text-[11px]">
                  <div class="flex items-center justify-between gap-2">
                    <span class="font-semibold" style="color: var(--puq-text-muted);">Manual Setup Key</span>
                    <button
                      type="button"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[10px] hover:bg-black/5 cursor-pointer"
                      style="border-color: var(--puq-border-strong);"
                      @click="copyTotpSecret"
                    >
                      <Copy class="h-3 w-3" />
                      <span>{{ totpSecretCopied ? 'Copied' : 'Copy' }}</span>
                    </button>
                  </div>
                  <div class="rounded border px-2.5 py-1.5 font-mono text-xs tracking-wider break-all select-all" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
                    {{ totpSetup.secret }}
                  </div>
                  <div class="text-[10px] leading-relaxed" style="color: var(--puq-text-muted);">
                    Compatible with any standard TOTP app (Google Authenticator, Microsoft Authenticator, Aegis, 1Password).
                  </div>
                </div>
              </div>
              <input
                v-model="totpCode"
                type="text"
                inputmode="numeric"
                maxlength="7"
                placeholder="Enter 6-digit verification code"
                class="w-full rounded-lg border px-3 py-1.5 font-mono tracking-widest"
                style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);"
              />
              <div class="flex justify-end gap-2">
                <button type="button" class="rounded-md border px-3.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Cancel</button>
                <button type="button" class="rounded-md bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer" @click="submitVerify2FA">Verify &amp; Enable</button>
              </div>
            </template>
          </div>

          <!-- Add Email Sub-Dialog -->
          <form v-else-if="subModal === 'add_email'" class="space-y-3" @submit.prevent="submitAddEmail">
            <label class="block space-y-1">
              <span>Email address *</span>
              <input v-model="newEmailForm.email" type="email" placeholder="user@example.com" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <label class="block space-y-1">
              <span>Sender name</span>
              <input v-model="newEmailForm.sender_name" type="text" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
            </label>
            <div class="grid grid-cols-[1fr_90px] gap-2">
              <label class="block space-y-1">
                <span>SMTP server</span>
                <input v-model="newEmailForm.smtp_host" type="text" placeholder="smtp.example.com" class="w-full rounded-lg border px-3 py-1.5" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
              </label>
              <label class="block space-y-1">
                <span>Port</span>
                <input v-model.number="newEmailForm.smtp_port" type="number" class="w-full rounded-lg border px-3 py-1.5 font-mono" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong);" />
              </label>
            </div>
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input v-model="newEmailForm.use_tls" type="checkbox" class="accent-[#0077e6]" />
              <span>Enable secure TLS connection</span>
            </label>
            <div class="flex justify-end gap-2 pt-2">
              <button type="button" class="rounded-md border px-3.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="subModal = null">Cancel</button>
              <button type="submit" class="rounded-md bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer">Add Account</button>
            </div>
          </form>
        </div>
      </div>
  </div>
</template>
