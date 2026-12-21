<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { Check, CheckCircle2, ChevronDown, Clock, Globe, RefreshCw, Search, Server } from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type { RegionalOptions, RegionalStatus } from '../desktop/types'

type RegionalTab = 'time' | 'language' | 'ntp'

interface TimezoneOption {
  value: string
  label: string
  offsetMinutes: number
  searchText: string
}

const NTP_PRESETS = ['time.google.com', 'pool.ntp.org', 'time.cloudflare.com', 'time.nist.gov']

const FALLBACK_ZONES = [
  'UTC',
  'Pacific/Midway',
  'Pacific/Honolulu',
  'America/Anchorage',
  'America/Los_Angeles',
  'America/Denver',
  'America/Chicago',
  'America/New_York',
  'America/Sao_Paulo',
  'Atlantic/Azores',
  'Europe/London',
  'Europe/Berlin',
  'Europe/Warsaw',
  'Europe/Kyiv',
  'Europe/Istanbul',
  'Africa/Cairo',
  'Asia/Dubai',
  'Asia/Almaty',
  'Asia/Kolkata',
  'Asia/Bangkok',
  'Asia/Singapore',
  'Asia/Tokyo',
  'Australia/Sydney',
  'Pacific/Auckland',
]

function computeTimezoneOffset(tz: string, refDate: Date): { offsetStr: string; offsetMinutes: number } {
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: tz,
      timeZoneName: 'shortOffset',
    }).formatToParts(refDate)
    const raw = parts.find((p) => p.type === 'timeZoneName')?.value || 'GMT'
    if (raw === 'GMT' || raw === 'UTC') {
      return { offsetStr: 'GMT+00:00', offsetMinutes: 0 }
    }
    const match = /^GMT([+-])(\d{1,2})(?::?(\d{2}))?$/.exec(raw)
    if (match) {
      const sign = match[1] === '-' ? -1 : 1
      const hrs = Number(match[2])
      const mins = Number(match[3] || '0')
      const total = sign * (hrs * 60 + mins)
      const labelSign = sign < 0 ? '-' : '+'
      return {
        offsetStr: `GMT${labelSign}${String(hrs).padStart(2, '0')}:${String(mins).padStart(2, '0')}`,
        offsetMinutes: total,
      }
    }
  } catch {
    // Ignore unsupported zone offset lookup.
  }
  return { offsetStr: 'GMT+00:00', offsetMinutes: 0 }
}

