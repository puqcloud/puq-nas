<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onMounted, ref, watch } from 'vue'
import {
  ChevronDown,
  ChevronRight,
  Edit3,
  Eye,
  Mail,
  Plus,
  Send,
  Trash2,
  Webhook,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  EmailRecipientProfile,
  NotificationEventCatalogItem,
  NotificationRule,
  NotificationSettings,
  NotificationSettingsResponse,
  NotificationWebhookConfig,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'open-section', sec: string): void
}>()

type NotifTab = 'email' | 'webhooks' | 'rules' | 'events'
const activeTab = ref<NotifTab>('rules')
const loading = ref(false)
const saving = ref(false)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)

const savedSettings = ref<NotificationSettings | null>(null)
const draft = ref<NotificationSettings | null>(null)
const catalog = ref<NotificationEventCatalogItem[]>([])

// Email modals
const showSenderModal = ref(false)
const senderDraft = ref({
  sender_enabled: true,
  smtp_server: '',
  smtp_port: 587,
  encryption: 'starttls' as 'none' | 'starttls' | 'ssl_tls',
  auth_enabled: true,
  username: '',
  password: '',
  password_set: false,
  sender_email: '',
  sender_name: 'PUQ-NAS',
})
const showRecipientModal = ref(false)
const selectedRecipientID = ref<string | null>(null)
const editingRecipientIdx = ref<number | null>(null)
const recipientDraft = ref<EmailRecipientProfile>({
  id: '',
  email: '',
  rule_id: 'rule-warning',
  enabled: true,
})

// Webhook modals
const selectedWebhookID = ref<string | null>(null)
const showWebhookModal = ref(false)
const editingWebhookIdx = ref<number | null>(null)
const webhookDraft = ref<NotificationWebhookConfig>({
  id: '',
  name: '',
  url: '',
  method: 'POST',
  content_type: 'application/json',
  headers: {},
  secret: '',
  secret_set: false,
  payload_template: '',
  rule_id: 'rule-warning',
  enabled: true,
})

// Rules state & modal
const selectedRuleID = ref<string>('rule-warning')
const showRuleModal = ref(false)
const ruleSearch = ref('')
const ruleDraft = ref<NotificationRule>({
  id: '',
  name: '',
  is_default: false,
  levels: ['warning', 'critical'],
  event_keys: [],
})
const ruleModalReadOnly = ref(false)
const collapsedRuleCats = ref<Record<string, boolean>>({})

// Events tab state & modals
const eventsSearch = ref('')
const selectedEventKey = ref<string | null>(null)
const collapsedEventCats = ref<Record<string, boolean>>({})
const showEditMessageModal = ref(false)
const messageDraft = ref('')
const showVariablesModal = ref(false)
const newVarKey = ref('')
const newVarVal = ref('')

const isSenderConfigured = computed(() => {
  const e = draft.value?.email
  return Boolean(e && e.sender_enabled && e.smtp_server.trim() && e.sender_email.trim())
})

const selectedRule = computed(() =>
  draft.value?.rules.find((r) => r.id === selectedRuleID.value) || draft.value?.rules[0] || null,
)

const selectedRecipient = computed(() =>
  draft.value?.email.recipients.find((r) => r.id === selectedRecipientID.value) || null,
)

const selectedWebhook = computed(() =>
  draft.value?.webhooks.find((w) => w.id === selectedWebhookID.value) || null,
)

const selectedEvent = computed(() =>
  catalog.value.find((e) => e.key === selectedEventKey.value) || null,
)

const groupedCatalog = computed(() => {
  const q = eventsSearch.value.trim().toLowerCase()
  const groups = new Map<string, NotificationEventCatalogItem[]>()
  for (const item of catalog.value) {
    if (q && !`${item.category} ${item.title} ${item.key}`.toLowerCase().includes(q)) continue
    const list = groups.get(item.category) || []
    list.push(item)
    groups.set(item.category, list)
  }
  return Array.from(groups.entries())
})

const ruleModalGroupedCatalog = computed(() => {
  const q = ruleSearch.value.trim().toLowerCase()
  const groups = new Map<string, NotificationEventCatalogItem[]>()
  for (const item of catalog.value) {
    if (q && !`${item.category} ${item.title} ${item.key}`.toLowerCase().includes(q)) continue
    const list = groups.get(item.category) || []
    list.push(item)
    groups.set(item.category, list)
  }
  return Array.from(groups.entries())
})

function cloneSettings(s: NotificationSettings): NotificationSettings {
  const c = JSON.parse(JSON.stringify(s || {})) as NotificationSettings
  c.rules = Array.isArray(c.rules) ? c.rules : []
  c.webhooks = Array.isArray(c.webhooks) ? c.webhooks : []
  c.event_overrides = c.event_overrides && typeof c.event_overrides === 'object' ? c.event_overrides : {}
  c.variables = c.variables && typeof c.variables === 'object' ? c.variables : {}
  c.email = c.email || {
    sender_enabled: false,
    smtp_server: '',
    smtp_port: 587,
    encryption: 'starttls',
    auth_enabled: true,
    username: '',
    sender_email: '',
    sender_name: 'PUQ-NAS',
    recipients: [],
    subject_prefix: '[PUQ-NAS]',
    send_welcome_email: false,
  }
  c.email.recipients = Array.isArray(c.email.recipients) ? c.email.recipients : []
  c.email.encryption = c.email.encryption || 'starttls'
  c.email.smtp_port = c.email.smtp_port || 587
  return c
}

