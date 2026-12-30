<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { pushSuccess } from '../desktop/useToastStore'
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
import {
  areNormalizedInterfacesEqual,
  buildEnslavedMap,
  buildNormalizedNetworkBaseline,
  cloneNormalizedNetworkConfig,
  diffNetworkConfigs,
} from '../desktop/networkUtils'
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
watch(okMsg, (v) => {
  if (v) {
    pushSuccess(v, 'Network')
    okMsg.value = null
  }
})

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
  bond_xmit_hash_policy: string
  bond_lacp_rate: string
  slaves: string[]
  vlan_filtering: boolean
  move_ip_from_slave: boolean
  ipv4_mode: 'dhcp' | 'manual' | 'none'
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
  deadline_ms: number
  status: 'checking' | 'reachable' | 'reconnecting'
} | null>(null)
const confirmingPending = ref(false)
const revertingPending = ref(false)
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
  displayInterfaces.value.find((i) => i.name === selectedIfaceName.value) || null,
)

const physicalMemberCandidates = computed(() =>
  displayInterfaces.value.filter((i) => i.kind === 'physical' || i.kind === 'bond'),
)

const baselineConfig = ref<NetworkConfig | null>(null)

const stagedSummary = computed(() => diffNetworkConfigs(baselineConfig.value, draftConfig.value))

const displayInterfaces = computed<LiveInterfaceInfo[]>(() => {
  const liveList = overview.value?.interfaces || []
  const liveMap = new Map(liveList.map((i) => [i.name, i]))
  const baseNames = new Set((overview.value?.config.interfaces || []).map((i) => i.name))
  const draftMap = new Map((draftConfig.value.interfaces || []).map((i) => [i.name, i]))

  const out: LiveInterfaceInfo[] = []
  for (const live of liveList) {
    const dCfg = draftMap.get(live.name)
    if ((live.kind === 'bridge' || live.kind === 'bond') && !dCfg) {
      // Staged deletion: hide from active list
      continue
    }
    if (dCfg) {
      out.push({
        ...live,
        config: dCfg,
        mtu: dCfg.manual_mtu && dCfg.mtu ? dCfg.mtu : live.mtu,
        is_default_gw: draftConfig.value.default_gateway_interface
          ? draftConfig.value.default_gateway_interface === live.name
          : live.is_default_gw,
      })
    } else {
      out.push(live)
    }
  }
  for (const dCfg of draftConfig.value.interfaces || []) {
    if (!liveMap.has(dCfg.name)) {
      out.push({
        name: dCfg.name,
        index: 999,
        mac: '',
        state: 'down',
        mtu: dCfg.mtu || 1500,
        speed_mbps: 0,
        kind: dCfg.kind,
        ipv4: dCfg.ipv4_mode === 'manual' && dCfg.ipv4_address ? [`${dCfg.ipv4_address}`] : [],
        ipv6: [],
        is_default_gw: Boolean(dCfg.set_default_gateway),
        configured: true,
        config: dCfg,
      })
    }
  }
  void baseNames
  return out
})

function ifaceStageStatus(name: string): '' | 'new' | 'modified' {
  const baseIfaces = baselineConfig.value?.interfaces || []
  const draftIfaces = draftConfig.value.interfaces || []
  const base = baseIfaces.find((i) => i.name === name)
  const draft = draftIfaces.find((i) => i.name === name)
  if (!base && draft) return 'new'
  if (base && draft) {
    const baseEnslaved = buildEnslavedMap(baseIfaces)
    const draftEnslaved = buildEnslavedMap(draftIfaces)
    if (!areNormalizedInterfacesEqual(base, draft, baseEnslaved, draftEnslaved)) return 'modified'
  }
  return ''
}

function slaveParentName(name: string): string {
  for (const iface of draftConfig.value.interfaces || []) {
    if ((iface.kind === 'bridge' || iface.kind === 'bond') && (iface.slaves || []).includes(name)) {
      return iface.name
    }
  }
  return ''
}

function ipv4ToInt(ip: string): number | null {
  const parts = ip.trim().split('.')
  if (parts.length !== 4) return null
  let out = 0
  for (const p of parts) {
    const n = Number(p)
    if (!Number.isInteger(n) || n < 0 || n > 255) return null
    out = ((out << 8) | n) >>> 0
  }
  return out
}