function buildAllTimezones(): TimezoneOption[] {
  const intlAny = Intl as unknown as { supportedValuesOf?: (key: string) => string[] }
  let rawZones: string[] = []
  try {
    rawZones = typeof intlAny.supportedValuesOf === 'function' ? intlAny.supportedValuesOf('timeZone') : []
  } catch {
    rawZones = []
  }
  const zoneSet = new Set<string>(rawZones.length > 0 ? rawZones : FALLBACK_ZONES)
  zoneSet.add('UTC')

  const now = new Date()
  const list: TimezoneOption[] = []
  for (const tz of zoneSet) {
    const { offsetStr, offsetMinutes } = computeTimezoneOffset(tz, now)
    const readable = tz === 'UTC' ? 'Coordinated Universal Time (UTC)' : tz.replace(/_/g, ' ').replace(/\//g, ' / ')
    const label = `(${offsetStr}) ${readable}`
    list.push({
      value: tz,
      label,
      offsetMinutes,
      searchText: `${tz} ${readable} ${offsetStr}`.toLowerCase(),
    })
  }
  list.sort((a, b) => {
    if (a.offsetMinutes !== b.offsetMinutes) return a.offsetMinutes - b.offsetMinutes
    if (a.value === 'UTC') return -1
    if (b.value === 'UTC') return 1
    return a.label.localeCompare(b.label)
  })
  return list
}

const ALL_TIMEZONES = buildAllTimezones()

const DISPLAY_LANGUAGES = [
  { value: 'browser', label: 'Browser default (English)' },
  { value: 'en', label: 'English' },
]

const NOTIFICATION_LANGUAGES = [
  { value: 'en', label: 'English' },
]

const CODEPAGES = ['English', 'UTF-8', 'Cyrillic (Windows-1251)', 'Central European (Windows-1250)', 'Japanese (Shift-JIS)']

const HOURS = Array.from({ length: 24 }, (_, i) => i)
const MIN_SECS = Array.from({ length: 60 }, (_, i) => i)

const activeTab = ref<RegionalTab>('time')
const loading = ref(true)
const saving = ref(false)
const syncing = ref(false)
const err = ref<string | null>(null)
const notice = ref<string | null>(null)
const status = ref<RegionalStatus | null>(null)
const customNtpServer = ref(false)

const tzDropdownOpen = ref(false)
const tzSearchQuery = ref('')
const tzPickerRef = ref<HTMLElement | null>(null)
const tzSearchInputRef = ref<HTMLInputElement | null>(null)

// Plain non-reactive timestamp + direct DOM text update prevents 1-second Vue re-renders
// from resetting open native <select> hover/scroll positions.
let serverNowMs = Date.now()
const clockEl = ref<HTMLSpanElement | null>(null)

const form = reactive<RegionalOptions & { manual_date: string; manual_hour: number; manual_minute: number; manual_second: number }>({
  date_format: 'MM/dd/YYYY',
  time_format: '24h',
  timezone: 'UTC',
  time_mode: 'ntp',
  ntp_server: 'time.google.com',
  display_language: 'browser',
  notification_language: 'en',
  codepage: 'English',
  ntp_service_enabled: false,
  manual_date: '',
  manual_hour: 0,
  manual_minute: 0,
  manual_second: 0,
})

let tickTimer: number | undefined

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

function formatClockDisplay(ms: number): string {
  const d = new Date(ms)
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: form.timezone || 'UTC',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: form.time_format === '12h',
    }).formatToParts(d)
    const get = (t: string) => parts.find((p) => p.type === t)?.value || '00'
    const dateStr =
      form.date_format === 'DD/MM/YYYY'
        ? `${get('day')}/${get('month')}/${get('year')}`
        : form.date_format === 'YYYY-MM-DD'
          ? `${get('year')}-${get('month')}-${get('day')}`
          : `${get('month')}/${get('day')}/${get('year')}`
    const dayPeriod = form.time_format === '12h' ? ` ${get('dayPeriod')}` : ''
    return `${dateStr} ${get('hour')}:${get('minute')}:${get('second')}${dayPeriod}`
  } catch {
    return status.value?.current_time_formatted || d.toISOString()
  }
}

function refreshClockDOM() {
  if (clockEl.value) {
    clockEl.value.textContent = formatClockDisplay(serverNowMs)
  }
}

const selectedTimezoneLabel = computed(() => {
  const found = ALL_TIMEZONES.find((z) => z.value === form.timezone)
  return found ? found.label : form.timezone || 'UTC'
})

const filteredTimezones = computed(() => {
  const q = tzSearchQuery.value.trim().toLowerCase()
  if (!q) return ALL_TIMEZONES
  return ALL_TIMEZONES.filter((z) => z.searchText.includes(q))
})

function toggleTimezoneDropdown() {
  tzDropdownOpen.value = !tzDropdownOpen.value
  if (tzDropdownOpen.value) {
    tzSearchQuery.value = ''
    void nextTick(() => {
      tzSearchInputRef.value?.focus()
    })
  }
}

function selectTimezone(tz: string) {
  form.timezone = tz
  tzDropdownOpen.value = false
}

function onDocumentMouseDown(ev: MouseEvent) {
  if (!tzDropdownOpen.value) return
  if (tzPickerRef.value && !tzPickerRef.value.contains(ev.target as Node)) {
    tzDropdownOpen.value = false
  }
}

function applyStatusPayload(st: RegionalStatus) {
  status.value = st
  form.date_format = st.options.date_format || 'MM/dd/YYYY'
  form.time_format = st.options.time_format || '24h'
  form.timezone = st.options.timezone || 'UTC'
  form.time_mode = st.options.time_mode || 'ntp'
  form.ntp_server = st.options.ntp_server || 'time.google.com'
  customNtpServer.value = !NTP_PRESETS.includes(form.ntp_server)
  form.display_language = st.options.display_language === 'en' ? 'en' : 'browser'
  form.notification_language = 'en'
  form.codepage = st.options.codepage || 'English'
  form.ntp_service_enabled = Boolean(st.options.ntp_service_enabled)
  form.manual_date = st.current_date_input
  form.manual_hour = st.current_hour
  form.manual_minute = st.current_minute
  form.manual_second = st.current_second

  const parsedMs = Date.parse(st.current_time_iso)
  if (!Number.isNaN(parsedMs)) {
    serverNowMs = parsedMs
  }
  void nextTick(refreshClockDOM)
}