watch(
  () => senderDraft.value.encryption,
  (enc) => {
    const p = senderDraft.value.smtp_port
    if (p === 25 || p === 465 || p === 587 || !p) {
      senderDraft.value.smtp_port = enc === 'ssl_tls' ? 465 : enc === 'none' ? 25 : 587
    }
  },
)

async function fetchSettings() {
  loading.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/notifications/settings', { cache: 'no-store' })
    const payload = (await res.json().catch(() => ({}))) as NotificationSettingsResponse & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    savedSettings.value = cloneSettings(payload.settings)
    draft.value = cloneSettings(payload.settings)
    catalog.value = payload.event_catalog || []
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load notification settings'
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
    const res = await fetch('/api/v1/notifications/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft.value),
    })
    const payload = (await res.json().catch(() => ({}))) as NotificationSettingsResponse & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    savedSettings.value = cloneSettings(payload.settings)
    draft.value = cloneSettings(payload.settings)
    okMsg.value = 'Notification settings applied.'
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to apply notification settings'
  } finally {
    saving.value = false
  }
}

function resetSettings() {
  if (!savedSettings.value) return
  draft.value = cloneSettings(savedSettings.value)
  errMsg.value = null
  okMsg.value = null
}

function openSenderSetup() {
  if (!draft.value) return
  senderDraft.value = {
    sender_enabled: true,
    smtp_server: draft.value.email.smtp_server,
    smtp_port: draft.value.email.smtp_port || 587,
    encryption: draft.value.email.encryption || 'starttls',
    auth_enabled: draft.value.email.auth_enabled,
    username: draft.value.email.username,
    password: '',
    password_set: Boolean(draft.value.email.password_set),
    sender_email: draft.value.email.sender_email,
    sender_name: draft.value.email.sender_name || 'PUQ-NAS',
  }
  showSenderModal.value = true
}

function saveSenderSetup() {
  if (!draft.value) return
  const rawPort = Number(senderDraft.value.smtp_port)
  const validPort = Number.isInteger(rawPort) && rawPort >= 1 && rawPort <= 65535 ? rawPort : 587
  draft.value.email.sender_enabled = senderDraft.value.sender_enabled
  draft.value.email.smtp_server = senderDraft.value.smtp_server.trim()
  draft.value.email.smtp_port = validPort
  draft.value.email.encryption = senderDraft.value.encryption
  draft.value.email.auth_enabled = senderDraft.value.auth_enabled
  draft.value.email.username = senderDraft.value.username.trim()
  if (senderDraft.value.password) {
    draft.value.email.password = senderDraft.value.password
    draft.value.email.password_set = true
  }
  draft.value.email.sender_email = senderDraft.value.sender_email.trim()
  draft.value.email.sender_name = senderDraft.value.sender_name.trim() || 'PUQ-NAS'
  showSenderModal.value = false
}

function openAddRecipient() {
  editingRecipientIdx.value = null
  recipientDraft.value = {
    id: `rcpt-${Date.now().toString(36)}`,
    email: '',
    rule_id: 'rule-warning',
    enabled: true,
  }
  showRecipientModal.value = true
}

function openEditRecipient() {
  if (!draft.value || !selectedRecipient.value) return
  const idx = draft.value.email.recipients.findIndex((r) => r.id === selectedRecipient.value!.id)
  if (idx < 0) return
  editingRecipientIdx.value = idx
  recipientDraft.value = { ...draft.value.email.recipients[idx] }
  showRecipientModal.value = true
}

function saveRecipient() {
  if (!draft.value || !recipientDraft.value.email.trim()) return
  recipientDraft.value.email = recipientDraft.value.email.trim()
  if (editingRecipientIdx.value !== null) {
    draft.value.email.recipients[editingRecipientIdx.value] = { ...recipientDraft.value }
  } else {
    draft.value.email.recipients.push({ ...recipientDraft.value })
    selectedRecipientID.value = recipientDraft.value.id
  }
  showRecipientModal.value = false
}

function deleteSelectedRecipient() {
  if (!draft.value || !selectedRecipientID.value) return
  draft.value.email.recipients = draft.value.email.recipients.filter((r) => r.id !== selectedRecipientID.value)
  selectedRecipientID.value = null
}

async function sendTestEmail() {
  if (!draft.value) return
  const targetEmail = (selectedRecipient.value?.email || draft.value.email.sender_email || '').trim()
  if (!targetEmail) return
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/notifications/test/email', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        to_email: targetEmail,
        email: draft.value.email,
      }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    okMsg.value = `Test email sent to ${targetEmail}.`
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to send test email'
  } finally {
    saving.value = false
  }
}

function openAddWebhook() {
  editingWebhookIdx.value = null
  webhookDraft.value = {
    id: `wh-${Date.now().toString(36)}`,
    name: '',
    url: '',
    method: 'POST',
    content_type: 'application/json',
    headers: {},
    secret: '',
    secret_set: false,
    payload_template: '{"text":"[{{severity}}] {{subject}} ({{hostname}}): {{message}}"}',
    rule_id: 'rule-warning',
    enabled: true,
  }
  showWebhookModal.value = true
}

