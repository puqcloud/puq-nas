<script setup lang="ts">
import { computed, ref } from 'vue'
import { AlertCircle, AlertTriangle, Bell, ChevronDown, ChevronUp, Info, Settings, X } from 'lucide-vue-next'
import type { AppId, NotificationItem } from '../desktop/types'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'

const props = defineProps<{
  open: boolean
  items: NotificationItem[]
  onClearAll: () => Promise<void>
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'refresh'): void
  (e: 'show-all'): void
  (e: 'navigate', appId: AppId, section?: string): void
}>()

const expandedGroups = ref<Record<string, boolean>>({})
const showConfirmClear = ref(false)
const detailItem = ref<NotificationItem | null>(null)
const clearing = ref(false)
const errMsg = ref<string | null>(null)

interface NotificationGroup {
  key: string
  category: string
  severity: 'info' | 'warning' | 'error'
  latest: NotificationItem
  items: NotificationItem[]
  unreadCount: number
}

const groups = computed<NotificationGroup[]>(() => {
  const map = new Map<string, NotificationGroup>()
  for (const item of props.items) {
    const k = `${item.category}::${item.group_key}`
    const existing = map.get(k)
    if (!existing) {
      map.set(k, {
        key: k,
        category: item.category,
        severity: item.severity,
        latest: item,
        items: [item],
        unreadCount: item.read ? 0 : 1,
      })
    } else {
      existing.items.push(item)
      if (!item.read) existing.unreadCount += 1
      if (item.severity === 'error') existing.severity = 'error'
      else if (item.severity === 'warning' && existing.severity === 'info') existing.severity = 'warning'
    }
  }
  return Array.from(map.values())
})

function toggleGroup(key: string) {
  expandedGroups.value[key] = !expandedGroups.value[key]
}