const ntpPresetValue = computed({
  get: () => (customNtpServer.value ? '__custom__' : form.ntp_server),
  set: (v: string) => {
    if (v === '__custom__') {
      customNtpServer.value = true
    } else {
      customNtpServer.value = false
      form.ntp_server = v
    }
  },
})

async function loadRegional() {
  loading.value = true
  err.value = null
  try {
    const res = await fetch('/api/v1/system/regional', { cache: 'no-store' })
    const payload = (await res.json()) as RegionalStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    applyStatusPayload(payload)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load regional options'
  } finally {
    loading.value = false
  }
}

function resetForm() {
  err.value = null
  notice.value = null
  tzDropdownOpen.value = false
  if (status.value) applyStatusPayload(status.value)
}

async function applySettings() {
  saving.value = true
  err.value = null
  notice.value = null
  try {
    const body: Record<string, unknown> = {
      date_format: form.date_format,
      time_format: form.time_format,
      timezone: form.timezone,
      time_mode: form.time_mode,
      ntp_server: form.ntp_server.trim() || 'time.google.com',
      display_language: form.display_language,
      notification_language: form.notification_language,
      codepage: form.codepage,
      ntp_service_enabled: form.ntp_service_enabled,
    }
    if (form.time_mode === 'manual') {
      body.manual_date = form.manual_date
      body.manual_time = `${pad2(form.manual_hour)}:${pad2(form.manual_minute)}:${pad2(form.manual_second)}`
    }

    const res = await fetch('/api/v1/system/regional', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const payload = (await res.json()) as RegionalStatus & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    applyStatusPayload(payload)
    notice.value = 'Regional options applied.'
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to apply regional options'
  } finally {
    saving.value = false
  }
}

async function updateNtpNow() {
  syncing.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/system/regional/sync-now', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ntp_server: form.ntp_server.trim() || 'time.google.com' }),
    })
    const payload = (await res.json()) as Partial<RegionalStatus> & { error?: string; state?: RegionalStatus }
    if (payload.state) {
      applyStatusPayload(payload.state)
    } else if (res.ok && payload.options) {
      applyStatusPayload(payload as RegionalStatus)
    }
    if (!res.ok) throw new Error(payload.error || `NTP sync failed (HTTP ${res.status})`)
    notice.value = `Synchronized time with ${form.ntp_server} (offset ${status.value?.ntp_offset_ms ?? 0} ms).`
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'NTP synchronization failed'
  } finally {
    syncing.value = false
  }
}

watch(
  [() => form.timezone, () => form.date_format, () => form.time_format, activeTab],
  () => {
    void nextTick(refreshClockDOM)
  },
)

onMounted(() => {
  document.addEventListener('mousedown', onDocumentMouseDown)
  void loadRegional()
  void nextTick(refreshClockDOM)
  tickTimer = window.setInterval(() => {
    serverNowMs += 1000
    refreshClockDOM()
  }, 1000)
})