function openEditWebhook() {
  if (!draft.value || !selectedWebhook.value) return
  const idx = draft.value.webhooks.findIndex((w) => w.id === selectedWebhook.value!.id)
  if (idx < 0) return
  editingWebhookIdx.value = idx
  webhookDraft.value = JSON.parse(JSON.stringify(draft.value.webhooks[idx])) as NotificationWebhookConfig
  showWebhookModal.value = true
}

function applyWebhookPreset(kind: 'slack' | 'discord' | 'teams' | 'custom') {
  if (kind === 'slack' || kind === 'discord') {
    webhookDraft.value.payload_template = '{"content":"**[{{severity}}]** {{subject}} ({{hostname}}): {{message}}"}'
    if (kind === 'slack') {
      webhookDraft.value.payload_template = '{"text":"*[{{severity}}]* {{subject}} ({{hostname}}): {{message}}"}'
    }
  } else if (kind === 'teams') {
    webhookDraft.value.payload_template = '{"title":"{{subject}}","text":"[{{severity}}] on {{hostname}}: {{message}}"}'
  } else {
    webhookDraft.value.payload_template = ''
  }
}

function saveWebhook() {
  if (!draft.value || !webhookDraft.value.name.trim() || !webhookDraft.value.url.trim()) return
  if (editingWebhookIdx.value !== null) {
    draft.value.webhooks[editingWebhookIdx.value] = JSON.parse(JSON.stringify(webhookDraft.value))
  } else {
    draft.value.webhooks.push(JSON.parse(JSON.stringify(webhookDraft.value)))
    selectedWebhookID.value = webhookDraft.value.id
  }
  showWebhookModal.value = false
}

function deleteSelectedWebhook() {
  if (!draft.value || !selectedWebhookID.value) return
  draft.value.webhooks = draft.value.webhooks.filter((w) => w.id !== selectedWebhookID.value)
  selectedWebhookID.value = null
}

async function sendTestWebhook() {
  if (!selectedWebhook.value) return
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/notifications/test/webhook', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        webhook_id: selectedWebhook.value.id,
        webhook: selectedWebhook.value,
      }),
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    okMsg.value = `Test webhook delivered (HTTP ${payload.status_code}).`
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Webhook test failed'
  } finally {
    saving.value = false
  }
}

function channelsForRule(ruleID: string) {
  const emails = (draft.value?.email.recipients || []).filter((r) => r.rule_id === ruleID).map((r) => r.email)
  const hooks = (draft.value?.webhooks || []).filter((w) => w.rule_id === ruleID).map((w) => w.name)
  return { emails, hooks }
}

function ruleName(ruleID: string): string {
  return draft.value?.rules.find((r) => r.id === ruleID)?.name || ruleID
}

function openAddRule() {
  ruleModalReadOnly.value = false
  ruleDraft.value = {
    id: `rule-${Date.now().toString(36)}`,
    name: 'Custom Rule',
    is_default: false,
    levels: [],
    event_keys: [],
  }
  showRuleModal.value = true
}

function openViewRule() {
  if (!selectedRule.value) return
  ruleModalReadOnly.value = selectedRule.value.is_default
  ruleDraft.value = JSON.parse(JSON.stringify(selectedRule.value)) as NotificationRule
  if (!ruleDraft.value.event_keys) ruleDraft.value.event_keys = []
  showRuleModal.value = true
}

function saveRule() {
  if (!draft.value || ruleModalReadOnly.value || !ruleDraft.value.name.trim()) return
  const idx = draft.value.rules.findIndex((r) => r.id === ruleDraft.value.id)
  if (idx >= 0) {
    draft.value.rules[idx] = JSON.parse(JSON.stringify(ruleDraft.value))
  } else {
    draft.value.rules.push(JSON.parse(JSON.stringify(ruleDraft.value)))
    selectedRuleID.value = ruleDraft.value.id
  }
  showRuleModal.value = false
}

function deleteSelectedRule() {
  if (!draft.value || !selectedRule.value || selectedRule.value.is_default) return
  draft.value.rules = draft.value.rules.filter((r) => r.id !== selectedRule.value!.id)
  selectedRuleID.value = 'rule-warning'
}

function isEventCheckedInRule(item: NotificationEventCatalogItem): boolean {
  if (ruleDraft.value.is_default) {
    const lvl = effectiveEventLevel(item)
    return lvl !== 'disabled' && ruleDraft.value.levels.includes(lvl)
  }
  return (ruleDraft.value.event_keys || []).includes(item.key)
}

function toggleEventInRule(key: string) {
  if (ruleModalReadOnly.value) return
  if (!ruleDraft.value.event_keys) ruleDraft.value.event_keys = []
  const idx = ruleDraft.value.event_keys.indexOf(key)
  if (idx >= 0) ruleDraft.value.event_keys.splice(idx, 1)
  else ruleDraft.value.event_keys.push(key)
}

function effectiveEventLevel(item: NotificationEventCatalogItem): 'info' | 'warning' | 'critical' | 'disabled' {
  return draft.value?.event_overrides[item.key]?.level || item.default_level
}