function formatTime(iso: string): string {
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) return iso
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000))
  if (diffSec < 60) return 'Just now'
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`
  return new Date(ts).toLocaleString()
}

async function confirmClear() {
  if (clearing.value) return
  errMsg.value = null
  clearing.value = true
  try {
    await props.onClearAll()
    showConfirmClear.value = false
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to clear notifications'
  } finally {
    clearing.value = false
  }
}

function openAction(item: NotificationItem) {
  if (!item.action_app) return
  emit('navigate', item.action_app, item.action_section || undefined)
  emit('close')
}
</script>

<template>
  <!-- Full-height Right Notifications Slide-over -->
  <aside
    v-if="open"
    class="fixed top-11 right-0 bottom-0 z-[75] w-96 max-w-[96vw] flex flex-col border-l shadow-2xl"
    style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    @click.stop
  >
    <div
      class="flex items-center justify-between border-b px-4 py-3 shrink-0"
      style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
    >
      <div class="flex items-center gap-2">
        <Bell class="h-4 w-4 text-[#0077e6]" />
        <span class="text-sm font-semibold">Notifications</span>
        <span class="text-xs font-mono" style="color: var(--puq-text-muted);">({{ items.length }})</span>
      </div>
      <div class="flex items-center gap-1">
        <button
          type="button"
          title="Notification Settings"
          class="rounded-lg p-1 hover:bg-black/5 cursor-pointer"
          style="color: var(--puq-text-muted);"
          @click="emit('navigate', 'control-panel', 'notification'); emit('close')"
        >
          <Settings class="h-4 w-4" />
        </button>
        <button
          type="button"
          class="rounded-lg p-1 hover:bg-black/5 cursor-pointer"
          style="color: var(--puq-text-muted);"
          @click="emit('close')"
        >
          <X class="h-4 w-4" />
        </button>
      </div>
    </div>

    <div class="flex-1 overflow-y-auto p-3 space-y-2.5">
      <div v-if="groups.length === 0" class="py-12 text-center text-xs" style="color: var(--puq-text-muted);">
        No system notifications.
      </div>

      <div
        v-for="grp in groups"
        :key="grp.key"
        class="rounded-xl border overflow-hidden transition-colors"
        :style="{
          backgroundColor: grp.unreadCount > 0 ? 'var(--puq-accent-soft)' : 'var(--puq-bg-muted)',
          borderColor: 'var(--puq-border)',
        }"
      >
        <!-- Group Header / Latest Item -->
        <div
          class="flex items-start gap-2.5 p-3 text-xs"
          :class="grp.items.length > 1 ? 'cursor-pointer' : ''"
          @click="grp.items.length > 1 && toggleGroup(grp.key)"
        >
          <AlertTriangle v-if="grp.severity === 'error'" class="h-4 w-4 text-rose-600 shrink-0 mt-0.5" />
          <AlertCircle v-else-if="grp.severity === 'warning'" class="h-4 w-4 text-amber-500 shrink-0 mt-0.5" />
          <Info v-else class="h-4 w-4 text-[#0077e6] shrink-0 mt-0.5" />

          <div class="flex-1 min-w-0 space-y-1">
            <div class="flex items-center justify-between gap-2">
              <span class="font-semibold truncate">
                {{ grp.category }}
                <span v-if="grp.items.length > 1" style="color: var(--puq-text-muted);">({{ grp.items.length }})</span>
              </span>
              <span class="text-[10px] shrink-0" style="color: var(--puq-text-muted);">
                {{ formatTime(grp.latest.created_at) }}
              </span>
            </div>

            <div class="font-medium">{{ grp.latest.title }}</div>
            <div class="text-[11px] leading-snug" style="color: var(--puq-text-muted);">
              {{ grp.latest.message }}
            </div>

            <div v-if="grp.items.length === 1" class="flex items-center gap-3 pt-0.5 text-[11px]">
              <button
                type="button"
                class="text-[#0077e6] hover:underline cursor-pointer"
                @click.stop="detailItem = grp.latest"
              >
                Details
              </button>
              <button
                v-if="grp.latest.action_app"
                type="button"
                class="text-[#0077e6] hover:underline cursor-pointer"
                @click.stop="openAction(grp.latest)"
              >
                Open App
              </button>
            </div>
          </div>

          <button
            v-if="grp.items.length > 1"
            type="button"
            class="rounded p-0.5 shrink-0 cursor-pointer"
            style="color: var(--puq-text-muted);"
          >
            <ChevronUp v-if="expandedGroups[grp.key]" class="h-4 w-4" />
            <ChevronDown v-else class="h-4 w-4" />
          </button>
        </div>

        <!-- Expanded History List inside Accordion -->
        <div
          v-if="grp.items.length > 1 && expandedGroups[grp.key]"
          class="border-t divide-y px-3 py-1.5 space-y-1.5 text-[11px]"
          style="background-color: var(--puq-bg-window); border-color: var(--puq-border);"
        >
          <div v-for="entry in grp.items" :key="entry.id" class="pt-1.5 first:pt-0 space-y-0.5">
            <div class="flex items-center justify-between gap-2">
              <span class="font-medium">{{ entry.title }}</span>
              <span class="text-[10px]" style="color: var(--puq-text-muted);">{{ formatTime(entry.created_at) }}</span>
            </div>
            <div style="color: var(--puq-text-muted);">{{ entry.message }}</div>
            <button
              type="button"
              class="text-[#0077e6] hover:underline cursor-pointer"
              @click.stop="detailItem = entry"
            >
              Details
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- Footer Buttons: Clear All / Show All -->
    <div
      class="flex items-center justify-end gap-2.5 border-t px-4 py-3 shrink-0"
      style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
    >
      <button
        type="button"
        :disabled="items.length === 0"
        class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 disabled:opacity-40 cursor-pointer"
        style="border-color: var(--puq-border-strong);"
        @click="showConfirmClear = true; errMsg = null"
      >
        Clear All
      </button>
      <button
        type="button"
        class="rounded-full bg-[#0077e6] px-4 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
        @click="emit('show-all')"
      >
        Show All
      </button>
    </div>

    <!-- Confirmation Modal: Clear All Notifications -->
    <div
      v-if="showConfirmClear"
      class="fixed inset-0 z-[90] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4"
      @click.self="!clearing && (showConfirmClear = false)"
    >
      <div
        class="relative w-full max-w-sm rounded-2xl border p-6 shadow-2xl space-y-4"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <WindowLoaderOverlay :loading="clearing" label="Clearing..." />
        <p class="text-xs leading-relaxed">
          All desktop notifications will be cleared for administrators. Are you sure you want to continue?
        </p>
        <InlineErrorAlert :message="errMsg" />
        <div class="flex justify-end gap-2.5">
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="showConfirmClear = false"
          >
            Cancel
          </button>
          <button
            type="button"
            class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer"
            @click="confirmClear"
          >
            Clear All
          </button>
        </div>
      </div>
    </div>

    <!-- Notification Details Modal -->
    <div
      v-if="detailItem"
      class="fixed inset-0 z-[90] flex items-center justify-center bg-slate-950/45 backdrop-blur-[1px] p-4"
      @click.self="detailItem = null"
    >
      <div
        class="w-full max-w-md rounded-2xl border p-5 shadow-2xl space-y-3"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
      >
        <div class="flex items-center justify-between border-b pb-2.5" style="border-color: var(--puq-border);">
          <h3 class="text-sm font-semibold">{{ detailItem.title }}</h3>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" @click="detailItem = null">
            <X class="h-4 w-4" />
          </button>
        </div>
        <div class="text-xs space-y-1.5">
          <div><span style="color: var(--puq-text-muted);">Category:</span> {{ detailItem.category }}</div>
          <div><span style="color: var(--puq-text-muted);">Time:</span> {{ formatTime(detailItem.created_at) }}</div>
          <div class="pt-1">{{ detailItem.message }}</div>
          <pre
            v-if="detailItem.details"
            class="mt-2 rounded-lg border p-2.5 text-[11px] font-mono whitespace-pre-wrap"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);"
          >{{ detailItem.details }}</pre>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button
            v-if="detailItem.action_app"
            type="button"
            class="rounded-full bg-[#0077e6] px-4 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="openAction(detailItem); detailItem = null"
          >
            Open {{ detailItem.action_app }}
          </button>
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="detailItem = null"
          >
            Close
          </button>
        </div>
      </div>
    </div>
  </aside>
</template>
