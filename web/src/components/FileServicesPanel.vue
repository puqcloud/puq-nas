<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
import { AlertTriangle, CheckCircle2, Info, RefreshCw, X } from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  FileServicesConfig,
  FileServicesStatus,
  IdentityUserView,
  SharedFolderView,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-shared-folder'): void
  (e: 'open-log-center'): void
}>()

const activeTab = ref<'smb' | 'nfs' | 'ftp' | 'rsync'>('smb')
const loading = ref(true)
const saving = ref(false)
const err = ref<string | null>(null)
const modalErr = ref<string | null>(null)
const notice = ref<string | null>(null)
watch(notice, (v) => {
  if (v) {
    pushSuccess(v, 'File Services')
    notice.value = null
  }
})

const statusSnapshot = ref<FileServicesStatus | null>(null)
const draft = ref<FileServicesConfig | null>(null)
const folders = ref<SharedFolderView[]>([])
const users = ref<IdentityUserView[]>([])

// Sub-modals
const smbAdvOpen = ref(false)
const nfsAdvOpen = ref(false)
const ftpAdvOpen = ref(false)
const ftpConnModalOpen = ref(false)
const selectedUserRootUser = ref('')

function cloneConfig(c: FileServicesConfig): FileServicesConfig {
  return JSON.parse(JSON.stringify(c)) as FileServicesConfig
}

const hostname = computed(() => statusSnapshot.value?.hostname || 'puq-nas')
const primaryIP = computed(() => statusSnapshot.value?.ipv4_addrs?.[0] || '')

const nfsRangeLabel = computed(() => {
  const maxP = draft.value?.nfs.max_protocol || 'NFSv4.1'
  if (maxP === 'NFSv3') return 'NFSv2, NFSv3'
  if (maxP === 'NFSv4') return 'NFSv2, NFSv3, NFSv4'
  return 'NFSv2, NFSv3, NFSv4, NFSv4.1'
})

const dirty = computed(() => {
  if (!draft.value || !statusSnapshot.value) return false
  return JSON.stringify(draft.value) !== JSON.stringify(statusSnapshot.value.config)
})

const activeTabWarnings = computed(() => {
  const out: string[] = []
  const st = statusSnapshot.value?.status
  if (!st) return out
  for (const key of ['smb', 'wsdd', 'nfs', 'ftp', 'sftp', 'rsync'] as const) {
    const item = st[key]
    if (item?.last_error) out.push(`${key.toUpperCase()}: ${item.last_error}`)
  }
  return out
})

