<script setup lang="ts">
import { computed, useAttrs } from 'vue'

const props = withDefaults(
  defineProps<{
    variant?: 'spinner' | 'float' | 'chase' | 'wave'
    size?: 'xs' | 'sm' | 'md' | 'lg' | 'xl' | '2xl'
  }>(),
  {
    variant: 'spinner',
    size: undefined,
  },
)

const attrs = useAttrs()

const SIZE_MAP: Record<NonNullable<typeof props.size>, string> = {
  xs: 'h-3.5 w-3.5',
  sm: 'h-4 w-4',
  md: 'h-6 w-6',
  lg: 'h-9 w-9',
  xl: 'h-12 w-12',
  '2xl': 'h-16 w-16',
}

const attrClassStr = computed(() => (typeof attrs.class === 'string' ? attrs.class : ''))

const sizeClass = computed(() => {
  if (props.size) return SIZE_MAP[props.size]
  if (/\b(?:h|w)-(?:\d+(?:\.\d+)?|\[)/.test(attrClassStr.value)) {
    return ''
  }
  return 'h-4 w-4'
})

const useSmallSpinner = computed(() => {
  if (props.variant !== 'spinner') return false
  if (props.size === 'xs' || props.size === 'sm') return true
  if (props.size) return false
  const c = attrClassStr.value
  return /\b(?:h|w)-(?:2\.5|3|3\.5|4)\b/.test(c) || c === ''
})

const src = computed(() => {
  switch (props.variant) {
    case 'float':
      return '/branding/loaders/puq-loader-float.webp'
    case 'chase':
      return '/branding/loaders/puq-loader-chase.webp'
    case 'wave':
      return '/branding/loaders/puq-loader-wave.webp'
    default:
      return useSmallSpinner.value
        ? '/branding/loaders/puq-loader-spinner-sm.webp'
        : '/branding/loaders/puq-loader-spinner.webp'
  }
})
</script>

<template>
  <img
    :src="src"
    alt=""
    aria-hidden="true"
    draggable="false"
    class="inline-block shrink-0 object-contain select-none pointer-events-none"
    :class="sizeClass"
  />
</template>
