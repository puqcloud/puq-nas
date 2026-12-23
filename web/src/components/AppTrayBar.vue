<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  AppWindow,
  CheckCircle2,
  ChevronLeft,
  Clock,
  ExternalLink,
  Loader2,
  Pause,
  RefreshCw,
  X,
} from 'lucide-vue-next'
import { onServerEvent } from '../desktop/useEventStream'

export interface TrayBadge {
  preset?: 'ok' | 'syncing' | 'paused' | 'warning' | 'error' | 'none'
  icon_id?: string
  text?: string
  color?: string
}

export interface TrayMenuItem {
  id?: string
  type: 'status' | 'section' | 'divider' | 'action' | 'toggle' | 'submenu' | 'launch_window'
  icon?: string
  icon_id?: string
  label?: string
  tooltip?: string
  progress_pct?: number
  action_id?: string
  payload?: Record<string, unknown>
  checked?: boolean
  disabled?: boolean
  danger?: boolean
  confirm?: string
  window_id?: string
  route?: string
  items?: TrayMenuItem[]
}

export interface DesktopTrayItem {
  app_id: string
  title: string
  tooltip: string
  icon_url: string
  icon_id?: string
  animate?: 'none' | 'spin' | 'pulse'
  badge?: TrayBadge | null
  badge_icon_url?: string
  status_text?: string
  progress_pct?: number
  menu_mode: 'declarative' | 'popover_url'
  menu?: TrayMenuItem[]
  popover_src?: string
  popover_size?: { width?: number; height?: number }
  toast?: { id: string; message: string } | null
}

const emit = defineEmits<{
  (e: 'launch-app', payload: { appId: string; windowId?: string; route?: string; title?: string; iconUrl?: string }): void
}>()

const items = ref<DesktopTrayItem[]>([])
const activeAppId = ref<string | null>(null)
const openSubmenuId = ref<string | null>(null)
const busyActionKey = ref<string | null>(null)
const toasts = ref<Array<{ id: string; appId: string; title: string; message: string }>>([])
const seenToastIds = new Set<string>()
let pollTimer: number | null = null
let unsubTray: (() => void) | null = null
let unsubApps: (() => void) | null = null

const activeItem = computed(() => items.value.find((i) => i.app_id === activeAppId.value) || null)

async function fetchTray() {
  try {
    const res = await fetch('/api/v1/desktop/tray', { cache: 'no-store' })
    if (!res.ok) return
    const data = (await res.json()) as { items?: DesktopTrayItem[] }
    const next = data.items || []
    items.value = next

    if (activeAppId.value && !next.some((i) => i.app_id === activeAppId.value)) {
      activeAppId.value = null
      openSubmenuId.value = null
    }

    for (const item of next) {
      if (item.toast && item.toast.id && !seenToastIds.has(item.toast.id)) {
        seenToastIds.add(item.toast.id)
        const tid = item.toast.id
        toasts.value.push({
          id: tid,
          appId: item.app_id,
          title: item.title,
          message: item.toast.message,
        })
        window.setTimeout(() => {
          toasts.value = toasts.value.filter((t) => t.id !== tid)
        }, 5000)
      }
    }
  } catch {
    // Keep last known tray state on transient network failures.
  }
}

function togglePopover(appId: string) {
  if (activeAppId.value === appId) {
    activeAppId.value = null
    openSubmenuId.value = null
  } else {
    activeAppId.value = appId
    openSubmenuId.value = null
  }
}

function closePopover() {
  activeAppId.value = null
  openSubmenuId.value = null
}

async function invokeAction(item: DesktopTrayItem, entry: TrayMenuItem) {
  if (entry.disabled) return
  const actionId = entry.action_id || entry.id
  if (!actionId) return
  if (entry.confirm && !window.confirm(entry.confirm)) {
    return
  }

  const key = `${item.app_id}:${actionId}`
  busyActionKey.value = key
  try {
    const payload =
      entry.type === 'toggle'
        ? { ...(entry.payload || {}), checked: !entry.checked }
        : entry.payload || {}
    await fetch(`/api/v1/desktop/tray/${encodeURIComponent(item.app_id)}/action`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action_id: actionId, payload }),
    })
    await fetchTray()
  } finally {
    busyActionKey.value = null
  }
}