function setEventLevel(item: NotificationEventCatalogItem, level: 'info' | 'warning' | 'critical' | 'disabled') {
  if (!draft.value) return
  const prev = draft.value.event_overrides[item.key] || { level: item.default_level }
  draft.value.event_overrides[item.key] = { ...prev, level }
}

function openEditMessageModal() {
  if (!selectedEvent.value || !draft.value) return
  messageDraft.value =
    draft.value.event_overrides[selectedEvent.value.key]?.message_template || selectedEvent.value.default_template
  showEditMessageModal.value = true
}

function saveMessageDraft() {
  if (!selectedEvent.value || !draft.value) return
  const prev = draft.value.event_overrides[selectedEvent.value.key] || { level: selectedEvent.value.default_level }
  draft.value.event_overrides[selectedEvent.value.key] = {
    ...prev,
    message_template: messageDraft.value,
  }
  showEditMessageModal.value = false
}

function addVariable() {
  if (!draft.value || !newVarKey.value.trim()) return
  draft.value.variables[newVarKey.value.trim()] = newVarVal.value.trim()
  newVarKey.value = ''
  newVarVal.value = ''
}

function levelClass(lvl: string): string {
  if (lvl === 'critical') return 'text-rose-600 font-semibold'
  if (lvl === 'warning') return 'text-amber-600 font-semibold'
  if (lvl === 'disabled') return 'opacity-50'
  return 'text-slate-600'
}

function levelText(lvl: string): string {
  if (lvl === 'critical') return 'Critical'
  if (lvl === 'warning') return 'Warning'
  if (lvl === 'disabled') return '—'
  return 'Info'
}

onMounted(fetchSettings)
</script>