const overlappingSubnets = computed<string[]>(() => {
  const buckets = new Map<string, string[]>()
  for (const nic of displayInterfaces.value) {
    if (slaveParentName(nic.name)) continue
    if (nic.config.ipv4_mode === 'none') continue
    const ipStr = nic.config.ipv4_mode === 'manual' ? (nic.config.ipv4_address || '') : (nic.ipv4?.[0]?.split('/')[0] || '')
    const maskStr = nic.config.ipv4_mode === 'manual' ? (nic.config.ipv4_netmask || '255.255.255.0') : (nic.netmask || '255.255.255.0')
    const ipInt = ipv4ToInt(ipStr)
    const maskInt = ipv4ToInt(maskStr)
    if (ipInt === null || maskInt === null) continue
    const netInt = (ipInt & maskInt) >>> 0
    const key = `${(netInt >>> 24) & 255}.${(netInt >>> 16) & 255}.${(netInt >>> 8) & 255}.${netInt & 255}/${maskStr}`
    const arr = buckets.get(key) || []
    arr.push(nic.name)
    buckets.set(key, arr)
  }
  const warnings: string[] = []
  for (const [subnet, names] of buckets.entries()) {
    if (names.length >= 2) {
      warnings.push(`${subnet} (${names.join(', ')})`)
    }
  }
  return warnings
})

function cloneConfig(c: NetworkConfig): NetworkConfig {
  return cloneNormalizedNetworkConfig(c)
}

async function loadNetwork(silent = false) {
  if (!silent) loading.value = true
  errMsg.value = null
  try {
    const res = await fetch('/api/v1/system/network', { cache: 'no-store' })
    const body = (await res.json()) as NetworkOverview & { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    overview.value = body
    const base = buildNormalizedNetworkBaseline(body)
    baselineConfig.value = base
    draftConfig.value = cloneNormalizedNetworkConfig(base)
    if (body.pending_confirm && body.pending_id) {
      startRollbackCountdown(body.pending_id, body.rollback_seconds || 30)
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to load network configuration'
  } finally {
    if (!silent) loading.value = false
  }
}

function resetDraft() {
  if (baselineConfig.value) {
    draftConfig.value = cloneNormalizedNetworkConfig(baselineConfig.value)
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
  const sec = Math.max(1, seconds)
  pendingModal.value = {
    pending_id: pendingId,
    remaining_sec: sec,
    deadline_ms: Date.now() + sec * 1000,
    status: 'checking',
  }
  countdownTimer = window.setInterval(() => {
    if (!pendingModal.value) {
      stopRollbackTimers()
      return
    }
    const rem = Math.max(0, Math.ceil((pendingModal.value.deadline_ms - Date.now()) / 1000))
    pendingModal.value.remaining_sec = rem
    if (rem <= 0) {
      stopRollbackTimers()
      pendingModal.value = null
      errMsg.value = 'Network confirmation timed out (30s). Settings were automatically rolled back to keep the appliance reachable.'
      void loadNetwork(true)
    }
  }, 250)

  probeTimer = window.setInterval(async () => {
    if (!pendingModal.value || confirmingPending.value || revertingPending.value) return
    try {
      const res = await fetch('/api/v1/system/network', { cache: 'no-store' })
      if (!res.ok) {
        if (pendingModal.value) pendingModal.value.status = 'reconnecting'
        return
      }
      const body = (await res.json()) as NetworkOverview
      if (!pendingModal.value) return
      if (!body.pending_confirm) {
        stopRollbackTimers()
        pendingModal.value = null
        await loadNetwork(true)
        emit('refresh')
        return
      }
      pendingModal.value.status = 'reachable'
      if (body.pending_id === pendingModal.value.pending_id && body.rollback_seconds && body.rollback_seconds > 0) {
        pendingModal.value.deadline_ms = Date.now() + body.rollback_seconds * 1000
      }
    } catch {
      if (pendingModal.value) pendingModal.value.status = 'reconnecting'
    }
  }, 2000)
}

async function applyNetworkConfig(cfg: NetworkConfig, requireConfirm: boolean) {
  saving.value = true
  errMsg.value = null
  okMsg.value = null
  try {
    let body: (NetworkApplyResult & { error?: string }) | null = null
    try {
      const res = await fetch('/api/v1/system/network', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ config: cfg, require_confirm: requireConfirm }),
      })
      body = (await res.json()) as NetworkApplyResult & { error?: string }
      if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    } catch (netErr) {
      if (requireConfirm && netErr instanceof TypeError) {
        for (let attempt = 0; attempt < 5; attempt++) {
          await new Promise((r) => window.setTimeout(r, 1000))
          try {
            const ovRes = await fetch('/api/v1/system/network', { cache: 'no-store' })
            if (ovRes.ok) {
              const ov = (await ovRes.json()) as NetworkOverview
              if (ov.pending_confirm && ov.pending_id) {
                startRollbackCountdown(ov.pending_id, ov.rollback_seconds || 30)
                return
              }
            }
          } catch {
            // keep polling during bridge/DHCP switchover
          }
        }
      }
      throw netErr
    }

    if (body?.pending_confirm && body.pending_id) {
      startRollbackCountdown(body.pending_id, body.rollback_seconds || 30)
    } else {
      okMsg.value = body?.message || 'Network settings saved and applied.'
      await loadNetwork(true)
      emit('refresh')
    }
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to apply network settings'
  } finally {
    saving.value = false
  }
}

