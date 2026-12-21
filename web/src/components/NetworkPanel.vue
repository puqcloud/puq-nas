<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Network,
  Plus,
  RotateCcw,
  ShieldCheck,
  Trash2,
  X,
} from 'lucide-vue-next'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  LiveInterfaceInfo,
  NetworkApplyResult,
  NetworkConfig,
  NetworkInterfaceConfig,
  NetworkOverview,
  StaticRouteConfig,
} from '../desktop/types'

const emit = defineEmits<{
  (e: 'refresh'): void
}>()

const activeTab = ref<'general' | 'interface' | 'route'>('general')
const loading = ref(false)
const saving = ref(false)
const errMsg = ref<string | null>(null)
const okMsg = ref<string | null>(null)

const overview = ref<NetworkOverview | null>(null)
const draftConfig = ref<NetworkConfig>({
  hostname: '',
  default_gateway_interface: '',
  manual_dns: false,
  preferred_dns: '',
  alternative_dns: '',
  proxy_enabled: false,
  proxy_address: '',
  proxy_port: 80,
  proxy_bypass_local: false,
  interfaces: [],
  static_routes: [],
})

const selectedIfaceName = ref<string>('')
const expandedIfaces = ref<Record<string, boolean>>({})
const showCreateMenu = ref(false)

// Modals
const showServiceOrderModal = ref(false)
const showDnsAdvancedModal = ref(false)
const showProxyAdvancedModal = ref(false)

// Edit Interface modal (IPv4 / IPv6 / 802.1X + Bond/Bridge configuration)
const editIfaceModal = ref<{
  tab: 'ipv4' | 'ipv6' | '8021x' | 'virtual'
  iface: NetworkInterfaceConfig
} | null>(null)

// Create Bond / Bridge modal
const createVirtualModal = ref<{
  kind: 'bond' | 'bridge'
  name: string
  bond_mode: string
  slaves: string[]
  ipv4_mode: 'dhcp' | 'manual'
  ipv4_address: string
  ipv4_netmask: string
  ipv4_gateway: string
} | null>(null)

// Create Static Route modal
const routeModal = ref<StaticRouteConfig | null>(null)

// 30-second Safe Rollback Confirmation state
const pendingModal = ref<{
  pending_id: string
  remaining_sec: number
  probing: boolean
} | null>(null)
let countdownTimer: number | null = null
let probeTimer: number | null = null

const BOND_MODES = [
  { id: '802.3ad', label: 'IEEE 802.3ad Dynamic Link Aggregation (LACP)' },
  { id: 'active-backup', label: 'Active-Backup (Failover)' },
  { id: 'balance-rr', label: 'Balance-RR (Round-Robin)' },
  { id: 'balance-xor', label: 'Balance-XOR' },
  { id: 'broadcast', label: 'Broadcast' },
  { id: 'balance-tlb', label: 'Adaptive Transmit Load Balancing (balance-tlb)' },
  { id: 'balance-alb', label: 'Adaptive Load Balancing (balance-alb)' },
]

const selectedLiveIface = computed(() =>
  overview.value?.interfaces.find((i) => i.name === selectedIfaceName.value) || null,
)

const physicalMemberCandidates = computed(() =>
  (overview.value?.interfaces || []).filter((i) => i.kind === 'physical' || i.kind === 'bond'),
)

function cloneConfig(c: NetworkConfig): NetworkConfig {
  return {
    ...c,
    interfaces: (c.interfaces || []).map((i) => ({ ...i, slaves: [...(i.slaves || [])] })),
    static_routes: (c.static_routes || []).map((r) => ({ ...r })),
  }
}

async function loadNetwork() {
  loading.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/system/network', { cache: 'no-store' })
    const body = (await res.json()) as NetworkOverview & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    overview.value = body
    draftConfig.value = cloneConfig(body.config)
    if (body.pending_confirm && body.pending_id) {
      startRollbackCountdown(body.pending_id, body.rollback_seconds || 30)
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load network configuration'
  } finally {
    loading.value = false
  }
}

function resetDraft() {
  if (overview.value) {
    draftConfig.value = cloneConfig(overview.value.config)
    errMsg.value = null
    okMsg.value = null
  }
}

function stopRollbackTimers() {
  if (countdownTimer !== null) {
    window.clearInterval(countdownTimer)
    countdownTimer = null
  }
  if (probeTimer !== null) {
    window.clearInterval(probeTimer)
    probeTimer = null
  }
}

function startRollbackCountdown(pendingId: string, seconds: number) {
  stopRollbackTimers()
  pendingModal.value = {
    pending_id: pendingId,
    remaining_sec: Math.max(1, seconds),
    probing: false,
  }
  countdownTimer = window.setInterval(() => {
    if (!pendingModal.value) {
      stopRollbackTimers()
      return
    }
    pendingModal.value.remaining_sec -= 1
    if (pendingModal.value.remaining_sec <= 0) {
      stopRollbackTimers()
      pendingModal.value = null
      errMsg.value = 'Network confirmation timed out (30s). Settings were automatically rolled back to keep the appliance reachable.'
      void loadNetwork()
    }
  }, 1000)

  probeTimer = window.setInterval(async () => {
    if (!pendingModal.value) return
    pendingModal.value.probing = true
    try {
      const ping = await fetch('/api/v1/system/network', { cache: 'no-store' })
      if (ping.ok && pendingModal.value) {
        await confirmPendingChange()
      }
    } catch {
      // Wait for host/switch or user switch to new IP/VLAN
    } finally {
      if (pendingModal.value) pendingModal.value.probing = false
    }
  }, 4000)
}