async function loadAll() {
  loading.value = true
  err.value = null
  try {
    const [fsRes, sfRes, uRes] = await Promise.all([
      fetch('/api/v1/storage/file-services', { cache: 'no-store' }),
      fetch('/api/v1/storage/shared-folders', { cache: 'no-store' }),
      fetch('/api/v1/users', { cache: 'no-store' }),
    ])
    const fsPayload = (await fsRes.json()) as FileServicesStatus & { error?: string }
    if (!fsRes.ok) throw new Error(fsPayload.error || `HTTP ${fsRes.status}`)
    statusSnapshot.value = fsPayload
    draft.value = cloneConfig(fsPayload.config)
    if (!draft.value.ftp.user_root_overrides) draft.value.ftp.user_root_overrides = {}

    if (sfRes.ok) {
      const sfPayload = (await sfRes.json()) as { folders?: SharedFolderView[] }
      folders.value = (sfPayload.folders || []).filter((f) => f.status !== 'locked' && f.status !== 'missing')
    }
    if (uRes.ok) {
      const uPayload = (await uRes.json()) as { users?: IdentityUserView[] }
      users.value = (uPayload.users || []).filter((u) => u.username !== 'guest')
      if (!selectedUserRootUser.value && users.value.length > 0) {
        selectedUserRootUser.value = users.value[0].username
      }
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load File Services configuration'
  } finally {
    loading.value = false
  }
}

function resetDraft() {
  if (!statusSnapshot.value) return
  draft.value = cloneConfig(statusSnapshot.value.config)
  if (!draft.value.ftp.user_root_overrides) draft.value.ftp.user_root_overrides = {}
  err.value = null
  modalErr.value = null
  notice.value = null
}

function validateBeforeApply(): string | null {
  const c = draft.value
  if (!c) return null
  if (!c.smb.workgroup.trim() || c.smb.workgroup.trim().length > 15) {
    return 'SMB Workgroup must be between 1 and 15 characters.'
  }
  if (c.ftp.timeout_sec < 1 || c.ftp.timeout_sec > 7200) {
    return 'FTP timeout must be between 1 and 7200 seconds.'
  }
  if (c.ftp.port < 1 || c.ftp.port > 65535 || c.sftp.port < 1 || c.sftp.port > 65535) {
    return 'Service ports must be between 1 and 65535.'
  }
  if ((c.ftp.enabled || c.ftp.ftps_enabled) && c.sftp.enabled && c.ftp.port === c.sftp.port) {
    return 'FTP and SFTP cannot listen on the same port.'
  }
  if (!c.ftp.use_default_pasv_range) {
    if (c.ftp.pasv_min_port < 1024 || c.ftp.pasv_max_port > 65535 || c.ftp.pasv_min_port > c.ftp.pasv_max_port) {
      return 'Passive FTP port range must be valid within 1024-65535.'
    }
  }
  if (c.ftp.anonymous_enabled && !c.ftp.anonymous_root_share) {
    return 'Select a Shared Folder for Anonymous FTP before applying.'
  }
  return null
}

async function applySettings() {
  if (!draft.value) return
  err.value = null
  notice.value = null
  const valErr = validateBeforeApply()
  if (valErr) {
    err.value = valErr
    return
  }
  saving.value = true
  try {
    const res = await fetch('/api/v1/storage/file-services?async=1', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft.value),
    })
    const payload = (await res.json()) as FileServicesStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (res.status === 202) {
      notice.value = 'Applying File Services configuration in Task Queue.'
      void loadAll()
    } else {
      statusSnapshot.value = payload
      draft.value = cloneConfig(payload.config)
      if (!draft.value.ftp.user_root_overrides) draft.value.ftp.user_root_overrides = {}
      notice.value = 'File Services configuration applied and daemons reconciled.'
    }
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to apply File Services configuration'
  } finally {
    saving.value = false
  }
}

function getUserRootValue(username: string): string {
  return draft.value?.ftp.user_root_overrides?.[username] || ''
}

