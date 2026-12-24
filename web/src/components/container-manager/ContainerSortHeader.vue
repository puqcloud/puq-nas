<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { ArrowUpDown, ChevronDown, ChevronUp } from 'lucide-vue-next'

const props = defineProps<{
  label: string
  sortKey: string
  sort: { key: string; dir: 'asc' | 'desc' }
  target: 'containers' | 'project'
}>()

const emit = defineEmits<{
  (e: 'sort', target: 'containers' | 'project', key: any): void
}>()

function active(): boolean {
  return props.sort.key === props.sortKey
}
</script>

<template>
  <th class="px-3 py-2.5">
    <button
      type="button"
      class="inline-flex items-center gap-1 cursor-pointer hover:text-sky-500 transition select-none"
      :title="`Sort by ${label}`"
      @click="emit('sort', target, sortKey)"
    >
      <span>{{ label }}</span>
      <ChevronUp v-if="active() && sort.dir === 'asc'" class="w-3 h-3 text-sky-500" />
      <ChevronDown v-else-if="active() && sort.dir === 'desc'" class="w-3 h-3 text-sky-500" />
      <ArrowUpDown v-else class="w-3 h-3 opacity-40" />
    </button>
  </th>
</template>