async function applyNetworkConfig(cfg: NetworkConfig, requireConfirm: boolean) {
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch('/api/v1/system/network', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ config: cfg, require_confirm: requireConfirm }),
    })
    const body = (await res.json()) as NetworkApplyResult & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)

    if (body.pending_confirm && body.pending_id) {
      startRollbackCountdown(body.pending_id, body.rollback_seconds || 30)
    } else {
      okMsg.value = body.message || 'Network settings saved and applied.'
      await loadNetwork()
      emit('refresh')
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to apply network settings'
  } finally {
    saving.value = false
  }
}

async function confirmPendingChange() {
  if (!pendingModal.value) return
  const pid = pendingModal.value.pending_id
  stopRollbackTimers()
  saving.value = true
  try {
    const res = await fetch('/api/v1/system/network/confirm', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    pendingModal.value = null
    okMsg.value = 'Network reachability verified and configuration permanently saved.'
    await loadNetwork()
    emit('refresh')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to confirm network changes'
  } finally {
    saving.value = false
  }
}

async function rollbackPendingChange() {
  if (!pendingModal.value) return
  const pid = pendingModal.value.pending_id
  stopRollbackTimers()
  saving.value = true
  try {
    const res = await fetch('/api/v1/system/network/rollback', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    pendingModal.value = null
    okMsg.value = 'Network configuration reverted to previous working state.'
    await loadNetwork()
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to roll back network settings'
  } finally {
    saving.value = false
  }
}

function toggleExpandIface(name: string) {
  expandedIfaces.value[name] = !expandedIfaces.value[name]
}

function openEditIfaceModal(live: LiveInterfaceInfo) {
  const existing = draftConfig.value.interfaces.find((i) => i.name === live.name)
  const cfg: NetworkInterfaceConfig = existing
    ? { ...existing, slaves: [...(existing.slaves || [])] }
    : {
        ...live.config,
        name: live.name,
        kind: live.kind === 'virtual' ? 'physical' : live.kind,
        bond_mode: live.config.bond_mode || (live.kind === 'bond' ? '802.3ad' : undefined),
        ipv4_mode: live.config.ipv4_mode || 'dhcp',
        ipv4_address: live.config.ipv4_address || (live.ipv4[0]?.split('/')[0] || ''),
        ipv4_netmask: live.config.ipv4_netmask || live.netmask || '255.255.255.0',
        ipv4_gateway: live.config.ipv4_gateway || live.gateway || '',
        mtu: live.mtu || 1500,
        ipv6_mode: live.config.ipv6_mode || 'off',
        dot1x_auth: live.config.dot1x_auth || 'auto',
        slaves: [...(live.config.slaves || [])],
      }
  editIfaceModal.value = { tab: 'ipv4', iface: cfg }
}

function toggleEditIfaceSlave(name: string) {
  if (!editIfaceModal.value) return
  const arr = editIfaceModal.value.iface.slaves || []
  const idx = arr.indexOf(name)
  if (idx >= 0) arr.splice(idx, 1)
  else arr.push(name)
  editIfaceModal.value.iface.slaves = [...arr]
}

async function saveEditIfaceModal() {
  if (!editIfaceModal.value) return
  const next = cloneConfig(draftConfig.value)
  const edited = editIfaceModal.value.iface
  const idx = next.interfaces.findIndex((i) => i.name === edited.name)
  if (idx >= 0) {
    next.interfaces[idx] = edited
  } else {
    next.interfaces.push(edited)
  }
  if (edited.set_default_gateway) {
    next.default_gateway_interface = edited.name
  }
  editIfaceModal.value = null
  await applyNetworkConfig(next, true)
}

function openCreateVirtual(kind: 'bond' | 'bridge') {
  showCreateMenu.value = false
  const prefix = kind === 'bond' ? 'bond' : 'br'
  const existingNames = new Set((overview.value?.interfaces || []).map((i) => i.name))
  let num = 0
  while (existingNames.has(`${prefix}${num}`)) num += 1
  createVirtualModal.value = {
    kind,
    name: `${prefix}${num}`,
    bond_mode: '802.3ad',
    slaves: [],
    ipv4_mode: 'dhcp',
    ipv4_address: '',
    ipv4_netmask: '255.255.255.0',
    ipv4_gateway: '',
  }
}

function toggleVirtualSlave(name: string) {
  if (!createVirtualModal.value) return
  const arr = createVirtualModal.value.slaves
  const idx = arr.indexOf(name)
  if (idx >= 0) arr.splice(idx, 1)
  else arr.push(name)
}

async function saveCreateVirtual() {
  const vm = createVirtualModal.value
  if (!vm) return
  const next = cloneConfig(draftConfig.value)
  next.interfaces.push({
    name: vm.name.trim(),
    kind: vm.kind,
    bond_mode: vm.kind === 'bond' ? vm.bond_mode : undefined,
    slaves: [...vm.slaves],
    ipv4_mode: vm.ipv4_mode,
    ipv4_address: vm.ipv4_address.trim(),
    ipv4_netmask: vm.ipv4_netmask.trim(),
    ipv4_gateway: vm.ipv4_gateway.trim(),
    mtu: 1500,
    ipv6_mode: 'off',
  })
  createVirtualModal.value = null
  await applyNetworkConfig(next, true)
}

async function deleteSelectedVirtualInterface() {
  const live = selectedLiveIface.value
  if (!live || (live.kind !== 'bond' && live.kind !== 'bridge')) return
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    const res = await fetch(`/api/v1/system/network/interfaces/${encodeURIComponent(live.name)}`, {
      method: 'DELETE',
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    selectedIfaceName.value = ''
    okMsg.value = `Deleted interface ${live.name}.`
    await loadNetwork()
    emit('refresh')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : `Failed to delete ${live.name}`
  } finally {
    saving.value = false
  }
}

function openAddRouteModal() {
  const defNic = overview.value?.default_gw_dev || overview.value?.interfaces[0]?.name || ''
  routeModal.value = {
    id: `route-${Date.now()}`,
    destination: '',
    netmask: '255.255.255.0',
    gateway: overview.value?.default_gateway || '',
    interface: defNic,
    metric: 100,
    enabled: true,
  }
}

async function saveRouteModal() {
  if (!routeModal.value) return
  const next = cloneConfig(draftConfig.value)
  next.static_routes.push({ ...routeModal.value })
  routeModal.value = null
  await applyNetworkConfig(next, true)
}

async function removeStaticRoute(id: string) {
  const next = cloneConfig(draftConfig.value)
  next.static_routes = next.static_routes.filter((r) => r.id !== id)
  await applyNetworkConfig(next, false)
}

onMounted(() => {
  void loadNetwork()
})

onBeforeUnmount(() => {
  stopRollbackTimers()
})
</script>

<template>
  <div class="relative flex-1 min-h-full p-5 flex flex-col space-y-4">
    <WindowLoaderOverlay :loading="loading || saving" :label="saving ? 'Applying network settings...' : 'Loading network configuration...'" />

    <!-- Top Tabs (TASK-009: strictly 3 tabs — General, Network Interface, Static Route) -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 pb-2">
      <div class="flex gap-1">
        <button
          v-for="tab in ([
            { id: 'general', label: 'General' },
            { id: 'interface', label: 'Network Interface' },
            { id: 'route', label: 'Static Route' },
          ] as const)"
          :key="tab.id"
          type="button"
          class="rounded-t-lg px-3.5 py-1.5 text-xs font-medium transition border-b-2 cursor-pointer"
          :class="activeTab === tab.id ? 'border-[#0077e6] text-[#0077e6] bg-sky-500/10' : 'border-transparent text-slate-400 hover:text-slate-200'"
          @click="activeTab = tab.id"
        >
          {{ tab.label }}
        </button>
      </div>
      <div class="flex items-center gap-1.5 text-[11px] text-slate-400">
        <ShieldCheck class="h-3.5 w-3.5 text-emerald-400" />
        <span>30s Safe Auto-Rollback Guard Active</span>
      </div>
    </div>

    <InlineErrorAlert :message="errMsg" />
    <div v-if="okMsg" class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-2.5 text-xs text-emerald-200">
      {{ okMsg }}
    </div>

    <!-- TAB 1: GENERAL (ref-058) -->
    <div v-if="activeTab === 'general'" class="flex-1 flex flex-col justify-between space-y-5 text-xs">
      <div class="space-y-5">
        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3.5">
          <div class="text-sm font-semibold text-slate-100">General</div>
          <p class="text-[11px] text-slate-400">Enter the server name, DNS server and default gateway information.</p>

          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2">
            <label class="text-slate-300" for="net-hostname">Server name:</label>
            <input
              id="net-hostname"
              v-model="draftConfig.hostname"
              type="text"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono"
            />
          </div>

          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2">
            <span class="text-slate-300">Default gateway:</span>
            <div class="flex flex-wrap items-center gap-3">
              <span class="font-mono text-sky-300">
                {{ overview?.default_gateway ? `${overview.default_gateway} (${overview.default_gw_dev || draftConfig.default_gateway_interface || 'auto'})` : 'DHCP / Auto' }}
              </span>
              <ActionButton size="xs" @click="showServiceOrderModal = true">Edit</ActionButton>
            </div>
          </div>

          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2">
            <span class="text-slate-300">IPv6 default gateway:</span>
            <span class="font-mono text-slate-400">{{ overview?.ipv6_default_gateway || '--' }}</span>
          </div>

          <label class="flex items-center gap-2 pt-1 cursor-pointer">
            <input v-model="draftConfig.manual_dns" type="checkbox" class="accent-[#0077e6]" />
            <span>Manually configure DNS server</span>
          </label>

          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Preferred DNS server:</label>
            <input
              v-model="draftConfig.preferred_dns"
              :disabled="!draftConfig.manual_dns"
              type="text"
              placeholder="e.g. 1.1.1.1"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
            />
          </div>
          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Alternative DNS server:</label>
            <input
              v-model="draftConfig.alternative_dns"
              :disabled="!draftConfig.manual_dns"
              type="text"
              placeholder="e.g. 8.8.8.8"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
            />
          </div>

          <div class="pt-1">
            <ActionButton size="xs" @click="showDnsAdvancedModal = true">Advanced Settings</ActionButton>
          </div>
        </div>

        <div class="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3.5">
          <div class="text-sm font-semibold text-slate-100">Proxy</div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="draftConfig.proxy_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span>Connect via a proxy server</span>
          </label>

          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Address:</label>
            <input
              v-model="draftConfig.proxy_address"
              :disabled="!draftConfig.proxy_enabled"
              type="text"
              placeholder="proxy.example.com"
              class="max-w-sm rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
            />
          </div>
          <div class="grid sm:grid-cols-[180px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Port:</label>
            <input
              v-model.number="draftConfig.proxy_port"
              :disabled="!draftConfig.proxy_enabled"
              type="number"
              min="1"
              max="65535"
              class="w-32 rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 font-mono disabled:opacity-40"
            />
          </div>
          <div class="flex flex-wrap items-center gap-4 pl-5">
            <ActionButton size="xs" :disabled="!draftConfig.proxy_enabled" @click="showProxyAdvancedModal = true">Advanced Settings</ActionButton>
            <label class="flex items-center gap-2 cursor-pointer" :class="!draftConfig.proxy_enabled ? 'opacity-45' : ''">
              <input v-model="draftConfig.proxy_bypass_local" :disabled="!draftConfig.proxy_enabled" type="checkbox" class="accent-[#0077e6]" />
              <span>Bypass proxy server for local addresses</span>
            </label>
          </div>
        </div>
      </div>

      <div class="flex justify-end gap-2 border-t border-slate-800 pt-3">
        <ActionButton @click="resetDraft">Reset</ActionButton>
        <ActionButton variant="primary" :loading="saving" @click="applyNetworkConfig(draftConfig, false)">Apply</ActionButton>
      </div>
    </div>

    <!-- TAB 2: NETWORK INTERFACE (ref-060..064) -->
    <div v-else-if="activeTab === 'interface'" class="space-y-3 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-1.5">
          <div class="relative">
            <ActionButton @click="showCreateMenu = !showCreateMenu">
              <Plus class="h-3.5 w-3.5" /> Create <ChevronDown class="h-3 w-3 ml-0.5" />
            </ActionButton>
            <div
              v-if="showCreateMenu"
              class="absolute left-0 mt-1 w-44 rounded-xl border border-slate-700 bg-slate-900 py-1 shadow-xl z-20"
            >
              <button
                type="button"
                class="w-full px-3 py-1.5 text-left hover:bg-sky-500/15 hover:text-sky-300 cursor-pointer"
                @click="openCreateVirtual('bond')"
              >
                Create Bond
              </button>
              <button
                type="button"
                class="w-full px-3 py-1.5 text-left hover:bg-sky-500/15 hover:text-sky-300 cursor-pointer"
                @click="openCreateVirtual('bridge')"
              >
                Create Bridge
              </button>
            </div>
          </div>
          <ActionButton :disabled="!selectedLiveIface" @click="selectedLiveIface && openEditIfaceModal(selectedLiveIface)">
            Edit
          </ActionButton>
          <ActionButton
            :disabled="!selectedLiveIface || (selectedLiveIface.kind !== 'bond' && selectedLiveIface.kind !== 'bridge')"
            @click="deleteSelectedVirtualInterface"
          >
            Delete
          </ActionButton>
        </div>
        <span class="text-[11px] text-slate-400">Interfaces listed in natural Linux kernel order</span>
      </div>

      <div class="space-y-2">
        <div
          v-for="nic in overview?.interfaces || []"
          :key="nic.name"
          class="rounded-xl border transition cursor-pointer overflow-hidden"
          :class="selectedIfaceName === nic.name ? 'border-[#0077e6] bg-sky-500/10' : 'border-slate-800 bg-slate-950/60 hover:border-slate-700'"
          @click="selectedIfaceName = nic.name"
        >
          <div class="grid grid-cols-[minmax(220px,1.3fr)_minmax(180px,1fr)_auto] items-center gap-3 px-4 py-3">
            <div class="flex items-center gap-3 min-w-0">
              <div
                class="flex h-8 w-8 items-center justify-center rounded-lg shrink-0"
                :class="nic.state === 'up' ? 'bg-sky-500/15 text-sky-400' : 'bg-slate-800 text-slate-400'"
              >
                <Network class="h-4 w-4" />
              </div>
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="font-semibold text-sm text-slate-100">{{ nic.name }}</span>
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] uppercase text-slate-400">{{ nic.kind }}</span>
                  <span v-if="nic.is_default_gw" class="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-300">Default Gateway</span>
                </div>
                <div
                  class="text-[11px] font-medium"
                  :class="nic.state === 'up' ? 'text-emerald-400' : 'text-slate-500'"
                >
                  {{ nic.state === 'up' ? 'Connected' : 'Disconnected' }}
                  <span v-if="nic.config.slaves?.length" class="text-slate-400 font-normal ml-1">({{ nic.config.slaves.join(', ') }})</span>
                </div>
              </div>
            </div>

            <div class="hidden sm:block text-left min-w-0">
              <div class="text-[11px] text-slate-400 uppercase">{{ nic.config.ipv4_mode || 'DHCP' }}</div>
              <div class="font-mono text-slate-100 truncate">{{ nic.ipv4?.length ? nic.ipv4.join(', ') : '--' }}</div>
            </div>

            <button
              type="button"
              class="rounded p-1 hover:bg-black/15 text-slate-400 cursor-pointer justify-self-end"
              @click.stop="toggleExpandIface(nic.name)"
            >
              <ChevronDown v-if="expandedIfaces[nic.name]" class="h-4 w-4" />
              <ChevronRight v-else class="h-4 w-4" />
            </button>
          </div>

          <div
            v-if="expandedIfaces[nic.name]"
            class="border-t border-slate-800/80 bg-slate-950/75 px-4 py-3 grid sm:grid-cols-2 gap-2 text-[11px]"
          >
            <div><span class="text-slate-400">IP address:</span> <span class="font-mono ml-2">{{ nic.ipv4?.[0] || '--' }}</span></div>
            <div><span class="text-slate-400">Subnet mask:</span> <span class="font-mono ml-2">{{ nic.netmask || '--' }}</span></div>
            <div><span class="text-slate-400">IPv6 address:</span> <span class="font-mono ml-2">{{ nic.ipv6?.[0] || '--' }}</span></div>
            <div><span class="text-slate-400">MAC address:</span> <span class="font-mono ml-2">{{ nic.mac || '--' }}</span></div>
            <div class="sm:col-span-2">
              <span class="text-slate-400">Network Status:</span>
              <span class="font-mono ml-2">
                {{ nic.speed_mbps > 0 ? `${nic.speed_mbps} Mbps` : 'Auto' }}{{ nic.duplex ? `, ${nic.duplex} duplex` : '' }}, MTU {{ nic.mtu }}
              </span>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- TAB 3: STATIC ROUTE -->
    <div v-else class="space-y-3 text-xs">
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-2">
          <ActionButton variant="primary" @click="openAddRouteModal">
            <Plus class="h-3.5 w-3.5" /> Create Static Route
          </ActionButton>
        </div>
        <span class="text-[11px] text-slate-400">Persisted routes + live kernel IPv4 routing table</span>
      </div>

      <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
        <table class="w-full text-left">
          <thead class="puq-table-head text-[11px] uppercase">
            <tr>
              <th class="px-3.5 py-2">Destination</th>
              <th class="px-3.5 py-2">Netmask</th>
              <th class="px-3.5 py-2">Gateway</th>
              <th class="px-3.5 py-2">Interface</th>
              <th class="px-3.5 py-2">Metric</th>
              <th class="px-3.5 py-2 text-right">Actions</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/80">
            <tr v-for="rt in draftConfig.static_routes" :key="rt.id" class="hover:bg-black/10">
              <td class="px-3.5 py-2 font-mono">{{ rt.destination }}</td>
              <td class="px-3.5 py-2 font-mono">{{ rt.netmask }}</td>
              <td class="px-3.5 py-2 font-mono text-sky-300">{{ rt.gateway }}</td>
              <td class="px-3.5 py-2 font-mono">{{ rt.interface }}</td>
              <td class="px-3.5 py-2 font-mono">{{ rt.metric }}</td>
              <td class="px-3.5 py-2 text-right">
                <button
                  type="button"
                  title="Delete route"
                  class="rounded p-1 text-rose-400 hover:bg-rose-500/15 cursor-pointer"
                  @click="removeStaticRoute(rt.id)"
                >
                  <Trash2 class="h-3.5 w-3.5" />
                </button>
              </td>
            </tr>
            <tr v-if="draftConfig.static_routes.length === 0">
              <td colspan="6" class="px-4 py-5 text-center text-slate-500">No custom static routes configured.</td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="rounded-xl border border-slate-800 bg-slate-950/60 overflow-hidden">
        <div class="border-b border-slate-800 px-3.5 py-2 text-[11px] font-semibold uppercase tracking-wider text-slate-400">
          Live Kernel Routing Table
        </div>
        <table class="w-full text-left">
          <thead class="puq-table-head text-[11px] uppercase">
            <tr>
              <th class="px-3.5 py-2">Destination</th>
              <th class="px-3.5 py-2">Gateway</th>
              <th class="px-3.5 py-2">Netmask</th>
              <th class="px-3.5 py-2">Metric</th>
              <th class="px-3.5 py-2">Interface</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-800/80">
            <tr v-for="(rt, idx) in overview?.routes || []" :key="idx">
              <td class="px-3.5 py-2 font-mono">{{ rt.destination }}</td>
              <td class="px-3.5 py-2 font-mono text-sky-300">{{ rt.gateway }}</td>
              <td class="px-3.5 py-2 font-mono text-slate-400">{{ rt.netmask }}</td>
              <td class="px-3.5 py-2 font-mono">{{ rt.metric }}</td>
              <td class="px-3.5 py-2 font-mono">{{ rt.interface }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- EDIT SERVICE ORDER MODAL (ref-059) -->
    <div v-if="showServiceOrderModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="showServiceOrderModal = false">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <div class="flex items-center justify-between border-b border-slate-800 pb-2.5">
          <h4 class="text-sm font-semibold">Edit Service Order</h4>
          <button type="button" class="text-slate-400 hover:text-white cursor-pointer" @click="showServiceOrderModal = false"><X class="h-4 w-4" /></button>
        </div>
        <p class="text-[11px] text-slate-400">
          Interfaces appear in native Linux kernel order. Select the preferred default gateway interface:
        </p>
        <div class="rounded-xl border border-slate-800 overflow-hidden">
          <table class="w-full text-left">
            <thead class="bg-slate-950 text-slate-400">
              <tr><th class="px-3 py-2">Default</th><th class="px-3 py-2">Network Interface</th><th class="px-3 py-2">Gateway</th></tr>
            </thead>
            <tbody class="divide-y divide-slate-800">
              <tr v-for="nic in overview?.interfaces || []" :key="nic.name">
                <td class="px-3 py-2">
                  <input v-model="draftConfig.default_gateway_interface" type="radio" :value="nic.name" class="accent-[#0077e6]" />
                </td>
                <td class="px-3 py-2 font-medium">{{ nic.name }}</td>
                <td class="px-3 py-2 font-mono text-sky-300">{{ nic.gateway || '--' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="flex justify-end gap-2">
          <ActionButton @click="showServiceOrderModal = false">Cancel</ActionButton>
          <ActionButton variant="primary" @click="showServiceOrderModal = false">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- EDIT INTERFACE MODAL (3 tabs: IPv4 / IPv6 / 802.1X — ref-061..063) -->
    <div v-if="editIfaceModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="editIfaceModal = null">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <div class="flex items-center justify-between border-b border-slate-800 pb-2.5">
          <h4 class="text-sm font-semibold">Edit {{ editIfaceModal.iface.name }}</h4>
          <button type="button" class="text-slate-400 hover:text-white cursor-pointer" @click="editIfaceModal = null"><X class="h-4 w-4" /></button>
        </div>

        <div class="flex gap-2 border-b border-slate-800 pb-2">
          <button
            v-for="tab in ([
              { id: 'ipv4', label: 'IPv4' },
              { id: 'ipv6', label: 'IPv6' },
              { id: '8021x', label: '802.1X' },
              ...((editIfaceModal.iface.kind === 'bond' || editIfaceModal.iface.kind === 'bridge') ? [{ id: 'virtual', label: editIfaceModal.iface.kind === 'bond' ? 'Bond Members' : 'Bridge Ports' }] : []),
            ] as const)"
            :key="tab.id"
            type="button"
            class="px-3 py-1 border-b-2 font-medium cursor-pointer"
            :class="editIfaceModal.tab === tab.id ? 'border-[#0077e6] text-[#0077e6]' : 'border-transparent text-slate-400'"
            @click="editIfaceModal.tab = tab.id as 'ipv4' | 'ipv6' | '8021x' | 'virtual'"
          >
            {{ tab.label }}
          </button>
        </div>

        <!-- IPv4 -->
        <div v-if="editIfaceModal.tab === 'ipv4'" class="space-y-3">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.ipv4_mode" type="radio" value="dhcp" class="accent-[#0077e6]" />
            <span>Get network configuration automatically (DHCP)</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.ipv4_mode" type="radio" value="manual" class="accent-[#0077e6]" />
            <span>Use manual configuration</span>
          </label>
          <div class="grid sm:grid-cols-[140px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">IP address:</label>
            <input v-model="editIfaceModal.iface.ipv4_address" :disabled="editIfaceModal.iface.ipv4_mode !== 'manual'" type="text" placeholder="192.168.131.67" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">Subnet mask:</label>
            <input v-model="editIfaceModal.iface.ipv4_netmask" :disabled="editIfaceModal.iface.ipv4_mode !== 'manual'" type="text" placeholder="255.255.255.0" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">Gateway:</label>
            <input v-model="editIfaceModal.iface.ipv4_gateway" :disabled="editIfaceModal.iface.ipv4_mode !== 'manual'" type="text" placeholder="192.168.131.1" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">DNS Server:</label>
            <input v-model="editIfaceModal.iface.ipv4_dns" :disabled="editIfaceModal.iface.ipv4_mode !== 'manual'" type="text" placeholder="1.1.1.1" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.set_default_gateway" type="checkbox" class="accent-[#0077e6]" />
            <span>Set as default gateway</span>
          </label>
          <div class="grid sm:grid-cols-[200px_1fr] items-center gap-2">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="editIfaceModal.iface.manual_mtu" type="checkbox" class="accent-[#0077e6]" />
              <span>Set MTU value manually</span>
            </label>
            <input v-model.number="editIfaceModal.iface.mtu" :disabled="!editIfaceModal.iface.manual_mtu" type="number" min="576" max="9000" class="w-32 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
          </div>
          <div class="grid sm:grid-cols-[200px_1fr] items-center gap-2">
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="editIfaceModal.iface.vlan_enabled" type="checkbox" class="accent-[#0077e6]" />
              <span>Enable VLAN (802.1Q)</span>
            </label>
            <input v-model.number="editIfaceModal.iface.vlan_id" :disabled="!editIfaceModal.iface.vlan_enabled" type="number" min="1" max="4094" placeholder="VLAN ID (1-4094)" class="w-40 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
          </div>
        </div>

        <!-- IPv6 -->
        <div v-else-if="editIfaceModal.tab === 'ipv6'" class="space-y-3">
          <div class="grid sm:grid-cols-[160px_1fr] items-center gap-2">
            <label class="text-slate-300">IPv6 setup:</label>
            <select v-model="editIfaceModal.iface.ipv6_mode" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option value="off">Off</option>
              <option value="auto">Automatic (SLAAC / DHCPv6)</option>
              <option value="manual">Manual</option>
            </select>
            <label class="text-slate-400">IPv6 address:</label>
            <input v-model="editIfaceModal.iface.ipv6_address" :disabled="editIfaceModal.iface.ipv6_mode !== 'manual'" type="text" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">Prefix length:</label>
            <input v-model.number="editIfaceModal.iface.ipv6_prefix_len" :disabled="editIfaceModal.iface.ipv6_mode !== 'manual'" type="number" min="1" max="128" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">Default gateway:</label>
            <input v-model="editIfaceModal.iface.ipv6_gateway" :disabled="editIfaceModal.iface.ipv6_mode !== 'manual'" type="text" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
            <label class="text-slate-400">Preferred DNS server:</label>
            <input v-model="editIfaceModal.iface.ipv6_dns" :disabled="editIfaceModal.iface.ipv6_mode !== 'manual'" type="text" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono disabled:opacity-40" />
          </div>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.ipv6_default_gateway" type="checkbox" class="accent-[#0077e6]" />
            <span>Set as default gateway</span>
          </label>
        </div>

        <!-- 802.1X -->
        <div v-else-if="editIfaceModal.tab === '8021x'" class="space-y-3">
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.dot1x_enabled" type="checkbox" class="accent-[#0077e6]" />
            <span>Enable 802.1X authentication</span>
          </label>
          <div class="grid sm:grid-cols-[140px_1fr] items-center gap-2 pl-5">
            <label class="text-slate-400">Authentication:</label>
            <select v-model="editIfaceModal.iface.dot1x_auth" :disabled="!editIfaceModal.iface.dot1x_enabled" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 disabled:opacity-40">
              <option value="auto">Auto</option>
              <option value="eap-peap">PEAP</option>
              <option value="eap-ttls">TTLS</option>
              <option value="eap-md5">MD5</option>
            </select>
            <label class="text-slate-400">Username:</label>
            <input v-model="editIfaceModal.iface.dot1x_username" :disabled="!editIfaceModal.iface.dot1x_enabled" type="text" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 disabled:opacity-40" />
            <label class="text-slate-400">Password:</label>
            <input v-model="editIfaceModal.iface.dot1x_password" :disabled="!editIfaceModal.iface.dot1x_enabled" type="password" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 disabled:opacity-40" />
          </div>
          <div class="text-[11px] text-slate-400">
            Status: <span class="font-mono text-slate-200">{{ editIfaceModal.iface.dot1x_enabled ? 'Configured' : 'Disabled' }}</span>
          </div>
        </div>

        <!-- Bond Members / Bridge Ports -->
        <div v-else class="space-y-3">
          <label v-if="editIfaceModal.iface.kind === 'bond'" class="block space-y-1">
            <span class="text-slate-300">Link Aggregation Mode</span>
            <select v-model="editIfaceModal.iface.bond_mode" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option v-for="m in BOND_MODES" :key="m.id" :value="m.id">{{ m.label }}</option>
            </select>
          </label>
          <div class="space-y-1.5">
            <div class="text-slate-300">Member Interfaces {{ editIfaceModal.iface.kind === 'bond' ? '(min 2)' : '(min 1)' }}</div>
            <div class="rounded-xl border border-slate-800 divide-y divide-slate-800 max-h-44 overflow-y-auto">
              <label
                v-for="cand in physicalMemberCandidates.filter((c) => c.name !== editIfaceModal?.iface.name)"
                :key="cand.name"
                class="flex items-center justify-between px-3 py-2 cursor-pointer hover:bg-black/15"
              >
                <span class="flex items-center gap-2">
                  <input
                    type="checkbox"
                    :checked="(editIfaceModal.iface.slaves || []).includes(cand.name)"
                    class="accent-[#0077e6]"
                    @change="toggleEditIfaceSlave(cand.name)"
                  />
                  <span class="font-mono font-medium">{{ cand.name }}</span>
                </span>
                <span class="font-mono text-slate-400">{{ cand.mac }}</span>
              </label>
            </div>
          </div>
        </div>

        <div class="flex justify-end gap-2 pt-2 border-t border-slate-800">
          <ActionButton @click="editIfaceModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" @click="saveEditIfaceModal">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- CREATE BOND / BRIDGE MODAL -->
    <div v-if="createVirtualModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="createVirtualModal = null">
      <div class="w-full max-w-lg rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <div class="flex items-center justify-between border-b border-slate-800 pb-2.5">
          <h4 class="text-sm font-semibold">{{ createVirtualModal.kind === 'bond' ? 'Create Bond' : 'Create Bridge' }}</h4>
          <button type="button" class="text-slate-400 hover:text-white cursor-pointer" @click="createVirtualModal = null"><X class="h-4 w-4" /></button>
        </div>
        <div class="space-y-3">
          <label class="block space-y-1">
            <span class="text-slate-300">Interface Name</span>
            <input v-model="createVirtualModal.name" type="text" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" />
          </label>
          <label v-if="createVirtualModal.kind === 'bond'" class="block space-y-1">
            <span class="text-slate-300">Link Aggregation Mode</span>
            <select v-model="createVirtualModal.bond_mode" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
              <option v-for="m in BOND_MODES" :key="m.id" :value="m.id">{{ m.label }}</option>
            </select>
          </label>
          <div class="space-y-1.5">
            <div class="text-slate-300">Select Member Interfaces {{ createVirtualModal.kind === 'bond' ? '(min 2)' : '(min 1)' }}</div>
            <div class="rounded-xl border border-slate-800 divide-y divide-slate-800 max-h-40 overflow-y-auto">
              <label v-for="nic in physicalMemberCandidates" :key="nic.name" class="flex items-center justify-between px-3 py-2 cursor-pointer hover:bg-black/15">
                <span class="flex items-center gap-2">
                  <input type="checkbox" :checked="createVirtualModal.slaves.includes(nic.name)" @change="toggleVirtualSlave(nic.name)" class="accent-[#0077e6]" />
                  <span class="font-mono font-medium">{{ nic.name }}</span>
                </span>
                <span class="font-mono text-slate-400">{{ nic.mac }}</span>
              </label>
            </div>
          </div>
          <div class="flex items-center gap-4">
            <label class="flex items-center gap-1.5"><input v-model="createVirtualModal.ipv4_mode" type="radio" value="dhcp" class="accent-[#0077e6]" /> <span>DHCP</span></label>
            <label class="flex items-center gap-1.5"><input v-model="createVirtualModal.ipv4_mode" type="radio" value="manual" class="accent-[#0077e6]" /> <span>Manual IP</span></label>
          </div>
          <div v-if="createVirtualModal.ipv4_mode === 'manual'" class="grid sm:grid-cols-3 gap-2">
            <input v-model="createVirtualModal.ipv4_address" placeholder="IP address" class="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono" />
            <input v-model="createVirtualModal.ipv4_netmask" placeholder="255.255.255.0" class="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono" />
            <input v-model="createVirtualModal.ipv4_gateway" placeholder="Gateway" class="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 font-mono" />
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2 border-t border-slate-800">
          <ActionButton @click="createVirtualModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" @click="saveCreateVirtual">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- CREATE STATIC ROUTE MODAL -->
    <div v-if="routeModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="routeModal = null">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl">
        <div class="flex items-center justify-between border-b border-slate-800 pb-2">
          <h4 class="text-sm font-semibold">Create Static Route</h4>
          <button type="button" class="text-slate-400 hover:text-white cursor-pointer" @click="routeModal = null"><X class="h-4 w-4" /></button>
        </div>
        <label class="block space-y-1"><span class="text-slate-300">Network Destination</span><input v-model="routeModal.destination" placeholder="10.20.0.0" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" /></label>
        <label class="block space-y-1"><span class="text-slate-300">Netmask</span><input v-model="routeModal.netmask" placeholder="255.255.0.0" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" /></label>
        <label class="block space-y-1"><span class="text-slate-300">Gateway</span><input v-model="routeModal.gateway" placeholder="192.168.131.1" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" /></label>
        <div class="grid grid-cols-2 gap-2">
          <label class="block space-y-1">
            <span class="text-slate-300">Interface</span>
            <select v-model="routeModal.interface" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono">
              <option v-for="nic in overview?.interfaces || []" :key="nic.name" :value="nic.name">{{ nic.name }}</option>
            </select>
          </label>
          <label class="block space-y-1"><span class="text-slate-300">Metric</span><input v-model.number="routeModal.metric" type="number" min="0" max="9999" class="w-full rounded border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono" /></label>
        </div>
        <div class="flex justify-end gap-2 pt-2 border-t border-slate-800">
          <ActionButton @click="routeModal = null">Cancel</ActionButton>
          <ActionButton variant="primary" @click="saveRouteModal">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- ADVANCED DNS / PROXY INFO MODALS -->
    <div v-if="showDnsAdvancedModal || showProxyAdvancedModal" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4" @click.self="showDnsAdvancedModal = false; showProxyAdvancedModal = false">
      <div class="w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-3 text-xs shadow-2xl">
        <h4 class="text-sm font-semibold">{{ showDnsAdvancedModal ? 'DNS Advanced Settings' : 'Proxy Advanced Settings' }}</h4>
        <p class="text-slate-400 leading-relaxed">
          {{
            showDnsAdvancedModal
              ? 'Manual DNS entries override DHCP resolvers across /etc/resolv.conf and are persisted inside encrypted vault.luks.'
              : 'HTTP/HTTPS outbound proxy settings are applied to system updates, repositories, and background fetchers.'
          }}
        </p>
        <div class="flex justify-end">
          <ActionButton variant="primary" @click="showDnsAdvancedModal = false; showProxyAdvancedModal = false">OK</ActionButton>
        </div>
      </div>
    </div>

    <!-- 30-SECOND SAFE ROLLBACK CONFIRMATION MODAL -->
    <div v-if="pendingModal" class="fixed inset-0 z-[70] flex items-center justify-center bg-slate-950/80 p-4">
      <div class="w-full max-w-md rounded-2xl border border-amber-500/50 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
        <div class="flex items-start gap-3">
          <AlertTriangle class="h-5 w-5 text-amber-400 shrink-0 mt-0.5" />
          <div class="space-y-1">
            <h4 class="text-sm font-semibold text-amber-200">Confirm Network Connectivity</h4>
            <p class="text-slate-300 leading-relaxed">
              Network changes were applied. Confirm reachability within
              <span class="font-mono font-bold text-amber-300">{{ pendingModal.remaining_sec }}s</span>
              or PUQ-NAS will automatically revert to the previous working network configuration.
            </p>
          </div>
        </div>
        <div class="flex justify-end gap-2 border-t border-slate-800 pt-3">
          <ActionButton @click="rollbackPendingChange">
            <RotateCcw class="h-3.5 w-3.5" /> Revert Now
          </ActionButton>
          <ActionButton variant="primary" :loading="saving" @click="confirmPendingChange">
            Confirm &amp; Keep Settings
          </ActionButton>
        </div>
      </div>
    </div>
  </div>
</template>