function setUserRootValue(username: string, value: string) {
  if (!draft.value) return
  if (!draft.value.ftp.user_root_overrides) draft.value.ftp.user_root_overrides = {}
  if (!value) {
    delete draft.value.ftp.user_root_overrides[username]
  } else {
    draft.value.ftp.user_root_overrides[username] = value
  }
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-4 text-xs">
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Applying File Services & permissions...' : 'Loading File Services...'" />

    <!-- Top Tabs + Live Daemon Status Bar -->
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800 pb-2.5">
      <div class="flex items-center gap-1">
        <button
          v-for="tab in ([
            { id: 'smb', label: 'SMB' },
            { id: 'nfs', label: 'NFS' },
            { id: 'ftp', label: 'FTP' },
            { id: 'rsync', label: 'rsync' },
          ] as const)"
          :key="tab.id"
          type="button"
          class="px-3 py-1.5 rounded-lg font-medium transition-colors"
          :class="activeTab === tab.id ? 'bg-sky-600/20 text-sky-300 border border-sky-500/40' : 'text-slate-400 hover:text-slate-200 hover:bg-slate-800/60'"
          @click="activeTab = tab.id"
        >
          {{ tab.label }}
        </button>
      </div>

      <div v-if="statusSnapshot" class="flex flex-wrap items-center gap-2 text-[11px]">
        <span
          v-for="svcKey in (['smb', 'nfs', 'ftp', 'sftp', 'rsync'] as const)"
          :key="svcKey"
          class="inline-flex items-center gap-1 rounded-full border px-2 py-0.5"
          :class="
            statusSnapshot.status[svcKey]?.running
              ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
              : statusSnapshot.status[svcKey]?.enabled
                ? 'border-amber-500/40 bg-amber-500/10 text-amber-300'
                : 'border-slate-700 bg-slate-900 text-slate-400'
          "
          :title="statusSnapshot.status[svcKey]?.detail || ''"
        >
          <span
            class="h-1.5 w-1.5 rounded-full"
            :class="statusSnapshot.status[svcKey]?.running ? 'bg-emerald-400' : statusSnapshot.status[svcKey]?.enabled ? 'bg-amber-400' : 'bg-slate-500'"
          />
          {{ svcKey.toUpperCase() }}:
          {{ statusSnapshot.status[svcKey]?.running ? 'Running' : statusSnapshot.status[svcKey]?.enabled ? 'Starting' : 'Stopped' }}
        </span>
        <ActionButton size="xs" @click="loadAll">
          <RefreshCw class="h-3.5 w-3.5" />
        </ActionButton>
      </div>
    </div>

    <InlineErrorAlert v-if="err" :message="err" />

    <div
      v-for="(w, idx) in activeTabWarnings"
      :key="idx"
      class="flex items-start gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3.5 py-2.5 text-amber-200"
    >
      <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
      <span>{{ w }}</span>
    </div>

    <!-- Main Form Body -->
    <div v-if="draft" class="flex-1 space-y-6">
      <!-- TAB: SMB (ref-015, without Aggregation Portal) -->
      <template v-if="activeTab === 'smb'">
        <section class="space-y-4">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">SMB Settings</h4>

          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.smb.enabled" type="checkbox" />
            <span>Enable SMB service</span>
          </label>

          <div class="pl-6 space-y-3">
            <div class="flex flex-wrap items-center gap-3">
              <label class="w-40 text-slate-300">Workgroup:</label>
              <input
                v-model="draft.smb.workgroup"
                type="text"
                maxlength="15"
                class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100"
              />
            </div>

            <label class="flex items-center gap-2 cursor-pointer text-slate-300">
              <input v-model="draft.smb.disallow_previous_versions" type="checkbox" />
              <span>Disallow access to Previous Versions</span>
            </label>

            <label class="flex items-center gap-2 cursor-pointer text-slate-300">
              <input v-model="draft.smb.hide_unreadable" type="checkbox" />
              <span>Hide shared folders from users without permission</span>
            </label>

            <div class="space-y-2">
              <label class="flex items-center gap-2 cursor-pointer text-slate-300">
                <input v-model="draft.smb.transfer_log_enabled" type="checkbox" />
                <span>Enable Transfer Log</span>
              </label>
              <div class="pl-6 flex flex-wrap gap-2">
                <ActionButton size="xs" :disabled="!draft.smb.transfer_log_enabled" @click="emit('open-log-center')">
                  View Logs
                </ActionButton>
              </div>
            </div>

            <div>
              <ActionButton size="sm" @click="modalErr = null; smbAdvOpen = true">Advanced Settings</ActionButton>
            </div>

            <div class="space-y-1 text-[11px] text-slate-400 pt-1">
              <div class="font-semibold text-sky-400">Note:</div>
              <ul class="list-disc pl-5 space-y-1">
                <li>
                  You can enable Recycle Bin, hide share visibility, or configure user/group ACLs on the edit page of
                  <button type="button" class="text-sky-400 hover:underline font-medium" @click="emit('open-shared-folder')">Shared Folder</button>.
                </li>
                <li>Share permissions strictly obey User &amp; Group rules: Application Permissions (SMB) and Folder Permissions (NA &gt; RW &gt; RO).</li>
              </ul>
            </div>

            <div class="rounded-xl border border-sky-500/30 bg-sky-500/10 p-4 space-y-1.5 text-[11px]">
              <div class="text-slate-200 flex items-center gap-1.5">
                <Info class="h-3.5 w-3.5 text-sky-400 shrink-0" />
                <span>Enter the following address to access shared folders using a computer in your local network:</span>
              </div>
              <div class="grid gap-1 sm:grid-cols-[160px_1fr] pt-1">
                <span class="font-semibold text-slate-300">PC (Windows Explorer):</span>
                <span class="font-mono text-sky-400 select-all">\\{{ primaryIP || hostname }}\&lt;share&gt;  (or \\{{ hostname }})</span>
                <span class="font-semibold text-slate-300">Mac (Finder):</span>
                <span class="font-mono text-sky-400 select-all">smb://{{ primaryIP || hostname }}/&lt;share&gt;  (or smb://{{ hostname }})</span>
              </div>
            </div>
          </div>
        </section>

        <section class="space-y-3">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">WS-Discovery</h4>
          <p class="text-slate-400">Local network devices can use network discovery to find shared folders on your PUQ-NAS over SMB.</p>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.smb.ws_discovery_enabled" type="checkbox" :disabled="!draft.smb.enabled" />
            <span>Enable network discovery to allow file access via SMB</span>
          </label>
        </section>
      </template>

      <!-- TAB: NFS (ref-016, ref-017) -->
      <template v-else-if="activeTab === 'nfs'">
        <section class="space-y-4">
          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.nfs.enabled" type="checkbox" />
            <span>Enable NFS service</span>
          </label>

          <div class="pl-6 space-y-3">
            <div class="flex flex-wrap items-center gap-3">
              <label class="w-44 text-slate-300">Maximum NFS protocol:</label>
              <select
                v-model="draft.nfs.max_protocol"
                :disabled="!draft.nfs.enabled"
                class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100"
              >
                <option value="NFSv3">NFSv3</option>
                <option value="NFSv4">NFSv4</option>
                <option value="NFSv4.1">NFSv4.1</option>
              </select>
            </div>

            <div class="flex flex-wrap items-center gap-3">
              <span class="w-44 text-slate-400">NFS range:</span>
              <span class="font-mono text-slate-200">{{ nfsRangeLabel }}</span>
            </div>

            <div class="pt-1">
              <ActionButton size="sm" :disabled="!draft.nfs.enabled" @click="modalErr = null; nfsAdvOpen = true">
                Advanced Settings
              </ActionButton>
            </div>

            <div class="space-y-1 text-[11px] text-slate-400 pt-2">
              <div class="font-semibold text-sky-400">Note:</div>
              <ul class="list-disc pl-5 space-y-1">
                <li>
                  You can configure client IP rules, squash modes, and read/write permissions for each share in
                  <button type="button" class="text-sky-400 hover:underline font-medium" @click="emit('open-shared-folder')">Shared Folder</button>
                  &rarr; Edit &rarr; <strong>NFS Permissions</strong>.
                </li>
                <li>Server exports become live on port <code class="font-mono">2049</code> via <code class="font-mono">/etc/exports</code> immediately after Apply.</li>
              </ul>
            </div>
          </div>
        </section>
      </template>

      <!-- TAB: FTP / FTPS & SFTP (ref-018, ref-019) -->
      <template v-else-if="activeTab === 'ftp'">
        <section class="space-y-3.5">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">FTP / FTPS</h4>

          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.ftp.enabled" type="checkbox" />
            <span>Enable FTP service (No encryption)</span>
          </label>

          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.ftp.ftps_enabled" type="checkbox" />
            <span>Enable FTP SSL/TLS encryption service (FTPS)</span>
          </label>

          <div class="pl-6 space-y-3">
            <div class="flex flex-wrap items-center gap-3">
              <label class="w-56 text-slate-300">Timeout:</label>
              <input
                v-model.number="draft.ftp.timeout_sec"
                type="number"
                min="1"
                max="7200"
                class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100"
              />
              <span class="text-slate-400">second(s) (1~7200)</span>
            </div>

            <div class="flex flex-wrap items-center gap-3">
              <label class="w-56 text-slate-300">Port number setting of FTP service:</label>
              <input
                v-model.number="draft.ftp.port"
                type="number"
                min="1"
                max="65535"
                class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100"
              />
            </div>

            <div class="space-y-2">
              <div class="text-slate-300">Port range of Passive FTP:</div>
              <label class="flex items-center gap-2 pl-4 cursor-pointer">
                <input v-model="draft.ftp.use_default_pasv_range" type="radio" :value="true" />
                <span>Use the default port range (55536-55899)</span>
              </label>
              <div class="flex flex-wrap items-center gap-2 pl-4">
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="draft.ftp.use_default_pasv_range" type="radio" :value="false" />
                  <span>Use the following port range:</span>
                </label>
                <span class="text-slate-400 ml-2">From:</span>
                <input
                  v-model.number="draft.ftp.pasv_min_port"
                  type="number"
                  min="1024"
                  max="65535"
                  :disabled="draft.ftp.use_default_pasv_range"
                  class="w-24 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 font-mono disabled:opacity-50"
                />
                <span class="text-slate-400">To:</span>
                <input
                  v-model.number="draft.ftp.pasv_max_port"
                  type="number"
                  min="1024"
                  max="65535"
                  :disabled="draft.ftp.use_default_pasv_range"
                  class="w-24 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 font-mono disabled:opacity-50"
                />
              </div>
            </div>

            <div class="space-y-2">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draft.ftp.report_external_ip" type="checkbox" />
                <span>Report external IP in PASV mode</span>
              </label>
              <div class="flex flex-wrap items-center gap-3 pl-6">
                <label class="w-40 text-slate-400">Assign external IP:</label>
                <input
                  v-model="draft.ftp.external_ip"
                  type="text"
                  :disabled="!draft.ftp.report_external_ip"
                  placeholder="e.g. 203.0.113.10"
                  class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-50"
                />
              </div>
            </div>

            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.ftp.enable_fxp" type="checkbox" />
              <span>Enable FXP</span>
            </label>

            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.ftp.support_ascii" type="checkbox" />
              <span>Support ASCII transfer mode</span>
            </label>

            <div class="flex flex-wrap items-center gap-3">
              <label class="w-56 text-slate-300">UTF-8 encoding:</label>
              <select v-model="draft.ftp.utf8_mode" class="w-44 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
                <option value="auto">Auto</option>
                <option value="force">Force</option>
                <option value="disable">Disable</option>
              </select>
            </div>

            <div class="space-y-1.5">
              <div class="text-slate-300">Display setting for file modification time:</div>
              <label class="flex items-center gap-2 pl-4 cursor-pointer">
                <input v-model="draft.ftp.time_display" type="radio" value="utc" />
                <span>UTC time</span>
              </label>
              <label class="flex items-center gap-2 pl-4 cursor-pointer">
                <input v-model="draft.ftp.time_display" type="radio" value="local" />
                <span>Local time on server</span>
              </label>
            </div>

            <div>
              <ActionButton size="sm" @click="modalErr = null; ftpConnModalOpen = true">Connection Restriction</ActionButton>
            </div>
          </div>
        </section>

        <section class="space-y-3">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">SFTP</h4>
          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.sftp.enabled" type="checkbox" />
            <span>Enable SFTP service</span>
          </label>
          <div class="flex flex-wrap items-center gap-3 pl-6">
            <label class="w-40 text-slate-300">Port number:</label>
            <input
              v-model.number="draft.sftp.port"
              type="number"
              min="1"
              max="65535"
              :disabled="!draft.sftp.enabled"
              class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-50"
            />
          </div>
        </section>

        <section class="space-y-2.5">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">General</h4>
          <p class="text-slate-400">Configure FTP file transfer logs, anonymous FTP, and custom user root directories.</p>
          <ActionButton size="sm" @click="modalErr = null; ftpAdvOpen = true">Advanced Settings</ActionButton>
        </section>
      </template>

      <!-- TAB: RSYNC (TASK-043) -->
      <template v-else-if="activeTab === 'rsync'">
        <section class="space-y-4">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">rsync Service</h4>

          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="draft.rsync.enabled" type="checkbox" />
            <span>Enable rsync service</span>
          </label>

          <div class="pl-6 space-y-3">
            <div class="flex flex-wrap items-center gap-3">
              <label class="w-44 text-slate-300">rsync daemon port:</label>
              <input
                v-model.number="draft.rsync.port"
                type="number"
                min="1"
                max="65535"
                :disabled="!draft.rsync.enabled"
                class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100 disabled:opacity-50"
              />
            </div>

            <div class="flex flex-wrap items-center gap-3">
              <label class="w-44 text-slate-300">Max connections:</label>
              <input
                v-model.number="draft.rsync.max_connections"
                type="number"
                min="0"
                max="500"
                :disabled="!draft.rsync.enabled"
                class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100 disabled:opacity-50"
              />
            </div>

            <div class="flex flex-wrap items-center gap-3">
              <label class="w-44 text-slate-300">Bandwidth limit (KB/s):</label>
              <input
                v-model.number="draft.rsync.bw_limit_kbps"
                type="number"
                min="0"
                :disabled="!draft.rsync.enabled"
                class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100 disabled:opacity-50"
              />
              <span class="text-slate-500">0 = unlimited</span>
            </div>

            <label class="flex items-center gap-2 cursor-pointer text-slate-300">
              <input v-model="draft.rsync.ssh_enabled" type="checkbox" :disabled="!draft.rsync.enabled" />
              <span>Allow rsync over SSH transport (uses user SSH permissions and authorized keys)</span>
            </label>

            <label class="flex items-center gap-2 cursor-pointer text-slate-300">
              <input v-model="draft.rsync.use_chroot" type="checkbox" :disabled="!draft.rsync.enabled" />
              <span>Enable chroot confinement per shared folder module</span>
            </label>
          </div>
        </section>

        <section class="space-y-2.5">
          <h4 class="text-xs font-semibold text-sky-400 border-b border-slate-800/80 pb-1.5">Exported Modules</h4>
          <p class="text-slate-400">
            Mounted shared folders accessible to users with <span class="font-mono text-slate-300">rsync</span> application privileges are automatically exported as modules.
          </p>
          <div v-if="folders.length === 0" class="text-slate-500">No active shared folders available.</div>
          <div v-else class="flex flex-wrap gap-2">
            <span
              v-for="sf in folders"
              :key="sf.id"
              class="rounded-lg border border-slate-800 bg-slate-950/70 px-2.5 py-1 font-mono text-[11px] text-sky-300"
            >
              rsync://{{ primaryIP || hostname }}:{{ draft.rsync.port }}/{{ sf.name }}
            </span>
          </div>
        </section>
      </template>
    </div>

    <!-- Bottom Apply / Reset Footer (TASK-007 unified footer) -->
    <div class="flex items-center justify-between border-t border-slate-800 pt-3">
      <span class="text-[11px] text-slate-400">
        {{ dirty ? 'Unsaved changes pending. Click Apply to activate.' : 'Configuration synchronized with system services.' }}
      </span>
      <div class="flex items-center gap-2">
        <ActionButton :disabled="!dirty || saving" @click="resetDraft">Reset</ActionButton>
        <ActionButton variant="primary" :loading="saving" @click="applySettings">Apply</ActionButton>
      </div>
    </div>

    <!-- MODAL: SMB ADVANCED SETTINGS -->
    <div v-if="smbAdvOpen && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="smbAdvOpen = false">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">SMB Advanced Settings</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="smbAdvOpen = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5">
          <div class="grid gap-3 sm:grid-cols-[170px_1fr] items-center">
            <span class="text-slate-300">Maximum SMB protocol:</span>
            <select v-model="draft.smb.max_protocol" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="SMB3">SMB3</option>
              <option value="SMB2">SMB2</option>
            </select>
            <span class="text-slate-300">Minimum SMB protocol:</span>
            <select v-model="draft.smb.min_protocol" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="SMB2">SMB2</option>
              <option value="SMB2_10">SMB2 and Large MTU</option>
              <option value="SMB3">SMB3</option>
            </select>
            <span class="text-slate-300">Transport encryption mode:</span>
            <select v-model="draft.smb.transport_encryption" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="auto">Auto</option>
              <option value="desired">Enable</option>
              <option value="required">Force</option>
              <option value="off">Disable</option>
            </select>
            <span class="text-slate-300">Server signing:</span>
            <select v-model="draft.smb.server_signing" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="default">Auto</option>
              <option value="desired">Enable if client supports</option>
              <option value="required">Force</option>
              <option value="disabled">Disable</option>
            </select>
          </div>
          <div class="space-y-2 pt-2 border-t border-slate-800/80">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.smb.opportunistic_locking" type="checkbox" />
              <span>Enable Opportunistic Locking</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.smb.enable_smb2_leases" type="checkbox" />
              <span>Enable SMB2 leases</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.smb.enable_durable_handles" type="checkbox" />
              <span>Enable durable handles</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.smb.enable_acl_xattr" type="checkbox" />
              <span>Enable Windows ACL xattr (acl_xattr)</span>
            </label>
            <label class="flex items-start gap-2 cursor-pointer">
              <input
                type="checkbox"
                class="mt-0.5"
                :checked="!draft.smb.disable_btrfs_fast_clone"
                @change="draft.smb.disable_btrfs_fast_clone = !($event.target as HTMLInputElement).checked"
              />
              <span>Enable Btrfs Fast Clone (instant zero-space server-side CoW file duplication via vfs_btrfs)</span>
            </label>
            <label class="flex items-start gap-2 cursor-pointer">
              <input v-model="draft.smb.enable_macos_fruit" type="checkbox" class="mt-0.5" />
              <span>Enable macOS compatibility &amp; Finder acceleration (VFS Fruit: catia, fruit, streams_xattr; preserves strict POSIX ACLs)</span>
            </label>
            <label class="flex items-center gap-2 cursor-pointer text-amber-300">
              <input v-model="draft.smb.enable_ntlmv1" type="checkbox" />
              <span>Enable NTLMv1 authentication (legacy compatibility, less secure)</span>
            </label>
          </div>
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton variant="primary" @click="smbAdvOpen = false">Done</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: NFS ADVANCED SETTINGS (ref-017) -->
    <div v-if="nfsAdvOpen && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="nfsAdvOpen = false">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">Advanced Settings</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="nfsAdvOpen = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draft.nfs.apply_default_unix_perms" type="checkbox" />
            <span>Apply default UNIX permissions</span>
          </label>

          <div class="space-y-2.5">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.nfs.custom_ports" type="checkbox" />
              <span>Customized ports</span>
            </label>
            <div class="pl-6 grid gap-2.5 sm:grid-cols-[140px_1fr] items-center">
              <span class="text-slate-400">statd port:</span>
              <input v-model.number="draft.nfs.statd_port" type="number" min="1" max="65535" :disabled="!draft.nfs.custom_ports" class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-50" />
              <span class="text-slate-400">nlockmgr port:</span>
              <input v-model.number="draft.nfs.lockd_port" type="number" min="1" max="65535" :disabled="!draft.nfs.custom_ports" class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-50" />
            </div>
          </div>

          <div class="space-y-2.5 border-t border-slate-800/80 pt-3">
            <div class="text-slate-300">Modify the default read/write packet size below.</div>
            <div class="grid gap-2.5 sm:grid-cols-[140px_1fr] items-center">
              <span class="text-slate-300">Read packet size:</span>
              <select v-model.number="draft.nfs.read_packet_kb" class="w-40 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option v-for="kb in [4, 8, 16, 32, 64]" :key="kb" :value="kb">{{ kb }}KB</option>
              </select>
              <span class="text-slate-300">Write packet size:</span>
              <select v-model.number="draft.nfs.write_packet_kb" class="w-40 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option v-for="kb in [4, 8, 16, 32, 64]" :key="kb" :value="kb">{{ kb }}KB</option>
              </select>
              <span class="text-slate-300">NFSv4 domain:</span>
              <input
                v-model="draft.nfs.nfsv4_domain"
                type="text"
                :disabled="draft.nfs.max_protocol === 'NFSv3'"
                placeholder="localdomain"
                class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 disabled:opacity-50"
              />
            </div>
          </div>

          <div class="border-t border-slate-800/80 pt-3 text-[11px] text-slate-400">
            Kerberos authentication requires Domain/LDAP integration (planned for an upcoming release).
          </div>
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton variant="primary" @click="nfsAdvOpen = false">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: FTP CONNECTION RESTRICTION -->
    <div v-if="ftpConnModalOpen && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="ftpConnModalOpen = false">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">Connection Restriction</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="ftpConnModalOpen = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5">
          <label class="flex items-center justify-between gap-3">
            <span class="text-slate-300">Max connections per IP (0 = unlimited):</span>
            <input v-model.number="draft.ftp.max_connections_per_ip" type="number" min="0" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
          </label>
          <label class="flex items-center justify-between gap-3">
            <span class="text-slate-300">Max total connections (0 = unlimited):</span>
            <input v-model.number="draft.ftp.max_connections" type="number" min="0" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
          </label>
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton variant="primary" @click="ftpConnModalOpen = false">Save</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: FTP ADVANCED SETTINGS (ref-019) -->
    <div v-if="ftpAdvOpen && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="ftpAdvOpen = false">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">Advanced Settings</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="ftpAdvOpen = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-4">
          <section class="space-y-2.5">
            <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Transfer Setting</h4>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.ftp.transfer_log_enabled" type="checkbox" />
              <span>Enable FTP file transfer log</span>
            </label>
            <div class="pl-6">
              <ActionButton size="xs" :disabled="!draft.ftp.transfer_log_enabled" @click="ftpAdvOpen = false; emit('open-log-center')">
                View Logs
              </ActionButton>
            </div>
          </section>

          <section class="space-y-3">
            <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Security Settings</h4>

            <div class="space-y-2">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draft.ftp.change_user_roots_enabled" type="checkbox" />
                <span>Change user root directories</span>
              </label>
              <div v-if="draft.ftp.change_user_roots_enabled" class="pl-6 grid gap-2 sm:grid-cols-2 items-center">
                <select v-model="selectedUserRootUser" class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5">
                  <option v-for="u in users" :key="u.username" :value="u.username">{{ u.username }}</option>
                </select>
                <select
                  :value="getUserRootValue(selectedUserRootUser)"
                  class="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5"
                  @change="setUserRootValue(selectedUserRootUser, ($event.target as HTMLSelectElement).value)"
                >
                  <option value="">Default (/ with permitted shares)</option>
                  <option value="home">User Home (home)</option>
                  <option v-for="sf in folders" :key="sf.id" :value="sf.id">{{ sf.name }}</option>
                </select>
              </div>
            </div>

            <div class="space-y-2">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="draft.ftp.anonymous_enabled" type="checkbox" />
                <span>Enable Anonymous FTP</span>
              </label>
              <div class="pl-6 space-y-2 text-slate-400">
                <p>Users can access the selected shared folder read-only using the "anonymous" username.</p>
                <div class="flex flex-wrap items-center gap-2">
                  <span class="text-slate-300">Shared folder:</span>
                  <select
                    v-model="draft.ftp.anonymous_root_share"
                    :disabled="!draft.ftp.anonymous_enabled"
                    class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100 disabled:opacity-50"
                  >
                    <option value="">Select a shared folder...</option>
                    <option v-for="sf in folders" :key="sf.id" :value="sf.id">{{ sf.name }}</option>
                  </select>
                </div>
                <div v-if="draft.ftp.anonymous_enabled && folders.length === 0" class="text-rose-400">
                  There is no shared folder available.
                </div>
              </div>
            </div>

            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="draft.ftp.apply_default_unix_perms" type="checkbox" />
              <span>Apply default UNIX permissions</span>
            </label>
          </section>
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton variant="primary" @click="ftpAdvOpen = false">Save</ActionButton>
        </footer>
      </div>
    </div>
  </div>
</template>
