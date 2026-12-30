<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  AlertTriangle,
  KeyRound,
  LogOut,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  Trash2,
  Users,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import { isValidEmail, normalizeTotpCode } from '../utils/validation'
import { generateQRCodeDataURL } from '../utils/qrcode'
import { onServerEvent } from '../desktop/useEventStream'
import type {
  AuthPolicy,
  IdentityGroup,
  IdentityUserView,
  QuotaSpec,
  SharedFolderView,
  SpeedLimitSpec,
  StorageLocationsOverview,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-storage-locations'): void
}>()

const APP_LABELS: Record<string, string> = {
  web_ui: 'PUQ-NAS Web Desktop',
  file_manager: 'File Manager',
  widgets: 'Desktop Widgets Panel',
  resource_monitor: 'Resource Monitor',
  log_center: 'Log Center',
  storage_manager: 'Storage Manager',
  control_panel: 'Control Panel',
  app_center: 'App Center',
  container_manager: 'Container Manager',
  virtual_machine_manager: 'Virtual Machine Manager',
  smb: 'SMB (Windows File Service)',
  sftp: 'SFTP (SSH File Transfer)',
  ftp: 'FTP / FTPS',
  rsync: 'Rsync',
  webdav: 'WebDAV',
  ssh: 'SSH & Web Shell (Terminal)',
}
const APP_IDS = Object.keys(APP_LABELS)
const appIDs = ref<string[]>(APP_IDS)
const appLabels = ref<Record<string, string>>({ ...APP_LABELS })
const SPEED_SERVICES = [
  { id: 'file_manager', label: 'File Manager' },
  { id: 'ftp', label: 'FTP' },
  { id: 'rsync', label: 'Rsync' },
  { id: 'webdav', label: 'WebDAV' },
]

const activeTab = ref<'user' | 'group' | 'advanced'>('user')
const users = ref<IdentityUserView[]>([])
const groups = ref<IdentityGroup[]>([])
const sharedFolders = ref<SharedFolderView[]>([])
const userHomeOv = ref<StorageLocationsOverview | null>(null)
const policy = ref<AuthPolicy>({
  password_settings: {
    allow_non_admin_email_reset: false,
    force_change_after_admin_reset: false,
    apply_strength_rules: true,
    exclude_name_and_description: true,
    require_mixed_case: true,
    require_numeric: true,
    require_special_char: false,
    exclude_common_passwords: false,
    min_length: 8,
    enable_password_history: false,
    password_history_count: 1,
  },
  password_expiration: {
    enabled: false,
    max_valid_days: 30,
    enable_min_valid_days: false,
    min_valid_days: 1,
    enable_prompt_days: false,
    prompt_days_before: 7,
    allow_change_after_expiry: true,
    send_expiry_emails: false,
    send_at_hour: 0,
    send_at_minute: 0,
    days_before_notify: 7,
  },
})

const loading = ref(true)
const initialized = ref(false)
const err = ref<string | null>(null)
const modalErr = ref<string | null>(null)
const notice = ref<string | null>(null)
watch(notice, (v) => {
  if (v) {
    pushSuccess(v, 'Users & Groups')
    notice.value = null
  }
})
const userFilter = ref('')
const groupFilter = ref('')
const selectedUsername = ref<string | null>(null)
const selectedGroupName = ref<string | null>(null)
const savingPolicy = ref(false)
const userHomeSaving = ref(false)
const userHomeEnabledDraft = ref(false)
const confirmUserHomeChange = ref<{ targetEnabled: boolean; busy: boolean } | null>(null)
const generatingPw = ref(false)
const signingOut = ref(false)

// 7-Step User Creation Wizard (TASK-008 ref-026..037).
const userWizard = ref<{
  step: 1 | 2 | 3 | 4 | 5 | 6 | 7
  username: string
  description: string
  email: string
  password: string
  confirmPassword: string
  sendMail: boolean
  disallowChange: boolean
  groups: string[]
  folder_perms: Record<string, string>
  quotas: Record<string, QuotaSpec>
  app_perms: Record<string, string>
  speed_limits: Record<string, SpeedLimitSpec>
  saving: boolean
} | null>(null)
const passwordGenModal = ref<{ target: 'wizard' | 'edit'; generated: string } | null>(null)

// 6-Tab Edit User Modal (ref-052..057).
const editUserModal = ref<{
  user: IdentityUserView
  tab: 'info' | 'groups' | 'permissions' | 'quota' | 'applications' | 'speed_limit' | 'ssh_keys'
  description: string
  email: string
  disallow_password_change: boolean
  deactivate_enabled: boolean
  deactivate_mode: 'immediately' | 'after'
  deactivate_after: string
  showChangePw: boolean
  newPassword: string
  confirmPassword: string
  twoFAEnabled: boolean
  twoFASetupOpen: boolean
  twoFASecret: string
  twoFAQrDataUrl: string
  twoFACode: string
  twoFABusy: boolean
  groups: string[]
  folder_perms: Record<string, string>
  quotas: Record<string, QuotaSpec>
  app_perms: Record<string, string>
  speed_limits: Record<string, SpeedLimitSpec>
  saving: boolean
} | null>(null)

const userSSHKeys = ref<Array<{ id: string; label: string; key_type: string; fingerprint: string; created_at: string }>>([])
const userSSHKeysLoading = ref(false)
async function loadUserSSHKeys(username: string) {
  userSSHKeysLoading.value = true
  try {
    const res = await fetch(`/api/v1/users/${encodeURIComponent(username)}/ssh-keys`, { cache: 'no-store' })
    if (res.ok) {
      const payload = (await res.json()) as { keys?: Array<{ id: string; label: string; key_type: string; fingerprint: string; created_at: string }> }
      userSSHKeys.value = payload.keys || []
    }
  } catch {
    // Ignore transient failure.
  } finally {
    userSSHKeysLoading.value = false
  }
}
async function revokeUserSSHKey(username: string, id: string) {
  const res = await fetch(`/api/v1/users/${encodeURIComponent(username)}/ssh-keys/${encodeURIComponent(id)}`, { method: 'DELETE' })
  if (res.ok) {
    await loadUserSSHKeys(username)
  }
}

// 7-Step Group Creation Wizard (ref-038..045).
const groupWizard = ref<{
  step: 1 | 2 | 3 | 4 | 5 | 6 | 7
  name: string
  description: string
  members: string[]
  memberSearch: string
  folder_perms: Record<string, string>
  quotas: Record<string, QuotaSpec>
  app_perms: Record<string, string>
  speed_limits: Record<string, SpeedLimitSpec>
  saving: boolean
} | null>(null)

// 6-Tab Edit Group Modal (ref-046..051).
const editGroupModal = ref<{
  group: IdentityGroup
  tab: 'info' | 'members' | 'permissions' | 'quota' | 'applications' | 'speed_limit'
  description: string
  members: string[]
  memberSearch: string
  folder_perms: Record<string, string>
  quotas: Record<string, QuotaSpec>
  app_perms: Record<string, string>
  speed_limits: Record<string, SpeedLimitSpec>
  saving: boolean
} | null>(null)

// Delete Confirm Modal.
const confirmDelete = ref<{ kind: 'user' | 'group'; name: string; busy: boolean } | null>(null)

const selectedUser = computed(() => users.value.find((u) => u.username === selectedUsername.value) || null)
const selectedGroup = computed(() => groups.value.find((g) => g.name === selectedGroupName.value) || null)
const userHomeRole = computed(() => userHomeOv.value?.roles.find((r) => r.role === 'user_home') || null)

const filteredUsers = computed(() => {
  const q = userFilter.value.trim().toLowerCase()
  if (!q) return users.value
  return users.value.filter(
    (u) =>
      u.username.toLowerCase().includes(q) ||
      (u.email || '').toLowerCase().includes(q) ||
      (u.description || '').toLowerCase().includes(q),
  )
})

const filteredGroups = computed(() => {
  const q = groupFilter.value.trim().toLowerCase()
  if (!q) return groups.value
  return groups.value.filter((g) => g.name.toLowerCase().includes(q) || (g.description || '').toLowerCase().includes(q))
})

const quotaTargets = computed(() => {
  const list: Array<{ key: string; label: string; kind: 'home' | 'share' }> = []
  if (userHomeOv.value?.user_home_enabled && userHomeRole.value?.volume_name) {
    list.push({ key: 'user_home', label: `User Home (${userHomeRole.value.volume_name})`, kind: 'home' })
  }
  for (const sf of sharedFolders.value) {
    list.push({ key: `share:${sf.id}`, label: `${sf.name} (${sf.volume_name})`, kind: 'share' })
  }
  return list
})

function fmtBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return 'No limit'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function fmtUsedBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  return fmtBytes(bytes)
}

function resolveGroupFolderPerm(groupNames: string[], folderId: string): string {
  const vals = groupNames.map((gn) => groups.value.find((g) => g.name === gn)?.folder_perms?.[folderId]).filter(Boolean) as string[]
  if (vals.includes('no_access')) return 'no_access'
  if (vals.includes('read_write')) return 'read_write'
  if (vals.includes('read_only')) return 'read_only'
  return ''
}

function resolveFolderPreview(userPerms: Record<string, string>, groupNames: string[], folderId: string): string {
  const cands: string[] = []
  if (userPerms[folderId]) cands.push(userPerms[folderId])
  const gp = resolveGroupFolderPerm(groupNames, folderId)
  if (gp) cands.push(gp)
  if (cands.length === 0 || cands.includes('no_access')) return 'no_access'
  if (cands.includes('read_write')) return 'read_write'
  if (cands.includes('read_only')) return 'read_only'
  return 'no_access'
}

function resolveGroupAppPerm(groupNames: string[], appId: string): string {
  const vals = groupNames.map((gn) => groups.value.find((g) => g.name === gn)?.app_perms?.[appId]).filter(Boolean) as string[]
  if (vals.includes('deny')) return 'deny'
  if (vals.includes('allow')) return 'allow'
  return ''
}

function resolveAppPreview(userPerms: Record<string, string>, groupNames: string[], appId: string): string {
  if (groupNames.includes('administrators')) return 'allow'
  const cands: string[] = []
  if (userPerms[appId]) cands.push(userPerms[appId])
  const gp = resolveGroupAppPerm(groupNames, appId)
  if (gp) cands.push(gp)
  if (cands.includes('deny')) return 'deny'
  if (cands.includes('allow')) return 'allow'
  return 'deny'
}

function resolveGroupQuotaBytes(groupNames: string[], targetKey: string): number {
  let minBytes = 0
  for (const gn of groupNames) {
    const q = groups.value.find((g) => g.name === gn)?.quotas?.[targetKey]
    if (q && q.bytes > 0 && (minBytes === 0 || q.bytes < minBytes)) minBytes = q.bytes
  }
  return minBytes
}