onBeforeUnmount(() => {
  document.removeEventListener('mousedown', onDocumentMouseDown)
  if (tickTimer) window.clearInterval(tickTimer)
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col justify-between gap-5 text-xs">
    <WindowLoaderOverlay
      :loading="(loading && !status) || saving || syncing"
      :label="syncing ? 'Synchronizing NTP clock...' : saving ? 'Applying Regional Options...' : 'Loading Regional Options...'"
    />

    <div class="space-y-4">
      <!-- Top Tabs -->
      <div class="flex items-center justify-between border-b border-slate-800">
        <div class="flex items-center gap-5">
          <button
            type="button"
            class="flex items-center gap-1.5 border-b-2 pb-2.5 text-xs font-medium transition cursor-pointer"
            :class="activeTab === 'time' ? 'border-[#0077e6] text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="activeTab = 'time'"
          >
            <Clock class="h-3.5 w-3.5" />
            Time
          </button>
          <button
            type="button"
            class="flex items-center gap-1.5 border-b-2 pb-2.5 text-xs font-medium transition cursor-pointer"
            :class="activeTab === 'language' ? 'border-[#0077e6] text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="activeTab = 'language'"
          >
            <Globe class="h-3.5 w-3.5" />
            Language
          </button>
          <button
            type="button"
            class="flex items-center gap-1.5 border-b-2 pb-2.5 text-xs font-medium transition cursor-pointer"
            :class="activeTab === 'ntp' ? 'border-[#0077e6] text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="activeTab = 'ntp'"
          >
            <Server class="h-3.5 w-3.5" />
            NTP Service
          </button>
        </div>

        <ActionButton size="xs" :loading="loading" @click="loadRegional">
          <RefreshCw class="h-3.5 w-3.5" />
          Refresh
        </ActionButton>
      </div>

      <InlineErrorAlert :message="err" />
      <div v-if="notice" class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-3 text-xs text-emerald-200 flex items-center gap-2">
        <CheckCircle2 class="h-4 w-4 shrink-0 text-emerald-400" />
        <span>{{ notice }}</span>
      </div>

      <!-- TAB 1: TIME -->
      <div v-if="activeTab === 'time'" class="space-y-5">
        <!-- Date & Time -->
        <div class="space-y-3 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="text-xs font-semibold text-sky-400">Date &amp; Time</div>
          <div class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-y-2.5 gap-x-4">
            <span class="text-slate-300">Current Time:</span>
            <span ref="clockEl" class="font-mono font-medium text-slate-100" />

            <label for="puq-reg-datefmt" class="text-slate-300">Date format:</label>
            <select
              id="puq-reg-datefmt"
              v-model="form.date_format"
              class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100"
            >
              <option value="MM/dd/YYYY">MM/dd/YYYY</option>
              <option value="DD/MM/YYYY">DD/MM/YYYY</option>
              <option value="YYYY-MM-DD">YYYY-MM-DD</option>
            </select>

            <label for="puq-reg-timefmt" class="text-slate-300">Time format:</label>
            <select
              id="puq-reg-timefmt"
              v-model="form.time_format"
              class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100"
            >
              <option value="24h">24-hour time</option>
              <option value="12h">12-hour time</option>
            </select>
          </div>
        </div>

        <!-- Time Zone (Searchable All IANA Regions) -->
        <div class="space-y-3 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="flex items-center justify-between gap-2">
            <div class="text-xs font-semibold text-sky-400">Time Zone</div>
            <span class="text-[11px] text-slate-400">{{ ALL_TIMEZONES.length }} regions</span>
          </div>
          <div class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-x-4">
            <label for="puq-reg-tz-btn" class="text-slate-300">Time zone:</label>
            <div ref="tzPickerRef" class="relative w-full max-w-sm">
              <button
                id="puq-reg-tz-btn"
                type="button"
                class="flex w-full items-center justify-between gap-2 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-left text-slate-100 hover:border-slate-600 cursor-pointer"
                @click="toggleTimezoneDropdown"
              >
                <span class="truncate">{{ selectedTimezoneLabel }}</span>
                <ChevronDown class="h-3.5 w-3.5 shrink-0 text-slate-400 transition-transform" :class="tzDropdownOpen ? 'rotate-180' : ''" />
              </button>

              <div
                v-if="tzDropdownOpen"
                class="absolute left-0 right-0 top-full z-40 mt-1 rounded-xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden"
                @keydown.esc="tzDropdownOpen = false"
              >
                <div class="border-b border-slate-800 p-2">
                  <div class="relative">
                    <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400" />
                    <input
                      ref="tzSearchInputRef"
                      v-model="tzSearchQuery"
                      type="text"
                      placeholder="Search city, country, or GMT offset..."
                      class="w-full rounded-lg border border-slate-700 bg-slate-950 py-1 pr-2.5 pl-8 text-xs text-slate-100 placeholder-slate-500 outline-none focus:border-sky-500"
                    />
                  </div>
                </div>
                <div class="max-h-60 overflow-y-auto p-1">
                  <button
                    v-for="tz in filteredTimezones"
                    :key="tz.value"
                    type="button"
                    class="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs transition cursor-pointer"
                    :class="form.timezone === tz.value ? 'bg-sky-500/20 text-sky-300 font-medium' : 'text-slate-200 hover:bg-slate-800'"
                    @click="selectTimezone(tz.value)"
                  >
                    <span class="truncate">{{ tz.label }}</span>
                    <Check v-if="form.timezone === tz.value" class="h-3.5 w-3.5 shrink-0 text-sky-400" />
                  </button>
                  <div v-if="filteredTimezones.length === 0" class="px-3 py-3 text-center text-slate-400">
                    No matching timezone found.
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- Time Setting -->
        <div class="space-y-4 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="text-xs font-semibold text-sky-400">Time Setting</div>

          <!-- Manually -->
          <div class="space-y-2.5">
            <label class="flex items-center gap-2 cursor-pointer text-slate-100 font-medium">
              <input v-model="form.time_mode" type="radio" value="manual" class="accent-[#0077e6]" />
              <span>Manually</span>
            </label>
            <div
              class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-y-2.5 gap-x-4 pl-6"
              :class="form.time_mode !== 'manual' ? 'opacity-50 pointer-events-none' : ''"
            >
              <label for="puq-reg-mdate" class="text-slate-300">Date:</label>
              <input
                id="puq-reg-mdate"
                v-model="form.manual_date"
                type="date"
                :disabled="form.time_mode !== 'manual'"
                class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono text-slate-100"
              />

              <span class="text-slate-300">Time:</span>
              <div class="flex items-center gap-2 max-w-sm">
                <select v-model.number="form.manual_hour" :disabled="form.time_mode !== 'manual'" class="flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono text-slate-100">
                  <option v-for="h in HOURS" :key="h" :value="h">{{ pad2(h) }}</option>
                </select>
                <span class="text-slate-400">:</span>
                <select v-model.number="form.manual_minute" :disabled="form.time_mode !== 'manual'" class="flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono text-slate-100">
                  <option v-for="m in MIN_SECS" :key="m" :value="m">{{ pad2(m) }}</option>
                </select>
                <span class="text-slate-400">:</span>
                <select v-model.number="form.manual_second" :disabled="form.time_mode !== 'manual'" class="flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 font-mono text-slate-100">
                  <option v-for="s in MIN_SECS" :key="s" :value="s">{{ pad2(s) }}</option>
                </select>
              </div>
            </div>
          </div>

          <!-- Synchronize with NTP server -->
          <div class="space-y-2.5 pt-1">
            <label class="flex items-center gap-2 cursor-pointer text-slate-100 font-medium">
              <input v-model="form.time_mode" type="radio" value="ntp" class="accent-[#0077e6]" />
              <span>Synchronize with NTP server</span>
            </label>
            <div
              class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-y-2.5 gap-x-4 pl-6"
              :class="form.time_mode !== 'ntp' ? 'opacity-50 pointer-events-none' : ''"
            >
              <label for="puq-reg-ntp" class="text-slate-300">Server address:</label>
              <div class="space-y-2 max-w-sm">
                <select
                  id="puq-reg-ntp"
                  v-model="ntpPresetValue"
                  :disabled="form.time_mode !== 'ntp'"
                  class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100"
                >
                  <option v-for="srv in NTP_PRESETS" :key="srv" :value="srv">{{ srv }}</option>
                  <option value="__custom__">Custom NTP Server...</option>
                </select>
                <input
                  v-if="customNtpServer"
                  v-model="form.ntp_server"
                  type="text"
                  placeholder="ntp.example.com"
                  :disabled="form.time_mode !== 'ntp'"
                  class="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100"
                />
              </div>

              <span class="text-slate-300">Status:</span>
              <div class="flex flex-wrap items-center gap-2">
                <span
                  class="font-semibold"
                  :class="
                    status?.ntp_status === 'error'
                      ? 'text-rose-400'
                      : status?.ntp_status === 'disabled'
                        ? 'text-slate-400'
                        : 'text-emerald-400'
                  "
                >
                  {{ status?.ntp_status === 'error' ? 'Error' : status?.ntp_status === 'disabled' ? 'Disabled' : 'Normal' }}
                </span>
                <span v-if="status?.ntp_last_sync_at" class="text-[11px] text-slate-400 font-mono">
                  (offset {{ status.ntp_offset_ms ?? 0 }} ms)
                </span>
                <span v-if="status?.ntp_last_error" class="text-[11px] text-rose-400">
                  {{ status.ntp_last_error }}
                </span>
              </div>

              <span />
              <div>
                <ActionButton
                  size="xs"
                  :loading="syncing"
                  :disabled="form.time_mode !== 'ntp' || !form.ntp_server.trim()"
                  @click="updateNtpNow"
                >
                  Update Now
                </ActionButton>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- TAB 2: LANGUAGE (English only; multilingual i18n planned in TASK-041) -->
      <div v-else-if="activeTab === 'language'" class="space-y-4">
        <div class="space-y-3 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="text-xs font-semibold text-sky-400">Display Language</div>
          <p class="text-slate-400">English is currently the only supported UI display language. Multilingual translation packs are scheduled for a future release.</p>
          <div class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-x-4">
            <label for="puq-reg-lang" class="text-slate-300">Display language:</label>
            <select id="puq-reg-lang" v-model="form.display_language" class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
              <option v-for="l in DISPLAY_LANGUAGES" :key="l.value" :value="l.value">{{ l.label }}</option>
            </select>
          </div>
        </div>

        <div class="space-y-3 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="text-xs font-semibold text-sky-400">Notification Language</div>
          <p class="text-slate-400">Select the language for email, webhook, and system alert notifications.</p>
          <div class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-x-4">
            <label for="puq-reg-nlang" class="text-slate-300">Notification language:</label>
            <select id="puq-reg-nlang" v-model="form.notification_language" class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
              <option v-for="l in NOTIFICATION_LANGUAGES" :key="l.value" :value="l.value">{{ l.label }}</option>
            </select>
          </div>
        </div>

        <div class="space-y-3 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
          <div class="text-xs font-semibold text-sky-400">Codepage</div>
          <p class="text-slate-400">Select the codepage for non-Unicode filename conversion.</p>
          <div class="grid max-w-2xl grid-cols-[150px_1fr] items-center gap-x-4">
            <label for="puq-reg-codepage" class="text-slate-300">Codepage:</label>
            <select id="puq-reg-codepage" v-model="form.codepage" class="w-full max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-slate-100">
              <option v-for="cp in CODEPAGES" :key="cp" :value="cp">{{ cp }}</option>
            </select>
          </div>
        </div>
      </div>

      <!-- TAB 3: NTP SERVICE -->
      <div v-else class="space-y-4 rounded-xl border border-slate-800 bg-slate-950/60 p-4">
        <p class="text-slate-300">NTP service allows other network devices to synchronize time with this PUQ-NAS.</p>

        <div class="flex items-center gap-3">
          <label class="flex items-center gap-2 cursor-pointer text-slate-100 font-medium">
            <input v-model="form.ntp_service_enabled" type="checkbox" class="rounded accent-[#0077e6]" />
            <span>Enable NTP service</span>
          </label>
          <span
            class="rounded-full px-2 py-0.5 text-[10px] font-medium border"
            :class="status?.ntp_service_running ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300' : 'border-slate-700 bg-slate-900 text-slate-400'"
          >
            {{ status?.ntp_service_running ? 'UDP :123 Listening' : 'Stopped' }}
          </span>
        </div>

        <p class="text-slate-400 leading-relaxed">
          <span class="font-semibold text-sky-400">Note:</span>
          NTP service must be enabled for accurate audit logging, snapshot replication schedules, and PUQ-HA high-availability cluster coordination.
        </p>
      </div>
    </div>

    <!-- Footer Reset / Apply -->
    <div class="flex justify-end gap-2.5 border-t border-slate-800 pt-3">
      <ActionButton :disabled="saving" @click="resetForm">Reset</ActionButton>
      <ActionButton variant="primary" :loading="saving" @click="applySettings">Apply</ActionButton>
    </div>
  </div>
</template>
