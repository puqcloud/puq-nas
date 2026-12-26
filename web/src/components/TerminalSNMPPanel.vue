<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import { Download, Shield, Terminal, X } from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type { SSHKeyRecord, TerminalSNMPConfig, TerminalSNMPStatus } from '../desktop/types'

const activeTab = ref<'terminal' | 'snmp'>('terminal')
const loading = ref(false)
const saving = ref(false)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)
watch(okMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Terminal & SNMP')
    okMsg.value = null
  }
})

const status = ref<TerminalSNMPStatus | null>(null)
const draft = ref<TerminalSNMPConfig>({
  ssh_enabled: false,
  ssh_port: 22,
  ssh_cipher_profile: 'high',
  ssh_ciphers: 'chacha20-poly1305@openssh.com,aes256-gcm@openssh.com,aes128-gcm@openssh.com',
  ssh_kex_algorithms: 'curve25519-sha256,curve25519-sha256@libssh.org',
  ssh_macs: 'hmac-sha2-512-etm@openssh.com,hmac-sha2-256-etm@openssh.com',
  prohibit_console_port: false,
  root_ssh_key_login: false,
  allow_user_ssh_keys: true,
  ssh_disable_password_auth: false,
  snmp_enabled: false,
  snmp_v1v2_enabled: false,
  snmp_community: 'public',
  snmp_v3_enabled: false,
  snmp_v3_username: '',
  snmp_v3_auth_protocol: 'SHA256',
  snmp_v3_auth_password: '',
  snmp_v3_privacy_enabled: false,
  snmp_v3_priv_protocol: 'AES',
  snmp_v3_priv_password: '',
  device_name: '',
  device_location: '',
  device_contact: '',
})

const showAdvancedModal = ref(false)
const confirmPolicyPassword = ref('')
const rootKeys = ref<SSHKeyRecord[]>([])
const rootKeysLoading = ref(false)
const showAddRootKeyModal = ref(false)
const addRootKeyLabel = ref('')
const addRootKeyText = ref('')
const addRootKeyPassword = ref('')
const addRootKeyBusy = ref(false)
const copiedKeyId = ref<string | null>(null)

async function loadRootKeys() {
  rootKeysLoading.value = true
  try {
    const res = await fetch('/api/v1/ssh/keys/root', { cache: 'no-store' })
    if (res.ok) {
      const payload = (await res.json()) as { keys?: SSHKeyRecord[] }
      rootKeys.value = payload.keys || []
    }
  } catch {
    // Ignore transient failure.
  } finally {
    rootKeysLoading.value = false
  }
}

async function copyFingerprint(id: string, fp: string) {
  try {
    await navigator.clipboard.writeText(fp)
    copiedKeyId.value = id
    window.setTimeout(() => {
      if (copiedKeyId.value === id) copiedKeyId.value = null
    }, 1500)
  } catch {
    // Ignore clipboard unavailable.
  }
}

function onRootPubFileChange(evt: Event) {
  const input = evt.target as HTMLInputElement
  const f = input.files?.[0]
  if (!f) return
  void f.text().then((txt) => {
    addRootKeyText.value = txt.trim()
    if (!addRootKeyLabel.value.trim()) {
      addRootKeyLabel.value = f.name.replace(/\.pub$/i, '')
    }
  })
}

async function addRootSSHKey() {
  addRootKeyBusy.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/ssh/keys/root', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        label: addRootKeyLabel.value.trim(),
        public_key: addRootKeyText.value.trim(),
        confirm_password: addRootKeyPassword.value,
      }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    showAddRootKeyModal.value = false
    addRootKeyLabel.value = ''
    addRootKeyText.value = ''
    addRootKeyPassword.value = ''
    okMsg.value = 'Root SSH public key added.'
    await Promise.all([loadRootKeys(), loadStatus()])
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to add root SSH key'
  } finally {
    addRootKeyBusy.value = false
  }
}

async function deleteRootSSHKey(id: string) {
  errMsg.value = null
  try {
    const res = await fetch(`/api/v1/ssh/keys/root/${encodeURIComponent(id)}`, { method: 'DELETE' })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    okMsg.value = 'Root SSH public key removed.'
    await Promise.all([loadRootKeys(), loadStatus()])
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to remove root SSH key'
  }
}

