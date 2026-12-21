<script setup lang="ts">
import { computed } from 'vue'
import { Loader2 } from 'lucide-vue-next'

const props = withDefaults(
  defineProps<{
    loading?: boolean
    disabled?: boolean
    variant?: 'primary' | 'secondary' | 'danger' | 'ghost' | 'emerald'
    size?: 'xs' | 'sm' | 'md'
    type?: 'button' | 'submit'
    title?: string
  }>(),
  {
    loading: false,
    disabled: false,
    variant: 'secondary',
    size: 'sm',
    type: 'button',
    title: undefined,
  },
)

const variantClasses = computed(() => {
  switch (props.variant) {
    case 'primary':
      return 'bg-sky-600 text-white hover:bg-sky-500 border-sky-500/40'
    case 'emerald':
      return 'bg-emerald-600 text-white hover:bg-emerald-500 border-emerald-500/40'
    case 'danger':
      return 'border-rose-500/40 bg-rose-500/15 text-rose-200 hover:bg-rose-500/25'
    case 'ghost':
      return 'border-transparent bg-transparent text-slate-300 hover:bg-slate-800 hover:text-slate-100'
    default:
      return 'border-slate-700 bg-slate-800/80 text-slate-200 hover:bg-slate-700'
  }
})

const sizeClasses = computed(() => {
  switch (props.size) {
    case 'xs':
      return 'px-2 py-1 text-[11px] rounded'
    case 'md':
      return 'px-4 py-2 text-xs rounded-lg'
    default:
      return 'px-3 py-1.5 text-xs rounded-lg'
  }
})
</script>

<template>
  <button
    :type="type"
    :title="title"
    :disabled="disabled || loading"
    class="inline-flex items-center justify-center gap-1.5 border font-medium transition disabled:opacity-45 disabled:cursor-not-allowed whitespace-nowrap"
    :class="[variantClasses, sizeClasses]"
  >
    <Loader2 v-if="loading" class="h-3.5 w-3.5 animate-spin shrink-0" />
    <slot />
  </button>
</template>