function quotaInputBytes(spec?: QuotaSpec): number {
  if (!spec || !spec.value || spec.value <= 0) return 0
  const mult = spec.unit === 'TB' ? 1024 ** 4 : spec.unit === 'MB' ? 1024 ** 2 : 1024 ** 3
  return Math.round(spec.value * mult)
}

function resolveEffectiveQuotaBytes(userQuotas: Record<string, QuotaSpec>, groupNames: string[], targetKey: string): number {
  const ub = quotaInputBytes(userQuotas[targetKey])
  if (ub > 0) return ub
  return resolveGroupQuotaBytes(groupNames, targetKey)
}

function resolveSpeedPreview(userSpeeds: Record<string, SpeedLimitSpec>, groupNames: string[], serviceId: string): SpeedLimitSpec {
  const us = userSpeeds[serviceId]
  if (us && (us.mode === 'cap' || us.mode === 'advanced')) return us
  let up = 0
  let down = 0
  for (const gn of groupNames) {
    const gs = groups.value.find((g) => g.name === gn)?.speed_limits?.[serviceId]
    if (!gs) continue
    if (gs.upload_mbps > 0 && (up === 0 || gs.upload_mbps < up)) up = gs.upload_mbps
    if (gs.download_mbps > 0 && (down === 0 || gs.download_mbps < down)) down = gs.download_mbps
  }
  return { mode: 'group', upload_mbps: up, download_mbps: down }
}

function formatPermLabel(p: string): string {
  if (p === 'read_write') return 'Read/Write'
  if (p === 'read_only') return 'Read Only'
  if (p === 'no_access') return 'No Access'
  if (p === 'allow') return 'Allow'
  if (p === 'deny') return 'Deny'
  return '—'
}

function formatDateLabel(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleDateString()
}

function toggleStringMember(arr: string[], name: string) {
  const idx = arr.indexOf(name)
  if (idx >= 0) arr.splice(idx, 1)
  else arr.push(name)
}

function toggleMapPerm(map: Record<string, string>, key: string, val: string) {
  if (map[key] === val) delete map[key]
  else map[key] = val
}

function setQuotaEntry(map: Record<string, QuotaSpec>, key: string, value: number, unit: string) {
  if (!value || value <= 0) {
    delete map[key]
    return
  }
  const u = unit || 'GB'
  const mult = u === 'TB' ? 1024 ** 4 : u === 'MB' ? 1024 ** 2 : 1024 ** 3
  map[key] = { value, unit: u, bytes: Math.round(value * mult) }
}

function initSpeedMap(existing?: Record<string, SpeedLimitSpec>): Record<string, SpeedLimitSpec> {
  const out: Record<string, SpeedLimitSpec> = {}
  for (const svc of SPEED_SERVICES) {
    const cur = existing?.[svc.id]
    out[svc.id] = cur ? { ...cur } : { mode: 'group', upload_mbps: 0, download_mbps: 0 }
  }
  return out
}

async function loadAll() {
  loading.value = true
  err.value = null
  try {
    const [uRes, gRes, sfRes, locRes] = await Promise.all([
      fetch('/api/v1/users', { cache: 'no-store' }),
      fetch('/api/v1/groups', { cache: 'no-store' }),
      fetch('/api/v1/storage/shared-folders', { cache: 'no-store' }),
      fetch('/api/v1/storage/locations', { cache: 'no-store' }),
    ])
    if (uRes.ok) {
      const up = (await uRes.json()) as {
        users?: IdentityUserView[]
        policy?: AuthPolicy
        supported_apps?: string[]
        app_labels?: Record<string, string>
      }
      users.value = up.users || []
      if (up.policy) policy.value = up.policy
      if (up.supported_apps && up.supported_apps.length > 0) {
        const merged = Array.from(new Set([...APP_IDS, ...up.supported_apps]))
        appIDs.value = merged
      }
      if (up.app_labels) {
        appLabels.value = { ...APP_LABELS, ...up.app_labels }
      }
    }
    if (gRes.ok) {
      const gp = (await gRes.json()) as { groups?: IdentityGroup[] }
      groups.value = gp.groups || []
    }
    if (sfRes.ok) {
      const sfp = (await sfRes.json()) as { folders?: SharedFolderView[] }
      sharedFolders.value = sfp.folders || []
    }
    if (locRes.ok) {
      userHomeOv.value = (await locRes.json()) as StorageLocationsOverview
      if (!confirmUserHomeChange.value) {
        userHomeEnabledDraft.value = Boolean(userHomeOv.value?.user_home_enabled)
      }
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load User & Group configuration'
  } finally {
    loading.value = false
    initialized.value = true
  }
}

async function syncUserHome(username: string, uid: number, quotaBytes: number) {
  await fetch(`/api/v1/storage/users/${encodeURIComponent(username)}/home-sync`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ uid, gid: 1001, quota_bytes: quotaBytes }),
  }).catch(() => undefined)
}

function openCreateUserWizard() {
  err.value = null
  modalErr.value = null
  notice.value = null
  userWizard.value = {
    step: 1,
    username: '',
    description: '',
    email: '',
    password: '',
    confirmPassword: '',
    sendMail: false,
    disallowChange: false,
    groups: ['users'],
    folder_perms: {},
    quotas: {},
    app_perms: {},
    speed_limits: initSpeedMap(),
    saving: false,
  }
}

async function openPasswordGenerator(target: 'wizard' | 'edit') {
  generatingPw.value = true
  try {
    const res = await fetch('/api/v1/users/generate-password', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ length: 14 }),
    })
    const payload = (await res.json()) as { password?: string }
    if (res.ok && payload.password) {
      passwordGenModal.value = { target, generated: payload.password }
    }
  } catch {
    // Non-fatal fallback.
  } finally {
    generatingPw.value = false
  }
}

function applyGeneratedPassword() {
  if (!passwordGenModal.value) return
  const pw = passwordGenModal.value.generated
  if (passwordGenModal.value.target === 'wizard' && userWizard.value) {
    userWizard.value.password = pw
    userWizard.value.confirmPassword = pw
  } else if (passwordGenModal.value.target === 'edit' && editUserModal.value) {
    editUserModal.value.newPassword = pw
    editUserModal.value.confirmPassword = pw
  }
  passwordGenModal.value = null
}

function nextUserWizardStep() {
  const wiz = userWizard.value
  if (!wiz) return
  modalErr.value = null
  if (wiz.step === 1) {
    const email = wiz.email.trim()
    if (email !== '' && !isValidEmail(email)) {
      modalErr.value = 'Please enter a valid email address (for example: user@example.com).'
      return
    }
  }
  wiz.step = ((wiz.step + 1) as 1 | 2 | 3 | 4 | 5 | 6 | 7)
}

async function submitCreateUserWizard() {
  const wiz = userWizard.value
  if (!wiz) return
  const email = wiz.email.trim()
  if (email !== '' && !isValidEmail(email)) {
    modalErr.value = 'Please enter a valid email address (for example: user@example.com).'
    wiz.step = 1
    return
  }
  if (wiz.password !== wiz.confirmPassword) {
    modalErr.value = 'Password and confirmation do not match.'
    return
  }
  wiz.saving = true
  modalErr.value = null
  try {
    const res = await fetch('/api/v1/users', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        username: wiz.username.trim(),
        description: wiz.description.trim(),
        email: wiz.email.trim(),
        password: wiz.password,
        disallow_password_change: wiz.disallowChange,
        send_notification_mail: wiz.sendMail,
        groups: wiz.groups,
        folder_perms: wiz.folder_perms,
        quotas: wiz.quotas,
        app_perms: wiz.app_perms,
        speed_limits: wiz.speed_limits,
      }),
    })
    const created = (await res.json()) as IdentityUserView & { error?: string }
    if (!res.ok) throw new Error(created.error || `HTTP ${res.status}`)

    const homeQuota = created.effective_quotas?.user_home?.effective_bytes || 0
    await syncUserHome(created.username, created.uid, homeQuota)
    userWizard.value = null
    selectedUsername.value = created.username
    notice.value = `User "${created.username}" created.`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to create user'
  } finally {
    if (userWizard.value) userWizard.value.saving = false
  }
}

function openEditUserModal(u: IdentityUserView) {
  err.value = null
  modalErr.value = null
  notice.value = null
  editUserModal.value = {
    user: u,
    tab: 'info',
    description: u.description || '',
    email: u.email || '',
    disallow_password_change: u.disallow_password_change,
    deactivate_enabled: u.deactivated || Boolean(u.deactivate_after),
    deactivate_mode: u.deactivate_after && !u.deactivated ? 'after' : 'immediately',
    deactivate_after: u.deactivate_after ? u.deactivate_after.slice(0, 10) : '',
    showChangePw: false,
    newPassword: '',
    confirmPassword: '',
    twoFAEnabled: Boolean(u.two_fa_enabled),
    twoFASetupOpen: false,
    twoFASecret: '',
    twoFAQrDataUrl: '',
    twoFACode: '',
    twoFABusy: false,
    groups: [...(u.groups || ['users'])],
    folder_perms: { ...(u.folder_perms || {}) },
    quotas: { ...(u.quotas || {}) },
    app_perms: { ...(u.app_perms || {}) },
    speed_limits: initSpeedMap(u.speed_limits),
    saving: false,
  }
}

