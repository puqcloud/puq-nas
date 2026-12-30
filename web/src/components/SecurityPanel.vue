<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Download,
  Edit3,
  FileKey2,
  Plus,
  RefreshCw,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  Upload,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  CertificateInfo,
  CertificateServiceBinding,
  FirewallProfile,
  FirewallRule,
  IPListEntry,
  SecurityBuiltinService,
  SecurityStateResponse,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'refresh'): void
}>()

type SecurityTab = 'security' | 'account' | 'firewall' | 'protection' | 'certificate' | 'advanced'
const activeTab = ref<SecurityTab>('security')
const loading = ref(false)
const saving = ref(false)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)
watch(okMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Security')
    okMsg.value = null
  }
})

const savedState = ref<SecurityStateResponse | null>(null)
const draft = ref<SecurityStateResponse | null>(null)
const interfaces = ref<string[]>(['eth0'])
const builtinServices = ref<SecurityBuiltinService[]>([])
const currentClientIP = ref('')
const kernelVulns = ref<Record<string, string>>({})

// Collapsible sections
const accountProtectionOpen = ref(false)
const dosProtectionOpen = ref(false)

// Tab 1 Modals: Allowed websites & Trusted Proxies
const showAllowedWebsitesModal = ref(false)
const newAllowedOrigin = ref('')
const showTrustedProxiesModal = ref(false)
const newTrustedProxy = ref('')

// Tab 2 Modal: Specific 2FA users/groups
const showSpecific2FAModal = ref(false)
const availableUsers = ref<string[]>([])
const availableGroups = ref<string[]>([])
const loadingIdentity = ref(false)

// Tab 3 Modal: Firewall Edit Rules
const showFirewallRulesModal = ref(false)
const editingRuleIdx = ref<number | null>(null)
const showRuleEditorModal = ref(false)
const ruleDraft = ref<FirewallRule>({
  id: '',
  name: '',
  enabled: true,
  ports: '3035',
  services: [],
  protocol: 'tcp',
  source_ip: 'all',
  interface: 'all',
  action: 'allow',
})
const rulePortMode = ref<'all' | 'services' | 'custom'>('custom')

// Tab 4 Modal: Auto Block Allow/Block List
const showAllowBlockModal = ref(false)
const ipListTab = ref<'block' | 'allow'>('block')
const ipListSearch = ref('')
const showAddIPModal = ref(false)
const addIPValue = ref('')
const addIPDesc = ref('')

// Tab 5 Certificate state & modals
const certificates = ref<CertificateInfo[]>([])
const certBindings = ref<CertificateServiceBinding[]>([])
const selectedCertID = ref<string | null>(null)
const certActionMenuOpen = ref(false)
const showCertSettingsModal = ref(false)
const bindingsDraft = ref<Record<string, string>>({})
const showCertEditModal = ref(false)
const editCertDesc = ref('')
const editCertDefault = ref(false)
const showCertExportModal = ref(false)
const exportIncludeKey = ref(false)
const exportPassword = ref('')
const exportErr = ref<string | null>(null)

// Create Certificate Wizard
const showCertWizard = ref(false)
const wizardStep = ref<1 | 2 | 3>(1)
const wizardMode = ref<'add' | 'replace'>('add')
const wizardTargetID = ref('')
const wizardDesc = ref('')
const wizardMethod = ref<'import' | 'lets_encrypt' | 'self_signed'>('import')
const wizardSetDefault = ref(false)
const importKeyFile = ref<File | null>(null)
const importCertFile = ref<File | null>(null)
const importChainFile = ref<File | null>(null)
const leDomain = ref('')
const leEmail = ref('')
const leSANs = ref('')

const TLS_CUSTOM_CIPHERS = [
  'TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256',
  'TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256',
  'TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384',
  'TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384',
  'TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256',
  'TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256',
  'TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA',
  'TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA',
]

const selectedCert = computed(() =>
  certificates.value.find((c) => c.id === selectedCertID.value) || certificates.value[0] || null,
)

const activeFirewallProfile = computed<FirewallProfile | null>(() => {
  if (!draft.value) return null
  return (
    draft.value.firewall.profiles.find((p) => p.name === draft.value!.firewall.active_profile) ||
    draft.value.firewall.profiles[0] ||
    null
  )
})

const filteredBlockList = computed<IPListEntry[]>(() => {
  const list = draft.value?.protection.auto_block.block_list || []
  const q = ipListSearch.value.trim().toLowerCase()
  if (!q) return list
  return list.filter((e) => e.ip.toLowerCase().includes(q) || (e.description || '').toLowerCase().includes(q))
})

const filteredAllowList = computed<IPListEntry[]>(() => {
  const list = draft.value?.protection.auto_block.allow_list || []
  const q = ipListSearch.value.trim().toLowerCase()
  if (!q) return list
  return list.filter((e) => e.ip.toLowerCase().includes(q) || (e.description || '').toLowerCase().includes(q))
})

const hasSelfLockoutWarning = computed(() => {
  if (!draft.value?.firewall.enabled || !activeFirewallProfile.value) return false
  const prof = activeFirewallProfile.value
  const webRule = prof.rules.find(
    (r) => r.enabled && (r.ports === 'all' || r.ports.split(',').some((p) => p.trim() === '3035')),
  )
  if (webRule) return webRule.action === 'deny'
  return prof.default_policy === 'deny'
})

function cloneState(src: SecurityStateResponse): SecurityStateResponse {
  const c = JSON.parse(JSON.stringify(src)) as SecurityStateResponse
  c.general.allowed_frame_websites = Array.isArray(c.general.allowed_frame_websites) ? c.general.allowed_frame_websites : []
  c.general.trusted_proxies = Array.isArray(c.general.trusted_proxies) ? c.general.trusted_proxies : []
  c.account.enforce_2fa_users = Array.isArray(c.account.enforce_2fa_users) ? c.account.enforce_2fa_users : []
  c.account.enforce_2fa_groups = Array.isArray(c.account.enforce_2fa_groups) ? c.account.enforce_2fa_groups : []
  c.firewall.profiles = Array.isArray(c.firewall.profiles)
    ? c.firewall.profiles.map((p) => ({
        ...p,
        rules: Array.isArray(p.rules)
          ? p.rules.map((r) => ({ ...r, services: Array.isArray(r.services) ? r.services : [] }))
          : [],
      }))
    : []
  c.protection.auto_block.allow_list = Array.isArray(c.protection.auto_block.allow_list) ? c.protection.auto_block.allow_list : []
  c.protection.auto_block.block_list = Array.isArray(c.protection.auto_block.block_list) ? c.protection.auto_block.block_list : []
  c.advanced.custom_ciphers = Array.isArray(c.advanced.custom_ciphers) ? c.advanced.custom_ciphers : []
  return c
}

async function fetchSecurity() {
  loading.value = true
  errMsg.value = null
  try {
    const [secRes, certRes] = await Promise.all([
      fetch('/api/v1/system/security', { cache: 'no-store' }),
      fetch('/api/v1/system/security/certificates', { cache: 'no-store' }),
    ])
    if (!secRes.ok) {
      const p = await secRes.json().catch(() => ({}))
      throw new Error(p.error || `HTTP ${secRes.status}`)
    }
    const data = (await secRes.json()) as SecurityStateResponse
    savedState.value = cloneState(data)
    draft.value = cloneState(data)
    interfaces.value = data.interfaces || ['eth0']
    builtinServices.value = data.builtin_services || []
    currentClientIP.value = data.current_client_ip || ''
    kernelVulns.value = data.kernel_vulnerabilities || {}

    if (certRes.ok) {
      const cdata = (await certRes.json()) as {
        certificates: CertificateInfo[]
        service_bindings: CertificateServiceBinding[]
      }
      certificates.value = cdata.certificates || []
      certBindings.value = cdata.service_bindings || []
      if (!selectedCertID.value && certificates.value.length > 0) {
        selectedCertID.value = certificates.value[0].id
      }
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load security settings'
  } finally {
    loading.value = false
  }
}

async function applySettings() {
  if (!draft.value) return
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/system/security', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        general: draft.value.general,
        account: draft.value.account,
        firewall: draft.value.firewall,
        protection: draft.value.protection,
        advanced: draft.value.advanced,
      }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) {
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
    await fetchSecurity()
    okMsg.value = 'Security settings applied.'
    emit('refresh')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to apply security settings'
  } finally {
    saving.value = false
  }
}