async function confirmPendingChange() {
  if (!pendingModal.value || confirmingPending.value || revertingPending.value) return
  const pid = pendingModal.value.pending_id
  confirmingPending.value = true
  try {
    const res = await fetch('/api/v1/system/network/confirm', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    stopRollbackTimers()
    pendingModal.value = null
    okMsg.value = 'Network reachability verified and configuration permanently saved.'
    await loadNetwork(true)
    emit('refresh')
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to confirm network changes'
  } finally {
    confirmingPending.value = false
  }
}

async function rollbackPendingChange() {
  if (!pendingModal.value || confirmingPending.value || revertingPending.value) return
  const pid = pendingModal.value.pending_id
  revertingPending.value = true
  try {
    const res = await fetch('/api/v1/system/network/rollback', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pending_id: pid }),
    })
    const body = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`)
    stopRollbackTimers()
    pendingModal.value = null
    okMsg.value = 'Network configuration reverted to previous working state.'
    await loadNetwork(true)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Failed to roll back network settings'
  } finally {
    revertingPending.value = false
  }
}

function toggleExpandIface(name: string) {
  expandedIfaces.value[name] = !expandedIfaces.value[name]
}

function cidrToNetmask(cidr?: string): string {
  if (!cidr || !cidr.includes('/')) return ''
  const bits = Number(cidr.split('/')[1])
  if (!Number.isInteger(bits) || bits < 0 || bits > 32) return ''
  const mask = bits === 0 ? 0 : (~0 << (32 - bits)) >>> 0
  return [(mask >>> 24) & 255, (mask >>> 16) & 255, (mask >>> 8) & 255, mask & 255].join('.')
}

function openEditIfaceModal(live: LiveInterfaceInfo) {
  const existing = draftConfig.value.interfaces.find((i) => i.name === live.name)
  const base: NetworkInterfaceConfig = existing
    ? { ...existing, slaves: [...(existing.slaves || [])] }
    : {
        ...live.config,
        name: live.name,
        kind: live.kind === 'virtual' ? 'physical' : live.kind,
        bond_mode: live.config.bond_mode || (live.kind === 'bond' ? '802.3ad' : undefined),
        ipv4_mode: live.config.ipv4_mode || 'dhcp',
        ipv4_address: live.config.ipv4_address || '',
        ipv4_netmask: live.config.ipv4_netmask || '',
        ipv4_gateway: live.config.ipv4_gateway || '',
        mtu: live.mtu || 1500,
        ipv6_mode: live.config.ipv6_mode || 'off',
        dot1x_auth: live.config.dot1x_auth || 'auto',
        slaves: [...(live.config.slaves || [])],
      }
  if (!base.ipv4_address && live.ipv4?.[0]) {
    base.ipv4_address = live.ipv4[0].split('/')[0] || ''
  }
  if (!base.ipv4_netmask) {
    base.ipv4_netmask = live.netmask || cidrToNetmask(live.ipv4?.[0]) || '255.255.255.0'
  }
  if (!base.ipv4_gateway) {
    base.ipv4_gateway = live.gateway || (live.is_default_gw ? overview.value?.default_gateway || '' : '')
  }
  base.set_default_gateway =
    Boolean(base.set_default_gateway) ||
    draftConfig.value.default_gateway_interface === live.name ||
    (!draftConfig.value.default_gateway_interface && Boolean(live.is_default_gw))
  editIfaceModal.value = { tab: 'ipv4', iface: base }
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
  const edited = { ...editIfaceModal.value.iface, slaves: [...(editIfaceModal.value.iface.slaves || [])] }
  const idx = next.interfaces.findIndex((i) => i.name === edited.name)
  if (idx >= 0) {
    next.interfaces[idx] = edited
  } else {
    next.interfaces.push(edited)
  }
  const currentGW = next.default_gateway_interface
  const currentGWIsEnslaved = currentGW
    ? next.interfaces.some((p) => (p.kind === 'bridge' || p.kind === 'bond') && (p.slaves || []).includes(currentGW))
    : false
  if (
    edited.set_default_gateway ||
    (edited.ipv4_mode === 'manual' && edited.ipv4_gateway?.trim() && (!currentGW || currentGWIsEnslaved))
  ) {
    edited.set_default_gateway = true
    next.default_gateway_interface = edited.name
  }
  if ((edited.kind === 'bridge' || edited.kind === 'bond') && edited.slaves.length > 0) {
    for (const sName of edited.slaves) {
      const sIface = next.interfaces.find((i) => i.name === sName)
      if (sIface) {
        if (sIface.set_default_gateway || next.default_gateway_interface === sName) {
          edited.set_default_gateway = true
          next.default_gateway_interface = edited.name
          sIface.set_default_gateway = false
        }
        sIface.ipv4_mode = 'none'
        sIface.ipv4_address = ''
        sIface.ipv4_netmask = ''
        sIface.ipv4_gateway = ''
      }
    }
  }
  draftConfig.value = next
  editIfaceModal.value = null
}

function openCreateVirtual(kind: 'bond' | 'bridge') {
  showCreateMenu.value = false
  const prefix = kind === 'bond' ? 'bond' : 'vmbr'
  const existingNames = new Set(displayInterfaces.value.map((i) => i.name))
  let num = 0
  while (existingNames.has(`${prefix}${num}`)) num += 1
  createVirtualModal.value = {
    kind,
    name: `${prefix}${num}`,
    bond_mode: '802.3ad',
    bond_xmit_hash_policy: 'layer2+3',
    bond_lacp_rate: 'fast',
    slaves: [],
    vlan_filtering: true,
    move_ip_from_slave: true,
    ipv4_mode: kind === 'bridge' ? 'dhcp' : 'dhcp',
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
  if (createVirtualModal.value.move_ip_from_slave && createVirtualModal.value.slaves.length > 0) {
    const primarySlave = displayInterfaces.value.find((i) => i.name === createVirtualModal.value!.slaves[0])
    if (primarySlave) {
      const liveAddr = primarySlave.ipv4?.[0]?.split('/')[0] || ''
      const addr = primarySlave.config.ipv4_address || liveAddr
      if ((primarySlave.config.ipv4_mode === 'manual' || Boolean(addr)) && addr) {
        createVirtualModal.value.ipv4_mode = 'manual'
        createVirtualModal.value.ipv4_address = addr
        createVirtualModal.value.ipv4_netmask =
          primarySlave.config.ipv4_netmask || primarySlave.netmask || cidrToNetmask(primarySlave.ipv4?.[0]) || '255.255.255.0'
        createVirtualModal.value.ipv4_gateway =
          primarySlave.config.ipv4_gateway || primarySlave.gateway || (primarySlave.is_default_gw ? overview.value?.default_gateway || '' : '')
      } else {
        createVirtualModal.value.ipv4_mode = 'dhcp'
      }
    }
  }
}

function saveCreateVirtual() {
  const vm = createVirtualModal.value
  if (!vm) return
  const next = cloneConfig(draftConfig.value)
  const newName = vm.name.trim()
  let setDefaultGW = Boolean(vm.ipv4_mode === 'manual' && vm.ipv4_gateway.trim())
  if (vm.slaves.length > 0) {
    for (const sName of vm.slaves) {
      const sIface = next.interfaces.find((i) => i.name === sName)
      if (sIface) {
        if (sIface.set_default_gateway || next.default_gateway_interface === sName) {
          setDefaultGW = true
          sIface.set_default_gateway = false
        }
        if (vm.move_ip_from_slave) {
          sIface.ipv4_mode = 'none'
          sIface.ipv4_address = ''
          sIface.ipv4_netmask = ''
          sIface.ipv4_gateway = ''
        }
      }
    }
    if (setDefaultGW) {
      next.default_gateway_interface = newName
    }
  }
  next.interfaces.push({
    name: newName,
    kind: vm.kind,
    bond_mode: vm.kind === 'bond' ? vm.bond_mode : undefined,
    bond_xmit_hash_policy: vm.kind === 'bond' ? vm.bond_xmit_hash_policy : undefined,
    bond_lacp_rate: vm.kind === 'bond' && vm.bond_mode === '802.3ad' ? vm.bond_lacp_rate : undefined,
    slaves: [...vm.slaves],
    vlan_filtering: vm.kind === 'bridge' ? vm.vlan_filtering : undefined,
    ipv4_mode: vm.ipv4_mode,
    ipv4_address: vm.ipv4_mode === 'manual' ? vm.ipv4_address.trim() : '',
    ipv4_netmask: vm.ipv4_mode === 'manual' ? vm.ipv4_netmask.trim() : '',
    ipv4_gateway: vm.ipv4_mode === 'manual' ? vm.ipv4_gateway.trim() : '',
    set_default_gateway: setDefaultGW,
    mtu: 1500,
    ipv6_mode: 'off',
  })
  draftConfig.value = next
  createVirtualModal.value = null
}

function deleteSelectedVirtualInterface() {
  const live = selectedLiveIface.value
  if (!live || (live.kind !== 'bond' && live.kind !== 'bridge')) return
  const next = cloneConfig(draftConfig.value)
  const target = next.interfaces.find((i) => i.name === live.name)
  if (target && target.slaves?.length) {
    const firstSlave = next.interfaces.find((i) => i.name === target.slaves![0])
    if (firstSlave && (target.ipv4_mode === 'manual' || target.set_default_gateway)) {
      firstSlave.ipv4_mode = target.ipv4_mode
      firstSlave.ipv4_address = target.ipv4_address
      firstSlave.ipv4_netmask = target.ipv4_netmask
      firstSlave.ipv4_gateway = target.ipv4_gateway
      firstSlave.set_default_gateway = target.set_default_gateway
      if (next.default_gateway_interface === target.name) {
        next.default_gateway_interface = firstSlave.name
      }
    }
  }
  next.interfaces = next.interfaces.filter((i) => i.name !== live.name)
  if (next.default_gateway_interface === live.name) {
    next.default_gateway_interface = ''
  }
  draftConfig.value = next
  selectedIfaceName.value = ''
}

function openAddRouteModal() {
  const defNic = overview.value?.default_gw_dev || displayInterfaces.value[0]?.name || ''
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

function saveRouteModal() {
  if (!routeModal.value) return
  const next = cloneConfig(draftConfig.value)
  next.static_routes.push({ ...routeModal.value })
  draftConfig.value = next
  routeModal.value = null
}

function removeStaticRoute(id: string) {
  const next = cloneConfig(draftConfig.value)
  next.static_routes = next.static_routes.filter((r) => r.id !== id)
  draftConfig.value = next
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

    <!-- Staged Unapplied Network Changes Banner (visible across all tabs) -->
    <div
      v-if="stagedSummary.dirty"
      class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs"
    >
      <div class="flex flex-wrap items-center gap-2 min-w-0">
        <AlertTriangle class="h-4 w-4 text-amber-400 shrink-0" />
        <span class="font-semibold text-amber-200">Unapplied network changes ({{ stagedSummary.items.length }}):</span>
        <span
          v-for="item in stagedSummary.items"
          :key="item"
          class="rounded bg-amber-500/20 px-2 py-0.5 text-[11px] font-mono text-amber-200"
        >
          {{ item }}
        </span>
      </div>
      <div class="flex items-center gap-2 shrink-0">
        <ActionButton size="xs" :disabled="saving" @click="resetDraft">Revert Changes</ActionButton>
        <ActionButton size="xs" variant="primary" :loading="saving" @click="applyNetworkConfig(draftConfig, true)">Apply Changes</ActionButton>
      </div>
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
        <ActionButton :disabled="!stagedSummary.dirty || saving" @click="resetDraft">Revert Changes</ActionButton>
        <ActionButton variant="primary" :disabled="!stagedSummary.dirty" :loading="saving" @click="applyNetworkConfig(draftConfig, true)">Apply Changes</ActionButton>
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

      <div
        v-if="overlappingSubnets.length"
        class="rounded-xl border border-amber-500/40 bg-amber-500/10 px-3.5 py-2 text-xs text-amber-200"
      >
        Overlapping IPv4 subnet detected across multiple interfaces:
        <span class="font-mono font-semibold">{{ overlappingSubnets.join('; ') }}</span>.
        Source-based policy routing and strict ARP isolation are automatically applied.
      </div>

      <div class="space-y-2">
        <div
          v-for="nic in displayInterfaces"
          :key="nic.name"
          class="rounded-xl border transition cursor-pointer overflow-hidden"
          :class="selectedIfaceName === nic.name ? 'border-[#0077e6] bg-sky-500/10' : 'border-slate-800 bg-slate-950/60 hover:border-slate-700'"
          @click="selectedIfaceName = nic.name"
          @dblclick="openEditIfaceModal(nic)"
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
                  <span v-if="ifaceStageStatus(nic.name) === 'new'" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">STAGED NEW</span>
                  <span v-else-if="ifaceStageStatus(nic.name) === 'modified'" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">STAGED</span>
                  <span v-if="slaveParentName(nic.name)" class="rounded bg-indigo-500/15 px-1.5 py-0.5 text-[10px] text-indigo-300">Port of {{ slaveParentName(nic.name) }}</span>
                </div>
                <div
                  class="text-[11px] font-medium"
                  :class="nic.state === 'up' ? 'text-emerald-400' : 'text-slate-500'"
                >
                  {{ nic.state === 'up' ? 'Connected' : ifaceStageStatus(nic.name) === 'new' ? 'Pending Apply' : 'Disconnected' }}
                  <span v-if="nic.config.slaves?.length" class="text-slate-400 font-normal ml-1">({{ nic.config.slaves.join(', ') }})</span>
                  <span v-if="nic.kind === 'bond' && nic.config.bond_mode === '802.3ad'" class="text-slate-400 font-normal ml-1.5">
                    · LACP {{ nic.bond_hash_policy || nic.config.bond_xmit_hash_policy || 'layer2+3' }}/{{ nic.bond_lacp_rate || nic.config.bond_lacp_rate || 'fast' }}
                    <template v-if="typeof nic.lacp_partner_count === 'number'">({{ nic.lacp_partner_count }} active)</template>
                  </span>
                  <span v-if="nic.config.ipv4_mode === 'dhcp' && nic.dhcp_lease_active" class="text-sky-400 font-normal ml-1.5">· DHCP Lease</span>
                </div>
              </div>
            </div>

            <div class="hidden sm:block text-left min-w-0">
              <div class="text-[11px] text-slate-400 uppercase">{{ nic.config.ipv4_mode || 'DHCP' }}</div>
              <div class="font-mono text-slate-100 truncate">
                {{ nic.config.ipv4_mode === 'manual' && nic.config.ipv4_address ? nic.config.ipv4_address : nic.config.ipv4_mode === 'none' ? '-- (L2 Bridge)' : (nic.ipv4?.length ? nic.ipv4.join(', ') : '--') }}
              </div>
            </div>

            <div class="flex items-center gap-1.5 justify-self-end" @click.stop>
              <ActionButton size="xs" @click="selectedIfaceName = nic.name; openEditIfaceModal(nic)">Edit</ActionButton>
              <ActionButton
                v-if="nic.kind === 'bond' || nic.kind === 'bridge'"
                size="xs"
                variant="danger"
                @click="selectedIfaceName = nic.name; deleteSelectedVirtualInterface()"
              >
                Delete
              </ActionButton>
              <button
                type="button"
                class="rounded p-1 hover:bg-black/15 text-slate-400 cursor-pointer"
                @click="toggleExpandIface(nic.name)"
              >
                <ChevronDown v-if="expandedIfaces[nic.name]" class="h-4 w-4" />
                <ChevronRight v-else class="h-4 w-4" />
              </button>
            </div>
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
              <tr v-for="nic in (displayInterfaces || []).filter((n) => !slaveParentName(n.name))" :key="nic.name">
                <td class="px-3 py-2">
                  <input v-model="draftConfig.default_gateway_interface" type="radio" :value="nic.name" class="accent-[#0077e6]" />
                </td>
                <td class="px-3 py-2 font-medium">{{ nic.name }}</td>
                <td class="px-3 py-2 font-mono text-sky-300">{{ nic.config.ipv4_gateway || nic.gateway || '--' }}</td>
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
          <div
            v-if="slaveParentName(editIfaceModal.iface.name)"
            class="rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-[11px] text-sky-300"
          >
            This interface is enslaved as a port of <span class="font-mono font-semibold">{{ slaveParentName(editIfaceModal.iface.name) }}</span>. Configure IPv4/Gateway settings on <span class="font-mono font-semibold">{{ slaveParentName(editIfaceModal.iface.name) }}</span> (or enable 802.1Q VLAN below).
          </div>
          <label class="flex items-center gap-2 cursor-pointer" :class="slaveParentName(editIfaceModal.iface.name) && !editIfaceModal.iface.vlan_enabled ? 'opacity-50' : ''">
            <input v-model="editIfaceModal.iface.ipv4_mode" :disabled="Boolean(slaveParentName(editIfaceModal.iface.name)) && !editIfaceModal.iface.vlan_enabled" type="radio" value="dhcp" class="accent-[#0077e6]" />
            <span>Get network configuration automatically (DHCP)</span>
          </label>
          <label class="flex items-center gap-2 cursor-pointer" :class="slaveParentName(editIfaceModal.iface.name) && !editIfaceModal.iface.vlan_enabled ? 'opacity-50' : ''">
            <input v-model="editIfaceModal.iface.ipv4_mode" :disabled="Boolean(slaveParentName(editIfaceModal.iface.name)) && !editIfaceModal.iface.vlan_enabled" type="radio" value="manual" class="accent-[#0077e6]" />
            <span>Use manual configuration</span>
          </label>
          <label v-if="editIfaceModal.iface.kind === 'bridge' || Boolean(slaveParentName(editIfaceModal.iface.name))" class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.ipv4_mode" type="radio" value="none" class="accent-[#0077e6]" />
            <span>No IPv4 address (L2 Port / Bridge Only)</span>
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
          <div v-if="editIfaceModal.iface.kind === 'bond' && (editIfaceModal.iface.bond_mode === '802.3ad' || editIfaceModal.iface.bond_mode === 'balance-xor')" class="grid grid-cols-2 gap-3">
            <label class="block space-y-1">
              <span class="text-slate-300">Transmit Hash Policy</span>
              <select v-model="editIfaceModal.iface.bond_xmit_hash_policy" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option value="layer2+3">layer2+3 (Recommended)</option>
                <option value="layer2">layer2</option>
                <option value="layer3+4">layer3+4</option>
              </select>
            </label>
            <label v-if="editIfaceModal.iface.bond_mode === '802.3ad'" class="block space-y-1">
              <span class="text-slate-300">LACP Rate</span>
              <select v-model="editIfaceModal.iface.bond_lacp_rate" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option value="fast">fast (1s)</option>
                <option value="slow">slow (30s)</option>
              </select>
            </label>
          </div>
          <label v-if="editIfaceModal.iface.kind === 'bridge'" class="flex items-center gap-2 cursor-pointer">
            <input v-model="editIfaceModal.iface.vlan_filtering" type="checkbox" class="accent-[#0077e6]" />
            <span>VLAN Aware (802.1Q bridge filtering)</span>
          </label>
          <div class="space-y-1.5">
            <div class="text-slate-300">Member Interfaces {{ editIfaceModal.iface.kind === 'bond' ? '(min 2)' : '(optional for L2 internal bridge)' }}</div>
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
          <div v-if="createVirtualModal.kind === 'bond' && (createVirtualModal.bond_mode === '802.3ad' || createVirtualModal.bond_mode === 'balance-xor')" class="grid grid-cols-2 gap-3">
            <label class="block space-y-1">
              <span class="text-slate-300">Transmit Hash Policy</span>
              <select v-model="createVirtualModal.bond_xmit_hash_policy" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option value="layer2+3">layer2+3 (Recommended)</option>
                <option value="layer2">layer2</option>
                <option value="layer3+4">layer3+4</option>
              </select>
            </label>
            <label v-if="createVirtualModal.bond_mode === '802.3ad'" class="block space-y-1">
              <span class="text-slate-300">LACP Rate</span>
              <select v-model="createVirtualModal.bond_lacp_rate" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5">
                <option value="fast">fast (1s)</option>
                <option value="slow">slow (30s)</option>
              </select>
            </label>
          </div>
          <div class="space-y-1.5">
            <div class="text-slate-300">Select Member Interfaces {{ createVirtualModal.kind === 'bond' ? '(min 2)' : '(optional for internal bridge)' }}</div>
            <div class="rounded-xl border border-slate-800 divide-y divide-slate-800 max-h-40 overflow-y-auto">
              <label v-for="nic in physicalMemberCandidates" :key="nic.name" class="flex items-center justify-between px-3 py-2 cursor-pointer hover:bg-black/15">
                <span class="flex items-center gap-2">
                  <input type="checkbox" :checked="createVirtualModal.slaves.includes(nic.name)" @change="toggleVirtualSlave(nic.name)" class="accent-[#0077e6]" />
                  <span class="font-mono font-medium">{{ nic.name }}</span>
                </span>
                <span class="font-mono text-slate-400">{{ nic.ipv4?.[0] || nic.mac }}</span>
              </label>
            </div>
          </div>
          <label v-if="createVirtualModal.kind === 'bridge'" class="flex items-center gap-2 cursor-pointer">
            <input v-model="createVirtualModal.vlan_filtering" type="checkbox" class="accent-[#0077e6]" />
            <span>VLAN Aware (802.1Q bridge filtering)</span>
          </label>
          <label v-if="createVirtualModal.slaves.length > 0" class="flex items-center gap-2 cursor-pointer text-sky-300">
            <input v-model="createVirtualModal.move_ip_from_slave" type="checkbox" class="accent-[#0077e6]" />
            <span>Move IPv4 &amp; Default Gateway from {{ createVirtualModal.slaves[0] }} to {{ createVirtualModal.name || 'bridge' }}</span>
          </label>
          <div class="flex items-center gap-4">
            <label class="flex items-center gap-1.5"><input v-model="createVirtualModal.ipv4_mode" type="radio" value="dhcp" class="accent-[#0077e6]" /> <span>DHCP</span></label>
            <label class="flex items-center gap-1.5"><input v-model="createVirtualModal.ipv4_mode" type="radio" value="manual" class="accent-[#0077e6]" /> <span>Manual IP</span></label>
            <label v-if="createVirtualModal.kind === 'bridge'" class="flex items-center gap-1.5"><input v-model="createVirtualModal.ipv4_mode" type="radio" value="none" class="accent-[#0077e6]" /> <span>None (L2 Only)</span></label>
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
    <Teleport to="body">
      <div v-if="pendingModal" class="fixed inset-0 z-[120] flex items-center justify-center bg-slate-950/80 backdrop-blur-[1px] p-4">
        <div :inert="confirmingPending || revertingPending" class="w-full max-w-md rounded-2xl border border-amber-500/50 bg-slate-900 p-5 space-y-4 text-xs shadow-2xl">
          <div class="flex items-start gap-3">
            <AlertTriangle class="h-5 w-5 text-amber-400 shrink-0 mt-0.5" />
            <div class="space-y-1.5">
              <h4 class="text-sm font-semibold text-amber-200">Confirm Network Connectivity</h4>
              <p class="text-slate-300 leading-relaxed">
                Network changes were applied. Confirm reachability within
                <span class="font-mono font-bold text-amber-300">{{ pendingModal.remaining_sec }}s</span>
                or PUQ-NAS will automatically revert to the previous working network configuration.
              </p>
              <div
                class="inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium"
                :class="pendingModal.status === 'reachable'
                  ? 'bg-emerald-500/15 text-emerald-300'
                  : pendingModal.status === 'reconnecting'
                    ? 'bg-amber-500/15 text-amber-300'
                    : 'bg-slate-800 text-slate-300'"
              >
                <span
                  class="h-1.5 w-1.5 rounded-full"
                  :class="pendingModal.status === 'reachable' ? 'bg-emerald-400' : pendingModal.status === 'reconnecting' ? 'bg-amber-400 animate-pulse' : 'bg-slate-400 animate-pulse'"
                />
                <span>
                  {{
                    pendingModal.status === 'reachable'
                      ? 'Host reachable — click Confirm & Keep Settings to save'
                      : pendingModal.status === 'reconnecting'
                        ? 'Reconnecting to host...'
                        : 'Checking host reachability...'
                  }}
                </span>
              </div>
            </div>
          </div>
          <div class="flex justify-end gap-2 border-t border-slate-800 pt-3">
            <ActionButton :disabled="confirmingPending" :loading="revertingPending" @click="rollbackPendingChange">
              <RotateCcw class="h-3.5 w-3.5" /> Revert Now
            </ActionButton>
            <ActionButton variant="primary" :disabled="revertingPending" :loading="confirmingPending" @click="confirmPendingChange">
              Confirm &amp; Keep Settings
            </ActionButton>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>
