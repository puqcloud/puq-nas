<!-- SPDX-License-Identifier: GPL-3.0-or-later -->
<script setup lang="ts">
import { ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import InlineErrorAlert from '../InlineErrorAlert.vue'
import { useDockerTaskStore } from '../../desktop/useDockerTaskStore'

export interface CMHostInterfaceItem {
  name: string
  kind: 'physical' | 'bond' | 'bridge'
  state: string
  ipv4: string[]
  is_up: boolean
}

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  close: []
  queued: [message: string]
}>()

const dockerTaskStore = useDockerTaskStore()
const interfaces = ref<CMHostInterfaceItem[]>([])
const error = ref('')
const form = ref({
  name: '',
  driver: 'bridge' as 'bridge' | 'macvlan' | 'ipvlan',
  host_interface: '',
  host_binding_ipv4: '',
  bridge_name: '',
  parent_interface: '',
  subnet: '',
  ip_range: '',
  gateway: '',
  enable_ipv6: false,
  internal: false,
  disable_masquerade: false,
})

async function loadInterfaces() {
  try {
    const res = await fetch('/api/v1/docker/networks/interfaces')
    const data = await res.json().catch(() => ({}))
    if (res.ok) interfaces.value = data.interfaces || []
  } catch {
    interfaces.value = []
  }
}

watch(
  () => props.open,
  (v) => {
    if (!v) return
    error.value = ''
    form.value = {
      name: '',
      driver: 'bridge',
      host_interface: '',
      host_binding_ipv4: '',
      bridge_name: '',
      parent_interface: '',
      subnet: '',
      ip_range: '',
      gateway: '',
      enable_ipv6: false,
      internal: false,
      disable_masquerade: false,
    }
    void loadInterfaces()
  },
)

watch(
  () => form.value.host_interface,
  (name) => {
    if (!name || form.value.driver !== 'bridge') return
    const found = interfaces.value.find((i) => i.name === name)
    if (found?.ipv4?.length) {
      form.value.host_binding_ipv4 = found.ipv4[0]
    }
  },
)

async function createNetwork() {
  error.value = ''
  if (!form.value.name.trim()) {
    error.value = 'Network name is required'
    return
  }
  try {
    await dockerTaskStore.enqueueAsyncPost('/api/v1/docker/networks', form.value)
    emit('queued', `Creating Docker network ${form.value.name}...`)
    emit('close')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to create network'
  }
}
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-50 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="emit('close')">
    <div class="w-full max-w-lg rounded-2xl border shadow-2xl overflow-hidden" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-window); color: var(--puq-text);">
      <div class="px-5 py-3.5 border-b flex items-center justify-between" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <h3 class="text-sm font-semibold">Add Docker Network</h3>
        <button type="button" class="cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>
      <div class="p-4 space-y-3 text-xs max-h-[75vh] overflow-y-auto">
        <InlineErrorAlert v-if="error" :message="error" />
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Network Name</label>
            <input v-model="form.name" type="text" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="lan-services" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Driver</label>
            <select v-model="form.driver" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option value="bridge">bridge (NAT / Port Binding)</option>
              <option value="macvlan">macvlan (L2 Host NIC)</option>
              <option value="ipvlan">ipvlan (L2/L3 Host NIC)</option>
            </select>
          </div>
        </div>

        <template v-if="form.driver === 'bridge'">
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Bind to Host Interface (optional)</label>
              <select v-model="form.host_interface" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
                <option value="">All Interfaces (0.0.0.0)</option>
                <option v-for="ifc in interfaces" :key="ifc.name" :value="ifc.name">
                  {{ ifc.name }} ({{ ifc.kind }}) {{ ifc.ipv4?.length ? `- ${ifc.ipv4[0]}` : '' }}
                </option>
              </select>
            </div>
            <div>
              <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Host Binding IPv4</label>
              <input v-model="form.host_binding_ipv4" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.131.67" />
            </div>
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Custom System Bridge Name (optional, max 15 chars)</label>
            <input v-model="form.bridge_name" type="text" maxlength="15" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="br-cm-lan" />
          </div>
        </template>

        <template v-else>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Parent Host Interface (required)</label>
            <select v-model="form.parent_interface" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <option value="">Select physical NIC / bond / bridge...</option>
              <option v-for="ifc in interfaces" :key="ifc.name" :value="ifc.name">
                {{ ifc.name }} ({{ ifc.kind }}, {{ ifc.state }}) {{ ifc.ipv4?.length ? `- ${ifc.ipv4[0]}` : '' }}
              </option>
            </select>
          </div>
        </template>

        <div class="grid grid-cols-3 gap-2">
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Subnet CIDR</label>
            <input v-model="form.subnet" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.10.0/24" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">IP Range CIDR</label>
            <input v-model="form.ip_range" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.10.128/25" />
          </div>
          <div>
            <label class="block text-[11px] mb-1" style="color: var(--puq-text-muted);">Gateway</label>
            <input v-model="form.gateway" type="text" class="w-full rounded-lg border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" placeholder="192.168.10.1" />
          </div>
        </div>

        <div class="flex flex-wrap gap-4 pt-1">
          <label class="flex items-center gap-1.5 cursor-pointer">
            <input v-model="form.internal" type="checkbox" />
            <span>Internal (no external access)</span>
          </label>
          <label class="flex items-center gap-1.5 cursor-pointer">
            <input v-model="form.enable_ipv6" type="checkbox" />
            <span>Enable IPv6</span>
          </label>
        </div>
      </div>
      <div class="px-5 py-3 border-t flex justify-end gap-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-titlebar);">
        <button type="button" class="px-3 py-1.5 rounded-lg border text-xs cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="emit('close')">Cancel</button>
        <button type="button" class="px-4 py-1.5 rounded-lg bg-[#0077e6] hover:bg-[#0066cc] text-white text-xs font-semibold cursor-pointer" @click="createNetwork">
          Create Network
        </button>
      </div>
    </div>
  </div>
</template>