async function loadStatus() {
  loading.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/system/terminal-snmp', { cache: 'no-store' })
    const body = (await res.json()) as TerminalSNMPStatus & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    status.value = body
    draft.value = { allow_user_ssh_keys: true, ...body.config }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load Terminal & SNMP configuration'
  } finally {
    loading.value = false
  }
}

function resetDraft() {
  if (status.value) {
    draft.value = { allow_user_ssh_keys: true, ...status.value.config }
    confirmPolicyPassword.value = ''
    errMsg.value = null
    okMsg.value = null
  }
}

async function applySettings() {
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/system/terminal-snmp', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        ...draft.value,
        confirm_password: confirmPolicyPassword.value,
      }),
    })
    const body = (await res.json()) as TerminalSNMPStatus & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    status.value = body
    draft.value = { allow_user_ssh_keys: true, ...body.config }
    confirmPolicyPassword.value = ''
    okMsg.value = 'Terminal & SNMP settings saved and applied.'
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to apply Terminal & SNMP settings'
  } finally {
    saving.value = false
  }
}

function downloadMIB() {
  window.location.assign('/api/v1/system/terminal-snmp/mib')
}

onMounted(() => {
  void loadStatus()
  void loadRootKeys()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col justify-between space-y-4 text-xs">
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Applying Terminal & SNMP settings...' : 'Loading Terminal & SNMP settings...'" />

    <div class="space-y-4">
      <!-- Top Tabs (TASK-012: Terminal & SNMP) -->
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2">
        <div class="flex gap-1">
          <button
            v-for="tab in ([
              { id: 'terminal', label: 'Terminal' },
              { id: 'snmp', label: 'SNMP' },
            ] as const)"
            :key="tab.id"
            type="button"
            class="rounded-t-lg px-3.5 py-1.5 text-xs font-medium transition border-b-2 cursor-pointer"
            :class="activeTab === tab.id ? 'border-[#0077e6] text-[#0077e6] bg-sky-500/10' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="activeTab = tab.id"
          >
            {{ tab.label }}
          </button>
        </div>

        <div class="flex items-center gap-2 text-[11px]">
          <span
            class="rounded-full px-2 py-0.5 font-mono"
            :class="status?.ssh_running
              ? 'bg-emerald-500/15 text-emerald-300'
              : (status?.ssh_error || status?.config?.ssh_enabled)
                ? 'bg-rose-500/15 text-rose-300'
                : 'bg-slate-800 text-slate-400'"
            :title="status?.ssh_error || ''"
          >
            SSH: {{ status?.ssh_running ? 'Running' : (status?.ssh_error || status?.config?.ssh_enabled) ? 'Error' : 'Stopped' }}
          </span>
          <span
            class="rounded-full px-2 py-0.5 font-mono"
            :class="status?.snmp_running
              ? 'bg-emerald-500/15 text-emerald-300'
              : (status?.snmp_error || status?.config?.snmp_enabled)
                ? 'bg-rose-500/15 text-rose-300'
                : 'bg-slate-800 text-slate-400'"
            :title="status?.snmp_error || ''"
          >
            SNMP: {{ status?.snmp_running ? 'Running' : (status?.snmp_error || status?.config?.snmp_enabled) ? 'Error' : 'Stopped' }}
          </span>
        </div>
      </div>

      <InlineErrorAlert :message="errMsg" />
      <div v-if="status?.ssh_error" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
        <strong>SSH Daemon Error:</strong> {{ status.ssh_error }}
      </div>
      <div v-if="status?.snmp_error" class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-2.5 text-xs text-rose-200">
        <strong>SNMP Daemon Error:</strong> {{ status.snmp_error }}
      </div>

      <!-- TAB 1: TERMINAL (SSH only, strictly NO Telnet — ref-073) -->
      <div v-if="activeTab === 'terminal'" class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-4">
        <p class="text-slate-400 leading-relaxed">
          Use Terminal service to sign in and manage your PUQ-NAS appliance via encrypted SSH (direct <span class="font-mono text-slate-200">root</span> SSH login is permanently disabled; administrators elevate with <span class="font-mono text-slate-200">sudo</span>).
        </p>

        <div class="space-y-3">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.ssh_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span class="font-medium text-slate-100">Enable SSH service</span>
          </label>

          <div class="grid sm:grid-cols-[120px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-300">Port:</label>
            <div class="flex flex-wrap items-center gap-3">
              <input
                v-model.number="draft.ssh_port"
                :disabled="!draft.ssh_enabled"
                type="number"
                min="1"
                max="65535"
                class="w-32 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
              />
              <span class="text-[11px] text-slate-500">Note: use a distinct port (e.g. 2222) if SFTP File Service already occupies port 22.</span>
            </div>
          </div>

          <div class="pl-5 pt-1">
            <ActionButton size="xs" @click="showAdvancedModal = true">
              <Shield class="h-3.5 w-3.5" /> Advanced Settings
            </ActionButton>
          </div>

          <label class="flex items-center gap-2 pt-2 cursor-pointer">
            <input v-model="draft.prohibit_console_port" type="checkbox" class="accent-[#0077e6]" />
            <span>Prohibit the use of console port</span>
          </label>
        </div>

        <!-- TASK-051: SSH Key Policy & Root Authorized Keys -->
        <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-3.5 space-y-3">
          <div class="font-semibold text-slate-200">SSH Key Authentication Policy</div>

          <label class="flex items-start gap-2 cursor-pointer">
            <input v-model="draft.root_ssh_key_login" type="checkbox" class="mt-0.5 accent-[#0077e6]" />
            <div>
              <div class="font-medium text-slate-200">Allow root SSH login (public key only)</div>
              <div class="text-[11px] text-slate-400">
                Intended for developers, debugging, and automation agents. Enforces <span class="font-mono text-sky-300">PermitRootLogin prohibit-password</span> (password login for root remains disabled) and requires at least one root key below.
              </div>
            </div>
          </label>

          <div v-if="draft.root_ssh_key_login && !status?.config?.root_ssh_key_login" class="pl-5 space-y-1">
            <label class="block text-[11px] text-amber-300">Admin password confirmation required to enable root SSH login:</label>
            <input
              v-model="confirmPolicyPassword"
              type="password"
              autocomplete="off"
              placeholder="Enter admin password"
              class="w-64 rounded-lg border border-amber-500/40 bg-slate-950 px-3 py-1.5"
            />
          </div>

          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.allow_user_ssh_keys" type="checkbox" class="accent-[#0077e6]" />
            <span>Allow users with SSH privilege to manage personal SSH keys in Personal &rarr; SSH Keys</span>
          </label>

          <label class="flex items-start gap-2 cursor-pointer">
            <input v-model="draft.ssh_disable_password_auth" type="checkbox" class="mt-0.5 accent-[#0077e6]" />
            <div>
              <div class="font-medium text-slate-200">Require SSH key authentication (disable password login)</div>
              <div class="text-[11px] text-slate-400">Sets <span class="font-mono">PasswordAuthentication no</span>. Requires at least one key configured for an allowed admin or root.</div>
            </div>
          </label>
        </div>

        <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-3.5 space-y-2.5">
          <div class="flex items-center justify-between gap-2">
            <div class="font-semibold text-slate-200">Root SSH Authorized Keys ({{ rootKeys.length }})</div>
            <ActionButton size="xs" variant="primary" @click="showAddRootKeyModal = true">+ Add Key</ActionButton>
          </div>
          <div v-if="rootKeysLoading" class="text-slate-400">Loading root SSH keys...</div>
          <div v-else-if="rootKeys.length === 0" class="text-slate-500">No root SSH public keys configured.</div>
          <div v-else class="overflow-x-auto rounded-lg border border-slate-800">
            <table class="w-full text-left text-[11px]">
              <thead class="bg-slate-950 text-slate-400 uppercase">
                <tr>
                  <th class="px-3 py-2">Label</th>
                  <th class="px-3 py-2">Type</th>
                  <th class="px-3 py-2">SHA256 Fingerprint</th>
                  <th class="px-3 py-2">Added By</th>
                  <th class="px-3 py-2 text-right">Action</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-800/70">
                <tr v-for="k in rootKeys" :key="k.id">
                  <td class="px-3 py-2 font-medium text-slate-100">{{ k.label }}</td>
                  <td class="px-3 py-2 font-mono text-sky-300">{{ k.key_type }}</td>
                  <td class="px-3 py-2 font-mono text-slate-300">
                    <button type="button" class="hover:text-sky-300 cursor-pointer" @click="copyFingerprint(k.id, k.fingerprint)">
                      {{ k.fingerprint }}
                      <span v-if="copiedKeyId === k.id" class="ml-1 text-emerald-300">(copied)</span>
                    </button>
                  </td>
                  <td class="px-3 py-2 text-slate-400">{{ k.added_by }}</td>
                  <td class="px-3 py-2 text-right">
                    <ActionButton size="xs" variant="danger" @click="deleteRootSSHKey(k.id)">Delete</ActionButton>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div class="rounded-lg border border-slate-800 bg-slate-900/60 p-3 space-y-1 text-[11px] text-slate-400">
          <div class="font-semibold text-slate-300">Allowed SSH Accounts (App Permission: SSH):</div>
          <div class="font-mono text-sky-300">
            {{ status?.allowed_ssh_users?.length ? status.allowed_ssh_users.join(', ') : 'admin' }}
          </div>
          <div class="pt-1">
            Note: Only administrators or accounts explicitly granted <strong>SSH (Terminal Service)</strong> in Control Panel &rarr; User &amp; Group may authenticate.
          </div>
        </div>
      </div>

      <!-- TAB 2: SNMP (ref-074) -->
      <div v-else class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-4">
        <p class="text-slate-400 leading-relaxed">
          Enable SNMP to allow external network management systems to monitor PUQ-NAS hardware, storage, and network status.
        </p>

        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="draft.snmp_enabled" type="checkbox" class="accent-[#0077e6]" />
          <span class="font-medium text-slate-100">Enable SNMP service</span>
        </label>

        <!-- SNMPv1, v2c -->
        <div class="pl-5 space-y-2.5" :class="!draft.snmp_enabled ? 'opacity-50' : ''">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.snmp_v1v2_enabled" :disabled="!draft.snmp_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span>SNMPv1, SNMPv2c service</span>
          </label>
          <div class="grid sm:grid-cols-[150px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Community:</label>
            <input
              v-model="draft.snmp_community"
              :disabled="!draft.snmp_enabled || !draft.snmp_v1v2_enabled"
              type="text"
              placeholder="public"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
            />
          </div>
        </div>

        <!-- SNMPv3 -->
        <div class="pl-5 space-y-2.5" :class="!draft.snmp_enabled ? 'opacity-50' : ''">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.snmp_v3_enabled" :disabled="!draft.snmp_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span>SNMPv3 service</span>
          </label>
          <div class="grid sm:grid-cols-[150px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Username:</label>
            <input
              v-model="draft.snmp_v3_username"
              :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled"
              type="text"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 disabled:opacity-40"
            />
            <label class="text-slate-400">Protocol:</label>
            <select
              v-model="draft.snmp_v3_auth_protocol"
              :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 disabled:opacity-40"
            >
              <option value="SHA256">SHA256</option>
              <option value="SHA1">SHA1</option>
              <option value="MD5">MD5</option>
            </select>
            <label class="text-slate-400">Password:</label>
            <input
              v-model="draft.snmp_v3_auth_password"
              :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled"
              type="password"
              placeholder="Min 8 characters"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 disabled:opacity-40"
            />
          </div>

          <label class="flex items-center gap-2 pl-5 pt-1 cursor-pointer">
            <input v-model="draft.snmp_v3_privacy_enabled" :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span>Enable SNMP privacy</span>
          </label>
          <div class="grid sm:grid-cols-[150px_1fr] items-center gap-2 pl-10">
            <label class="text-slate-400">Protocol:</label>
            <select
              v-model="draft.snmp_v3_priv_protocol"
              :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled || !draft.snmp_v3_privacy_enabled"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 disabled:opacity-40"
            >
              <option value="AES">AES</option>
              <option value="DES">DES</option>
            </select>
            <label class="text-slate-400">Password:</label>
            <input
              v-model="draft.snmp_v3_priv_password"
              :disabled="!draft.snmp_enabled || !draft.snmp_v3_enabled || !draft.snmp_v3_privacy_enabled"
              type="password"
              placeholder="Min 8 characters"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 disabled:opacity-40"
            />
          </div>
        </div>

        <!-- SNMP Device Information -->
        <div class="border-t border-slate-800 pt-3.5 space-y-2.5">
          <div class="font-semibold text-slate-200">SNMP Device Information</div>
          <div class="grid sm:grid-cols-[150px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Device Name:</label>
            <input v-model="draft.device_name" type="text" class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5" />
            <label class="text-slate-400">Device Location:</label>
            <input v-model="draft.device_location" type="text" placeholder="Server Room / Rack 1" class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5" />
            <label class="text-slate-400">Contact:</label>
            <input v-model="draft.device_contact" type="text" placeholder="admin@example.com" class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5" />
          </div>
        </div>

        <div class="pt-1">
          <button
            type="button"
            class="inline-flex items-center gap-1.5 text-[#0077e6] hover:underline cursor-pointer"
            @click="downloadMIB"
          >
            <Download class="h-3.5 w-3.5" />
            <span>Download PUQ-NAS MIB files</span>
          </button>
        </div>
      </div>
    </div>

      <!-- MODAL: ADD ROOT SSH KEY -->
      <div v-if="showAddRootKeyModal" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!addRootKeyBusy && (showAddRootKeyModal = false)">
        <div class="relative w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
          <WindowLoaderOverlay :loading="addRootKeyBusy" label="Adding SSH key..." />
          <div :inert="addRootKeyBusy">
          <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
            <h3 class="text-sm font-semibold text-slate-100">Add Root SSH Public Key</h3>
            <button type="button" :disabled="addRootKeyBusy" class="text-slate-400 hover:text-white disabled:opacity-40" @click="showAddRootKeyModal = false"><X class="h-4 w-4" /></button>
          </header>
          <div class="p-5 space-y-3">
            <label class="block space-y-1">
              <span class="text-slate-400">Label / Name</span>
              <input v-model="addRootKeyLabel" type="text" placeholder="Dev Laptop / CI Agent" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" />
            </label>
            <label class="block space-y-1">
              <span class="text-slate-400">Public Key (or choose .pub file)</span>
              <textarea v-model="addRootKeyText" rows="3" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA..." class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-[11px]" />
            </label>
            <input type="file" accept=".pub" class="text-[11px] text-slate-400" @change="onRootPubFileChange" />
            <label class="block space-y-1">
              <span class="text-slate-400">Confirm Admin Password</span>
              <input v-model="addRootKeyPassword" type="password" autocomplete="off" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5" />
            </label>
            <div class="flex justify-end gap-2 pt-2">
              <ActionButton :disabled="addRootKeyBusy" @click="showAddRootKeyModal = false">Cancel</ActionButton>
              <ActionButton variant="primary" :loading="addRootKeyBusy" :disabled="!addRootKeyText.trim() || !addRootKeyPassword" @click="addRootSSHKey()">Add Key</ActionButton>
            </div>
          </div>
          </div>
        </div>
      </div>

      <!-- Shared Footer Reset / Apply -->
    <div class="flex justify-end gap-2 border-t border-slate-800 pt-3">
      <ActionButton @click="resetDraft">Reset</ActionButton>
      <ActionButton variant="primary" :loading="saving" @click="applySettings">Apply</ActionButton>
    </div>

    <!-- SSH Advanced Settings Modal -->
    <div v-if="showAdvancedModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="showAdvancedModal = false">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <div class="flex items-center justify-between border-b border-slate-800 pb-2">
          <h4 class="text-sm font-semibold flex items-center gap-2"><Terminal class="h-4 w-4 text-[#0077e6]" /> SSH Security Level</h4>
          <button type="button" class="text-slate-400 hover:text-white cursor-pointer" @click="showAdvancedModal = false"><X class="h-4 w-4" /></button>
        </div>
        <div class="space-y-2">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.ssh_cipher_profile" type="radio" value="high" class="accent-[#0077e6]" />
            <span>High (Modern AEAD ciphers &amp; Curve25519 only)</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.ssh_cipher_profile" type="radio" value="medium" class="accent-[#0077e6]" />
            <span>Medium (Compatible with legacy OpenSSH clients)</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.ssh_cipher_profile" type="radio" value="custom" class="accent-[#0077e6]" />
            <span>Custom</span>
          </label>
        </div>
        <div v-if="draft.ssh_cipher_profile === 'custom'" class="space-y-2 pt-1">
          <label class="block space-y-1"><span class="text-slate-400">Ciphers</span><input v-model="draft.ssh_ciphers" class="w-full rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-[11px]" /></label>
          <label class="block space-y-1"><span class="text-slate-400">KexAlgorithms</span><input v-model="draft.ssh_kex_algorithms" class="w-full rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-[11px]" /></label>
          <label class="block space-y-1"><span class="text-slate-400">MACs</span><input v-model="draft.ssh_macs" class="w-full rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono text-[11px]" /></label>
        </div>
        <div class="flex justify-end border-t border-slate-800 pt-2">
          <ActionButton variant="primary" @click="showAdvancedModal = false">OK</ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