function resetDraft() {
  if (!savedState.value) return
  draft.value = cloneState(savedState.value)
  errMsg.value = null
  okMsg.value = null
}

function addAllowedWebsite() {
  if (!draft.value) return
  const val = newAllowedOrigin.value.trim()
  if (!val) return
  if (!draft.value.general.allowed_frame_websites.includes(val)) {
    draft.value.general.allowed_frame_websites.push(val)
  }
  newAllowedOrigin.value = ''
}

function removeAllowedWebsite(idx: number) {
  draft.value?.general.allowed_frame_websites.splice(idx, 1)
}

function addTrustedProxy() {
  if (!draft.value) return
  const val = newTrustedProxy.value.trim()
  if (!val) return
  if (!draft.value.general.trusted_proxies.includes(val)) {
    draft.value.general.trusted_proxies.push(val)
  }
  newTrustedProxy.value = ''
}

function removeTrustedProxy(idx: number) {
  draft.value?.general.trusted_proxies.splice(idx, 1)
}

async function openSpecific2FAModal() {
  showSpecific2FAModal.value = true
  loadingIdentity.value = true
  try {
    const [uRes, gRes] = await Promise.all([
      fetch('/api/v1/users', { cache: 'no-store' }),
      fetch('/api/v1/groups', { cache: 'no-store' }),
    ])
    if (uRes.ok) {
      const uData = await uRes.json()
      availableUsers.value = (uData.users || []).map((u: { username: string }) => u.username)
    }
    if (gRes.ok) {
      const gData = await gRes.json()
      availableGroups.value = (gData.groups || []).map((g: { name: string }) => g.name)
    }
  } finally {
    loadingIdentity.value = false
  }
}

function toggle2FAUser(u: string) {
  if (!draft.value) return
  const list = draft.value.account.enforce_2fa_users
  const idx = list.indexOf(u)
  if (idx >= 0) list.splice(idx, 1)
  else list.push(u)
}

function toggle2FAGroup(g: string) {
  if (!draft.value) return
  const list = draft.value.account.enforce_2fa_groups
  const idx = list.indexOf(g)
  if (idx >= 0) list.splice(idx, 1)
  else list.push(g)
}

function openCreateRule() {
  editingRuleIdx.value = null
  rulePortMode.value = 'custom'
  ruleDraft.value = {
    id: `rule-${Date.now().toString(36)}`,
    name: 'Custom Rule',
    enabled: true,
    ports: '',
    services: [],
    protocol: 'tcp',
    source_ip: 'all',
    interface: 'all',
    action: 'allow',
  }
  showRuleEditorModal.value = true
}

function openEditRule(idx: number) {
  const prof = activeFirewallProfile.value
  if (!prof) return
  editingRuleIdx.value = idx
  const r = prof.rules[idx]
  ruleDraft.value = JSON.parse(JSON.stringify(r)) as FirewallRule
  if (r.ports === 'all') rulePortMode.value = 'all'
  else if ((r.services || []).length > 0) rulePortMode.value = 'services'
  else rulePortMode.value = 'custom'
  showRuleEditorModal.value = true
}

function toggleServiceInRule(svc: SecurityBuiltinService) {
  if (!ruleDraft.value.services) ruleDraft.value.services = []
  const idx = ruleDraft.value.services.indexOf(svc.id)
  if (idx >= 0) ruleDraft.value.services.splice(idx, 1)
  else ruleDraft.value.services.push(svc.id)

  const selected = builtinServices.value.filter((s) => ruleDraft.value.services!.includes(s.id))
  ruleDraft.value.ports = selected.map((s) => s.ports).join(',')
  if (selected.length === 1) {
    ruleDraft.value.protocol = selected[0].protocol as FirewallRule['protocol']
    ruleDraft.value.name = selected[0].name
  } else if (selected.length > 1) {
    ruleDraft.value.protocol = 'all'
    ruleDraft.value.name = selected.map((s) => s.name).join(', ')
  }
}

function saveRuleDraft() {
  const prof = activeFirewallProfile.value
  if (!prof) return
  if (rulePortMode.value === 'all') {
    ruleDraft.value.ports = 'all'
    ruleDraft.value.services = []
  }
  if (!ruleDraft.value.ports.trim()) {
    ruleDraft.value.ports = 'all'
  }
  if (editingRuleIdx.value !== null) {
    prof.rules[editingRuleIdx.value] = { ...ruleDraft.value }
  } else {
    prof.rules.push({ ...ruleDraft.value })
  }
  showRuleEditorModal.value = false
}

function deleteRule(idx: number) {
  activeFirewallProfile.value?.rules.splice(idx, 1)
}

async function addIPListEntry() {
  const ip = addIPValue.value.trim()
  if (!ip) return
  saving.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/system/security/autoblock/entries', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        list: ipListTab.value,
        ip,
        description: addIPDesc.value.trim(),
      }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    addIPValue.value = ''
    addIPDesc.value = ''
    showAddIPModal.value = false
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to add IP entry'
  } finally {
    saving.value = false
  }
}

async function removeIPListEntry(list: 'allow' | 'block', ip: string, clearAll = false) {
  saving.value = true
  errMsg.value = null
  try {
    const qs = clearAll
      ? `list=${list}&all=1`
      : `list=${list}&ip=${encodeURIComponent(ip)}`
    const res = await fetch(`/api/v1/system/security/autoblock/entries?${qs}`, {
      method: 'DELETE',
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to remove IP entry'
  } finally {
    saving.value = false
  }
}

function openCertWizard() {
  wizardStep.value = 1
  wizardMode.value = 'add'
  wizardTargetID.value = selectedCert.value?.id || certificates.value[0]?.id || ''
  wizardDesc.value = ''
  wizardMethod.value = 'import'
  wizardSetDefault.value = false
  importKeyFile.value = null
  importCertFile.value = null
  importChainFile.value = null
  leDomain.value = ''
  leEmail.value = ''
  leSANs.value = ''
  showCertWizard.value = true
}

function openCertSettingsModal() {
  const map: Record<string, string> = {}
  for (const b of certBindings.value) {
    map[b.service_id] = b.cert_id
  }
  bindingsDraft.value = map
  showCertSettingsModal.value = true
}

async function saveCertBindings() {
  saving.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/system/security/certificates/bindings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ bindings: bindingsDraft.value }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    showCertSettingsModal.value = false
    okMsg.value = 'Certificate service bindings updated.'
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to update certificate bindings'
  } finally {
    saving.value = false
  }
}

function openEditCertModal() {
  if (!selectedCert.value) return
  certActionMenuOpen.value = false
  editCertDesc.value = selectedCert.value.description
  editCertDefault.value = selectedCert.value.is_default
  showCertEditModal.value = true
}