async function startAdminUser2FA() {
  const modal = editUserModal.value
  if (!modal || modal.twoFABusy) return
  modalErr.value = null
  modal.twoFABusy = true
  try {
    const res = await fetch(`/api/v1/users/${encodeURIComponent(modal.user.username)}/2fa/setup`, { method: 'POST' })
    const body = (await res.json()) as { secret?: string; otpauth_url?: string; error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    modal.twoFASecret = body.secret || ''
    modal.twoFACode = ''
    modal.twoFAQrDataUrl = body.otpauth_url ? await generateQRCodeDataURL(body.otpauth_url) : ''
    modal.twoFASetupOpen = true
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to initialize 2FA setup'
  } finally {
    if (editUserModal.value) editUserModal.value.twoFABusy = false
  }
}

async function verifyAdminUser2FA() {
  const modal = editUserModal.value
  if (!modal || modal.twoFABusy) return
  modalErr.value = null
  const code = normalizeTotpCode(modal.twoFACode)
  if (code.length !== 6) {
    modalErr.value = 'Enter the 6-digit verification code.'
    return
  }
  modal.twoFABusy = true
  try {
    const res = await fetch(`/api/v1/users/${encodeURIComponent(modal.user.username)}/2fa/verify`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    modal.twoFAEnabled = true
    modal.twoFASetupOpen = false
    modal.twoFASecret = ''
    modal.twoFAQrDataUrl = ''
    modal.twoFACode = ''
    modal.user.two_fa_enabled = true
    notice.value = `Enabled 2-Factor Authentication for "${modal.user.username}".`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Invalid verification code'
  } finally {
    if (editUserModal.value) editUserModal.value.twoFABusy = false
  }
}

async function disableAdminUser2FA() {
  const modal = editUserModal.value
  if (!modal || modal.twoFABusy) return
  modalErr.value = null
  modal.twoFABusy = true
  try {
    const res = await fetch(`/api/v1/users/${encodeURIComponent(modal.user.username)}/2fa/disable`, { method: 'POST' })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    modal.twoFAEnabled = false
    modal.twoFASetupOpen = false
    modal.twoFASecret = ''
    modal.twoFAQrDataUrl = ''
    modal.twoFACode = ''
    modal.user.two_fa_enabled = false
    notice.value = `Disabled 2-Factor Authentication for "${modal.user.username}".`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to disable 2FA'
  } finally {
    if (editUserModal.value) editUserModal.value.twoFABusy = false
  }
}

async function saveEditUserModal() {
  const modal = editUserModal.value
  if (!modal) return
  const trimmedEmail = modal.email.trim()
  if (trimmedEmail !== '' && !isValidEmail(trimmedEmail)) {
    modalErr.value = 'Please enter a valid email address (for example: user@example.com).'
    modal.tab = 'info'
    return
  }
  if (modal.showChangePw && modal.newPassword) {
    if (modal.newPassword !== modal.confirmPassword) {
      modalErr.value = 'New password and confirmation do not match.'
      return
    }
  }
  modal.saving = true
  modalErr.value = null
  try {
    if (modal.showChangePw && modal.newPassword) {
      const pwRes = await fetch(`/api/v1/users/${encodeURIComponent(modal.user.username)}/password`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password: modal.newPassword }),
      })
      const pwPayload = (await pwRes.json()) as { error?: string }
      if (!pwRes.ok) throw new Error(pwPayload.error || `Password HTTP ${pwRes.status}`)
    }

    const deactivated = modal.deactivate_enabled && modal.deactivate_mode === 'immediately'
    const deactivateAfter = modal.deactivate_enabled && modal.deactivate_mode === 'after' ? modal.deactivate_after : ''

    const res = await fetch(`/api/v1/users/${encodeURIComponent(modal.user.username)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        description: modal.description,
        email: trimmedEmail,
        disallow_password_change: modal.disallow_password_change,
        deactivated,
        deactivate_after: deactivateAfter,
        groups: modal.groups,
        folder_perms: modal.folder_perms,
        quotas: modal.quotas,
        app_perms: modal.app_perms,
        speed_limits: modal.speed_limits,
      }),
    })
    const updated = (await res.json()) as IdentityUserView & { error?: string }
    if (!res.ok) throw new Error(updated.error || `HTTP ${res.status}`)

    const homeQuota = updated.effective_quotas?.user_home?.effective_bytes || 0
    await syncUserHome(updated.username, updated.uid, homeQuota)
    editUserModal.value = null
    notice.value = `Updated user "${updated.username}".`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to update user'
  } finally {
    if (editUserModal.value) editUserModal.value.saving = false
  }
}

async function signOutAllDevices(username: string) {
  signingOut.value = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/users/${encodeURIComponent(username)}/sign-out-all`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })
    const payload = (await res.json()) as { revoked_sessions?: number; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    notice.value = `Signed "${username}" out of ${payload.revoked_sessions ?? 0} session(s).`
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to revoke sessions'
  } finally {
    signingOut.value = false
  }
}

function openCreateGroupWizard() {
  err.value = null
  modalErr.value = null
  notice.value = null
  groupWizard.value = {
    step: 1,
    name: '',
    description: '',
    members: [],
    memberSearch: '',
    folder_perms: {},
    quotas: {},
    app_perms: {},
    speed_limits: initSpeedMap(),
    saving: false,
  }
}

async function submitCreateGroupWizard() {
  const wiz = groupWizard.value
  if (!wiz) return
  wiz.saving = true
  modalErr.value = null
  try {
    const res = await fetch('/api/v1/groups', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: wiz.name.trim(),
        description: wiz.description.trim(),
        members: wiz.members,
        folder_perms: wiz.folder_perms,
        quotas: wiz.quotas,
        app_perms: wiz.app_perms,
        speed_limits: wiz.speed_limits,
      }),
    })
    const created = (await res.json()) as IdentityGroup & { error?: string }
    if (!res.ok) throw new Error(created.error || `HTTP ${res.status}`)
    groupWizard.value = null
    selectedGroupName.value = created.name
    notice.value = `Group "${created.name}" created.`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to create group'
  } finally {
    if (groupWizard.value) groupWizard.value.saving = false
  }
}

function openEditGroupModal(g: IdentityGroup) {
  err.value = null
  modalErr.value = null
  notice.value = null
  editGroupModal.value = {
    group: g,
    tab: 'info',
    description: g.description || '',
    members: [...(g.members || [])],
    memberSearch: '',
    folder_perms: { ...(g.folder_perms || {}) },
    quotas: { ...(g.quotas || {}) },
    app_perms: { ...(g.app_perms || {}) },
    speed_limits: initSpeedMap(g.speed_limits),
    saving: false,
  }
}

async function saveEditGroupModal() {
  const modal = editGroupModal.value
  if (!modal) return
  modal.saving = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/groups/${encodeURIComponent(modal.group.name)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        description: modal.description,
        members: modal.members,
        folder_perms: modal.folder_perms,
        quotas: modal.quotas,
        app_perms: modal.app_perms,
        speed_limits: modal.speed_limits,
      }),
    })
    const payload = (await res.json()) as IdentityGroup & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    editGroupModal.value = null
    notice.value = `Updated group "${payload.name}".`
    await loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to update group'
  } finally {
    if (editGroupModal.value) editGroupModal.value.saving = false
  }
}

async function executeDeleteConfirm() {
  const modal = confirmDelete.value
  if (!modal) return
  modal.busy = true
  modalErr.value = null
  try {
    const url =
      modal.kind === 'user'
        ? `/api/v1/users/${encodeURIComponent(modal.name)}`
        : `/api/v1/groups/${encodeURIComponent(modal.name)}`
    const res = await fetch(url, { method: 'DELETE' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (modal.kind === 'user') {
      users.value = users.value.filter((u) => u.username !== modal.name)
      if (selectedUsername.value === modal.name) selectedUsername.value = null
    } else {
      groups.value = groups.value.filter((g) => g.name !== modal.name)
      if (selectedGroupName.value === modal.name) selectedGroupName.value = null
    }
    notice.value = `Deleted ${modal.kind} "${modal.name}".`
    confirmDelete.value = null
    void loadAll()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : `Failed to delete ${modal.kind}`
  } finally {
    if (confirmDelete.value) confirmDelete.value.busy = false
  }
}

const userHomePendingChange = computed(
  () => Boolean(userHomeOv.value) && userHomeEnabledDraft.value !== Boolean(userHomeOv.value?.user_home_enabled),
)

function requestSaveAdvanced() {
  err.value = null
  notice.value = null
  if (userHomePendingChange.value) {
    confirmUserHomeChange.value = {
      targetEnabled: userHomeEnabledDraft.value,
      busy: false,
    }
    return
  }
  void applyAdvancedSettings(false)
}

async function confirmAndApplyAdvanced() {
  if (!confirmUserHomeChange.value || confirmUserHomeChange.value.busy) return
  confirmUserHomeChange.value.busy = true
  try {
    await applyAdvancedSettings(true)
    confirmUserHomeChange.value = null
  } finally {
    if (confirmUserHomeChange.value) {
      confirmUserHomeChange.value.busy = false
    }
  }
}

async function applyAdvancedSettings(includeUserHome: boolean) {
  savingPolicy.value = true
  if (includeUserHome) userHomeSaving.value = true
  err.value = null
  try {
    const res = await fetch('/api/v1/auth/policy', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(policy.value),
    })
    const payload = (await res.json()) as AuthPolicy & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    policy.value = payload

    if (includeUserHome && userHomePendingChange.value) {
      const targetEnabled = userHomeEnabledDraft.value
      const homeRes = await fetch('/api/v1/storage/locations/user-home-service', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: targetEnabled }),
      })
      const homePayload = (await homeRes.json()) as StorageLocationsOverview & { error?: string }
      if (!homeRes.ok) throw new Error(homePayload.error || `HTTP ${homeRes.status}`)
      userHomeOv.value = homePayload
      userHomeEnabledDraft.value = Boolean(homePayload.user_home_enabled)
      notice.value = targetEnabled
        ? 'Advanced settings applied and User Home service enabled.'
        : 'Advanced settings applied and User Home service disabled (existing user home directories were preserved on disk).'
    } else {
      notice.value = 'Password settings and expiration policy saved.'
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to apply advanced settings'
  } finally {
    savingPolicy.value = false
    userHomeSaving.value = false
  }
}

function resetAdvancedSettings() {
  confirmUserHomeChange.value = null
  notice.value = null
  void loadAll()
}

let unsubAppsChanged: (() => void) | null = null

onMounted(() => {
  void loadAll()
  unsubAppsChanged = onServerEvent('apps.changed', () => {
    void loadAll()
  })
})