function handleMenuClick(item: DesktopTrayItem, entry: TrayMenuItem) {
  if (entry.disabled) return
  if (entry.type === 'launch_window') {
    emit('launch-app', {
      appId: item.app_id,
      windowId: entry.window_id || 'main',
      route: entry.route,
      title: item.title,
      iconUrl: item.icon_url,
    })
    closePopover()
    return
  }
  if (entry.type === 'action' || entry.type === 'toggle') {
    void invokeAction(item, entry)
    if (entry.type === 'action') {
      closePopover()
    }
  }
}

function handleSubmenuItemClick(item: DesktopTrayItem, sub: TrayMenuItem) {
  if (sub.disabled) return
  if (sub.action_id || sub.id) {
    void invokeAction(item, sub)
    closePopover()
  }
}

function onWindowClick() {
  closePopover()
}

onMounted(() => {
  void fetchTray()
  window.addEventListener('click', onWindowClick)
  unsubTray = onServerEvent('apps.tray.updated', () => {
    void fetchTray()
  })
  unsubApps = onServerEvent('apps.changed', () => {
    void fetchTray()
  })
  pollTimer = window.setInterval(() => {
    if (document.visibilityState === 'visible') {
      void fetchTray()
    }
  }, 10000)
})

onBeforeUnmount(() => {
  window.removeEventListener('click', onWindowClick)
  if (unsubTray) unsubTray()
  if (unsubApps) unsubApps()
  if (pollTimer !== null) window.clearInterval(pollTimer)
})
</script>

