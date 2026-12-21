<script setup lang="ts">
import { ref, watch } from 'vue'
import { CalendarClock, X } from 'lucide-vue-next'

const props = defineProps<{
  open: boolean
  grid?: boolean[][]
  title?: string
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'apply', grid: boolean[][]): void
}>()

const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const HOURS = Array.from({ length: 24 }, (_, i) => i)

const draft = ref<boolean[][]>([])
const painting = ref<boolean | null>(null)

function cloneGrid(src?: boolean[][]): boolean[][] {
  if (src && src.length === 7 && src.every((r) => r.length === 24)) {
    return src.map((r) => [...r])
  }
  return Array.from({ length: 7 }, () => Array.from({ length: 24 }, () => true))
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      draft.value = cloneGrid(props.grid)
      painting.value = null
    }
  },
  { immediate: true },
)

function startCell(dayIdx: number, hrIdx: number) {
  const nextVal = !draft.value[dayIdx][hrIdx]
  painting.value = nextVal
  draft.value[dayIdx][hrIdx] = nextVal
}

function enterCell(dayIdx: number, hrIdx: number) {
  if (painting.value === null) return
  draft.value[dayIdx][hrIdx] = painting.value
}

function stopPaint() {
  painting.value = null
}

function applyPreset(mode: 'all' | 'nights' | 'weekends' | 'clear') {
  draft.value = Array.from({ length: 7 }, (_, d) =>
    Array.from({ length: 24 }, (__, h) => {
      if (mode === 'all') return true
      if (mode === 'clear') return false
      if (mode === 'nights') return h >= 0 && h < 6
      return d === 0 || d === 6
    }),
  )
}
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/55 backdrop-blur-[1px] p-4 select-none"
    @mouseup="stopPaint"
    @mouseleave="stopPaint"
    @click.self="emit('close')"
  >
    <div
      class="w-full max-w-3xl rounded-2xl border shadow-2xl overflow-hidden flex flex-col"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <header class="puq-wizard-header flex items-center justify-between px-5 py-3.5">
        <div class="flex items-center gap-2">
          <CalendarClock class="h-4 w-4 text-white/90" />
          <h3 class="text-sm font-semibold">{{ title || 'Set Data Scrubbing Time Grid (7×24)' }}</h3>
        </div>
        <button type="button" class="rounded-lg p-1 text-white/85 hover:bg-white/15 hover:text-white cursor-pointer" @click="emit('close')">
          <X class="h-4 w-4" />
        </button>
      </header>

      <div class="p-5 space-y-4 text-xs">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <p style="color: var(--puq-text-muted);">
            Click or drag across cells to allow scheduled execution during specific hours.
          </p>
          <div class="flex flex-wrap items-center gap-1.5">
            <button type="button" class="rounded-full border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="applyPreset('all')">All Hours</button>
            <button type="button" class="rounded-full border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="applyPreset('nights')">Nights (00–06)</button>
            <button type="button" class="rounded-full border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="applyPreset('weekends')">Weekends</button>
            <button type="button" class="rounded-full border px-2.5 py-1 text-[11px] hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="applyPreset('clear')">Clear</button>
          </div>
        </div>

        <div class="overflow-x-auto rounded-xl border p-3" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
          <div class="min-w-[600px] space-y-1">
            <div class="grid grid-cols-[46px_repeat(24,minmax(0,1fr))] gap-1 text-[10px] font-mono text-center" style="color: var(--puq-text-muted);">
              <div />
              <div v-for="h in HOURS" :key="h">{{ h.toString().padStart(2, '0') }}</div>
            </div>
            <div v-for="(dayLabel, dIdx) in DAYS" :key="dayLabel" class="grid grid-cols-[46px_repeat(24,minmax(0,1fr))] gap-1 items-center">
              <div class="text-[11px] font-medium pr-2 text-right">{{ dayLabel }}</div>
              <button
                v-for="hIdx in HOURS"
                :key="hIdx"
                type="button"
                class="h-6 rounded border transition-colors cursor-pointer"
                :style="draft[dIdx]?.[hIdx]
                  ? { backgroundColor: '#0077e6', borderColor: '#0066cc' }
                  : { backgroundColor: 'var(--puq-bg-window)', borderColor: 'var(--puq-border)' }"
                :title="`${dayLabel} ${hIdx.toString().padStart(2, '0')}:00–${(hIdx + 1).toString().padStart(2, '0')}:00`"
                @mousedown.prevent="startCell(dIdx, hIdx)"
                @mouseenter="enterCell(dIdx, hIdx)"
              />
            </div>
          </div>
        </div>

        <div class="flex items-center gap-4 text-[11px]" style="color: var(--puq-text-muted);">
          <span class="inline-flex items-center gap-1.5"><span class="h-3 w-3 rounded bg-[#0077e6]" /> Allowed to run</span>
          <span class="inline-flex items-center gap-1.5"><span class="h-3 w-3 rounded border" style="background-color: var(--puq-bg-window); border-color: var(--puq-border);" /> Paused / Restricted</span>
        </div>
      </div>

      <footer class="flex justify-end gap-2.5 border-t px-5 py-3" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);">
        <button type="button" class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer" style="border-color: var(--puq-border-strong);" @click="emit('close')">
          Cancel
        </button>
        <button type="button" class="rounded-full bg-[#0077e6] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer" @click="emit('apply', cloneGrid(draft))">
          OK
        </button>
      </footer>
    </div>
  </div>
</template>