async function saveCertEdit() {
  if (!selectedCert.value) return
  saving.value = true
  errMsg.value = null
  try {
    const res = await fetch(`/api/v1/system/security/certificates/${encodeURIComponent(selectedCert.value.id)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        description: editCertDesc.value.trim(),
        set_default: editCertDefault.value,
      }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    showCertEditModal.value = false
    okMsg.value = 'Certificate updated.'
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to update certificate'
  } finally {
    saving.value = false
  }
}

async function deleteSelectedCert() {
  if (!selectedCert.value) return
  certActionMenuOpen.value = false
  saving.value = true
  errMsg.value = null
  try {
    const res = await fetch(`/api/v1/system/security/certificates/${encodeURIComponent(selectedCert.value.id)}`, {
      method: 'DELETE',
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    selectedCertID.value = null
    okMsg.value = 'Certificate deleted.'
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to delete certificate'
  } finally {
    saving.value = false
  }
}

async function renewSelectedCert() {
  if (!selectedCert.value) return
  certActionMenuOpen.value = false
  saving.value = true
  errMsg.value = null
  try {
    const res = await fetch(`/api/v1/system/security/certificates/${encodeURIComponent(selectedCert.value.id)}/renew`, {
      method: 'POST',
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    okMsg.value = 'Certificate renewed.'
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to renew certificate'
  } finally {
    saving.value = false
  }
}

function exportSelectedCert() {
  if (!selectedCert.value) return
  certActionMenuOpen.value = false
  exportIncludeKey.value = false
  exportPassword.value = ''
  exportErr.value = null
  showCertExportModal.value = true
}

async function performCertExport() {
  if (!selectedCert.value) return
  const certID = selectedCert.value.id
  if (!exportIncludeKey.value) {
    showCertExportModal.value = false
    window.location.href = `/api/v1/system/security/certificates/${encodeURIComponent(certID)}/export`
    return
  }
  if (!exportPassword.value) {
    exportErr.value = 'Enter your administrator password to include the private key.'
    return
  }
  saving.value = true
  exportErr.value = null
  try {
    const res = await fetch(`/api/v1/system/security/certificates/${encodeURIComponent(certID)}/export`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        confirm_password: exportPassword.value,
        include_private_key: true,
      }),
    })
    if (!res.ok) {
      const payload = await res.json().catch(() => ({}))
      throw new Error(payload.error || `HTTP ${res.status}`)
    }
    const blob = await res.blob()
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `puqnas-${certID}.tar.gz`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    showCertExportModal.value = false
  } catch (err) {
    exportErr.value = err instanceof Error ? err.message : 'Failed to export certificate'
  } finally {
    saving.value = false
  }
}

async function submitWizard() {
  saving.value = true
  errMsg.value = null
  try {
    if (wizardMethod.value === 'import') {
      if (!importKeyFile.value || !importCertFile.value) {
        throw new Error('Private key and certificate files are required.')
      }
      const fd = new FormData()
      fd.append('mode', wizardMode.value)
      if (wizardMode.value === 'replace') fd.append('target_id', wizardTargetID.value)
      fd.append('description', wizardDesc.value.trim())
      fd.append('set_default', wizardSetDefault.value ? 'true' : 'false')
      fd.append('key', importKeyFile.value)
      fd.append('cert', importCertFile.value)
      if (importChainFile.value) fd.append('chain', importChainFile.value)
      const res = await fetch('/api/v1/system/security/certificates/import', {
        method: 'POST',
        body: fd,
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      selectedCertID.value = payload.id
    } else if (wizardMethod.value === 'lets_encrypt') {
      const res = await fetch('/api/v1/system/security/certificates/letsencrypt', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          mode: wizardMode.value,
          target_id: wizardMode.value === 'replace' ? wizardTargetID.value : '',
          description: wizardDesc.value.trim(),
          set_default: wizardSetDefault.value,
          domain: leDomain.value.trim(),
          email: leEmail.value.trim(),
          sans: leSANs.value.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean),
        }),
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      selectedCertID.value = payload.id
    } else {
      const res = await fetch('/api/v1/system/security/certificates/self-signed', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          mode: wizardMode.value,
          target_id: wizardMode.value === 'replace' ? wizardTargetID.value : '',
          description: wizardDesc.value.trim(),
          set_default: wizardSetDefault.value,
        }),
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
      selectedCertID.value = payload.id
    }
    showCertWizard.value = false
    okMsg.value = 'Certificate saved and activated.'
    await fetchSecurity()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Certificate operation failed'
  } finally {
    saving.value = false
  }
}

function toggleCustomCipher(cipher: string) {
  if (!draft.value) return
  if (!draft.value.advanced.custom_ciphers) draft.value.advanced.custom_ciphers = []
  const idx = draft.value.advanced.custom_ciphers.indexOf(cipher)
  if (idx >= 0) draft.value.advanced.custom_ciphers.splice(idx, 1)
  else draft.value.advanced.custom_ciphers.push(cipher)
}

function formatDateShort(iso: string): string {
  if (!iso) return '-'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleDateString()
}

onMounted(() => {
  void fetchSecurity()
  void fetchBackupTokens()
})

interface BackupProviderTokenInfo {
  id: string
  client_name: string
  created_by: string
  token_prefix: string
  created_at: string
  last_used_at?: string
}

const backupTokens = ref<BackupProviderTokenInfo[]>([])
const backupTlsSha256 = ref('')
const backupTokensLoading = ref(false)
const newBackupTokenName = ref('Backup Center')
const createdBackupToken = ref<{
  token: string
  tls_cert_sha256: string
  info: BackupProviderTokenInfo
} | null>(null)

async function fetchBackupTokens() {
  backupTokensLoading.value = true
  try {
    const res = await fetch('/api/v1/system/backup-tokens')
    if (!res.ok) return
    const payload = await res.json().catch(() => ({}))
    backupTokens.value = Array.isArray(payload.tokens) ? payload.tokens : []
    backupTlsSha256.value = typeof payload.tls_cert_sha256 === 'string' ? payload.tls_cert_sha256 : ''
  } catch {
    // Non-admin or unavailable token store should not block the rest of SecurityPanel
  } finally {
    backupTokensLoading.value = false
  }
}

async function createBackupToken() {
  errMsg.value = null
  okMsg.value = null
  saving.value = true
  try {
    const res = await fetch('/api/v1/system/backup-tokens', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ client_name: newBackupTokenName.value.trim() || 'Backup Center' }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    createdBackupToken.value = payload
    okMsg.value = 'Backup Provider API token created. Copy it now; it will not be shown again.'
    await fetchBackupTokens()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to create backup token'
  } finally {
    saving.value = false
  }
}

async function revokeBackupToken(id: string) {
  errMsg.value = null
  okMsg.value = null
  saving.value = true
  try {
    const res = await fetch(`/api/v1/system/backup-tokens/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (createdBackupToken.value?.info?.id === id) {
      createdBackupToken.value = null
    }
    okMsg.value = 'Backup Provider API token revoked.'
    await fetchBackupTokens()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to revoke backup token'
  } finally {
    saving.value = false
  }
}

async function copyText(val: string) {
  if (!val) return
  try {
    await navigator.clipboard.writeText(val)
    okMsg.value = 'Copied to clipboard.'
  } catch {
    errMsg.value = 'Clipboard copy failed'
  }
}
</script>

<template>
  <div class="relative flex-1 min-h-full flex flex-col">
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Applying security changes...' : 'Loading security configuration...'" />

    <!-- Top Tabs -->
    <div class="flex items-center gap-1 border-b px-5 pt-2" style="border-color: var(--puq-border);">
      <button
        v-for="tab in ([
          ['security', 'Security'],
          ['account', 'Account'],
          ['firewall', 'Firewall'],
          ['protection', 'Protection'],
          ['certificate', 'Certificate'],
          ['advanced', 'Advanced'],
        ] as Array<[SecurityTab, string]>)"
        :key="tab[0]"
        type="button"
        class="px-3.5 py-2 text-xs font-semibold border-b-2 -mb-px transition cursor-pointer"
        :class="activeTab === tab[0] ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent hover:opacity-80'"
        :style="activeTab !== tab[0] ? { color: 'var(--puq-text-muted)' } : undefined"
        @click="activeTab = tab[0]; okMsg = null; errMsg = null"
      >
        {{ tab[1] }}
      </button>
    </div>

    <div class="flex-1 overflow-auto p-5 space-y-4">
      <InlineErrorAlert :message="errMsg" />

      <template v-if="draft">
        <!-- TAB 1: SECURITY -->
        <div v-if="activeTab === 'security'" class="space-y-5 text-xs">
          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">General</h3>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.general.skip_ip_check" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Enhance browser compatibility by skipping IP checking</span>
            </label>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.general.enable_csrf_protection" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Improve protection against cross-site request forgery attacks</span>
            </label>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.general.enable_csp_header" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Improve security with HTTP Content Security Policy (CSP) header</span>
            </label>

            <div class="pt-1 space-y-2">
              <label class="flex items-center gap-2.5 cursor-pointer">
                <input v-model="draft.general.iframe_policy" type="radio" value="disallow" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Do not allow PUQ-NAS to be embedded with iFrame</span>
              </label>
              <div class="flex flex-wrap items-center gap-3">
                <label class="flex items-center gap-2.5 cursor-pointer">
                  <input v-model="draft.general.iframe_policy" type="radio" value="allow_list" class="h-3.5 w-3.5 accent-[#0077e6]" />
                  <span>Allow specific websites to embed PUQ-NAS with iFrame</span>
                </label>
                <ActionButton
                  size="sm"
                  :disabled="draft.general.iframe_policy !== 'allow_list'"
                  @click="showAllowedWebsitesModal = true"
                >
                  Allowed websites ({{ draft.general.allowed_frame_websites.length }})
                </ActionButton>
              </div>
            </div>

            <label class="flex items-start gap-2.5 pt-1 cursor-pointer">
              <input v-model="draft.general.clear_sessions_on_restart" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Clear all saved user login sessions upon system restart</span>
            </label>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Login Settings</h3>
            <div class="flex items-center gap-3">
              <label for="logout-timer" class="font-medium">Logout timer (minutes):</label>
              <input
                id="logout-timer"
                v-model.number="draft.general.logout_timer_minutes"
                type="number"
                min="1"
                max="10080"
                class="w-24 rounded-lg border px-2.5 py-1 text-xs"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
              />
            </div>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.general.allow_stay_signed_in" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Allow users to stay signed in on web browsers</span>
            </label>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.general.allow_2fa_trusted_devices" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Allow users on web browsers to skip 2-factor authentication by trusting devices</span>
            </label>
          </div>

          <div class="rounded-xl border p-4 flex items-center justify-between gap-4" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="space-y-1">
              <h3 class="text-sm font-bold">Trusted Proxies</h3>
              <p style="color: var(--puq-text-muted);">
                Trust X-Forwarded-For client IP headers when connections arrive from designated reverse proxy IP addresses or CIDR subnets.
              </p>
            </div>
            <ActionButton size="sm" @click="showTrustedProxiesModal = true">
              Trusted Proxies ({{ draft.general.trusted_proxies.length }})
            </ActionButton>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="flex flex-wrap items-start justify-between gap-3">
              <div class="space-y-1">
                <h3 class="text-sm font-bold">Backup Provider API Tokens</h3>
                <p style="color: var(--puq-text-muted);">
                  Allow remote PUQ-NAS Backup Center instances to connect securely via HTTPS using Bearer tokens and TLS certificate pinning.
                </p>
              </div>
              <ActionButton size="sm" :disabled="backupTokensLoading" @click="fetchBackupTokens">
                Refresh
              </ActionButton>
            </div>

            <div v-if="backupTlsSha256" class="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
              <span class="font-medium">TLS SHA-256 Pin:</span>
              <code class="text-[11px] break-all flex-1">{{ backupTlsSha256 }}</code>
              <ActionButton size="sm" @click="copyText(backupTlsSha256)">Copy</ActionButton>
            </div>

            <div class="flex flex-wrap items-center gap-2">
              <input
                v-model="newBackupTokenName"
                type="text"
                placeholder="Client name (e.g. Offsite Backup NAS)"
                class="flex-1 min-w-[200px] rounded-lg border px-2.5 py-1.5 text-xs"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
              />
              <ActionButton size="sm" variant="primary" :disabled="saving" @click="createBackupToken">
                Create Token
              </ActionButton>
            </div>

            <div v-if="createdBackupToken" class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 p-3 space-y-2">
              <div class="flex items-center justify-between gap-2">
                <span class="font-semibold text-emerald-600 dark:text-emerald-400">New Token (copy now, shown once):</span>
                <div class="flex items-center gap-2">
                  <ActionButton size="sm" @click="copyText(createdBackupToken.token)">Copy Token</ActionButton>
                  <ActionButton size="sm" @click="createdBackupToken = null">Dismiss</ActionButton>
                </div>
              </div>
              <code class="block text-[11px] break-all select-all">{{ createdBackupToken.token }}</code>
            </div>

            <div v-if="backupTokens.length > 0" class="overflow-x-auto rounded-lg border" style="border-color: var(--puq-border);">
              <table class="w-full text-left border-collapse">
                <thead>
                  <tr class="border-b" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
                    <th class="px-3 py-2 font-semibold">Client</th>
                    <th class="px-3 py-2 font-semibold">Prefix</th>
                    <th class="px-3 py-2 font-semibold">Created</th>
                    <th class="px-3 py-2 font-semibold">Last Used</th>
                    <th class="px-3 py-2 font-semibold text-right">Action</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="tok in backupTokens" :key="tok.id" class="border-b last:border-b-0" style="border-color: var(--puq-border);">
                    <td class="px-3 py-2 font-medium">{{ tok.client_name }}</td>
                    <td class="px-3 py-2 font-mono text-[11px]">{{ tok.token_prefix }}</td>
                    <td class="px-3 py-2">{{ formatDateShort(tok.created_at) }}</td>
                    <td class="px-3 py-2">{{ tok.last_used_at ? formatDateShort(tok.last_used_at) : 'Never' }}</td>
                    <td class="px-3 py-2 text-right">
                      <ActionButton size="sm" variant="danger" :disabled="saving" @click="revokeBackupToken(tok.id)">
                        Revoke
                      </ActionButton>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-else class="text-[11px]" style="color: var(--puq-text-muted);">
              No Backup Provider API tokens issued yet.
            </p>
          </div>
        </div>

        <!-- TAB 2: ACCOUNT -->
        <div v-else-if="activeTab === 'account'" class="space-y-5 text-xs">
          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">2-Factor Authentication</h3>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.account.enforce_2fa" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span class="font-medium">Enforce 2-factor authentication for the following users</span>
            </label>

            <div class="pl-6 space-y-2" :class="{ 'opacity-50 pointer-events-none': !draft.account.enforce_2fa }">
              <label class="flex items-center gap-2.5 cursor-pointer">
                <input v-model="draft.account.enforce_2fa_scope" type="radio" value="administrators" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Administrator group users</span>
              </label>
              <label class="flex items-center gap-2.5 cursor-pointer">
                <input v-model="draft.account.enforce_2fa_scope" type="radio" value="all" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>All users</span>
              </label>
              <div class="flex items-center gap-3">
                <label class="flex items-center gap-2.5 cursor-pointer">
                  <input v-model="draft.account.enforce_2fa_scope" type="radio" value="specific" class="h-3.5 w-3.5 accent-[#0077e6]" />
                  <span>Specific users or groups</span>
                </label>
                <ActionButton
                  size="sm"
                  :disabled="draft.account.enforce_2fa_scope !== 'specific'"
                  @click="openSpecific2FAModal"
                >
                  Settings ({{ draft.account.enforce_2fa_users.length + draft.account.enforce_2fa_groups.length }})
                </ActionButton>
              </div>
              <p class="text-[11px]" style="color: var(--puq-text-muted);">
                Users covered by this policy will be prompted to configure TOTP in Personal -&gt; Account.
              </p>
            </div>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Adaptive MFA</h3>
            <p style="color: var(--puq-text-muted);">
              Require multi-factor authentication when administrator accounts sign in from untrusted browsers or unrecognized IP addresses.
            </p>
            <label class="flex items-start gap-2.5 cursor-pointer">
              <input v-model="draft.account.enable_adaptive_mfa" type="checkbox" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Enable Adaptive Multi-Factor Authentication for administrator group users</span>
            </label>
          </div>

          <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <button
              type="button"
              class="w-full flex items-center justify-between px-4 py-3 text-left font-bold text-sm cursor-pointer hover:bg-black/5"
              @click="accountProtectionOpen = !accountProtectionOpen"
            >
              <span>Account Protection</span>
              <ChevronDown v-if="accountProtectionOpen" class="h-4 w-4" />
              <ChevronRight v-else class="h-4 w-4" />
            </button>
            <div v-if="accountProtectionOpen" class="px-4 pb-4 space-y-3 border-t pt-3" style="border-color: var(--puq-border);">
              <label class="flex items-center gap-2.5 cursor-pointer">
                <input v-model="draft.account.enable_account_protection" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span class="font-medium">Enable account protection</span>
              </label>
              <div class="grid gap-3 sm:grid-cols-2 pl-6" :class="{ 'opacity-50 pointer-events-none': !draft.account.enable_account_protection }">
                <div class="rounded-lg border p-3 space-y-2" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
                  <div class="font-semibold">Untrusted Clients</div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Login attempts:</span>
                    <input v-model.number="draft.account.account_untrusted_attempts" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Within (minutes):</span>
                    <input v-model.number="draft.account.account_untrusted_within_minutes" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Cancel block after (min):</span>
                    <input v-model.number="draft.account.account_untrusted_block_minutes" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                </div>
                <div class="rounded-lg border p-3 space-y-2" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
                  <div class="font-semibold">Trusted Clients</div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Login attempts:</span>
                    <input v-model.number="draft.account.account_trusted_attempts" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Within (minutes):</span>
                    <input v-model.number="draft.account.account_trusted_within_minutes" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                  <div class="flex items-center justify-between gap-2">
                    <span>Cancel block after (min):</span>
                    <input v-model.number="draft.account.account_trusted_block_minutes" type="number" min="1" class="w-20 rounded border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- TAB 3: FIREWALL -->
        <div v-else-if="activeTab === 'firewall'" class="space-y-5 text-xs">
          <div
            v-if="hasSelfLockoutWarning"
            class="rounded-xl border border-amber-300 bg-amber-50 px-3.5 py-2.5 text-xs text-amber-800 flex items-start gap-2"
          >
            <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
            <span>
              Warning: Your active firewall rules or default policy may block HTTPS management port <strong>3035</strong>. Verify your rules before applying.
            </span>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">General</h3>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="draft.firewall.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span class="font-medium">Enable firewall</span>
            </label>
            <label class="flex items-center gap-2.5 pl-6 cursor-pointer" :class="{ 'opacity-50': !draft.firewall.enabled }">
              <input v-model="draft.firewall.enable_notifications" :disabled="!draft.firewall.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Enable firewall notifications</span>
            </label>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Firewall Profile</h3>
            <div class="flex flex-wrap items-center gap-3">
              <label for="fw-profile" class="font-medium">Firewall Profile:</label>
              <select
                id="fw-profile"
                v-model="draft.firewall.active_profile"
                class="rounded-lg border px-3 py-1.5 text-xs"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
              >
                <option v-for="p in draft.firewall.profiles" :key="p.name" :value="p.name">{{ p.name }}</option>
              </select>
              <ActionButton size="sm" @click="showFirewallRulesModal = true">
                Edit Rules ({{ activeFirewallProfile?.rules.length || 0 }})
              </ActionButton>
            </div>
            <p class="text-[11px]" style="color: var(--puq-text-muted);">
              Rules are applied atomically via host <span class="font-mono">nftables</span> (<span class="font-mono">table inet puqnas_fw</span>) and reflected in Control Panel -&gt; Info Center -&gt; Service.
            </p>
          </div>
        </div>

        <!-- TAB 4: PROTECTION -->
        <div v-else-if="activeTab === 'protection'" class="space-y-5 text-xs">
          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Auto Block</h3>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="draft.protection.auto_block.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span class="font-medium">Enable auto block</span>
            </label>

            <div class="pl-6 space-y-2.5" :class="{ 'opacity-50 pointer-events-none': !draft.protection.auto_block.enabled }">
              <div class="flex items-center gap-3">
                <span class="w-36">Login attempts:</span>
                <input v-model.number="draft.protection.auto_block.login_attempts" type="number" min="1" class="w-24 rounded-lg border px-2.5 py-1 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" />
              </div>
              <div class="flex items-center gap-3">
                <span class="w-36">Within (minutes):</span>
                <input v-model.number="draft.protection.auto_block.within_minutes" type="number" min="1" class="w-24 rounded-lg border px-2.5 py-1 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" />
              </div>
              <label class="flex items-center gap-2.5 pt-1 cursor-pointer">
                <input v-model="draft.protection.auto_block.enable_expiration" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Enable block expiration</span>
              </label>
              <div class="flex items-center gap-3 pl-6">
                <span class="w-30">Unblock after (days):</span>
                <input
                  v-model.number="draft.protection.auto_block.unblock_after_days"
                  :disabled="!draft.protection.auto_block.enable_expiration"
                  type="number"
                  min="0"
                  class="w-24 rounded-lg border px-2.5 py-1 text-xs"
                  style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
                />
              </div>
            </div>

            <div class="pt-2">
              <ActionButton size="sm" @click="showAllowBlockModal = true">
                Allow/Block List ({{ draft.protection.auto_block.block_list.length }} blocked / {{ draft.protection.auto_block.allow_list.length }} allowed)
              </ActionButton>
            </div>
          </div>

          <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <button
              type="button"
              class="w-full flex items-center justify-between px-4 py-3 text-left font-bold text-sm cursor-pointer hover:bg-black/5"
              @click="dosProtectionOpen = !dosProtectionOpen"
            >
              <span>Denial-of-Service (DoS) Protection</span>
              <ChevronDown v-if="dosProtectionOpen" class="h-4 w-4" />
              <ChevronRight v-else class="h-4 w-4" />
            </button>
            <div v-if="dosProtectionOpen" class="px-4 pb-4 space-y-2.5 border-t pt-3" style="border-color: var(--puq-border);">
              <label class="flex items-center gap-2.5 cursor-pointer">
                <input v-model="draft.protection.dos.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span class="font-medium">Enable DoS protection</span>
              </label>
              <label class="flex items-center gap-2.5 pl-6 cursor-pointer" :class="{ 'opacity-50': !draft.protection.dos.enabled }">
                <input v-model="draft.protection.dos.enable_syn_flood_protection" :disabled="!draft.protection.dos.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Enable SYN flood protection (TCP SYN cookies and rate limit)</span>
              </label>
              <label class="flex items-center gap-2.5 pl-6 cursor-pointer" :class="{ 'opacity-50': !draft.protection.dos.enabled }">
                <input v-model="draft.protection.dos.enable_icmp_flood_protection" :disabled="!draft.protection.dos.enabled" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
                <span>Enable ICMP flood rate limiting</span>
              </label>
            </div>
          </div>
        </div>

        <!-- TAB 5: CERTIFICATE -->
        <div v-else-if="activeTab === 'certificate'" class="space-y-4 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 relative">
              <ActionButton variant="primary" size="sm" @click="openCertWizard">
                <Plus class="h-3.5 w-3.5" />
                Add
              </ActionButton>
              <div class="relative">
                <ActionButton size="sm" :disabled="!selectedCert" @click="certActionMenuOpen = !certActionMenuOpen">
                  Action
                  <ChevronDown class="h-3.5 w-3.5" />
                </ActionButton>
                <div
                  v-if="certActionMenuOpen && selectedCert"
                  class="absolute left-0 top-full mt-1 z-30 w-44 rounded-xl border shadow-lg py-1"
                  style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
                >
                  <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-black/5 flex items-center gap-2 cursor-pointer" @click="openEditCertModal">
                    <Edit3 class="h-3.5 w-3.5" /> Edit
                  </button>
                  <button
                    type="button"
                    :disabled="selectedCert.is_default"
                    class="w-full px-3 py-1.5 text-left hover:bg-black/5 disabled:opacity-40 flex items-center gap-2 cursor-pointer text-rose-600"
                    @click="deleteSelectedCert"
                  >
                    <Trash2 class="h-3.5 w-3.5" /> Delete
                  </button>
                  <button
                    type="button"
                    :disabled="selectedCert.source === 'imported'"
                    class="w-full px-3 py-1.5 text-left hover:bg-black/5 disabled:opacity-40 flex items-center gap-2 cursor-pointer"
                    @click="renewSelectedCert"
                  >
                    <RefreshCw class="h-3.5 w-3.5" /> Renew certificate
                  </button>
                  <button type="button" class="w-full px-3 py-1.5 text-left hover:bg-black/5 flex items-center gap-2 cursor-pointer" @click="exportSelectedCert">
                    <Download class="h-3.5 w-3.5" /> Export certificate
                  </button>
                </div>
              </div>
              <ActionButton size="sm" @click="openCertSettingsModal">Settings</ActionButton>
            </div>
          </div>

          <div class="space-y-3">
            <div
              v-for="cert in certificates"
              :key="cert.id"
              class="rounded-xl border p-4 cursor-pointer transition"
              :class="selectedCert?.id === cert.id ? 'ring-2 ring-[#0077e6]' : 'hover:border-[#0077e6]/50'"
              style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
              @click="selectedCertID = cert.id; certActionMenuOpen = false"
            >
              <div class="flex flex-wrap items-center justify-between gap-2 pb-2 border-b" style="border-color: var(--puq-border);">
                <div class="flex items-center gap-2">
                  <FileKey2 class="h-4 w-4 text-[#0077e6]" />
                  <span class="font-bold text-sm">{{ cert.description || cert.subject_cn }}</span>
                  <span v-if="cert.is_default" class="rounded-full bg-[#0077e6]/10 px-2 py-0.5 text-[10px] font-semibold text-[#0077e6]">
                    (Default certificate)
                  </span>
                </div>
                <span class="text-[11px] font-medium text-emerald-600">
                  Expires: {{ formatDateShort(cert.not_after) }}
                </span>
              </div>
              <div class="grid gap-1.5 pt-2.5 sm:grid-cols-[180px_1fr]">
                <span style="color: var(--puq-text-muted);">Issued by:</span>
                <span class="font-medium">{{ cert.issuer }}</span>
                <span style="color: var(--puq-text-muted);">Subject Alternative Name:</span>
                <span class="font-mono text-[11px]">{{ (cert.sans || []).join(', ') || cert.subject_cn }}</span>
                <span style="color: var(--puq-text-muted);">For:</span>
                <span>{{ (cert.services || []).join(', ') || 'Unassigned' }}</span>
                <span style="color: var(--puq-text-muted);">Algorithm:</span>
                <span class="font-mono text-[11px]">{{ cert.key_algorithm }}</span>
              </div>
            </div>
          </div>
        </div>

        <!-- TAB 6: ADVANCED -->
        <div v-else-if="activeTab === 'advanced'" class="space-y-5 text-xs">
          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">HTTP Compression</h3>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="draft.advanced.enable_http_compression" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Enable HTTP Compression (gzip)</span>
            </label>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">TLS/SSL Profile Level</h3>
            <div class="space-y-2">
              <label class="flex items-start gap-2.5 cursor-pointer">
                <input v-model="draft.advanced.tls_profile" type="radio" value="modern" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
                <span><strong>Modern compatibility</strong> — TLS 1.3 only, strongest forward secrecy</span>
              </label>
              <label class="flex items-start gap-2.5 cursor-pointer">
                <input v-model="draft.advanced.tls_profile" type="radio" value="intermediate" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
                <span><strong>Intermediate compatibility</strong> — TLS 1.2+ with AEAD cipher suites (Recommended)</span>
              </label>
              <label class="flex items-start gap-2.5 cursor-pointer">
                <input v-model="draft.advanced.tls_profile" type="radio" value="old" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
                <span><strong>Old backward compatibility</strong> — Broad TLS 1.2 cipher support for legacy clients</span>
              </label>
              <label class="flex items-start gap-2.5 cursor-pointer">
                <input v-model="draft.advanced.tls_profile" type="radio" value="custom" class="mt-0.5 h-3.5 w-3.5 accent-[#0077e6]" />
                <span><strong>Custom Settings</strong></span>
              </label>
            </div>
            <div v-if="draft.advanced.tls_profile === 'custom'" class="pl-6 pt-2 grid gap-1.5 sm:grid-cols-2">
              <label v-for="cs in TLS_CUSTOM_CIPHERS" :key="cs" class="flex items-center gap-2 font-mono text-[11px] cursor-pointer">
                <input
                  type="checkbox"
                  :checked="(draft.advanced.custom_ciphers || []).includes(cs)"
                  class="h-3.5 w-3.5 accent-[#0077e6]"
                  @change="toggleCustomCipher(cs)"
                />
                <span>{{ cs }}</span>
              </label>
            </div>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Spectre and Meltdown Protection</h3>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="draft.advanced.spectre_meltdown_protection" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Enable kernel Spectre and Meltdown CPU vulnerability mitigations</span>
            </label>
            <p class="text-[11px]" style="color: var(--puq-text-muted);">
              Disabling CPU speculative-execution mitigations may improve I/O throughput in trusted LANs at the cost of reduced isolation.
            </p>
            <div v-if="Object.keys(kernelVulns).length > 0" class="flex flex-wrap gap-1.5 pt-1">
              <span
                v-for="(val, key) in kernelVulns"
                :key="key"
                class="rounded-md border px-2 py-0.5 text-[10px] font-mono"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border);"
                :title="val"
              >
                {{ key }}: {{ val.slice(0, 36) }}
              </span>
            </div>
          </div>
        </div>
      </template>
    </div>

    <!-- Footer Reset / Apply for non-Certificate tabs -->
    <div
      v-if="activeTab !== 'certificate'"
      class="flex items-center justify-end gap-2 border-t px-5 py-3"
      style="border-color: var(--puq-border); background-color: var(--puq-bg-window);"
    >
      <ActionButton size="sm" :disabled="saving" @click="resetDraft">Reset</ActionButton>
      <ActionButton variant="primary" size="sm" :disabled="saving" @click="applySettings">Apply</ActionButton>
    </div>

    <!-- MODAL: Allowed Websites -->
    <div v-if="showAllowedWebsitesModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Allowed Websites (iFrame)</h4>
          <button type="button" class="cursor-pointer" @click="showAllowedWebsitesModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex gap-2">
          <input v-model="newAllowedOrigin" type="text" placeholder="https://portal.example.com" class="flex-1 rounded-lg border px-2.5 py-1.5 text-xs" style="border-color: var(--puq-border-strong);" @keyup.enter="addAllowedWebsite" />
          <ActionButton variant="primary" size="sm" @click="addAllowedWebsite">Add</ActionButton>
        </div>
        <div class="max-h-48 overflow-auto space-y-1.5 text-xs">
          <div v-for="(site, idx) in draft.general.allowed_frame_websites" :key="site" class="flex items-center justify-between rounded-lg border px-3 py-1.5" style="border-color: var(--puq-border);">
            <span class="font-mono">{{ site }}</span>
            <button type="button" class="text-rose-600 cursor-pointer" @click="removeAllowedWebsite(idx)"><Trash2 class="h-3.5 w-3.5" /></button>
          </div>
          <div v-if="draft.general.allowed_frame_websites.length === 0" class="text-center py-4" style="color: var(--puq-text-muted);">No websites added.</div>
        </div>
        <div class="flex justify-end"><ActionButton variant="primary" size="sm" @click="showAllowedWebsitesModal = false">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Trusted Proxies -->
    <div v-if="showTrustedProxiesModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-4" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Trusted Proxies</h4>
          <button type="button" class="cursor-pointer" @click="showTrustedProxiesModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex gap-2">
          <input v-model="newTrustedProxy" type="text" placeholder="192.168.1.10 or 10.0.0.0/8" class="flex-1 rounded-lg border px-2.5 py-1.5 text-xs" style="border-color: var(--puq-border-strong);" @keyup.enter="addTrustedProxy" />
          <ActionButton variant="primary" size="sm" @click="addTrustedProxy">Add</ActionButton>
        </div>
        <div class="max-h-48 overflow-auto space-y-1.5 text-xs">
          <div v-for="(p, idx) in draft.general.trusted_proxies" :key="p" class="flex items-center justify-between rounded-lg border px-3 py-1.5" style="border-color: var(--puq-border);">
            <span class="font-mono">{{ p }}</span>
            <button type="button" class="text-rose-600 cursor-pointer" @click="removeTrustedProxy(idx)"><Trash2 class="h-3.5 w-3.5" /></button>
          </div>
          <div v-if="draft.general.trusted_proxies.length === 0" class="text-center py-4" style="color: var(--puq-text-muted);">No trusted proxies configured.</div>
        </div>
        <div class="flex justify-end"><ActionButton variant="primary" size="sm" @click="showTrustedProxiesModal = false">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Specific 2FA Users/Groups -->
    <div v-if="showSpecific2FAModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Enforce 2FA for Specific Users &amp; Groups</h4>
          <button type="button" class="cursor-pointer" @click="showSpecific2FAModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div v-if="loadingIdentity" class="py-4 text-center">Loading users and groups...</div>
        <div v-else class="grid gap-4 sm:grid-cols-2">
          <div class="space-y-1.5">
            <div class="font-semibold">Users</div>
            <div class="max-h-48 overflow-auto rounded-lg border p-2 space-y-1" style="border-color: var(--puq-border);">
              <label v-for="u in availableUsers" :key="u" class="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" :checked="draft.account.enforce_2fa_users.includes(u)" @change="toggle2FAUser(u)" />
                <span>{{ u }}</span>
              </label>
            </div>
          </div>
          <div class="space-y-1.5">
            <div class="font-semibold">Groups</div>
            <div class="max-h-48 overflow-auto rounded-lg border p-2 space-y-1" style="border-color: var(--puq-border);">
              <label v-for="g in availableGroups" :key="g" class="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" :checked="draft.account.enforce_2fa_groups.includes(g)" @change="toggle2FAGroup(g)" />
                <span>{{ g }}</span>
              </label>
            </div>
          </div>
        </div>
        <div class="flex justify-end"><ActionButton variant="primary" size="sm" @click="showSpecific2FAModal = false">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Firewall Edit Rules -->
    <div v-if="showFirewallRulesModal && activeFirewallProfile" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-3xl rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Edit Firewall Rules — Profile: {{ activeFirewallProfile.name }}</h4>
          <button type="button" class="cursor-pointer" @click="showFirewallRulesModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <ActionButton variant="primary" size="sm" @click="openCreateRule"><Plus class="h-3.5 w-3.5" /> Create</ActionButton>
          </div>
          <div class="flex items-center gap-2">
            <span>If no rules are matched:</span>
            <select v-model="activeFirewallProfile.default_policy" class="rounded-lg border px-2.5 py-1 text-xs" style="border-color: var(--puq-border-strong);">
              <option value="allow">Allow access</option>
              <option value="deny">Deny access</option>
            </select>
          </div>
        </div>
        <div class="max-h-72 overflow-auto rounded-xl border" style="border-color: var(--puq-border);">
          <table class="w-full text-left border-collapse">
            <thead class="border-b" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <tr>
                <th class="px-3 py-2">Enabled</th>
                <th class="px-3 py-2">Ports / Service</th>
                <th class="px-3 py-2">Protocol</th>
                <th class="px-3 py-2">Source IP</th>
                <th class="px-3 py-2">Interface</th>
                <th class="px-3 py-2">Action</th>
                <th class="px-3 py-2 text-right">Actions</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(r, idx) in activeFirewallProfile.rules" :key="r.id" class="border-b last:border-b-0" style="border-color: var(--puq-border);">
                <td class="px-3 py-2"><input v-model="r.enabled" type="checkbox" class="accent-[#0077e6]" /></td>
                <td class="px-3 py-2"><div class="font-semibold">{{ r.name }}</div><div class="font-mono text-[11px]">{{ r.ports }}</div></td>
                <td class="px-3 py-2 uppercase">{{ r.protocol }}</td>
                <td class="px-3 py-2 font-mono">{{ r.source_ip }}</td>
                <td class="px-3 py-2">{{ r.interface }}</td>
                <td class="px-3 py-2 font-semibold" :class="r.action === 'allow' ? 'text-emerald-600' : 'text-rose-600'">{{ r.action }}</td>
                <td class="px-3 py-2 text-right space-x-2">
                  <button type="button" class="text-[#0077e6] cursor-pointer" @click="openEditRule(idx)">Edit</button>
                  <button type="button" class="text-rose-600 cursor-pointer" @click="deleteRule(idx)">Delete</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="flex justify-end"><ActionButton variant="primary" size="sm" @click="showFirewallRulesModal = false">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Single Rule Editor -->
    <div v-if="showRuleEditorModal" class="fixed inset-0 z-[60] flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">{{ editingRuleIdx === null ? 'Create Firewall Rule' : 'Edit Firewall Rule' }}</h4>
          <button type="button" class="cursor-pointer" @click="showRuleEditorModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="space-y-2.5">
          <div>
            <label class="font-semibold block mb-1">Rule Name</label>
            <input v-model="ruleDraft.name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
          </div>
          <div>
            <label class="font-semibold block mb-1">Ports</label>
            <div class="flex gap-4 mb-2">
              <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="rulePortMode" type="radio" value="all" /> All</label>
              <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="rulePortMode" type="radio" value="services" /> Built-in applications</label>
              <label class="flex items-center gap-1.5 cursor-pointer"><input v-model="rulePortMode" type="radio" value="custom" /> Custom</label>
            </div>
            <div v-if="rulePortMode === 'services'" class="max-h-32 overflow-auto rounded-lg border p-2 grid gap-1 sm:grid-cols-2" style="border-color: var(--puq-border);">
              <label v-for="svc in builtinServices" :key="svc.id" class="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" :checked="(ruleDraft.services || []).includes(svc.id)" @change="toggleServiceInRule(svc)" />
                <span>{{ svc.name }} ({{ svc.ports }})</span>
              </label>
            </div>
            <input v-else-if="rulePortMode === 'custom'" v-model="ruleDraft.ports" type="text" placeholder="3035 or 80,443 or 55536-55567" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" />
          </div>
          <div class="grid gap-3 sm:grid-cols-2">
            <div>
              <label class="font-semibold block mb-1">Protocol</label>
              <select v-model="ruleDraft.protocol" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);">
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
                <option value="all">All</option>
                <option value="icmp">ICMP</option>
              </select>
            </div>
            <div>
              <label class="font-semibold block mb-1">Interface</label>
              <select v-model="ruleDraft.interface" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);">
                <option value="all">All interfaces</option>
                <option v-for="ifc in interfaces" :key="ifc" :value="ifc">{{ ifc }}</option>
              </select>
            </div>
          </div>
          <div class="grid gap-3 sm:grid-cols-2">
            <div>
              <label class="font-semibold block mb-1">Source IP / CIDR</label>
              <input v-model="ruleDraft.source_ip" type="text" placeholder="all or 192.168.1.0/24" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" />
            </div>
            <div>
              <label class="font-semibold block mb-1">Action</label>
              <select v-model="ruleDraft.action" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);">
                <option value="allow">Allow</option>
                <option value="deny">Deny</option>
              </select>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <ActionButton size="sm" @click="showRuleEditorModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" @click="saveRuleDraft">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: Allow/Block List -->
    <div v-if="showAllowBlockModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-2xl rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Allow / Block List (Your IP: <span class="font-mono">{{ currentClientIP || 'unknown' }}</span>)</h4>
          <button type="button" class="cursor-pointer" @click="showAllowBlockModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex items-center justify-between border-b pb-2" style="border-color: var(--puq-border);">
          <div class="flex gap-2">
            <button type="button" class="px-3 py-1 rounded-lg font-semibold cursor-pointer" :class="ipListTab === 'block' ? 'bg-[#0077e6] text-white' : 'hover:bg-black/5'" @click="ipListTab = 'block'">
              Block List ({{ draft.protection.auto_block.block_list.length }})
            </button>
            <button type="button" class="px-3 py-1 rounded-lg font-semibold cursor-pointer" :class="ipListTab === 'allow' ? 'bg-[#0077e6] text-white' : 'hover:bg-black/5'" @click="ipListTab = 'allow'">
              Allow List ({{ draft.protection.auto_block.allow_list.length }})
            </button>
          </div>
          <div class="flex items-center gap-2">
            <input v-model="ipListSearch" type="text" placeholder="Search IP..." class="rounded-lg border px-2.5 py-1 text-xs" style="border-color: var(--puq-border-strong);" />
            <ActionButton variant="primary" size="sm" @click="showAddIPModal = true"><Plus class="h-3.5 w-3.5" /> Create</ActionButton>
            <ActionButton size="sm" @click="removeIPListEntry(ipListTab, '', true)">Clear All</ActionButton>
          </div>
        </div>
        <div class="max-h-64 overflow-auto rounded-xl border" style="border-color: var(--puq-border);">
          <table class="w-full text-left border-collapse">
            <thead class="border-b" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <tr>
                <th class="px-3 py-2">IP Address / CIDR</th>
                <th class="px-3 py-2">Description</th>
                <th class="px-3 py-2">Created</th>
                <th class="px-3 py-2">Expires</th>
                <th class="px-3 py-2 text-right">Action</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="entry in (ipListTab === 'block' ? filteredBlockList : filteredAllowList)"
                :key="entry.ip"
                class="border-b last:border-b-0"
                style="border-color: var(--puq-border);"
              >
                <td class="px-3 py-2 font-mono font-semibold">{{ entry.ip }}</td>
                <td class="px-3 py-2">{{ entry.description || '-' }}</td>
                <td class="px-3 py-2">{{ formatDateShort(entry.created_at) }}</td>
                <td class="px-3 py-2">{{ entry.expires_at ? formatDateShort(entry.expires_at) : 'Never' }}</td>
                <td class="px-3 py-2 text-right">
                  <button type="button" class="text-rose-600 cursor-pointer" @click="removeIPListEntry(ipListTab, entry.ip)">Remove</button>
                </td>
              </tr>
              <tr v-if="(ipListTab === 'block' ? filteredBlockList : filteredAllowList).length === 0">
                <td colspan="5" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">No entries in this list.</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="flex justify-end"><ActionButton size="sm" @click="showAllowBlockModal = false">Close</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Add IP Entry -->
    <div v-if="showAddIPModal" class="fixed inset-0 z-[60] flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-sm rounded-2xl border p-5 shadow-2xl space-y-3 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <h4 class="text-sm font-bold">Add IP to {{ ipListTab === 'block' ? 'Block List' : 'Allow List' }}</h4>
        <div>
          <label class="block font-semibold mb-1">IP Address or CIDR</label>
          <input v-model="addIPValue" type="text" placeholder="192.168.1.50 or 10.0.0.0/24" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" />
        </div>
        <div>
          <label class="block font-semibold mb-1">Description (optional)</label>
          <input v-model="addIPDesc" type="text" placeholder="Trusted workstation" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
        </div>
        <div class="flex justify-end gap-2">
          <ActionButton size="sm" @click="showAddIPModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" @click="addIPListEntry">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: Certificate Settings (Service Bindings) -->
    <div v-if="showCertSettingsModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Certificate Settings</h4>
          <button type="button" class="cursor-pointer" @click="showCertSettingsModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="flex justify-end">
          <ActionButton size="sm" @click="showCertSettingsModal = false; activeTab = 'advanced'">Configure Advanced</ActionButton>
        </div>
        <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border);">
          <table class="w-full text-left border-collapse">
            <thead class="border-b" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <tr>
                <th class="px-3 py-2">Service</th>
                <th class="px-3 py-2">Certificate</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="b in certBindings" :key="b.service_id" class="border-b last:border-b-0" style="border-color: var(--puq-border);">
                <td class="px-3 py-2 font-medium">{{ b.service_name }}</td>
                <td class="px-3 py-2">
                  <select v-model="bindingsDraft[b.service_id]" class="w-full rounded-lg border px-2 py-1 text-xs" style="border-color: var(--puq-border-strong);">
                    <option v-for="c in certificates" :key="c.id" :value="c.id">{{ c.description || c.subject_cn }}</option>
                  </select>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="flex justify-end gap-2">
          <ActionButton size="sm" @click="showCertSettingsModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" @click="saveCertBindings">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: Edit Certificate -->
    <div v-if="showCertEditModal && selectedCert" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <h4 class="text-sm font-bold">Edit Certificate</h4>
        <div>
          <label class="block font-semibold mb-1">Description:</label>
          <input v-model="editCertDesc" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
        </div>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="editCertDefault" type="checkbox" :disabled="selectedCert.is_default" class="accent-[#0077e6]" />
          <span>Set as default certificate</span>
        </label>
        <div class="flex justify-end gap-2">
          <ActionButton size="sm" @click="showCertEditModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" @click="saveCertEdit">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- MODAL: Create Certificate Wizard -->
    <div v-if="showCertWizard" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Create Certificate (Step {{ wizardStep }} of 3)</h4>
          <button type="button" class="cursor-pointer" @click="showCertWizard = false"><X class="h-4 w-4" /></button>
        </div>

        <!-- Step 1 -->
        <div v-if="wizardStep === 1" class="space-y-3">
          <p class="font-medium">Please choose an action:</p>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="wizardMode" type="radio" value="add" class="accent-[#0077e6]" />
            <span>Add a new certificate</span>
          </label>
          <label class="flex items-center gap-2.5 cursor-pointer">
            <input v-model="wizardMode" type="radio" value="replace" class="accent-[#0077e6]" />
            <span>Replace an existing certificate</span>
          </label>
          <div v-if="wizardMode === 'replace'" class="pl-6">
            <select v-model="wizardTargetID" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);">
              <option v-for="c in certificates" :key="c.id" :value="c.id">{{ c.description || c.subject_cn }}</option>
            </select>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton size="sm" @click="showCertWizard = false">Cancel</ActionButton>
            <ActionButton variant="primary" size="sm" @click="wizardStep = 2">Next</ActionButton>
          </div>
        </div>

        <!-- Step 2 -->
        <div v-else-if="wizardStep === 2" class="space-y-3">
          <div>
            <label class="block font-semibold mb-1">Description:</label>
            <input v-model="wizardDesc" type="text" placeholder="Optional certificate description" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
          </div>
          <div class="space-y-2">
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="wizardMethod" type="radio" value="import" class="accent-[#0077e6]" />
              <span>Import certificate</span>
            </label>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="wizardMethod" type="radio" value="lets_encrypt" class="accent-[#0077e6]" />
              <span>Get a certificate from Let's Encrypt</span>
            </label>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="wizardMethod" type="radio" value="self_signed" class="accent-[#0077e6]" />
              <span>Create self-signed certificate (PUQ-NAS Local CA)</span>
            </label>
          </div>
          <label class="flex items-center gap-2.5 pt-1 cursor-pointer">
            <input v-model="wizardSetDefault" type="checkbox" class="accent-[#0077e6]" />
            <span>Set as default certificate</span>
          </label>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton size="sm" @click="wizardStep = 1">Back</ActionButton>
            <ActionButton v-if="wizardMethod === 'self_signed'" variant="primary" size="sm" @click="submitWizard">Done</ActionButton>
            <ActionButton v-else variant="primary" size="sm" @click="wizardStep = 3">Next</ActionButton>
          </div>
        </div>

        <!-- Step 3A: Import -->
        <div v-else-if="wizardMethod === 'import'" class="space-y-3">
          <p class="font-semibold">Import Certificate Files</p>
          <p style="color: var(--puq-text-muted);">
            Supports X.509 PEM/DER certificates and unencrypted RSA or ECC private keys.
          </p>
          <div>
            <label class="block font-semibold mb-1">Private Key:</label>
            <input type="file" accept=".key,.pem,.der" @change="(e) => importKeyFile = (e.target as HTMLInputElement).files?.[0] || null" />
          </div>
          <div>
            <label class="block font-semibold mb-1">Certificate:</label>
            <input type="file" accept=".crt,.cer,.pem,.der" @change="(e) => importCertFile = (e.target as HTMLInputElement).files?.[0] || null" />
          </div>
          <div>
            <label class="block font-semibold mb-1">Intermediate certificate (optional):</label>
            <input type="file" accept=".crt,.cer,.pem,.der" @change="(e) => importChainFile = (e.target as HTMLInputElement).files?.[0] || null" />
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton size="sm" @click="wizardStep = 2">Back</ActionButton>
            <ActionButton variant="primary" size="sm" @click="submitWizard">OK</ActionButton>
          </div>
        </div>

        <!-- Step 3B: Let's Encrypt -->
        <div v-else class="space-y-3">
          <p class="font-semibold">Get a Certificate from Let's Encrypt</p>
          <p style="color: var(--puq-text-muted);">
            Requires public DNS pointing to this NAS and TCP port 80 open for HTTP-01 validation.
          </p>
          <div>
            <label class="block font-semibold mb-1">Domain name:</label>
            <input v-model="leDomain" type="text" placeholder="nas.example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
          </div>
          <div>
            <label class="block font-semibold mb-1">Email:</label>
            <input v-model="leEmail" type="email" placeholder="admin@example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
          </div>
          <div>
            <label class="block font-semibold mb-1">Subject Alternative Name (optional):</label>
            <input v-model="leSANs" type="text" placeholder="www.example.com, files.example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <ActionButton size="sm" @click="wizardStep = 2">Back</ActionButton>
            <ActionButton variant="primary" size="sm" @click="submitWizard">Done</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Export Certificate -->
    <div v-if="showCertExportModal && selectedCert" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-4 text-xs" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between">
          <h4 class="text-sm font-bold">Export Certificate</h4>
          <button type="button" class="cursor-pointer" @click="showCertExportModal = false"><X class="h-4 w-4" /></button>
        </div>
        <p style="color: var(--puq-text-muted);">
          By default only the public certificate (<span class="font-mono">cert.pem</span>) and chain are exported. Including the private key requires password confirmation.
        </p>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="exportIncludeKey" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
          <span class="font-medium">Include private key (<span class="font-mono">privkey.pem</span>)</span>
        </label>
        <div v-if="exportIncludeKey">
          <label class="block font-semibold mb-1">Administrator Password</label>
          <input
            v-model="exportPassword"
            type="password"
            placeholder="Enter password to confirm"
            class="w-full rounded-lg border px-2.5 py-1.5"
            style="border-color: var(--puq-border-strong);"
            @keyup.enter="performCertExport"
          />
        </div>
        <div v-if="exportErr" class="rounded-lg border px-3 py-2 text-rose-700 bg-rose-500/10 border-rose-500/30">
          {{ exportErr }}
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <ActionButton size="sm" @click="showCertExportModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" size="sm" :disabled="saving" @click="performCertExport">Export</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