<template>
  <div v-if="items.length > 0" class="relative flex items-center gap-1 pr-1.5 mr-0.5 border-r border-white/15" @click.stop>
    <div v-for="item in items" :key="item.app_id" class="relative">
      <button
        type="button"
        :title="item.tooltip || item.title"
        class="relative flex h-8 w-8 items-center justify-center rounded-lg transition cursor-pointer"
        :class="activeAppId === item.app_id ? 'bg-[#0077e6] text-white' : 'text-slate-200 hover:bg-white/15'"
        @click.stop="togglePopover(item.app_id)"
      >
        <img
          :src="item.icon_url"
          :alt="item.title"
          class="h-4 w-4 object-contain"
          :class="item.animate === 'spin' ? 'animate-spin' : item.animate === 'pulse' ? 'animate-pulse' : ''"
        />

        <!-- Custom badge icon -->
        <img
          v-if="item.badge_icon_url"
          :src="item.badge_icon_url"
          alt=""
          class="absolute -right-0.5 -bottom-0.5 h-3 w-3 rounded-full bg-slate-900 p-0.5 object-contain"
        />
        <!-- Text/counter badge -->
        <span
          v-else-if="item.badge?.text"
          class="absolute -right-0.5 -top-0.5 min-w-[14px] rounded-full px-1 text-center text-[9px] font-bold leading-[14px] text-white shadow"
          :style="{ backgroundColor: item.badge.color || '#2563eb' }"
        >
          {{ item.badge.text }}
        </span>
        <!-- System preset badge -->
        <span
          v-else-if="item.badge?.preset && item.badge.preset !== 'none'"
          class="absolute right-0.5 bottom-0.5 flex h-3 w-3 items-center justify-center rounded-full bg-slate-900/90 shadow"
        >
          <CheckCircle2 v-if="item.badge.preset === 'ok'" class="h-2.5 w-2.5 text-emerald-400" />
          <Loader2 v-else-if="item.badge.preset === 'syncing'" class="h-2.5 w-2.5 animate-spin text-sky-400" />
          <Pause v-else-if="item.badge.preset === 'paused'" class="h-2.5 w-2.5 text-amber-400" />
          <AlertTriangle v-else-if="item.badge.preset === 'warning'" class="h-2.5 w-2.5 text-amber-400" />
          <span v-else-if="item.badge.preset === 'error'" class="h-2 w-2 rounded-full bg-rose-500" />
        </span>
      </button>

      <!-- Popover -->
      <div
        v-if="activeItem && activeItem.app_id === item.app_id"
        class="absolute right-0 mt-2 rounded-xl border shadow-2xl text-xs z-[80] overflow-visible"
        :style="{
          backgroundColor: 'var(--puq-bg-window)',
          borderColor: 'var(--puq-border-strong)',
          color: 'var(--puq-text)',
          width: item.menu_mode === 'popover_url' ? `${item.popover_size?.width || 320}px` : '272px',
        }"
        @click.stop
      >
        <!-- Custom sandboxed iframe popover -->
        <template v-if="item.menu_mode === 'popover_url' && item.popover_src">
          <div class="flex items-center justify-between border-b px-3 py-2" style="border-color: var(--puq-border);">
            <div class="flex items-center gap-2 font-semibold truncate">
              <img :src="item.icon_url" alt="" class="h-4 w-4 shrink-0 object-contain" />
              <span class="truncate">{{ item.title }}</span>
            </div>
            <button
              type="button"
              title="Open Application"
              class="rounded p-1 hover:bg-black/10 cursor-pointer"
              @click="emit('launch-app', { appId: item.app_id, windowId: 'main', title: item.title, iconUrl: item.icon_url }); closePopover()"
            >
              <ExternalLink class="h-3.5 w-3.5" />
            </button>
          </div>
          <iframe
            :src="item.popover_src"
            sandbox="allow-scripts allow-same-origin allow-forms"
            class="w-full border-0 rounded-b-xl bg-transparent"
            :style="{ height: `${item.popover_size?.height || 380}px` }"
          />
        </template>

        <!-- Declarative menu -->
        <div v-else class="p-1.5">
          <div class="flex items-center gap-2 px-2.5 py-1.5 border-b mb-1" style="border-color: var(--puq-border);">
            <img :src="item.icon_url" alt="" class="h-4 w-4 shrink-0 object-contain" />
            <div class="min-w-0 flex-1">
              <div class="font-semibold truncate">{{ item.title }}</div>
              <div v-if="item.status_text" class="text-[11px] truncate" style="color: var(--puq-text-muted);">
                {{ item.status_text }}
              </div>
            </div>
          </div>

          <template v-for="(entry, idx) in item.menu || []" :key="entry.id || `m-${idx}`">
            <div v-if="entry.type === 'divider'" class="my-1 border-t" style="border-color: var(--puq-border);" />

            <div
              v-else-if="entry.type === 'section'"
              class="px-2.5 py-1 text-[10px] font-semibold uppercase tracking-wider"
              style="color: var(--puq-text-muted);"
            >
              {{ entry.label }}
            </div>

            <div v-else-if="entry.type === 'status'" class="px-2.5 py-1.5 space-y-1">
              <div class="flex items-center gap-2 text-[11px]">
                <RefreshCw v-if="entry.icon === 'sync' || entry.icon_id === 'syncing'" class="h-3.5 w-3.5 animate-spin text-sky-500 shrink-0" />
                <CheckCircle2 v-else class="h-3.5 w-3.5 text-emerald-500 shrink-0" />
                <span class="truncate">{{ entry.label }}</span>
              </div>
              <div v-if="typeof entry.progress_pct === 'number'" class="h-1.5 w-full overflow-hidden rounded-full bg-black/10 dark:bg-white/10">
                <div
                  class="h-full rounded-full bg-[#0077e6] transition-all"
                  :style="{ width: `${Math.max(0, Math.min(100, entry.progress_pct))}%` }"
                />
              </div>
            </div>

            <div
              v-else-if="entry.type === 'submenu'"
              class="relative"
              @mouseenter="openSubmenuId = entry.id || `sub-${idx}`"
              @mouseleave="openSubmenuId = null"
            >
              <button
                type="button"
                class="w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer"
                @click="openSubmenuId = openSubmenuId === (entry.id || `sub-${idx}`) ? null : (entry.id || `sub-${idx}`)"
              >
                <span class="flex items-center gap-2 truncate">
                  <ChevronLeft class="h-3.5 w-3.5 shrink-0 opacity-70" />
                  <Clock v-if="entry.icon === 'clock'" class="h-3.5 w-3.5 shrink-0 opacity-70" />
                  <span class="truncate">{{ entry.label }}</span>
                </span>
              </button>

              <!-- Flyout submenu on the left -->
              <div
                v-if="openSubmenuId === (entry.id || `sub-${idx}`)"
                class="absolute right-full top-0 mr-1 w-60 rounded-xl border p-1.5 shadow-2xl z-[85]"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
              >
                <div
                  v-if="!entry.items || entry.items.length === 0"
                  class="px-2.5 py-2 text-[11px]"
                  style="color: var(--puq-text-muted);"
                >
                  No recent items
                </div>
                <button
                  v-for="(sub, sidx) in entry.items || []"
                  :key="sub.id || `sub-${sidx}`"
                  type="button"
                  :title="sub.tooltip || sub.label"
                  class="w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[11px] hover:bg-[#e8f3ff] hover:text-[#0077e6] transition cursor-pointer truncate"
                  @click="handleSubmenuItemClick(item, sub)"
                >
                  <span class="truncate">{{ sub.label }}</span>
                </button>
              </div>
            </div>

            <button
              v-else-if="entry.type === 'toggle'"
              type="button"
              :disabled="entry.disabled"
              class="w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left hover:bg-[#e8f3ff] hover:text-[#0077e6] disabled:opacity-50 transition cursor-pointer"
              @click="handleMenuClick(item, entry)"
            >
              <span class="truncate">{{ entry.label }}</span>
              <span
                class="inline-flex h-4 w-7 items-center rounded-full p-0.5 transition"
                :class="entry.checked ? 'bg-[#0077e6] justify-end' : 'bg-slate-400/50 justify-start'"
              >
                <span class="h-3 w-3 rounded-full bg-white shadow" />
              </span>
            </button>

            <button
              v-else
              type="button"
              :disabled="entry.disabled"
              class="w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left transition cursor-pointer disabled:opacity-50"
              :class="
                entry.danger
                  ? 'text-rose-500 hover:bg-rose-500/10'
                  : 'hover:bg-[#e8f3ff] hover:text-[#0077e6]'
              "
              @click="handleMenuClick(item, entry)"
            >
              <AppWindow v-if="entry.type === 'launch_window'" class="h-3.5 w-3.5 shrink-0 opacity-75" />
              <Pause v-else-if="entry.icon === 'pause'" class="h-3.5 w-3.5 shrink-0 opacity-75" />
              <RefreshCw v-else-if="entry.icon === 'sync'" class="h-3.5 w-3.5 shrink-0 opacity-75" />
              <span class="truncate">{{ entry.label }}</span>
            </button>
          </template>
        </div>
      </div>
    </div>

    <!-- Deduplicated Desktop Toasts -->
    <div v-if="toasts.length > 0" class="fixed right-4 top-12 z-[95] flex flex-col gap-2 w-72">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="flex items-start gap-2.5 rounded-xl border px-3 py-2.5 shadow-xl text-xs"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <CheckCircle2 class="h-4 w-4 shrink-0 text-emerald-500 mt-0.5" />
        <div class="min-w-0 flex-1">
          <div class="font-semibold truncate">{{ t.title }}</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">{{ t.message }}</div>
        </div>
        <button
          type="button"
          class="rounded p-0.5 hover:bg-black/10 cursor-pointer"
          @click="toasts = toasts.filter((x) => x.id !== t.id)"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>
  </div>
</template>