onBeforeUnmount(() => {
  unsubAppsChanged?.()
  unsubAppsChanged = null
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-4">
    <WindowLoaderOverlay
      :loading="(loading && !initialized) || savingPolicy || userHomeSaving"
      :label="savingPolicy ? 'Saving password policy...' : userHomeSaving ? 'Updating User Home service...' : 'Loading users and groups...'"
    />
    <!-- Top Section Tabs (ref-023..ref-025) -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2">
      <div class="flex gap-1">
        <button
          v-for="tab in ([{ id: 'user', label: 'User' }, { id: 'group', label: 'Group' }, { id: 'advanced', label: 'Advanced' }] as const)"
          :key="tab.id"
          type="button"
          class="px-3 py-1.5 text-xs font-medium border-b-2 transition"
          :class="activeTab === tab.id ? 'border-sky-500 text-sky-300' : 'border-transparent text-slate-400 hover:text-slate-200'"
          @click="activeTab = tab.id"
        >
          {{ tab.label }}
        </button>
      </div>
      <ActionButton size="xs" :loading="loading" @click="loadAll">
        <RefreshCw class="h-3.5 w-3.5" /> Refresh
      </ActionButton>
    </div>

    <InlineErrorAlert :message="err" />

    <!-- TAB 1: USER (ref-023: no Export / no Delegate) -->
    <template v-if="activeTab === 'user'">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-1.5">
          <ActionButton size="xs" variant="primary" @click="openCreateUserWizard">
            <Plus class="h-3.5 w-3.5" /> Create
          </ActionButton>
          <ActionButton size="xs" :disabled="!selectedUser" @click="selectedUser && openEditUserModal(selectedUser)">
            Edit
          </ActionButton>
          <ActionButton
            size="xs"
            variant="danger"
            :disabled="!selectedUser || selectedUser.is_system"
            @click="modalErr = null; selectedUser && (confirmDelete = { kind: 'user', name: selectedUser.username, busy: false })"
          >
            Delete
          </ActionButton>
        </div>
        <div class="relative w-56">
          <Search class="h-3.5 w-3.5 text-slate-500 absolute left-2.5 top-2" />
          <input v-model="userFilter" type="text" placeholder="Filter" class="w-full rounded-lg border border-slate-700 bg-slate-950 pl-8 pr-2.5 py-1 text-xs" />
        </div>
      </div>

      <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
        <table class="w-full text-left text-xs">
          <thead class="bg-slate-900 text-slate-400 uppercase">
            <tr>
              <th class="px-3 py-2">Name</th>
              <th class="px-3 py-2">Email</th>
              <th class="px-3 py-2">Description</th>
              <th class="px-3 py-2">2FA Status</th>
              <th class="px-3 py-2">Status</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/80">
            <tr
              v-for="u in filteredUsers"
              :key="u.username"
              class="cursor-pointer transition"
              :class="selectedUsername === u.username ? 'bg-sky-500/15' : 'hover:bg-slate-900/60'"
              @click="selectedUsername = u.username"
              @dblclick="openEditUserModal(u)"
            >
              <td class="px-3 py-2 font-medium text-slate-100">
                {{ u.username }}
                <span class="ml-1 font-mono text-[10px] text-slate-500">(#{{ u.uid }})</span>
              </td>
              <td class="px-3 py-2 text-slate-300">{{ u.email || '—' }}</td>
              <td class="px-3 py-2 text-slate-400">{{ u.description || '—' }}</td>
              <td class="px-3 py-2 text-slate-300">{{ u.two_fa_enabled ? 'Enabled' : 'Disabled' }}</td>
              <td class="px-3 py-2 font-medium" :class="u.status === 'Deactivated' ? 'text-rose-400' : 'text-emerald-300'">
                {{ u.status }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="flex justify-end text-[11px] text-slate-500">{{ filteredUsers.length }} items</div>
    </template>

    <!-- TAB 2: GROUP (ref-024: no Export / no Delegate) -->
    <template v-else-if="activeTab === 'group'">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-1.5">
          <ActionButton size="xs" variant="primary" @click="openCreateGroupWizard">
            <Plus class="h-3.5 w-3.5" /> Create
          </ActionButton>
          <ActionButton size="xs" :disabled="!selectedGroup" @click="selectedGroup && openEditGroupModal(selectedGroup)">
            Edit
          </ActionButton>
          <ActionButton
            size="xs"
            variant="danger"
            :disabled="!selectedGroup || selectedGroup.is_system"
            @click="modalErr = null; selectedGroup && (confirmDelete = { kind: 'group', name: selectedGroup.name, busy: false })"
          >
            Delete
          </ActionButton>
        </div>
        <div class="relative w-56">
          <Search class="h-3.5 w-3.5 text-slate-500 absolute left-2.5 top-2" />
          <input v-model="groupFilter" type="text" placeholder="Filter" class="w-full rounded-lg border border-slate-700 bg-slate-950 pl-8 pr-2.5 py-1 text-xs" />
        </div>
      </div>

      <div class="overflow-x-auto rounded-xl border border-slate-800 bg-slate-950/60">
        <table class="w-full text-left text-xs">
          <thead class="bg-slate-900 text-slate-400 uppercase">
            <tr>
              <th class="px-3 py-2">Name</th>
              <th class="px-3 py-2">Description</th>
              <th class="px-3 py-2">Members</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/80">
            <tr
              v-for="g in filteredGroups"
              :key="g.name"
              class="cursor-pointer transition"
              :class="selectedGroupName === g.name ? 'bg-sky-500/15' : 'hover:bg-slate-900/60'"
              @click="selectedGroupName = g.name"
              @dblclick="openEditGroupModal(g)"
            >
              <td class="px-3 py-2 font-medium text-slate-100">
                <Users class="h-3.5 w-3.5 inline mr-1.5 text-sky-400" />
                {{ g.name }}
                <span class="ml-1 font-mono text-[10px] text-slate-500">(#{{ g.gid }})</span>
              </td>
              <td class="px-3 py-2 text-slate-400">{{ g.description || '—' }}</td>
              <td class="px-3 py-2 font-mono text-slate-300">{{ g.members?.length || 0 }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="flex justify-end text-[11px] text-slate-500">{{ filteredGroups.length }} items</div>
    </template>

    <!-- TAB 3: ADVANCED (ref-025 + TASK-037 User Home rule) -->
    <template v-else>
      <div class="space-y-4 text-xs">
        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5">
          <div class="font-semibold text-sky-300">Password Settings</div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="policy.password_settings.allow_non_admin_email_reset" type="checkbox" />
            <span>Allow non-administrator users to reset forgotten passwords via email</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="policy.password_settings.force_change_after_admin_reset" type="checkbox" />
            <span>Force password change after the administrator resets user password</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="policy.password_settings.apply_strength_rules" type="checkbox" />
            <span>Apply password strength rules</span>
          </label>
          <div class="pl-6 space-y-1.5" :class="!policy.password_settings.apply_strength_rules ? 'opacity-45' : ''">
            <label class="flex items-center gap-2"><input v-model="policy.password_settings.exclude_name_and_description" type="checkbox" :disabled="!policy.password_settings.apply_strength_rules" /><span>Exclude name and description of user from password</span></label>
            <label class="flex items-center gap-2"><input v-model="policy.password_settings.require_mixed_case" type="checkbox" :disabled="!policy.password_settings.apply_strength_rules" /><span>Include mixed case</span></label>
            <label class="flex items-center gap-2"><input v-model="policy.password_settings.require_numeric" type="checkbox" :disabled="!policy.password_settings.apply_strength_rules" /><span>Include numeric characters</span></label>
            <label class="flex items-center gap-2"><input v-model="policy.password_settings.require_special_char" type="checkbox" :disabled="!policy.password_settings.apply_strength_rules" /><span>Include special characters</span></label>
            <label class="flex items-center gap-2"><input v-model="policy.password_settings.exclude_common_passwords" type="checkbox" :disabled="!policy.password_settings.apply_strength_rules" /><span>Exclude common password</span></label>
            <div class="flex items-center gap-3">
              <span class="w-44">Minimal password length</span>
              <input v-model.number="policy.password_settings.min_length" type="number" min="8" max="64" class="w-20 rounded border border-slate-700 bg-slate-900 px-2 py-1 font-mono" />
            </div>
            <div class="flex items-center gap-3">
              <label class="flex items-center gap-2 w-44">
                <input v-model="policy.password_settings.enable_password_history" type="checkbox" />
                <span>Password history (times)</span>
              </label>
              <input v-model.number="policy.password_settings.password_history_count" type="number" min="1" max="20" :disabled="!policy.password_settings.enable_password_history" class="w-20 rounded border border-slate-700 bg-slate-900 px-2 py-1 font-mono" />
            </div>
          </div>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-2.5">
          <div class="font-semibold text-sky-300">Password Expiration</div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="policy.password_expiration.enabled" type="checkbox" />
            <span>Enable password expiration</span>
          </label>
          <div class="pl-6 space-y-2" :class="!policy.password_expiration.enabled ? 'opacity-45' : ''">
            <div class="flex items-center gap-3">
              <span class="w-64">Maximum password valid duration (days):</span>
              <input v-model.number="policy.password_expiration.max_valid_days" type="number" min="1" :disabled="!policy.password_expiration.enabled" class="w-20 rounded border border-slate-700 bg-slate-900 px-2 py-1 font-mono" />
            </div>
            <div class="flex items-center gap-3">
              <label class="flex items-center gap-2 w-64"><input v-model="policy.password_expiration.enable_min_valid_days" type="checkbox" :disabled="!policy.password_expiration.enabled" /><span>Minimum password valid duration (days)</span></label>
              <input v-model.number="policy.password_expiration.min_valid_days" type="number" min="1" :disabled="!policy.password_expiration.enabled || !policy.password_expiration.enable_min_valid_days" class="w-20 rounded border border-slate-700 bg-slate-900 px-2 py-1 font-mono" />
            </div>
            <div class="flex items-center gap-3">
              <label class="flex items-center gap-2 w-64"><input v-model="policy.password_expiration.enable_prompt_days" type="checkbox" :disabled="!policy.password_expiration.enabled" /><span>Prompt before expiration (days)</span></label>
              <input v-model.number="policy.password_expiration.prompt_days_before" type="number" min="1" :disabled="!policy.password_expiration.enabled || !policy.password_expiration.enable_prompt_days" class="w-20 rounded border border-slate-700 bg-slate-900 px-2 py-1 font-mono" />
            </div>
            <label class="flex items-center gap-2"><input v-model="policy.password_expiration.allow_change_after_expiry" type="checkbox" :disabled="!policy.password_expiration.enabled" /><span>Allow users to change password after expiration</span></label>
          </div>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="font-semibold text-sky-300">User Home</div>
            <span
              v-if="userHomePendingChange"
              class="rounded-full border border-amber-500/40 bg-amber-500/15 px-2.5 py-0.5 text-[10px] font-semibold text-amber-300"
            >
              Unsaved change — click Apply
            </span>
          </div>

          <div
            v-if="userHomeOv && !userHomeRole?.volume_id"
            class="rounded-lg border border-amber-500/40 bg-amber-500/10 p-3 flex flex-wrap items-center justify-between gap-3"
          >
            <div class="flex items-start gap-2.5 min-w-0 flex-1">
              <AlertTriangle class="h-4 w-4 shrink-0 text-amber-400 mt-0.5" />
              <div class="space-y-0.5">
                <div class="font-semibold text-amber-200">User Home directory (@homes) is not configured</div>
                <p class="text-[11px] text-amber-200/85">
                  Assign an encrypted storage volume for User Home in Storage Locations before enabling personal user home directories.
                </p>
              </div>
            </div>
            <ActionButton size="xs" variant="primary" @click="emit('open-storage-locations')">
              Configure in Storage Locations
            </ActionButton>
          </div>

          <label class="flex items-center gap-2 cursor-pointer">
            <input
              v-model="userHomeEnabledDraft"
              type="checkbox"
              :disabled="savingPolicy || userHomeSaving || (!userHomeEnabledDraft && !userHomeRole?.volume_id)"
            />
            <span>Enable user home service</span>
          </label>

          <div
            v-if="userHomePendingChange && !userHomeEnabledDraft"
            class="rounded-lg border border-amber-500/40 bg-amber-500/10 p-3 flex items-start gap-2.5 text-[11px] text-amber-100"
          >
            <AlertTriangle class="h-4 w-4 shrink-0 text-amber-400 mt-0.5" />
            <div class="space-y-1">
              <div class="font-semibold text-amber-200">Warning: Disabling User Home service (pending Apply)</div>
              <p class="text-amber-100/90 leading-relaxed">
                Personal <span class="font-mono">home</span> and <span class="font-mono">homes</span> folder access via File Manager, SMB, FTP/SFTP, and applications will be turned off when you click <strong>Apply</strong>.
                <strong>Existing user home folders and files (<span class="font-mono">@homes/&lt;username&gt;</span>) on {{ userHomeRole?.volume_name || 'the assigned volume' }} will NOT be deleted and will remain intact on disk.</strong>
              </p>
            </div>
          </div>

          <div
            v-else-if="userHomePendingChange && userHomeEnabledDraft"
            class="rounded-lg border border-sky-500/40 bg-sky-500/10 p-3 flex items-start gap-2.5 text-[11px] text-sky-100"
          >
            <AlertTriangle class="h-4 w-4 shrink-0 text-sky-400 mt-0.5" />
            <div class="space-y-1">
              <div class="font-semibold text-sky-200">Enabling User Home service (pending Apply)</div>
              <p class="text-sky-100/90 leading-relaxed">
                Clicking <strong>Apply</strong> will activate personal home directories (<span class="font-mono">@homes/&lt;username&gt;</span>) on
                <strong>{{ userHomeRole?.volume_name || 'the assigned volume' }}</strong>
                <span v-if="userHomeRole?.full_path" class="font-mono">({{ userHomeRole.full_path }})</span>
                and expose <span class="font-mono">home</span> to authenticated users in File Manager and enabled file services.
              </p>
            </div>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-slate-800 bg-slate-900/70 px-3 py-2.5">
            <div>
              <div class="text-[11px] text-slate-400">Home volume</div>
              <div class="font-semibold text-slate-100">
                {{ userHomeRole?.volume_name ? `${userHomeRole.volume_name} (${userHomeRole.full_path})` : 'Not configured' }}
              </div>
            </div>
            <ActionButton size="xs" variant="primary" @click="emit('open-storage-locations')">Change in Storage Locations</ActionButton>
          </div>
        </div>

        <div class="flex justify-end gap-2">
          <ActionButton :disabled="savingPolicy || userHomeSaving" @click="resetAdvancedSettings">Reset</ActionButton>
          <ActionButton variant="primary" :loading="savingPolicy || userHomeSaving" @click="requestSaveAdvanced">Apply</ActionButton>
        </div>
      </div>
    </template>

    <!-- USER CREATION WIZARD (7 steps, ref-026..037) -->
    <div v-if="userWizard" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!userWizard.saving && (userWizard = null)">
      <div class="relative w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="userWizard.saving" label="Creating user account & home subvolume..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/80">User Creation Wizard — Step {{ userWizard.step }} of 7</div>
            <h3 class="text-sm font-semibold text-white">
              {{
                userWizard.step === 1
                  ? 'Enter user information'
                  : userWizard.step === 2
                    ? 'Join groups'
                    : userWizard.step === 3
                      ? 'Assign shared folders permissions'
                      : userWizard.step === 4
                        ? 'Assign user quota'
                        : userWizard.step === 5
                          ? 'Assign application permissions'
                          : userWizard.step === 6
                            ? 'Set user speed limit'
                            : 'Confirm settings'
              }}
            </h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white" @click="userWizard = null"><X class="h-4 w-4" /></button>
        </header>

        <div class="p-5 space-y-3 max-h-[68vh] overflow-y-auto">
          <template v-if="userWizard.step === 1">
            <div class="grid gap-3 sm:grid-cols-2">
              <label class="space-y-1">
                <span class="text-slate-300">Name <span class="text-rose-400">*</span></span>
                <input
                  v-model="userWizard.username"
                  type="text"
                  placeholder="lowercase, e.g. alice"
                  class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5"
                  @blur="userWizard.username = userWizard.username.trim().toLowerCase()"
                />
                <span class="block text-[10px] text-slate-400">Lowercase POSIX username (a-z, 0-9, _, -)</span>
              </label>
              <label class="space-y-1"><span class="text-slate-300">Email</span><input v-model="userWizard.email" type="email" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            </div>
            <label class="block space-y-1"><span class="text-slate-300">Description</span><input v-model="userWizard.description" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            <div class="grid gap-3 sm:grid-cols-2">
              <label class="space-y-1"><span class="text-slate-300">Password <span class="text-rose-400">*</span></span><input v-model="userWizard.password" type="password" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
              <label class="space-y-1"><span class="text-slate-300">Confirm password <span class="text-rose-400">*</span></span><input v-model="userWizard.confirmPassword" type="password" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            </div>
            <div class="flex flex-wrap items-center gap-3">
              <ActionButton size="xs" :loading="generatingPw" @click="openPasswordGenerator('wizard')"><KeyRound class="h-3.5 w-3.5" /> Generate Random Password</ActionButton>
            </div>
            <label class="flex items-center gap-2"><input v-model="userWizard.sendMail" type="checkbox" /><span>Send a notification mail to the newly created user</span></label>
            <label class="flex items-center gap-2"><input v-model="userWizard.disallowChange" type="checkbox" /><span>Disallow the user to change account password</span></label>
          </template>

          <template v-else-if="userWizard.step === 2">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Name</th><th class="px-3 py-2">Description</th><th class="px-3 py-2 text-center">Add</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="g in groups" :key="g.name">
                    <td class="px-3 py-2 font-medium">{{ g.name }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ g.description || '—' }}</td>
                    <td class="px-3 py-2 text-center"><input type="checkbox" :checked="userWizard.groups.includes(g.name)" @change="toggleStringMember(userWizard.groups, g.name)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="userWizard.step === 3">
            <div v-if="sharedFolders.length === 0" class="rounded-xl border border-slate-800 p-4 text-slate-400">No shared folders created yet. Create folders in Control Panel &rarr; Shared Folder.</div>
            <div v-else class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Name</th><th class="px-3 py-2">Preview</th><th class="px-3 py-2">Group Permissions</th><th class="px-3 py-2 text-center">No Access</th><th class="px-3 py-2 text-center">Read/Write</th><th class="px-3 py-2 text-center">Read Only</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="sf in sharedFolders" :key="sf.id">
                    <td class="px-3 py-2 font-medium">{{ sf.name }}</td>
                    <td class="px-3 py-2 font-medium text-sky-300">{{ formatPermLabel(resolveFolderPreview(userWizard.folder_perms, userWizard.groups, sf.id)) }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ formatPermLabel(resolveGroupFolderPerm(userWizard.groups, sf.id)) }}</td>
                    <td v-for="p in ['no_access', 'read_write', 'read_only']" :key="p" class="px-3 py-2 text-center">
                      <input type="checkbox" :checked="userWizard.folder_perms[sf.id] === p" @change="toggleMapPerm(userWizard.folder_perms, sf.id, p)" />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="text-[11px] text-slate-400">Note: When there is conflict between user and group permission, precedence is strict: NA &gt; RW &gt; RO.</div>
          </template>

          <template v-else-if="userWizard.step === 4">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Volume / Shared Folder</th><th class="px-3 py-2">Effective Quota</th><th class="px-3 py-2">Group Quota</th><th class="px-3 py-2">User Quota (MB / GB / TB)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="tgt in quotaTargets" :key="tgt.key">
                    <td class="px-3 py-2 font-medium">{{ tgt.label }}</td>
                    <td class="px-3 py-2 font-mono text-sky-300">{{ fmtBytes(resolveEffectiveQuotaBytes(userWizard.quotas, userWizard.groups, tgt.key)) }}</td>
                    <td class="px-3 py-2 font-mono text-slate-400">{{ fmtBytes(resolveGroupQuotaBytes(userWizard.groups, tgt.key)) }}</td>
                    <td class="px-3 py-2 flex items-center gap-2">
                      <input
                        type="number"
                        min="0"
                        placeholder="No limit"
                        :value="userWizard.quotas[tgt.key]?.value || ''"
                        class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono"
                        @input="setQuotaEntry(userWizard.quotas, tgt.key, Number(($event.target as HTMLInputElement).value), userWizard.quotas[tgt.key]?.unit || 'GB')"
                      />
                      <select
                        :value="userWizard.quotas[tgt.key]?.unit || 'GB'"
                        class="rounded border border-slate-700 bg-slate-950 px-2 py-1"
                        @change="setQuotaEntry(userWizard.quotas, tgt.key, userWizard.quotas[tgt.key]?.value || 0, ($event.target as HTMLSelectElement).value)"
                      >
                        <option value="MB">MB</option><option value="GB">GB</option><option value="TB">TB</option>
                      </select>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="userWizard.step === 5">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Application</th><th class="px-3 py-2">Preview</th><th class="px-3 py-2">Group Permissions</th><th class="px-3 py-2 text-center">Allow</th><th class="px-3 py-2 text-center">Deny</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="appId in appIDs" :key="appId">
                    <td class="px-3 py-2 font-medium">{{ appLabels[appId] || appId }}</td>
                    <td class="px-3 py-2 font-medium" :class="resolveAppPreview(userWizard.app_perms, userWizard.groups, appId) === 'deny' ? 'text-rose-400' : 'text-emerald-300'">{{ formatPermLabel(resolveAppPreview(userWizard.app_perms, userWizard.groups, appId)) }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ formatPermLabel(resolveGroupAppPerm(userWizard.groups, appId)) }}</td>
                    <td v-for="ap in ['allow', 'deny']" :key="ap" class="px-3 py-2 text-center">
                      <input type="checkbox" :checked="userWizard.app_perms[appId] === ap" @change="toggleMapPerm(userWizard.app_perms, appId, ap)" />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="text-[11px] text-slate-400">Priority: Administrators = Full Access; otherwise Deny &gt; Allow &gt; Default Deny.</div>
          </template>

          <template v-else-if="userWizard.step === 6">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Service</th><th class="px-3 py-2">Result (MB/s)</th><th class="px-3 py-2">Speed Limit</th><th class="px-3 py-2">Upload (MB/s)</th><th class="px-3 py-2">Download (MB/s)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="svc in SPEED_SERVICES" :key="svc.id">
                    <td class="px-3 py-2 font-medium">{{ svc.label }}</td>
                    <td class="px-3 py-2 font-mono text-slate-300">
                      {{ resolveSpeedPreview(userWizard.speed_limits, userWizard.groups, svc.id).upload_mbps || 'Unlimited' }} / {{ resolveSpeedPreview(userWizard.speed_limits, userWizard.groups, svc.id).download_mbps || 'Unlimited' }}
                    </td>
                    <td class="px-3 py-2">
                      <select v-model="userWizard.speed_limits[svc.id].mode" class="rounded border border-slate-700 bg-slate-950 px-2 py-1">
                        <option value="group">Apply group settings</option>
                        <option value="cap">Set up speed cap</option>
                        <option value="advanced">Advanced settings</option>
                      </select>
                    </td>
                    <td class="px-3 py-2"><input v-model.number="userWizard.speed_limits[svc.id].upload_mbps" type="number" min="0" :disabled="userWizard.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                    <td class="px-3 py-2"><input v-model.number="userWizard.speed_limits[svc.id].download_mbps" type="number" min="0" :disabled="userWizard.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else>
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <tbody class="divide-y divide-slate-800/80">
                  <tr><td class="px-3 py-2 text-slate-400">Username</td><td class="px-3 py-2 font-semibold">{{ userWizard.username }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Email</td><td class="px-3 py-2">{{ userWizard.email || '—' }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Groups</td><td class="px-3 py-2 font-mono">{{ userWizard.groups.join(', ') }}</td></tr>
                  <tr><td class="px-3 py-2 text-slate-400">Quotas configured</td><td class="px-3 py-2 font-mono">{{ Object.keys(userWizard.quotas).length }}</td></tr>
                </tbody>
              </table>
            </div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton v-if="userWizard.step > 1" @click="userWizard.step = ((userWizard.step - 1) as 1|2|3|4|5|6|7)">Back</ActionButton>
          <ActionButton
            v-if="userWizard.step < 7"
            variant="primary"
            :disabled="userWizard.step === 1 && (!userWizard.username.trim() || !userWizard.password || userWizard.password !== userWizard.confirmPassword)"
            @click="nextUserWizardStep"
          >
            Next
          </ActionButton>
          <ActionButton v-else variant="primary" :loading="userWizard.saving" @click="submitCreateUserWizard">Done</ActionButton>
        </footer>
      </div>
    </div>

    <!-- GROUP CREATION WIZARD (7 steps, ref-038..045) -->
    <div v-if="groupWizard" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!groupWizard.saving && (groupWizard = null)">
      <div class="relative w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="groupWizard.saving" label="Creating group..." />
        <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
          <div>
            <div class="text-[11px] text-white/80">Group Creation Wizard — Step {{ groupWizard.step }} of 7</div>
            <h3 class="text-sm font-semibold text-white">
              {{
                groupWizard.step === 1
                  ? 'Enter group information'
                  : groupWizard.step === 2
                    ? 'Select members'
                    : groupWizard.step === 3
                      ? 'Assign shared folder permissions'
                      : groupWizard.step === 4
                        ? 'Assign group quota'
                        : groupWizard.step === 5
                          ? 'Assign application permissions'
                          : groupWizard.step === 6
                            ? 'Set group speed limit'
                            : 'Confirm settings'
              }}
            </h3>
          </div>
          <button type="button" class="text-white/80 hover:text-white" @click="groupWizard = null"><X class="h-4 w-4" /></button>
        </header>

        <div class="p-5 space-y-3 max-h-[68vh] overflow-y-auto">
          <template v-if="groupWizard.step === 1">
            <label class="block space-y-1"><span class="text-slate-300">Group Name <span class="text-rose-400">*</span></span><input v-model="groupWizard.name" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            <label class="block space-y-1"><span class="text-slate-300">Group description</span><input v-model="groupWizard.description" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
          </template>

          <template v-else-if="groupWizard.step === 2">
            <input v-model="groupWizard.memberSearch" type="text" placeholder="Search users" class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1" />
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">User</th><th class="px-3 py-2">Description</th><th class="px-3 py-2 text-center">Add</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="u in users.filter((item) => item.username.toLowerCase().includes(groupWizard!.memberSearch.toLowerCase()))" :key="u.username">
                    <td class="px-3 py-2 font-medium">{{ u.username }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ u.description || '—' }}</td>
                    <td class="px-3 py-2 text-center"><input type="checkbox" :checked="groupWizard.members.includes(u.username)" @change="toggleStringMember(groupWizard.members, u.username)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="groupWizard.step === 3">
            <div v-if="sharedFolders.length === 0" class="rounded-xl border border-slate-800 p-4 text-slate-400">No shared folders created yet.</div>
            <div v-else class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Name</th><th class="px-3 py-2 text-center">No Access</th><th class="px-3 py-2 text-center">Read/Write</th><th class="px-3 py-2 text-center">Read Only</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="sf in sharedFolders" :key="sf.id">
                    <td class="px-3 py-2 font-medium">{{ sf.name }}</td>
                    <td v-for="p in ['no_access', 'read_write', 'read_only']" :key="p" class="px-3 py-2 text-center">
                      <input type="checkbox" :checked="groupWizard.folder_perms[sf.id] === p" @change="toggleMapPerm(groupWizard.folder_perms, sf.id, p)" />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="groupWizard.step === 4">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Volume / Shared Folder</th><th class="px-3 py-2">Quota per Member (MB / GB / TB)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="tgt in quotaTargets" :key="tgt.key">
                    <td class="px-3 py-2 font-medium">{{ tgt.label }}</td>
                    <td class="px-3 py-2 flex items-center gap-2">
                      <input type="number" min="0" placeholder="No limit" :value="groupWizard.quotas[tgt.key]?.value || ''" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono" @input="setQuotaEntry(groupWizard.quotas, tgt.key, Number(($event.target as HTMLInputElement).value), groupWizard.quotas[tgt.key]?.unit || 'GB')" />
                      <select :value="groupWizard.quotas[tgt.key]?.unit || 'GB'" class="rounded border border-slate-700 bg-slate-950 px-2 py-1" @change="setQuotaEntry(groupWizard.quotas, tgt.key, groupWizard.quotas[tgt.key]?.value || 0, ($event.target as HTMLSelectElement).value)">
                        <option value="MB">MB</option><option value="GB">GB</option><option value="TB">TB</option>
                      </select>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="groupWizard.step === 5">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Application</th><th class="px-3 py-2 text-center">Allow</th><th class="px-3 py-2 text-center">Deny</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="appId in appIDs" :key="appId">
                    <td class="px-3 py-2 font-medium">{{ appLabels[appId] || appId }}</td>
                    <td v-for="ap in ['allow', 'deny']" :key="ap" class="px-3 py-2 text-center">
                      <input type="checkbox" :checked="groupWizard.app_perms[appId] === ap" @change="toggleMapPerm(groupWizard.app_perms, appId, ap)" />
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="groupWizard.step === 6">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Service</th><th class="px-3 py-2">Speed Limit</th><th class="px-3 py-2">Upload (MB/s)</th><th class="px-3 py-2">Download (MB/s)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="svc in SPEED_SERVICES" :key="svc.id">
                    <td class="px-3 py-2 font-medium">{{ svc.label }}</td>
                    <td class="px-3 py-2"><select v-model="groupWizard.speed_limits[svc.id].mode" class="rounded border border-slate-700 bg-slate-950 px-2 py-1"><option value="group">Unlimited</option><option value="cap">Set up speed cap</option><option value="advanced">Advanced settings</option></select></td>
                    <td class="px-3 py-2"><input v-model.number="groupWizard.speed_limits[svc.id].upload_mbps" type="number" min="0" :disabled="groupWizard.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                    <td class="px-3 py-2"><input v-model.number="groupWizard.speed_limits[svc.id].download_mbps" type="number" min="0" :disabled="groupWizard.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else>
            <div class="rounded-xl border border-slate-800 p-3 space-y-1">
              <div><strong>Group Name:</strong> {{ groupWizard.name }}</div>
              <div><strong>Members ({{ groupWizard.members.length }}):</strong> {{ groupWizard.members.join(', ') || 'None' }}</div>
            </div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton v-if="groupWizard.step > 1" @click="groupWizard.step = ((groupWizard.step - 1) as 1|2|3|4|5|6|7)">Back</ActionButton>
          <ActionButton v-if="groupWizard.step < 7" variant="primary" :disabled="groupWizard.step === 1 && !groupWizard.name.trim()" @click="groupWizard.step = ((groupWizard.step + 1) as 1|2|3|4|5|6|7)">Next</ActionButton>
          <ActionButton v-else variant="primary" :loading="groupWizard.saving" @click="submitCreateGroupWizard">Done</ActionButton>
        </footer>
      </div>
    </div>

    <!-- EDIT USER MODAL (6 tabs, ref-052..057) -->
    <div v-if="editUserModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!editUserModal.saving && (editUserModal = null)">
      <div class="relative w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="editUserModal.saving" label="Saving user changes..." />
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">{{ editUserModal.user.username }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="editUserModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="flex flex-wrap gap-1 border-b border-slate-800 px-5 pt-2">
          <button
            v-for="tab in ([
              { id: 'info', label: 'Info' },
              { id: 'groups', label: 'User Groups' },
              { id: 'permissions', label: 'Permissions' },
              { id: 'quota', label: 'Quota' },
              { id: 'applications', label: 'Applications' },
              { id: 'speed_limit', label: 'Speed Limit' },
              { id: 'ssh_keys', label: 'SSH Keys' },
            ] as const)"
            :key="tab.id"
            type="button"
            class="px-3 py-1.5 border-b-2 text-xs font-medium"
            :class="editUserModal.tab === tab.id ? 'border-sky-500 text-sky-300' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editUserModal.tab = tab.id; if (tab.id === 'ssh_keys') void loadUserSSHKeys(editUserModal.user.username)"
          >
            {{ tab.label }}
          </button>
        </div>

        <div class="p-5 space-y-3 max-h-[65vh] overflow-y-auto">
          <template v-if="editUserModal.tab === 'ssh_keys'">
            <div v-if="userSSHKeysLoading" class="text-slate-400 py-4 text-center">Loading user SSH keys...</div>
            <div v-else-if="userSSHKeys.length === 0" class="text-slate-500 py-4 text-center">No SSH public keys registered for {{ editUserModal.user.username }}.</div>
            <div v-else class="overflow-x-auto rounded-lg border border-slate-800">
              <table class="w-full text-left text-xs">
                <thead class="bg-slate-950 text-slate-400 uppercase text-[11px]">
                  <tr>
                    <th class="px-3 py-2">Label</th>
                    <th class="px-3 py-2">Type</th>
                    <th class="px-3 py-2">Fingerprint</th>
                    <th class="px-3 py-2 text-right">Action</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-800/70">
                  <tr v-for="k in userSSHKeys" :key="k.id">
                    <td class="px-3 py-2 font-medium text-slate-100">{{ k.label }}</td>
                    <td class="px-3 py-2 font-mono text-sky-300">{{ k.key_type }}</td>
                    <td class="px-3 py-2 font-mono text-[11px] text-slate-300">{{ k.fingerprint }}</td>
                    <td class="px-3 py-2 text-right">
                      <ActionButton size="xs" variant="danger" @click="revokeUserSSHKey(editUserModal.user.username, k.id)">Revoke</ActionButton>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
          <template v-if="editUserModal.tab === 'info'">
            <div class="grid gap-3 sm:grid-cols-2">
              <label class="space-y-1"><span class="text-slate-400">Name</span><input :value="editUserModal.user.username" disabled class="w-full rounded border border-slate-800 bg-slate-950 px-3 py-1.5 text-slate-400" /></label>
              <label class="space-y-1"><span class="text-slate-300">Email</span><input v-model="editUserModal.email" type="email" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            </div>
            <label class="block space-y-1"><span class="text-slate-300">Description</span><input v-model="editUserModal.description" type="text" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
            <div class="flex flex-wrap items-center gap-3 pt-1">
              <span class="text-slate-400">Password last changed: <span class="font-mono text-slate-200">{{ formatDateLabel(editUserModal.user.password_changed_at) }}</span></span>
              <ActionButton size="xs" @click="editUserModal.showChangePw = !editUserModal.showChangePw">Change Password</ActionButton>
            </div>
            <div v-if="editUserModal.showChangePw" class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-2">
              <div class="grid gap-2 sm:grid-cols-2">
                <input v-model="editUserModal.newPassword" type="password" placeholder="New password" class="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5" />
                <input v-model="editUserModal.confirmPassword" type="password" placeholder="Confirm password" class="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5" />
              </div>
              <ActionButton size="xs" :loading="generatingPw" @click="openPasswordGenerator('edit')"><KeyRound class="h-3.5 w-3.5" /> Generate Random Password</ActionButton>
            </div>
            <label class="flex items-center gap-2"><input v-model="editUserModal.disallow_password_change" type="checkbox" /><span>Disallow the user to change account password</span></label>
            <div v-if="editUserModal.user.username !== 'admin'" class="space-y-1.5">
              <label class="flex items-center gap-2"><input v-model="editUserModal.deactivate_enabled" type="checkbox" /><span>Deactivate this account</span></label>
              <div v-if="editUserModal.deactivate_enabled" class="pl-6 flex flex-wrap items-center gap-4">
                <label class="flex items-center gap-1.5"><input v-model="editUserModal.deactivate_mode" type="radio" value="immediately" /><span>Immediately</span></label>
                <label class="flex items-center gap-1.5"><input v-model="editUserModal.deactivate_mode" type="radio" value="after" /><span>After:</span><input v-model="editUserModal.deactivate_after" type="date" :disabled="editUserModal.deactivate_mode !== 'after'" class="rounded border border-slate-700 bg-slate-950 px-2 py-0.5" /></label>
              </div>
            </div>
            <div class="pt-1">
              <ActionButton size="xs" :loading="signingOut" @click="signOutAllDevices(editUserModal.user.username)"><LogOut class="h-3.5 w-3.5" /> Sign Out of All Devices</ActionButton>
            </div>
            <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-3 space-y-2.5">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                  <ShieldCheck class="h-4 w-4 text-sky-400" />
                  <span class="font-medium text-slate-200">2-Factor Authentication (TOTP)</span>
                  <span
                    class="rounded-full px-2 py-0.5 text-[10px] font-semibold"
                    :class="editUserModal.twoFAEnabled ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-400'"
                  >
                    {{ editUserModal.twoFAEnabled ? 'Enabled' : 'Disabled' }}
                  </span>
                </div>
                <div class="flex items-center gap-2">
                  <ActionButton
                    v-if="editUserModal.twoFAEnabled"
                    size="xs"
                    :loading="editUserModal.twoFABusy"
                    @click="disableAdminUser2FA"
                  >
                    Disable 2FA
                  </ActionButton>
                  <ActionButton
                    v-else-if="!editUserModal.twoFASetupOpen"
                    size="xs"
                    :loading="editUserModal.twoFABusy"
                    @click="startAdminUser2FA"
                  >
                    Enable 2FA
                  </ActionButton>
                </div>
              </div>
              <div v-if="editUserModal.twoFASetupOpen && !editUserModal.twoFAEnabled" class="space-y-2.5 pt-1 border-t border-slate-800">
                <p class="text-[11px] text-slate-400">
                  Scan this QR code in an authenticator app or enter the secret manually, then enter the 6-digit code to activate 2FA for this user.
                </p>
                <div class="flex flex-col sm:flex-row items-center gap-3">
                  <div v-if="editUserModal.twoFAQrDataUrl" class="shrink-0 rounded-xl bg-white p-2 border border-slate-300">
                    <img :src="editUserModal.twoFAQrDataUrl" alt="User TOTP QR Code" class="h-32 w-32 block" />
                  </div>
                  <div class="min-w-0 flex-1 space-y-2">
                    <div class="text-[11px] text-slate-400">Manual Setup Key</div>
                    <div class="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono text-xs text-slate-200 break-all select-all">
                      {{ editUserModal.twoFASecret }}
                    </div>
                    <div class="flex items-center gap-2">
                      <input
                        v-model="editUserModal.twoFACode"
                        type="text"
                        inputmode="numeric"
                        maxlength="7"
                        placeholder="6-digit code"
                        class="w-36 rounded border border-slate-700 bg-slate-900 px-2.5 py-1 font-mono tracking-widest text-xs"
                      />
                      <ActionButton size="xs" variant="primary" :loading="editUserModal.twoFABusy" @click="verifyAdminUser2FA">Verify &amp; Enable</ActionButton>
                      <ActionButton size="xs" @click="editUserModal.twoFASetupOpen = false">Cancel</ActionButton>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </template>

          <template v-else-if="editUserModal.tab === 'groups'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Group</th><th class="px-3 py-2">Description</th><th class="px-3 py-2 text-center">Member</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="g in groups" :key="g.name">
                    <td class="px-3 py-2 font-medium">{{ g.name }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ g.description || '—' }}</td>
                    <td class="px-3 py-2 text-center"><input type="checkbox" :checked="editUserModal.groups.includes(g.name)" @change="toggleStringMember(editUserModal.groups, g.name)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editUserModal.tab === 'permissions'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Shared Folder</th><th class="px-3 py-2">Preview</th><th class="px-3 py-2">Group</th><th class="px-3 py-2 text-center">No Access</th><th class="px-3 py-2 text-center">Read/Write</th><th class="px-3 py-2 text-center">Read Only</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="sf in sharedFolders" :key="sf.id">
                    <td class="px-3 py-2 font-medium">{{ sf.name }}</td>
                    <td class="px-3 py-2 font-medium text-sky-300">{{ formatPermLabel(resolveFolderPreview(editUserModal.folder_perms, editUserModal.groups, sf.id)) }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ formatPermLabel(resolveGroupFolderPerm(editUserModal.groups, sf.id)) }}</td>
                    <td v-for="p in ['no_access', 'read_write', 'read_only']" :key="p" class="px-3 py-2 text-center"><input type="checkbox" :checked="editUserModal.folder_perms[sf.id] === p" @change="toggleMapPerm(editUserModal.folder_perms, sf.id, p)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editUserModal.tab === 'quota'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Target</th><th class="px-3 py-2">Used Capacity</th><th class="px-3 py-2">Effective Quota</th><th class="px-3 py-2">Group Quota</th><th class="px-3 py-2">User Quota (MB / GB / TB)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="tgt in quotaTargets" :key="tgt.key">
                    <td class="px-3 py-2 font-medium">{{ tgt.label }}</td>
                    <td class="px-3 py-2 font-mono text-slate-300">
                      {{ tgt.kind === 'share' ? fmtUsedBytes(sharedFolders.find((f) => `share:${f.id}` === tgt.key)?.user_usage?.[String(editUserModal.user.uid)]) : '—' }}
                    </td>
                    <td class="px-3 py-2 font-mono text-sky-300">{{ fmtBytes(resolveEffectiveQuotaBytes(editUserModal.quotas, editUserModal.groups, tgt.key)) }}</td>
                    <td class="px-3 py-2 font-mono text-slate-400">{{ fmtBytes(resolveGroupQuotaBytes(editUserModal.groups, tgt.key)) }}</td>
                    <td class="px-3 py-2 flex items-center gap-2">
                      <input type="number" min="0" placeholder="No limit" :value="editUserModal.quotas[tgt.key]?.value || ''" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono" @input="setQuotaEntry(editUserModal.quotas, tgt.key, Number(($event.target as HTMLInputElement).value), editUserModal.quotas[tgt.key]?.unit || 'GB')" />
                      <select :value="editUserModal.quotas[tgt.key]?.unit || 'GB'" class="rounded border border-slate-700 bg-slate-950 px-2 py-1" @change="setQuotaEntry(editUserModal.quotas, tgt.key, editUserModal.quotas[tgt.key]?.value || 0, ($event.target as HTMLSelectElement).value)">
                        <option value="MB">MB</option><option value="GB">GB</option><option value="TB">TB</option>
                      </select>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editUserModal.tab === 'applications'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Application</th><th class="px-3 py-2">Preview</th><th class="px-3 py-2">Group</th><th class="px-3 py-2 text-center">Allow</th><th class="px-3 py-2 text-center">Deny</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="appId in appIDs" :key="appId">
                    <td class="px-3 py-2 font-medium">{{ appLabels[appId] || appId }}</td>
                    <td class="px-3 py-2 font-medium" :class="resolveAppPreview(editUserModal.app_perms, editUserModal.groups, appId) === 'deny' ? 'text-rose-400' : 'text-emerald-300'">{{ formatPermLabel(resolveAppPreview(editUserModal.app_perms, editUserModal.groups, appId)) }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ formatPermLabel(resolveGroupAppPerm(editUserModal.groups, appId)) }}</td>
                    <td v-for="ap in ['allow', 'deny']" :key="ap" class="px-3 py-2 text-center"><input type="checkbox" :checked="editUserModal.app_perms[appId] === ap" @change="toggleMapPerm(editUserModal.app_perms, appId, ap)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else>
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Service</th><th class="px-3 py-2">Result (MB/s)</th><th class="px-3 py-2">Speed Limit</th><th class="px-3 py-2">Upload (MB/s)</th><th class="px-3 py-2">Download (MB/s)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="svc in SPEED_SERVICES" :key="svc.id">
                    <td class="px-3 py-2 font-medium">{{ svc.label }}</td>
                    <td class="px-3 py-2 font-mono text-slate-300">{{ resolveSpeedPreview(editUserModal.speed_limits, editUserModal.groups, svc.id).upload_mbps || 'Unlimited' }} / {{ resolveSpeedPreview(editUserModal.speed_limits, editUserModal.groups, svc.id).download_mbps || 'Unlimited' }}</td>
                    <td class="px-3 py-2"><select v-model="editUserModal.speed_limits[svc.id].mode" class="rounded border border-slate-700 bg-slate-950 px-2 py-1"><option value="group">Apply group settings</option><option value="cap">Set up speed cap</option><option value="advanced">Advanced settings</option></select></td>
                    <td class="px-3 py-2"><input v-model.number="editUserModal.speed_limits[svc.id].upload_mbps" type="number" min="0" :disabled="editUserModal.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                    <td class="px-3 py-2"><input v-model.number="editUserModal.speed_limits[svc.id].download_mbps" type="number" min="0" :disabled="editUserModal.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton @click="editUserModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="editUserModal.saving" @click="saveEditUserModal">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- EDIT GROUP MODAL (6 tabs, ref-046..051) -->
    <div v-if="editGroupModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!editGroupModal.saving && (editGroupModal = null)">
      <div class="relative w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="editGroupModal.saving" label="Saving group changes..." />
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">{{ editGroupModal.group.name }}</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="editGroupModal = null"><X class="h-4 w-4" /></button>
        </header>
        <div class="flex flex-wrap gap-1 border-b border-slate-800 px-5 pt-2">
          <button
            v-for="tab in ([
              { id: 'info', label: 'Group Information' },
              { id: 'members', label: 'Members' },
              { id: 'permissions', label: 'Permissions' },
              { id: 'quota', label: 'Quota' },
              { id: 'applications', label: 'Applications' },
              { id: 'speed_limit', label: 'Speed Limit' },
            ] as const)"
            :key="tab.id"
            type="button"
            class="px-3 py-1.5 border-b-2 text-xs font-medium"
            :class="editGroupModal.tab === tab.id ? 'border-sky-500 text-sky-300' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editGroupModal.tab = tab.id"
          >
            {{ tab.label }}
          </button>
        </div>

        <div class="p-5 space-y-3 max-h-[65vh] overflow-y-auto">
          <template v-if="editGroupModal.tab === 'info'">
            <label class="block space-y-1"><span class="text-slate-400">Group Name</span><input :value="editGroupModal.group.name" disabled class="w-full rounded border border-slate-800 bg-slate-950 px-3 py-1.5 text-slate-400" /></label>
            <label class="block space-y-1"><span class="text-slate-300">Description</span><input v-model="editGroupModal.description" type="text" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5" /></label>
          </template>

          <template v-else-if="editGroupModal.tab === 'members'">
            <input v-model="editGroupModal.memberSearch" type="text" placeholder="Search users" class="w-56 rounded border border-slate-700 bg-slate-950 px-2.5 py-1" />
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">User</th><th class="px-3 py-2">Description</th><th class="px-3 py-2 text-center">Member</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="u in users.filter((item) => item.username.toLowerCase().includes(editGroupModal!.memberSearch.toLowerCase()))" :key="u.username">
                    <td class="px-3 py-2 font-medium">{{ u.username }}</td>
                    <td class="px-3 py-2 text-slate-400">{{ u.description || '—' }}</td>
                    <td class="px-3 py-2 text-center"><input type="checkbox" :checked="editGroupModal.members.includes(u.username)" @change="toggleStringMember(editGroupModal.members, u.username)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editGroupModal.tab === 'permissions'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Shared Folder</th><th class="px-3 py-2 text-center">No Access</th><th class="px-3 py-2 text-center">Read/Write</th><th class="px-3 py-2 text-center">Read Only</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="sf in sharedFolders" :key="sf.id">
                    <td class="px-3 py-2 font-medium">{{ sf.name }}</td>
                    <td v-for="p in ['no_access', 'read_write', 'read_only']" :key="p" class="px-3 py-2 text-center"><input type="checkbox" :checked="editGroupModal.folder_perms[sf.id] === p" @change="toggleMapPerm(editGroupModal.folder_perms, sf.id, p)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editGroupModal.tab === 'quota'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Target</th><th class="px-3 py-2">Quota per Member (MB / GB / TB)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="tgt in quotaTargets" :key="tgt.key">
                    <td class="px-3 py-2 font-medium">{{ tgt.label }}</td>
                    <td class="px-3 py-2 flex items-center gap-2">
                      <input type="number" min="0" placeholder="No limit" :value="editGroupModal.quotas[tgt.key]?.value || ''" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono" @input="setQuotaEntry(editGroupModal.quotas, tgt.key, Number(($event.target as HTMLInputElement).value), editGroupModal.quotas[tgt.key]?.unit || 'GB')" />
                      <select :value="editGroupModal.quotas[tgt.key]?.unit || 'GB'" class="rounded border border-slate-700 bg-slate-950 px-2 py-1" @change="setQuotaEntry(editGroupModal.quotas, tgt.key, editGroupModal.quotas[tgt.key]?.value || 0, ($event.target as HTMLSelectElement).value)">
                        <option value="MB">MB</option><option value="GB">GB</option><option value="TB">TB</option>
                      </select>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else-if="editGroupModal.tab === 'applications'">
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Application</th><th class="px-3 py-2 text-center">Allow</th><th class="px-3 py-2 text-center">Deny</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="appId in appIDs" :key="appId">
                    <td class="px-3 py-2 font-medium">{{ appLabels[appId] || appId }}</td>
                    <td v-for="ap in ['allow', 'deny']" :key="ap" class="px-3 py-2 text-center"><input type="checkbox" :checked="editGroupModal.app_perms[appId] === ap" @change="toggleMapPerm(editGroupModal.app_perms, appId, ap)" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>

          <template v-else>
            <div class="rounded-xl border border-slate-800 overflow-hidden">
              <table class="w-full text-left">
                <thead class="bg-slate-950 text-slate-400 uppercase"><tr><th class="px-3 py-2">Service</th><th class="px-3 py-2">Speed Limit</th><th class="px-3 py-2">Upload (MB/s)</th><th class="px-3 py-2">Download (MB/s)</th></tr></thead>
                <tbody class="divide-y divide-slate-800/80">
                  <tr v-for="svc in SPEED_SERVICES" :key="svc.id">
                    <td class="px-3 py-2 font-medium">{{ svc.label }}</td>
                    <td class="px-3 py-2"><select v-model="editGroupModal.speed_limits[svc.id].mode" class="rounded border border-slate-700 bg-slate-950 px-2 py-1"><option value="group">Unlimited</option><option value="cap">Set up speed cap</option><option value="advanced">Advanced settings</option></select></td>
                    <td class="px-3 py-2"><input v-model.number="editGroupModal.speed_limits[svc.id].upload_mbps" type="number" min="0" :disabled="editGroupModal.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                    <td class="px-3 py-2"><input v-model.number="editGroupModal.speed_limits[svc.id].download_mbps" type="number" min="0" :disabled="editGroupModal.speed_limits[svc.id].mode === 'group'" class="w-24 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono disabled:opacity-40" /></td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
        </div>

        <div v-if="modalErr" class="px-5 py-2 border-t border-slate-800/80">
          <InlineErrorAlert :message="modalErr" />
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton @click="editGroupModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="editGroupModal.saving" @click="saveEditGroupModal">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- PASSWORD GENERATOR MODAL (ref-027) -->
    <div v-if="passwordGenModal" class="fixed inset-0 z-[60] flex items-center justify-center bg-slate-950/80 p-4" @click.self="passwordGenModal = null">
      <div class="w-full max-w-sm rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl">
        <div class="font-semibold text-slate-100">Password generator</div>
        <input v-model="passwordGenModal.generated" type="text" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-sky-300 select-all" />
        <div class="flex justify-end gap-2">
          <ActionButton @click="passwordGenModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" @click="applyGeneratedPassword">Apply</ActionButton>
        </div>
      </div>
    </div>

    <!-- USER HOME APPLY CONFIRMATION MODAL -->
    <div
      v-if="confirmUserHomeChange"
      class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4"
      @click.self="!confirmUserHomeChange.busy && (confirmUserHomeChange = null)"
    >
      <div
        class="relative w-full max-w-md rounded-2xl border bg-slate-900 p-5 space-y-3.5 text-xs shadow-2xl overflow-hidden"
        :class="confirmUserHomeChange.targetEnabled ? 'border-sky-500/40' : 'border-amber-500/40'"
      >
        <WindowLoaderOverlay :loading="confirmUserHomeChange.busy" label="Applying User Home settings..." />
        <div
          class="font-semibold text-sm flex items-center gap-2"
          :class="confirmUserHomeChange.targetEnabled ? 'text-sky-300' : 'text-amber-300'"
        >
          <AlertTriangle class="h-4 w-4 shrink-0" />
          {{ confirmUserHomeChange.targetEnabled ? 'Enable User Home Service?' : 'Disable User Home Service?' }}
        </div>
        <div v-if="!confirmUserHomeChange.targetEnabled" class="space-y-2 text-slate-300 leading-relaxed">
          <p>
            Disabling the User Home service will immediately turn off personal <span class="font-mono text-slate-100">home</span> and
            <span class="font-mono text-slate-100">homes</span> folder access across File Manager, SMB, FTP/SFTP, and applications.
          </p>
          <div class="rounded-lg border border-slate-800 bg-slate-950/70 p-2.5 text-[11px] text-slate-200">
            <strong>Data retention:</strong> Existing user home directories and files
            (<span class="font-mono text-sky-300">{{ userHomeRole?.full_path || '@homes' }}/&lt;username&gt;</span>)
            will <strong>NOT be deleted</strong> and will remain safely stored on
            <strong>{{ userHomeRole?.volume_name || 'the assigned volume' }}</strong>.
          </div>
        </div>
        <div v-else class="space-y-2 text-slate-300 leading-relaxed">
          <p>
            Enabling the User Home service will activate personal home directories on
            <strong>{{ userHomeRole?.volume_name || 'the assigned volume' }}</strong>
            <span v-if="userHomeRole?.full_path" class="font-mono text-sky-300">({{ userHomeRole.full_path }})</span>.
          </p>
          <p class="text-[11px] text-slate-400">
            Each user will have access to their personal <span class="font-mono text-slate-200">home</span> directory in File Manager and enabled file services, and any existing <span class="font-mono text-slate-200">@homes/&lt;username&gt;</span> folders on that volume will be re-attached intact.
          </p>
        </div>
        <div class="flex justify-end gap-2 pt-1">
          <ActionButton :disabled="confirmUserHomeChange.busy" @click="confirmUserHomeChange = null">Cancel</ActionButton>
          <ActionButton variant="primary" :loading="confirmUserHomeChange.busy" @click="confirmAndApplyAdvanced">
            {{ confirmUserHomeChange.targetEnabled ? 'Enable & Apply' : 'Disable & Apply' }}
          </ActionButton>
        </div>
      </div>
    </div>

    <!-- DELETE CONFIRMATION MODAL -->
    <div v-if="confirmDelete" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!confirmDelete.busy && (confirmDelete = null)">
      <div class="relative w-full max-w-sm rounded-2xl border border-rose-500/40 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl overflow-hidden">
        <WindowLoaderOverlay :loading="confirmDelete.busy" label="Deleting..." />
        <div class="font-semibold text-rose-300 flex items-center gap-2">
          <Trash2 class="h-4 w-4" /> Delete {{ confirmDelete.kind === 'user' ? 'User' : 'Group' }}
        </div>
        <p class="text-slate-300">Permanently delete {{ confirmDelete.kind }} <strong>{{ confirmDelete.name }}</strong>?</p>
        <InlineErrorAlert v-if="modalErr" :message="modalErr" />
        <div class="flex justify-end gap-2">
          <ActionButton @click="confirmDelete = null">Cancel</ActionButton>
          <ActionButton variant="danger" :loading="confirmDelete.busy" @click="executeDeleteConfirm">Delete</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