<template>
  <div class="relative flex-1 min-h-full flex flex-col">
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Saving notification settings...' : 'Loading notifications...'" />

    <!-- Tabs (Email, Webhooks, Rules, Events — Push Service intentionally omitted in 1B) -->
    <div class="flex items-center gap-1 border-b px-5 pt-2" style="border-color: var(--puq-border);">
      <button
        v-for="tab in ([
          ['email', 'Email'],
          ['webhooks', 'Webhooks'],
          ['rules', 'Rules'],
          ['events', 'Events'],
        ] as Array<[NotifTab, string]>)"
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

    <div class="flex-1 overflow-auto p-5 space-y-4 text-xs">
      <InlineErrorAlert :message="errMsg" />
      <div
        v-if="okMsg"
        class="rounded-xl border border-emerald-200 bg-emerald-50 px-3.5 py-2 text-xs text-emerald-700 flex items-center justify-between"
      >
        <span>{{ okMsg }}</span>
        <button type="button" class="cursor-pointer hover:opacity-70" @click="okMsg = null"><X class="h-3.5 w-3.5" /></button>
      </div>

      <template v-if="draft">
        <!-- TAB 1: EMAIL (ref-084 Clean-Room) -->
        <div v-if="activeTab === 'email'" class="space-y-5">
          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold flex items-center gap-2"><Mail class="h-4 w-4 text-[#0077e6]" /> Email</h3>
            <p style="color: var(--puq-text-muted);">Receive notifications via email when system status changes or errors occur.</p>
            <div class="space-y-2 pt-1">
              <div class="font-semibold">Sender (SMTP)</div>
              <div class="flex flex-wrap items-center gap-4">
                <span style="color: var(--puq-text-muted);">Sender email:</span>
                <span class="font-mono font-medium">{{ draft.email.sender_email || '-' }}</span>
                <span v-if="draft.email.smtp_server" class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                  ({{ draft.email.smtp_server }}:{{ draft.email.smtp_port }}, {{ draft.email.encryption.toUpperCase() }})
                </span>
              </div>
              <div>
                <ActionButton size="sm" @click="openSenderSetup">Set Up</ActionButton>
              </div>
            </div>
          </div>

          <div class="rounded-xl border p-4 space-y-3 relative" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <div class="font-semibold text-sm">Recipient Profiles</div>
            <div class="flex flex-wrap items-center gap-2">
              <ActionButton variant="primary" size="sm" :disabled="!isSenderConfigured" @click="openAddRecipient"><Plus class="h-3.5 w-3.5" /> Add</ActionButton>
              <ActionButton size="sm" :disabled="!isSenderConfigured || !selectedRecipient" @click="openEditRecipient"><Edit3 class="h-3.5 w-3.5" /> Edit</ActionButton>
              <ActionButton size="sm" :disabled="!isSenderConfigured || !selectedRecipient" @click="deleteSelectedRecipient"><Trash2 class="h-3.5 w-3.5" /> Delete</ActionButton>
              <ActionButton size="sm" :disabled="!isSenderConfigured || (!selectedRecipient && !draft.email.sender_email.trim())" @click="sendTestEmail"><Send class="h-3.5 w-3.5" /> {{ selectedRecipient ? 'Send Test Email' : 'Send Test to Sender' }}</ActionButton>
            </div>

            <div class="relative rounded-xl border overflow-hidden min-h-[120px]" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
              <table class="w-full text-left border-collapse">
                <thead class="border-b" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
                  <tr>
                    <th class="px-3 py-2">Email</th>
                    <th class="px-3 py-2 w-40">Rule</th>
                  </tr>
                </thead>
                <tbody>
                  <tr
                    v-for="r in (draft.email.recipients || [])"
                    :key="r.id"
                    class="border-b last:border-b-0 cursor-pointer"
                    :class="selectedRecipientID === r.id ? 'bg-[#0077e6]/12' : 'hover:bg-black/5'"
                    style="border-color: var(--puq-border);"
                    @click="selectedRecipientID = r.id"
                  >
                    <td class="px-3 py-2 font-mono">{{ r.email }}</td>
                    <td class="px-3 py-2">{{ ruleName(r.rule_id) }}</td>
                  </tr>
                </tbody>
              </table>
              <div v-if="!isSenderConfigured" class="absolute inset-0 flex items-center justify-center bg-white/75 dark:bg-slate-900/75">
                <div class="rounded-lg border px-4 py-2 shadow-sm font-medium" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
                  Please set up sender first.
                </div>
              </div>
              <div v-else-if="(draft.email.recipients || []).length === 0" class="py-6 text-center" style="color: var(--puq-text-muted);">
                No items
              </div>
            </div>
          </div>

          <div class="rounded-xl border p-4 space-y-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <h3 class="text-sm font-bold">Email Settings</h3>
            <p style="color: var(--puq-text-muted);">Add a prefix for your email subject line to distinguish the sender/device.</p>
            <div class="flex items-center gap-3">
              <label for="email-prefix" class="w-32">Subject prefix:</label>
              <input id="email-prefix" v-model="draft.email.subject_prefix" type="text" class="w-64 rounded-lg border px-2.5 py-1.5 font-mono" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);" />
            </div>
            <label class="flex items-center gap-2.5 cursor-pointer">
              <input v-model="draft.email.send_welcome_email" type="checkbox" class="h-3.5 w-3.5 accent-[#0077e6]" />
              <span>Send welcome message to new users</span>
            </label>
          </div>
        </div>

        <!-- TAB 2: WEBHOOKS -->
        <div v-else-if="activeTab === 'webhooks'" class="space-y-4">
          <p style="color: var(--puq-text-muted);">Send HTTP/HTTPS JSON notifications to external monitoring systems, Slack, Discord, Telegram, or custom automation endpoints.</p>
          <div class="flex flex-wrap items-center gap-2">
            <ActionButton variant="primary" size="sm" @click="openAddWebhook"><Plus class="h-3.5 w-3.5" /> Add</ActionButton>
            <ActionButton size="sm" :disabled="!selectedWebhook" @click="openEditWebhook"><Edit3 class="h-3.5 w-3.5" /> Edit</ActionButton>
            <ActionButton size="sm" :disabled="!selectedWebhook" @click="deleteSelectedWebhook"><Trash2 class="h-3.5 w-3.5" /> Delete</ActionButton>
            <ActionButton size="sm" :disabled="!selectedWebhook" @click="sendTestWebhook"><Send class="h-3.5 w-3.5" /> Send Test</ActionButton>
          </div>
          <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
            <table class="w-full text-left border-collapse">
              <thead class="border-b" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
                <tr>
                  <th class="px-3 py-2">Name</th>
                  <th class="px-3 py-2">URL</th>
                  <th class="px-3 py-2 w-32">Rule</th>
                  <th class="px-3 py-2 w-24">Status</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="wh in draft.webhooks"
                  :key="wh.id"
                  class="border-b last:border-b-0 cursor-pointer"
                  :class="selectedWebhookID === wh.id ? 'bg-[#0077e6]/12' : 'hover:bg-black/5'"
                  style="border-color: var(--puq-border);"
                  @click="selectedWebhookID = wh.id"
                >
                  <td class="px-3 py-2 font-semibold flex items-center gap-1.5"><Webhook class="h-3.5 w-3.5 text-[#0077e6]" /> {{ wh.name }}</td>
                  <td class="px-3 py-2 font-mono truncate max-w-[260px]">{{ wh.url }}</td>
                  <td class="px-3 py-2">{{ ruleName(wh.rule_id) }}</td>
                  <td class="px-3 py-2" :class="wh.enabled ? 'text-emerald-600 font-semibold' : 'opacity-50'">{{ wh.enabled ? 'Enabled' : 'Disabled' }}</td>
                </tr>
                <tr v-if="draft.webhooks.length === 0">
                  <td colspan="4" class="px-3 py-8 text-center" style="color: var(--puq-text-muted);">No webhooks configured.</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- TAB 3: RULES (ref-083) -->
        <div v-else-if="activeTab === 'rules'" class="space-y-4">
          <p style="color: var(--puq-text-muted);">You can create different notification rules for different system events. Each rule can be applied to multiple delivery channels, such as email or webhook.</p>
          <div class="flex items-center gap-2">
            <ActionButton variant="primary" size="sm" @click="openAddRule"><Plus class="h-3.5 w-3.5" /> Add</ActionButton>
            <ActionButton size="sm" :disabled="!selectedRule" @click="openViewRule"><Eye class="h-3.5 w-3.5" /> {{ selectedRule?.is_default ? 'View' : 'Edit' }}</ActionButton>
            <ActionButton size="sm" :disabled="!selectedRule || selectedRule.is_default" @click="deleteSelectedRule"><Trash2 class="h-3.5 w-3.5" /> Delete</ActionButton>
          </div>

          <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
            <div class="grid grid-cols-[180px_1fr_1fr] border-b px-4 py-2 font-semibold" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <span>Rule</span>
              <span>Email</span>
              <span>Webhooks</span>
            </div>
            <div
              v-for="rule in draft.rules"
              :key="rule.id"
              class="border-b last:border-b-0 px-4 py-3 cursor-pointer space-y-1"
              :class="selectedRuleID === rule.id ? 'bg-[#0077e6]/10' : 'hover:bg-black/5'"
              style="border-color: var(--puq-border);"
              @click="selectedRuleID = rule.id"
              @dblclick="openViewRule"
            >
              <div class="font-bold">{{ rule.name }}</div>
              <div v-if="channelsForRule(rule.id).emails.length === 0 && channelsForRule(rule.id).hooks.length === 0" class="text-[11px]" style="color: var(--puq-text-muted);">
                This rule has not been applied to any delivery channels.
              </div>
              <div v-else class="grid grid-cols-[180px_1fr_1fr] text-[11px]">
                <span style="color: var(--puq-text-muted);">{{ rule.is_default ? 'Default rule' : 'Custom rule' }}</span>
                <span class="font-mono">{{ channelsForRule(rule.id).emails.join(', ') || '-' }}</span>
                <span>{{ channelsForRule(rule.id).hooks.join(', ') || '-' }}</span>
              </div>
            </div>
          </div>
          <div class="text-right text-[11px]" style="color: var(--puq-text-muted);">{{ draft.rules.length }} items</div>
        </div>

        <!-- TAB 4: EVENTS (ref-118) -->
        <div v-else-if="activeTab === 'events'" class="space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <ActionButton size="sm" :disabled="!selectedEvent" @click="openEditMessageModal">Edit Message</ActionButton>
              <ActionButton size="sm" @click="showVariablesModal = true">Edit Variables</ActionButton>
            </div>
            <input
              v-model="eventsSearch"
              type="text"
              placeholder="Search events..."
              class="w-60 rounded-lg border px-2.5 py-1.5"
              style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
            />
          </div>

          <div class="rounded-xl border overflow-hidden" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);">
            <div class="grid grid-cols-[120px_1fr] border-b px-4 py-2 font-semibold" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
              <span>Level</span>
              <span>Event</span>
            </div>
            <div v-for="[category, items] in groupedCatalog" :key="category" class="border-b last:border-b-0" style="border-color: var(--puq-border);">
              <button
                type="button"
                class="w-full flex items-center gap-2 px-3 py-2 font-semibold text-left hover:bg-black/5 cursor-pointer"
                style="background-color: var(--puq-bg-muted);"
                @click="collapsedEventCats[category] = !collapsedEventCats[category]"
              >
                <ChevronRight v-if="collapsedEventCats[category]" class="h-3.5 w-3.5" />
                <ChevronDown v-else class="h-3.5 w-3.5" />
                <span>{{ category }} ({{ items.length }})</span>
              </button>
              <div v-if="!collapsedEventCats[category]">
                <div
                  v-for="item in items"
                  :key="item.key"
                  class="grid grid-cols-[120px_1fr] items-center px-4 py-1.5 border-t cursor-pointer"
                  :class="selectedEventKey === item.key ? 'bg-[#0077e6]/10' : 'hover:bg-black/5'"
                  style="border-color: var(--puq-border);"
                  @click="selectedEventKey = item.key"
                >
                  <select
                    :value="effectiveEventLevel(item)"
                    class="w-24 rounded border px-1.5 py-0.5 text-xs bg-transparent"
                    :class="levelClass(effectiveEventLevel(item))"
                    style="border-color: var(--puq-border);"
                    @change="(e) => setEventLevel(item, (e.target as HTMLSelectElement).value as 'info' | 'warning' | 'critical' | 'disabled')"
                  >
                    <option value="critical">Critical</option>
                    <option value="warning">Warning</option>
                    <option value="info">Info</option>
                    <option value="disabled">— (Off)</option>
                  </select>
                  <span>{{ item.title }}</span>
                </div>
              </div>
            </div>
          </div>

          <p class="text-[11px]" style="color: var(--puq-text-muted);">
            Note: The language of the notification messages can be configured in
            <button type="button" class="text-[#0077e6] hover:underline cursor-pointer" @click="emit('open-section', 'regional')">Regional Options</button>.
          </p>
        </div>
      </template>
    </div>

    <!-- Footer Reset / Apply -->
    <div class="flex items-center justify-end gap-2 border-t px-5 py-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-window);">
      <ActionButton size="sm" :disabled="saving" @click="resetSettings">Reset</ActionButton>
      <ActionButton variant="primary" size="sm" :disabled="saving" @click="applySettings">Apply</ActionButton>
    </div>

    <!-- MODAL: SMTP Sender Setup -->
    <div v-if="showSenderModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between"><h4 class="text-sm font-bold">Set Up Sender (SMTP)</h4><button type="button" class="cursor-pointer" @click="showSenderModal = false"><X class="h-4 w-4" /></button></div>
        <div class="space-y-2.5">
          <div><label class="block font-semibold mb-1">SMTP server</label><input v-model="senderDraft.smtp_server" type="text" placeholder="smtp.example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
          <div class="grid gap-3 grid-cols-2">
            <div><label class="block font-semibold mb-1">SMTP port</label><input v-model.number="senderDraft.smtp_port" type="number" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
            <div><label class="block font-semibold mb-1">Encryption</label><select v-model="senderDraft.encryption" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);"><option value="none">None</option><option value="starttls">STARTTLS</option><option value="ssl_tls">SSL/TLS</option></select></div>
          </div>
          <label class="flex items-center gap-2 cursor-pointer"><input v-model="senderDraft.auth_enabled" type="checkbox" class="accent-[#0077e6]" /><span>Authentication required</span></label>
          <div v-if="senderDraft.auth_enabled" class="grid gap-3 grid-cols-2">
            <div><label class="block font-semibold mb-1">Username</label><input v-model="senderDraft.username" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
            <div><label class="block font-semibold mb-1">Password</label><input v-model="senderDraft.password" type="password" :placeholder="senderDraft.password_set ? 'Saved (unchanged)' : ''" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
          </div>
          <div><label class="block font-semibold mb-1">Sender email</label><input v-model="senderDraft.sender_email" type="email" placeholder="nas@example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
          <div><label class="block font-semibold mb-1">Sender name</label><input v-model="senderDraft.sender_name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
        </div>
        <div class="flex justify-end gap-2 pt-2"><ActionButton size="sm" @click="showSenderModal = false">Cancel</ActionButton><ActionButton variant="primary" size="sm" @click="saveSenderSetup">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Recipient Profile -->
    <div v-if="showRecipientModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-sm rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <h4 class="text-sm font-bold">{{ editingRecipientIdx === null ? 'Add Recipient' : 'Edit Recipient' }}</h4>
        <div><label class="block font-semibold mb-1">Email address</label><input v-model="recipientDraft.email" type="email" placeholder="admin@example.com" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
        <div><label class="block font-semibold mb-1">Rule</label><select v-model="recipientDraft.rule_id" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);"><option v-for="r in draft.rules" :key="r.id" :value="r.id">{{ r.name }}</option></select></div>
        <div class="flex justify-end gap-2 pt-2"><ActionButton size="sm" @click="showRecipientModal = false">Cancel</ActionButton><ActionButton variant="primary" size="sm" @click="saveRecipient">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: Webhook -->
    <div v-if="showWebhookModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-lg rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <h4 class="text-sm font-bold">{{ editingWebhookIdx === null ? 'Add Webhook' : 'Edit Webhook' }}</h4>
        <div class="flex gap-2">
          <ActionButton size="sm" @click="applyWebhookPreset('slack')">Slack Preset</ActionButton>
          <ActionButton size="sm" @click="applyWebhookPreset('discord')">Discord Preset</ActionButton>
          <ActionButton size="sm" @click="applyWebhookPreset('teams')">Teams Preset</ActionButton>
          <ActionButton size="sm" @click="applyWebhookPreset('custom')">Default JSON</ActionButton>
        </div>
        <div class="grid gap-3 sm:grid-cols-2">
          <div><label class="block font-semibold mb-1">Name</label><input v-model="webhookDraft.name" type="text" placeholder="Ops Alert" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
          <div><label class="block font-semibold mb-1">Rule</label><select v-model="webhookDraft.rule_id" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);"><option v-for="r in draft.rules" :key="r.id" :value="r.id">{{ r.name }}</option></select></div>
        </div>
        <div><label class="block font-semibold mb-1">Webhook URL</label><input v-model="webhookDraft.url" type="url" placeholder="https://hooks.example.com/..." class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" /></div>
        <div class="grid gap-3 sm:grid-cols-2">
          <div><label class="block font-semibold mb-1">HTTP Method</label><select v-model="webhookDraft.method" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);"><option value="POST">POST</option><option value="PUT">PUT</option></select></div>
          <div><label class="block font-semibold mb-1">HMAC Secret (optional)</label><input v-model="webhookDraft.secret" type="password" :placeholder="webhookDraft.secret_set ? 'Saved' : ''" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" /></div>
        </div>
        <div><label class="block font-semibold mb-1">Payload Template (optional)</label><textarea v-model="webhookDraft.payload_template" rows="3" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" /></div>
        <label class="flex items-center gap-2 cursor-pointer"><input v-model="webhookDraft.enabled" type="checkbox" class="accent-[#0077e6]" /><span>Enabled</span></label>
        <div class="flex justify-end gap-2 pt-2"><ActionButton size="sm" @click="showWebhookModal = false">Cancel</ActionButton><ActionButton variant="primary" size="sm" @click="saveWebhook">OK</ActionButton></div>
      </div>
    </div>

    <!-- MODAL: View / Edit Rule (ref-085) -->
    <div v-if="showRuleModal" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-2xl max-h-[82vh] flex flex-col rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between"><h4 class="text-sm font-bold">{{ ruleModalReadOnly ? 'View Rule' : 'Edit Rule' }}</h4><button type="button" class="cursor-pointer" @click="showRuleModal = false"><X class="h-4 w-4" /></button></div>
        <div v-if="ruleModalReadOnly" class="rounded-lg border px-3 py-2 font-medium" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
          <strong>{{ ruleDraft.name }}</strong> is a default rule and cannot be modified or deleted.
        </div>
        <div v-else>
          <label class="block font-semibold mb-1">Rule Name</label>
          <input v-model="ruleDraft.name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong);" />
        </div>
        <div class="flex justify-end"><input v-model="ruleSearch" type="text" placeholder="Search" class="w-56 rounded-lg border px-2.5 py-1" style="border-color: var(--puq-border-strong);" /></div>
        <div class="flex-1 overflow-auto rounded-xl border" style="border-color: var(--puq-border);">
          <div class="grid grid-cols-[36px_100px_1fr] border-b px-3 py-2 font-semibold" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
            <span></span><span>Level</span><span>Event</span>
          </div>
          <div v-for="[cat, items] in ruleModalGroupedCatalog" :key="cat" class="border-b last:border-b-0" style="border-color: var(--puq-border);">
            <button type="button" class="w-full flex items-center gap-2 px-3 py-1.5 font-semibold text-left hover:bg-black/5 cursor-pointer" style="background-color: var(--puq-bg-muted);" @click="collapsedRuleCats[cat] = !collapsedRuleCats[cat]">
              <ChevronRight v-if="collapsedRuleCats[cat]" class="h-3.5 w-3.5" /><ChevronDown v-else class="h-3.5 w-3.5" />
              <span>{{ cat }}</span>
            </button>
            <div v-if="!collapsedRuleCats[cat]">
              <label v-for="item in items" :key="item.key" class="grid grid-cols-[36px_100px_1fr] items-center px-3 py-1.5 border-t cursor-pointer hover:bg-black/5" style="border-color: var(--puq-border);">
                <input type="checkbox" :disabled="ruleModalReadOnly" :checked="isEventCheckedInRule(item)" class="accent-[#0077e6]" @change="toggleEventInRule(item.key)" />
                <span :class="levelClass(effectiveEventLevel(item))">{{ levelText(effectiveEventLevel(item)) }}</span>
                <span>{{ item.title }}</span>
              </label>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2">
          <ActionButton v-if="ruleModalReadOnly" size="sm" @click="showRuleModal = false">Close</ActionButton>
          <template v-else>
            <ActionButton size="sm" @click="showRuleModal = false">Cancel</ActionButton>
            <ActionButton variant="primary" size="sm" @click="saveRule">OK</ActionButton>
          </template>
        </div>
      </div>
    </div>

    <!-- MODAL: Edit Message -->
    <div v-if="showEditMessageModal && selectedEvent" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <h4 class="text-sm font-bold">Edit Notification Message</h4>
        <div class="font-medium">{{ selectedEvent.title }}</div>
        <textarea v-model="messageDraft" rows="4" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong);" />
        <p class="text-[11px]" style="color: var(--puq-text-muted);">
          Placeholders:
          <span class="font-mono">&#123;&#123;title&#125;&#125;</span>,
          <span class="font-mono">&#123;&#123;message&#125;&#125;</span>,
          <span class="font-mono">&#123;&#123;hostname&#125;&#125;</span>,
          <span class="font-mono">&#123;&#123;category&#125;&#125;</span>
        </p>
        <div class="flex justify-between pt-2">
          <ActionButton size="sm" @click="messageDraft = selectedEvent.default_template">Reset to Default</ActionButton>
          <div class="flex gap-2">
            <ActionButton size="sm" @click="showEditMessageModal = false">Cancel</ActionButton>
            <ActionButton variant="primary" size="sm" @click="saveMessageDraft">OK</ActionButton>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Edit Variables -->
    <div v-if="showVariablesModal && draft" class="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 text-xs">
      <div class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between"><h4 class="text-sm font-bold">Notification Variables</h4><button type="button" class="cursor-pointer" @click="showVariablesModal = false"><X class="h-4 w-4" /></button></div>
        <div class="flex gap-2">
          <input v-model="newVarKey" type="text" placeholder="Variable name" class="w-1/2 rounded-lg border px-2.5 py-1" style="border-color: var(--puq-border-strong);" />
          <input v-model="newVarVal" type="text" placeholder="Value" class="w-1/2 rounded-lg border px-2.5 py-1" style="border-color: var(--puq-border-strong);" />
          <ActionButton variant="primary" size="sm" @click="addVariable">Add</ActionButton>
        </div>
        <div class="space-y-1.5 max-h-48 overflow-auto">
          <div v-for="(val, key) in draft.variables" :key="key" class="flex items-center justify-between rounded-lg border px-3 py-1.5" style="border-color: var(--puq-border);">
            <span class="font-mono">{{ key }} = {{ val }}</span>
            <button type="button" class="text-rose-600 cursor-pointer" @click="delete draft.variables[key]"><Trash2 class="h-3.5 w-3.5" /></button>
          </div>
        </div>
        <div class="flex justify-end"><ActionButton variant="primary" size="sm" @click="showVariablesModal = false">OK</ActionButton></div>
      </div>
    </div>
  </div>
</template>
