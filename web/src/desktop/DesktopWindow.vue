<script setup lang="ts">
import { computed, onBeforeUnmount } from 'vue'
import { Maximize2, Minimize2, Minus, X } from 'lucide-vue-next'
import type { WindowState } from './types'

const props = defineProps<{
  win: WindowState
  isTop: boolean
}>()

const emit = defineEmits<{
  (e: 'focus'): void
  (e: 'minimize'): void
  (e: 'maximize'): void
  (e: 'close'): void
  (e: 'move', x: number, y: number): void
  (e: 'resize', w: number, h: number): void
}>()

let dragMode: 'move' | 'resize' | null = null
let startX = 0
let startY = 0
let origX = 0
let origY = 0
let origW = 0
let origH = 0

function onTitlePointerDown(evt: PointerEvent) {
  if (props.win.maximized || (evt.target as HTMLElement).closest('button')) return
  emit('focus')
  dragMode = 'move'
  startX = evt.clientX
  startY = evt.clientY
  origX = props.win.x
  origY = props.win.y
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', stopPointer)
}

function onResizePointerDown(evt: PointerEvent) {
  if (props.win.maximized || props.win.resizable === false) return
  evt.stopPropagation()
  emit('focus')
  dragMode = 'resize'
  startX = evt.clientX
  startY = evt.clientY
  origW = props.win.w
  origH = props.win.h
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', stopPointer)
}

function onPointerMove(evt: PointerEvent) {
  if (!dragMode) return
  const dx = evt.clientX - startX
  const dy = evt.clientY - startY
  if (dragMode === 'move') {
    emit('move', origX + dx, origY + dy)
  } else {
    emit('resize', origW + dx, origH + dy)
  }
}

function stopPointer() {
  dragMode = null
  window.removeEventListener('pointermove', onPointerMove)
  window.removeEventListener('pointerup', stopPointer)
}

onBeforeUnmount(stopPointer)

const windowStyle = computed(() => {
  if (props.win.maximized) {
    return {
      left: '0px',
      top: '0px',
      width: '100%',
      height: '100%',
      zIndex: props.win.zIndex,
    }
  }
  return {
    left: `${props.win.x}px`,
    top: `${props.win.y}px`,
    width: `${props.win.w}px`,
    height: `${props.win.h}px`,
    zIndex: props.win.zIndex,
  }
})
</script>

<template>
  <section
    v-show="!win.minimized"
    :style="{ ...windowStyle, backgroundColor: 'var(--puq-bg-window)', borderColor: isTop ? 'var(--puq-accent)' : 'var(--puq-border-strong)', color: 'var(--puq-text)' }"
    class="absolute flex flex-col overflow-hidden rounded-xl border shadow-2xl transition-[border-color] max-md:!inset-0 max-md:!w-full max-md:!h-full max-md:!rounded-none"
    :class="isTop ? 'ring-1 ring-[#0077e6]/25' : ''"
    @pointerdown="emit('focus')"
  >
    <header
      class="flex h-10 shrink-0 select-none items-center justify-between border-b px-3.5 cursor-move"
      style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
      @pointerdown="onTitlePointerDown"
      @dblclick="win.maximizable !== false && emit('maximize')"
    >
      <div class="flex items-center gap-2 text-xs font-semibold tracking-wide" style="color: var(--puq-text);">
        <span class="h-2 w-2 rounded-full" :class="isTop ? 'bg-[#0077e6]' : 'bg-slate-400'" />
        <span>{{ win.title }}</span>
      </div>
      <div class="flex items-center gap-1">
        <button
          type="button"
          title="Minimize"
          class="rounded p-1 hover:bg-black/10 transition"
          style="color: var(--puq-text-muted);"
          @click.stop="emit('minimize')"
        >
          <Minus class="h-3.5 w-3.5" />
        </button>
        <button
          v-if="win.maximizable !== false"
          type="button"
          title="Maximize / Restore"
          class="hidden md:inline-flex rounded p-1 hover:bg-black/10 transition"
          style="color: var(--puq-text-muted);"
          @click.stop="emit('maximize')"
        >
          <Minimize2 v-if="win.maximized" class="h-3.5 w-3.5" />
          <Maximize2 v-else class="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          title="Close"
          class="rounded p-1 hover:bg-rose-600 hover:text-white transition"
          style="color: var(--puq-text-muted);"
          @click.stop="emit('close')"
        >
          <X class="h-3.5 w-3.5" />
        </button>
      </div>
    </header>

    <div class="relative flex-1 min-h-0 overflow-hidden puq-themed-surface">
      <slot />
    </div>

    <div
      v-if="!win.maximized && win.resizable !== false"
      title="Resize window"
      class="hidden md:block absolute bottom-0 right-0 h-3.5 w-3.5 cursor-nwse-resize"
      @pointerdown="onResizePointerDown"
    >
      <svg class="h-3.5 w-3.5" style="color: var(--puq-text-subtle);" viewBox="0 0 12 12">
        <path d="M11 5L5 11M11 8.5L8.5 11" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" />
      </svg>
    </div>
  </section>
</template>
