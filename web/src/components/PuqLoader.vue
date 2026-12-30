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

// Use a crisp vector SVG spinner with currentColor for compact (<48px) UI controls.
const useVectorSpinner = computed(() => {
  if (props.variant !== 'spinner') return false
  if (props.size === 'xl' || props.size === '2xl') return false
  if (props.size) return true
  const c = attrClassStr.value
  return !/\b(?:h|w)-(?:12|14|16|20|24)\b/.test(c)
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
      return '/branding/loaders/puq-loader-spinner.webp'
  }
})
</script>

<template>
  <svg
    v-if="useVectorSpinner"
    viewBox="0 0 24 24"
    fill="none"
    aria-hidden="true"
    class="inline-block shrink-0 animate-spin select-none pointer-events-none"
    :class="sizeClass"
  >
    <circle cx="12" cy="12" r="9.5" stroke="currentColor" stroke-opacity="0.25" stroke-width="2.5" />
    <path
      d="M21.5 12a9.5 9.5 0 0 0-9.5-9.5"
      stroke="currentColor"
      stroke-opacity="0.95"
      stroke-width="2.5"
      stroke-linecap="round"
    />
  </svg>
  <img
    v-else
    :src="src"
    alt=""
    aria-hidden="true"
    draggable="false"
    class="inline-block shrink-0 object-contain select-none pointer-events-none"
    :class="sizeClass"
  />
</template>
