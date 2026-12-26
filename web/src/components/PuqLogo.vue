<script setup lang="ts">
import { computed } from 'vue'
import { useTheme } from '../desktop/useTheme'

const props = withDefaults(
  defineProps<{
    variant?: 'lockup' | 'cube' | 'wordmark'
    surface?: 'dark' | 'light' | 'auto'
    alt?: string
  }>(),
  {
    variant: 'lockup',
    surface: 'auto',
    alt: 'PUQ-NAS',
  },
)

const { theme } = useTheme()

const resolvedSurface = computed<'dark' | 'light'>(() => {
  if (props.surface === 'dark' || props.surface === 'light') {
    return props.surface
  }
  return theme.value === 'light' ? 'light' : 'dark'
})

const src = computed(() => {
  if (props.variant === 'cube') {
    return '/branding/puq-cube.webp'
  }
  if (props.variant === 'wordmark') {
    return resolvedSurface.value === 'light'
      ? '/branding/puq-wordmark-light.webp'
      : '/branding/puq-wordmark-dark.webp'
  }
  return resolvedSurface.value === 'light'
    ? '/branding/puq-nas-lockup-light.webp'
    : '/branding/puq-nas-lockup-dark.webp'
})
</script>

<template>
  <img
    :src="src"
    :alt="alt"
    draggable="false"
    class="inline-block w-auto shrink-0 object-contain select-none"
  />
</template>
