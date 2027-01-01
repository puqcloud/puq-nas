<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Activity,
  Archive,
  ArrowRightLeft,
  Camera,
  ChevronDown,
  ChevronRight,
  CircuitBoard,
  Cloud,
  Cpu,
  Disc,
  Edit3,
  Eye,
  FolderOpen,
  HardDrive,
  History,
  KeyRound,
  Layers,
  Lock,
  Monitor,
  Network,
  Play,
  Plus,
  Power,
  RefreshCw,
  RotateCcw,
  Save,
  Server,
  Shield,
  ShieldCheck,
  Sliders,
  Square,
  Terminal,
  Trash2,
  Unlock,
  Usb,
  Users,
} from 'lucide-vue-next'
import VMMNoVNCConsole from './VMMNoVNCConsole.vue'
import VMMMetricsCharts from './VMMMetricsCharts.vue'
import NasFilePickerModal from './NasFilePickerModal.vue'
import PuqLoader from '../PuqLoader.vue'
import PuqConfirmModal from '../PuqConfirmModal.vue'
import DeleteVMModal from './DeleteVMModal.vue'
import { deduplicateVMName, formatStorageName, parsePortableRef } from '../../desktop/vmmTypes'
import { useVMDetailWindows } from '../../desktop/useVMDetailWindows'
import { useVMTaskStore } from '../../desktop/useVMTaskStore'
import { pushSuccess, pushToast } from '../../desktop/useToastStore'
import { validateVMName } from '../../utils/vmName'
import type {
  VMBackupRecord,
  VMBridge,
  VMConfig,
  VMDatastore,
  VMDisk,
  VMHostDevice,
  VMImage,
  VMNIC,
  VMOperation,
  VMSettings,
  VMSnapshotRecord,
  VMStatusView,
  VMUnusedDisk,
  VMUSBDevice,
} from '../../desktop/vmmTypes'

const props = defineProps<{
  vmUuid: string
  initialTab?: string
  isAdmin: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'updated'): void
}>()

type DetailTab =
  | 'summary'
  | 'console'
  | 'hardware'
  | 'options'
  | 'cloudinit'
  | 'tasks'
  | 'snapshots'
  | 'backup'
  | 'firewall'
  | 'permissions'

const vmTaskStore = useVMTaskStore()
const activeTab = ref<DetailTab>((props.initialTab as DetailTab) || 'summary')

const vmView = ref<VMStatusView | null>(null)
const allVMs = ref<VMStatusView[]>([])
const draft = ref<VMConfig | null>(null)
const datastores = ref<VMDatastore[]>([])
const bridges = ref<VMBridge[]>([])
const images = ref<VMImage[]>([])
const hostDevices = ref<VMHostDevice[]>([])
const snapshots = ref<VMSnapshotRecord[]>([])
const backups = ref<VMBackupRecord[]>([])

const loading = ref(true)
const saving = ref(false)
const errMsg = ref('')
const busyMap = ref<Record<string, boolean>>({})
const vmmSettings = ref<VMSettings>({
  reserved_host_memory_mb: 1024,
  default_boot_splash: 'puq-lockup',
  default_boot_splash_timeout_ms: 3000,
  cpu_alert_percent: 90,
  mem_alert_percent: 90,
  next_vmid: 100,
})

function isBusy(key: string): boolean {
  return Boolean(busyMap.value[key])
}

async function withBusy<T>(key: string, fn: () => Promise<T>): Promise<T> {
  busyMap.value = { ...busyMap.value, [key]: true }
  try {
    return await fn()
  } finally {
    const next = { ...busyMap.value }
    delete next[key]
    busyMap.value = next
  }
}

const cpuAlertThreshold = computed(() => vmmSettings.value.cpu_alert_percent ?? 90)
const memAlertThreshold = computed(() => vmmSettings.value.mem_alert_percent ?? 90)

function barColorClass(pct: number, threshold: number, normalClass: string): string {
  if (pct >= threshold) return 'bg-rose-500'
  if (pct >= Math.max(50, threshold - 15)) return 'bg-amber-500'
  return normalClass
}

function pctTextClass(pct: number, threshold: number): string {
  if (pct >= threshold) return 'text-rose-400 font-semibold'
  if (pct >= Math.max(50, threshold - 15)) return 'text-amber-400'
  return ''
}

const vmActiveTasks = computed(() => vmTaskStore.runningOpsForVM(props.vmUuid))
const expandedTaskIDs = ref<Record<string, boolean>>({})

const optionsOp = computed(() => vmTaskStore.runningOpForTarget('options', 'options', props.vmUuid))
const permsOp = computed(() => vmTaskStore.runningOpForTarget('permissions', 'permissions', props.vmUuid))
const notesOp = computed(() => vmTaskStore.runningOpForTarget('notes', 'notes', props.vmUuid))
const cloudInitOp = computed(() => vmTaskStore.runningOpForTarget('cloudinit', 'cloudinit0', props.vmUuid))
const firewallOp = computed(() => vmTaskStore.runningOpForTarget('firewall', 'firewall', props.vmUuid))

function hwOp(targetType: string, targetId: string) {
  return vmTaskStore.runningOpForTarget(targetType, targetId, props.vmUuid)
}

const activeBackupOps = computed(() =>
  vmTaskStore.activeOperations.value.filter(
    (o) =>
      o.kind === 'vm_backup' &&
      o.vm_uuid === props.vmUuid &&
      !backups.value.some((b) => backupMatchesOp(b, o)),
  ),
)

const optimisticFinishedBackups = ref<Record<string, { op: VMOperation; expiresAt: number }>>({})

function backupMatchesOp(b: VMBackupRecord, op: VMOperation): boolean {
  if (!b || !op) return false
  if (op.target_id && (b.file_name === op.target_id || b.file_path === op.target_id || b.file_path.endsWith('/' + op.target_id))) {
    return true
  }
  if (op.kind === 'vm_backup' && op.vm_uuid && b.vm_uuid === op.vm_uuid) {
    const dstId = op.target_storage_id || op.storage_id
    if (!dstId || b.storage_id === dstId) {
      const bTs = Date.parse(b.created_at || '')
      const opTs = Date.parse(op.started_at || '')
      if (!Number.isNaN(bTs) && !Number.isNaN(opTs) && Math.abs(bTs - opTs) <= 15000) {
        return true
      }
    }
  }
  return false
}

const visibleBackups = computed(() =>
  backups.value.filter((b) => !vmTaskStore.isTargetRecentlyDeleted(b.file_path)),
)

const visibleOptimisticBackups = computed(() => {
  const now = Date.now()
  return Object.values(optimisticFinishedBackups.value)
    .filter((entry) => entry.expiresAt > now && !visibleBackups.value.some((b) => backupMatchesOp(b, entry.op)))
    .map((entry) => entry.op)
})

vmTaskStore.onOperationFinished((op) => {
  if (op.vm_uuid === props.vmUuid && op.kind === 'vm_backup' && op.status === 'completed') {
    optimisticFinishedBackups.value[op.id] = { op, expiresAt: Date.now() + 8000 }
    window.setTimeout(() => {
      delete optimisticFinishedBackups.value[op.id]
    }, 8200)
  }
})

const activeSnapshotOps = computed(() =>
  vmTaskStore.activeOperations.value.filter(
    (o) =>
      (o.kind === 'vm_snapshot' || o.kind === 'vm_rollback') &&
      o.vm_uuid === props.vmUuid &&
      !(o.kind === 'vm_snapshot' && snapshots.value.some((s) => s.name === o.target_id || s.id === o.target_id)),
  ),
)

const canResetStuckLock = computed(
  () => props.isAdmin && Boolean(activeLock.value) && vmActiveTasks.value.length === 0,
)

async function resetStuckLock() {
  await withBusy('reset-vm-lock', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/reset-lock`, {
        method: 'POST',
        credentials: 'include',
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Failed to reset lock')
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      emit('updated')
      pushSuccess('VM lock cleared.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Failed to reset lock'
    }
  })
}

const HW_ROW_BASE =
  'cursor-pointer transition-colors duration-150 hover:bg-[#0077e6]/[0.09] hover:shadow-[inset_3px_0_0_0_#0077e6]'
function hwRowClass(key: string, disabled = false): string {
  const active =
    selectedHwKey.value === key
      ? 'bg-[#0077e6]/[0.14] shadow-[inset_3px_0_0_0_#0077e6]'
      : ''
  return `${HW_ROW_BASE} ${active} ${disabled ? 'opacity-65' : ''}`
}

// Hardware selection & menus
const selectedHwKey = ref('')
const hwAddOpen = ref(false)
const diskModalOpen = ref(false)
const diskModalMode = ref<'add' | 'edit'>('add')
const diskModalTab = ref<'disk' | 'bandwidth'>('disk')
const diskForm = ref<VMDisk>({
  id: 'scsi0',
  storage_id: '',
  format: 'qcow2',
  size_bytes: 32 * 1024 * 1024 * 1024,
  controller: 'virtio-scsi-single',
  discard: true,
  iothread: true,
  ssd_emulation: false,
  cache: 'none',
  backup: true,
  aio: '',
  readonly: false,
  read_mbps: 0,
  write_mbps: 0,
  read_max_burst_mb: 0,
  write_max_burst_mb: 0,
  read_iops: 0,
  write_iops: 0,
  read_max_burst_iops: 0,
  write_max_burst_iops: 0,
  max_iops: 0,
})
const diskSizeGiB = ref(32)

const nicModalOpen = ref(false)
const nicModalMode = ref<'add' | 'edit'>('add')
const nicForm = ref<VMNIC>({
  id: 'net0',
  bridge: '',
  vlan_tag: 0,
  model: 'virtio',
  mac: '',
  disconnected: false,
  firewall: false,
  rate_limit_mbps: 0,
  mtu: 0,
  multiqueues: 0,
})

const cdModalOpen = ref(false)
const cdModalIsNew = ref(false)
const cdIsoPickerOpen = ref(false)
const cdForm = ref({ slot: 'ide2', storage_id: '', iso_path: '', role: 'boot' })

const hwSimpleModal = ref<'' | 'memory' | 'cpu' | 'bios' | 'display' | 'machine' | 'scsihw' | 'usb' | 'pci' | 'virtiofs'>('')
const simpleMemMB = ref(2048)
const simpleBalloon = ref(true)
const simpleBalloonMinMB = ref(0)
const simpleMemShares = ref(0)
const simpleAllowKSM = ref(true)
const simpleSockets = ref(1)
const simpleCores = ref(2)
const simpleVCPUs = ref(0)
const simpleCPUType = ref('host')
const simpleCPUUnits = ref(0)
const simpleCPULimit = ref(0)
const simpleNUMA = ref(false)
const simpleHyperV = ref(false)
const simpleCPUPinning = ref('')
const simpleCPUFlags = ref<Record<string, 'on' | 'off' | ''>>({})

const PROXMOX_CPU_FLAGS: Array<{ name: string; desc: string }> = [
  { name: 'md-clear', desc: 'Required to let the guest OS know if MDS is mitigated correctly' },
  { name: 'pcid', desc: 'Meltdown fix cost reduction on Westmere, Sandy- and Ivy Bridge Intel CPUs' },
  { name: 'spec-ctrl', desc: 'Allows improved Spectre mitigation with Intel CPUs' },
  { name: 'ssbd', desc: 'Protection for "Speculative Store Bypass" for Intel models' },
  { name: 'ibpb', desc: 'Allows improved Spectre mitigation with AMD CPUs' },
  { name: 'virt-ssbd', desc: 'Basis for "Speculative Store Bypass" protection for AMD models' },
  { name: 'amd-ssbd', desc: 'Improves Spectre mitigation performance with AMD CPUs, best used with "virt-ssbd"' },
  { name: 'amd-no-ssb', desc: 'Notifies guest OS that host is not vulnerable for Spectre on AMD CPUs' },
  { name: 'pdpe1gb', desc: 'Allow guest OS to use 1 GB size pages, if host HW supports it' },
  { name: 'hv-tlbflush', desc: 'Improve performance in overcommitted Windows guests. May lead to guest bluescreens on old CPUs' },
  { name: 'hv-evmcs', desc: 'Improve performance for nested virtualization. Only supported on Intel CPUs.' },
  { name: 'aes', desc: 'Activate AES instruction set for HW acceleration.' },
  { name: 'nested-virt', desc: 'Enable nested virtualization (vmx / svm)' },
]

const simpleBIOS = ref<'seabios' | 'ovmf'>('ovmf')
const simpleDisplay = ref('std')
const simpleVRAM = ref(16)
const simpleMachine = ref('q35')
const simpleSCSIHW = ref('virtio-scsi-single')

const usbModalEditID = ref('')
const usbForm = ref({
  mode: 'vendor_product' as 'spice' | 'vendor_product' | 'port',
  vendor_product: '',
  host_bus_port: '',
  usb3: true,
})

const simplePCI = ref('')
const simplePCIAllFunctions = ref(true)
const simplePCIPrimaryGPU = ref(false)
const simplePCIRomBar = ref(true)
const simplePCIPCIExpress = ref(true)
const pciSearch = ref('')
const simpleVFS = ref({ host_path: '', mount_tag: 'share' })
const pickerOpen = ref(false)

const moveStorageModalOpen = ref(false)
const moveStorageTarget = ref('')
const moveStorageMoveDisks = ref(false)

const filteredPCIDevices = computed(() => {
  const q = pciSearch.value.trim().toLowerCase()
  const list = hostDevices.value.filter((x) => x.kind === 'pci')
  if (!q) return list
  return list.filter(
    (d) =>
      (d.id || '').toLowerCase().includes(q) ||
      (d.label || '').toLowerCase().includes(q) ||
      (d.class_name || '').toLowerCase().includes(q) ||
      (d.vendor_name || '').toLowerCase().includes(q) ||
      (d.device_name || '').toLowerCase().includes(q) ||
      (d.driver || '').toLowerCase().includes(q),
  )
})

function pciDisplayLabel(p: { bdf: string; label?: string }): string {
  if (p.label && p.label.trim()) return p.label
  const found = hostDevices.value.find((d) => d.kind === 'pci' && d.id === p.bdf)
  if (found) {
    const dev = [found.vendor_name, found.device_name].filter(Boolean).join(' ')
    if (dev && found.class_name) return `${found.class_name}: ${dev}`
    if (found.label) return found.label
  }
  return p.bdf
}

function openMoveStorageModal() {
  if (!draft.value) return
  const alt = imageDatastores.value.find((d) => d.id !== draft.value?.storage_id)
  moveStorageTarget.value = alt?.id || imageDatastores.value[0]?.id || ''
  moveStorageMoveDisks.value = false
  moveStorageModalOpen.value = true
}

async function submitMoveStorage() {
  if (!moveStorageTarget.value || isBusy('move-vm-storage')) return
  errMsg.value = ''
  await withBusy('move-vm-storage', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/move-storage`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          target_storage_id: moveStorageTarget.value,
          move_disks: moveStorageMoveDisks.value,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      moveStorageModalOpen.value = false
      pushSuccess('VM storage relocation queued in Task Queue.', draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Move storage failed'
    }
  })
}

async function onUpdateStatsMode(mode: 'inherit' | 'enabled' | 'disabled') {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  next.options.stats_mode = mode
  await saveDraft(next, `Telemetry mode set to ${mode}.`, 'options')
}

// Structured Options Table & Edit Modal
type OptionRowKey =
  | 'name'
  | 'autostart'
  | 'start_order'
  | 'os_type'
  | 'boot_order'
  | 'tablet_pointer'
  | 'hotplug'
  | 'acpi'
  | 'kvm'
  | 'freeze_cpu'
  | 'local_time_rtc'
  | 'rtc_start_date'
  | 'smbios'
  | 'guest_agent'
  | 'protection'
  | 'boot_splash'

const selectedOptionKey = ref<OptionRowKey>('name')
const editOptionModal = ref<OptionRowKey | ''>('')
const optDraftOptions = ref<VMConfig['options'] | null>(null)
const optDraftName = ref('')
const optDraftBootOrder = ref<Array<{ device: string; enabled: boolean }>>([])
const optDraftHotplug = ref<string[]>(['disk', 'network', 'usb'])
const optDraftLocalTimeRTC = ref<'default' | 'yes' | 'no'>('default')
const optDraftSMBIOS = ref({
  uuid: '',
  manufacturer: '',
  product: '',
  version: '',
  serial: '',
  sku: '',
  family: '',
})
const optionsAdvancedOpen = ref(false)
const optionsDirty = ref(false)
const bootOrderTouched = ref(false)

function defaultBootOrderEnabled(dev: string): boolean {
  return !dev.startsWith('net')
}

function syncOptionsFormFromDraft() {
  if (!draft.value) return
  optDraftOptions.value = JSON.parse(JSON.stringify(draft.value.options))
  optDraftName.value = draft.value.name
  const allDevs: string[] = [
    ...(draft.value.hardware.disks || []).map((d) => d.id),
    ...(draft.value.hardware.cdroms || []).map((c) => c.slot),
    ...(draft.value.hardware.networks || []).map((n) => n.id),
  ]
  const validSet = new Set(allDevs)
  const existing = (draft.value.options.boot_order ? [...draft.value.options.boot_order] : []).filter((b) =>
    validSet.has(b.device)
  )
  const seen = new Set(existing.map((b) => b.device))
  for (const dev of allDevs) {
    if (!seen.has(dev)) existing.push({ device: dev, enabled: defaultBootOrderEnabled(dev) })
  }
  optDraftBootOrder.value = existing
  bootOrderTouched.value = false
  optDraftHotplug.value = draft.value.options.hotplug?.length ? [...draft.value.options.hotplug] : ['disk', 'network', 'usb']
  optDraftLocalTimeRTC.value =
    draft.value.options.local_time_rtc === true ? 'yes' : draft.value.options.local_time_rtc === false ? 'no' : 'default'
  const sm = draft.value.options.smbios || {}
  optDraftSMBIOS.value = {
    uuid: sm.uuid || '',
    manufacturer: sm.manufacturer || '',
    product: sm.product || '',
    version: sm.version || '',
    serial: sm.serial || '',
    sku: sm.sku || '',
    family: sm.family || '',
  }
  optionsDirty.value = false
}

function describeBootDevice(device: string): {
  kind: 'Disk' | 'CD-ROM' | 'Network' | 'Device'
  badgeClass: string
  detail: string
} {
  const hw = draft.value?.hardware
  if (hw) {
    const disk = (hw.disks || []).find((d) => d.id === device)
    if (disk) {
      const sz = disk.size_bytes ? formatBytes(disk.size_bytes) : 'Disk'
      const fmt = (disk.format || 'qcow2').toUpperCase()
      return {
        kind: 'Disk',
        badgeClass: 'bg-emerald-500/15 text-emerald-500 border-emerald-500/30',
        detail: `${sz} • ${fmt}${disk.storage_id ? ` • ${storageDisplayName(disk.storage_id)}` : ''}`,
      }
    }
    const cd = (hw.cdroms || []).find((c) => c.slot === device)
    if (cd) {
      const isoName = cd.iso_path ? cd.iso_path.split('/').pop() || cd.iso_path : 'Empty drive'
      return {
        kind: 'CD-ROM',
        badgeClass: 'bg-amber-500/15 text-amber-500 border-amber-500/30',
        detail: isoName,
      }
    }
    const nic = (hw.networks || []).find((n) => n.id === device)
    if (nic) {
      return {
        kind: 'Network',
        badgeClass: 'bg-sky-500/15 text-sky-500 border-sky-500/30',
        detail: `${nic.model || 'virtio'} • ${nic.bridge || 'disconnected'}`,
      }
    }
  }
  if (device.startsWith('ide') || device.startsWith('cd')) {
    return { kind: 'CD-ROM', badgeClass: 'bg-amber-500/15 text-amber-500 border-amber-500/30', detail: 'Optical drive' }
  }
  if (device.startsWith('net')) {
    return { kind: 'Network', badgeClass: 'bg-sky-500/15 text-sky-500 border-sky-500/30', detail: 'PXE / Network boot' }
  }
  return { kind: 'Disk', badgeClass: 'bg-emerald-500/15 text-emerald-500 border-emerald-500/30', detail: 'Virtual disk' }
}

const resolvedOptionsVMName = computed(() =>
  deduplicateVMName(optDraftName.value || draft.value?.name || 'vm', otherVMs.value.map((v) => v.config.name))
)

watch(
  () => draft.value,
  (val) => {
    if (val && !optionsDirty.value) {
      syncOptionsFormFromDraft()
    }
  },
  { immediate: true }
)

// Detach / Attach / Delete Unused disk modals
const detachDiskTarget = ref<VMDisk | null>(null)
const attachUnusedTarget = ref<VMUnusedDisk | null>(null)
const attachForm = ref({
  controller: 'virtio-scsi-single',
  cache: 'none',
  discard: true,
  iothread: true,
  backup: true,
})
const deleteUnusedTarget = ref<VMUnusedDisk | null>(null)

// Resize / Move disk / Reassign / Clone / Delete / Confirm modals
const resizeDiskTarget = ref<VMDisk | null>(null)
const resizeAddGiB = ref(10)
const moveDiskTarget = ref<{ id: string; storage_id?: string; format?: string } | null>(null)
const moveTargetStorage = ref('')
const moveTargetFormat = ref<'qcow2' | 'raw'>('qcow2')
const moveDeleteSource = ref(true)

const reassignTarget = ref<VMUnusedDisk | null>(null)
const reassignForm = ref({
  target_vm_uuid: '',
  attach: true,
  controller: 'virtio-scsi-single',
  backup: true,
})

const cloneModalOpen = ref(false)
const cloneName = ref('')
const cloneTargetStorage = ref('')
const cloneDiskFormat = ref<'same' | 'qcow2' | 'raw'>('same')
const cloneRegenerateMacs = ref(true)
const cloneStartAfter = ref(false)
const notesDirty = ref(false)
const firewallDirty = ref(false)
const permsDirty = ref(false)
const cloudInitDirty = ref(false)
const { updateVMWindowTitle } = useVMDetailWindows()
const deleteVMModalOpen = ref(false)
const confirmAction = ref<{
  title: string
  message: string
  confirmLabel: string
  variant: 'danger' | 'warning' | 'primary'
  run: () => Promise<void>
} | null>(null)
const confirmBusy = ref(false)

// Snapshot modals
const snapCreateOpen = ref(false)
const snapName = ref('')
const snapDesc = ref('')
const snapIncludeRAM = ref(false)
const snapCreateErr = ref('')
const snapEditTarget = ref<VMSnapshotRecord | null>(null)
const snapEditDesc = ref('')

watch(snapCreateOpen, (isOpen) => {
  if (isOpen) {
    snapCreateErr.value = ''
  }
})

// Backup modals
const backupNowOpen = ref(false)
const backupForm = ref({
  storage_id: '',
  mode: 'snapshot',
  compress: 'zstd',
  protected: false,
  notes: '',
})
const backupNotesTarget = ref<VMBackupRecord | null>(null)
const backupNotesText = ref('')
const restoreTarget = ref<VMBackupRecord | null>(null)
const restoreForm = ref({ target_vm_uuid: '', storage_id: '', start_after: false })

// Cloud-Init password & preview
const ciPassword = ref('')
const ciPerNIC = ref<Record<string, { mode: 'dhcp' | 'static'; cidr: string; gw: string }>>({})
const ciCustomMode = ref(false)
const ciPreviewOpen = ref(false)
const ciPreview = ref<{ meta_data: string; user_data: string; network_config: string; iso_path?: string; iso_exists?: boolean; iso_size_bytes?: number } | null>(null)

// Firewall rule draft
const fwRuleDraft = ref({ direction: 'IN', action: 'ACCEPT', protocol: 'tcp', dport: '22', source: '', comment: '' })

// Permissions
const allUsers = ref<string[]>([])
const allGroups = ref<string[]>([])

const isRunning = computed(() => {
  const s = vmView.value?.power_state || vmView.value?.status
  return s === 'running' || s === 'paused' || s === 'starting' || s === 'shutting_down'
})

const isPaused = computed(() => {
  const s = vmView.value?.power_state || vmView.value?.status
  return s === 'paused'
})

const activeLock = computed(() => vmView.value?.active_lock || vmView.value?.config?.lock || draft.value?.lock || '')

const effectiveDetailStatus = computed(() => {
  const ops = vmActiveTasks.value
  if (ops.some((o) => o.kind === 'vm_delete')) return 'deleting'
  if (ops.some((o) => o.kind === 'vm_backup' || o.kind === 'vm_backup_stream')) return 'backing_up'
  if (ops.some((o) => o.kind === 'vm_restore')) return 'restoring'
  if (ops.some((o) => o.kind === 'vm_clone')) return 'cloning'
  if (ops.some((o) => o.kind === 'vm_migrate' || o.kind === 'vm_storage_move')) return 'migrating'
  const st = vmView.value?.status || 'loading'
  if (
    (st === 'backing_up' || st === 'restoring' || st === 'cloning' || st === 'migrating' || st === 'deleting') &&
    vmTaskStore.state.loaded &&
    !vmView.value?.config?.lock &&
    !vmView.value?.active_lock
  ) {
    return vmView.value?.power_state || 'stopped'
  }
  return st
})

const isVMLockedForEdit = computed(() =>
  Boolean(activeLock.value) ||
  effectiveDetailStatus.value === 'backing_up' ||
  effectiveDetailStatus.value === 'restoring' ||
  effectiveDetailStatus.value === 'cloning' ||
  effectiveDetailStatus.value === 'migrating' ||
  effectiveDetailStatus.value === 'deleting'
)

const lockStatusBannerText = computed(() => {
  const st = effectiveDetailStatus.value
  const lk = activeLock.value
  if (st === 'backing_up' || lk === 'backup') return 'Backup is in progress. Editing and power actions are locked until backup finishes.'
  if (st === 'restoring' || lk === 'restore') return 'Restore is in progress. Editing and power actions are locked until restore finishes.'
  if (st === 'cloning' || lk === 'cloning') return 'Cloning is in progress. Editing and power actions are locked until cloning finishes.'
  if (st === 'migrating' || lk === 'migrating') return 'Migration is in progress. Editing and power actions are locked until migration finishes.'
  if (lk) return `Operation "${lk}" is in progress. Editing is temporarily locked.`
  return ''
})

function storageDisplayName(storageId?: string, fallback = 'custom'): string {
  if (!storageId) return fallback
  const resolved = formatStorageName(datastores.value, storageId, fallback)
  if (resolved !== storageId) return resolved
  const storeName = vmTaskStore.storageNameById(storageId)
  if (storeName && storeName !== storageId) return storeName
  if (storageId === 'ds-default') return 'Default VM Storage'
  return resolved
}

const imageDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('images'))
  )
)

const backupDatastores = computed(() =>
  datastores.value.filter(
    (d) => d.enabled !== false && (d.type === 'pbs' || !d.content_types?.length || d.content_types.includes('backup'))
  )
)

const selectedBackupDatastore = computed(
  () => backupDatastores.value.find((d) => d.id === backupForm.value.storage_id) || null
)

const isoImages = computed(() => images.value.filter((i) => i.kind === 'iso'))

const vmTasks = computed(() => vmTaskStore.state.operations.filter((o) => o.vm_uuid === props.vmUuid))

let pollTimer: number | null = null

async function loadAll(silent = false) {
  if (!silent) loading.value = true
  try {
    const applyVMs = async (r: Response) => {
      if (!r.ok) return
      const data = await r.json()
      allVMs.value = data.vms || []
      const found = allVMs.value.find((v: VMStatusView) => v.config.uuid === props.vmUuid) || null
      vmView.value = found
      if (found) {
        updateVMWindowTitle(props.vmUuid, found.config.name)
      }
      if (found && !draft.value) {
        draft.value = JSON.parse(JSON.stringify(found.config))
        syncCloudInitForm()
      } else if (found && draft.value) {
        // Keep location, lock, snapshots, and non-dirty sections synced on every poll/op
        draft.value.storage_id = found.config.storage_id
        draft.value.path_mode = found.config.path_mode
        draft.value.vm_dir_rel = found.config.vm_dir_rel
        draft.value.custom_dir = found.config.custom_dir
        draft.value.updated_at = found.config.updated_at
        draft.value.lock = found.config.lock
        draft.value.snapshots = found.config.snapshots
        draft.value.template = found.config.template
        if (vmActiveTasks.value.length === 0 && !saving.value) {
          const prevCI = cloudInitDirty.value ? draft.value.hardware.cloud_init : null
          draft.value.hardware = JSON.parse(JSON.stringify(found.config.hardware))
          if (prevCI) {
            draft.value.hardware.cloud_init = prevCI
          } else {
            syncCloudInitForm()
          }
          if (!optionsDirty.value) {
            draft.value.name = found.config.name
            draft.value.options = JSON.parse(JSON.stringify(found.config.options))
            syncOptionsFormFromDraft()
          }
          if (!notesDirty.value) {
            draft.value.description = found.config.description
          }
          if (!firewallDirty.value) {
            draft.value.firewall = JSON.parse(JSON.stringify(found.config.firewall))
          }
          if (!permsDirty.value) {
            draft.value.permissions = JSON.parse(JSON.stringify(found.config.permissions))
          }
        }
      }
    }
    await Promise.all([
      fetch('/api/v1/vms', { credentials: 'include' }).then(applyVMs),
      fetch('/api/v1/vms/datastores', { credentials: 'include' }).then(async (r) => {
        if (r.ok) datastores.value = (await r.json()).datastores || []
      }),
      fetch('/api/v1/vms/networks', { credentials: 'include' }).then(async (r) => {
        if (r.ok) bridges.value = (await r.json()).networks || []
      }),
      fetch('/api/v1/vms/images', { credentials: 'include' }).then(async (r) => {
        if (r.ok) images.value = (await r.json()).images || []
      }),
      fetch('/api/v1/vms/host-devices', { credentials: 'include' }).then(async (r) => {
        if (r.ok) hostDevices.value = (await r.json()).devices || []
      }),
      fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/snapshots`, { credentials: 'include' }).then(async (r) => {
        if (r.ok) snapshots.value = (await r.json()).snapshots || []
      }),
      fetch(`/api/v1/vms/backups?vm_uuid=${encodeURIComponent(props.vmUuid)}`, { credentials: 'include' }).then(async (r) => {
        if (r.ok) backups.value = (await r.json()).backups || []
      }),
      fetch('/api/v1/vms/settings', { credentials: 'include' }).then(async (r) => {
        if (r.ok) vmmSettings.value = await r.json()
      }),
    ])
  } catch (err) {
    if (!silent) errMsg.value = err instanceof Error ? err.message : 'Failed to load VM details'
  } finally {
    loading.value = false
  }
}

async function loadUsersAndGroups() {
  try {
    const [uRes, gRes] = await Promise.all([
      fetch('/api/v1/users', { credentials: 'include' }),
      fetch('/api/v1/groups', { credentials: 'include' }),
    ])
    if (uRes.ok) allUsers.value = ((await uRes.json()).users || []).map((u: any) => u.username)
    if (gRes.ok) allGroups.value = ((await gRes.json()).groups || []).map((g: any) => g.name)
  } catch {
    // ignore
  }
}

function syncCloudInitForm() {
  const ci = draft.value?.hardware.cloud_init
  const nics = draft.value?.hardware.networks || []
  const map: Record<string, { mode: 'dhcp' | 'static'; cidr: string; gw: string }> = {}
  const targets = nics.length > 0 ? nics.map((n) => n.id) : ['net0']
  for (const nicID of targets) {
    const spec = ci?.ip_configs?.[nicID] || ''
    if (spec && !spec.includes('ip=dhcp')) {
      const parts = spec.split(',')
      const ipPart = parts.find((p) => p.startsWith('ip='))
      const gwPart = parts.find((p) => p.startsWith('gw='))
      map[nicID] = { mode: 'static', cidr: ipPart ? ipPart.slice(3) : '', gw: gwPart ? gwPart.slice(3) : '' }
    } else {
      map[nicID] = { mode: 'dhcp', cidr: '', gw: '' }
    }
  }
  ciPerNIC.value = map
  ciCustomMode.value = Boolean(ci?.custom_user_data?.trim())
}

async function saveDraft(nextCfg?: VMConfig, note?: string, section?: string): Promise<boolean> {
  const target = nextCfg || draft.value
  if (!target || saving.value) return false
  saving.value = true
  errMsg.value = ''
  try {
    const qs = section ? `?async=true&section=${encodeURIComponent(section)}` : '?async=true'
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}${qs}`, {
      method: 'PUT',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(target),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    if (data.operation) {
      vmTaskStore.upsertOperation(data.operation)
    }
    if (data.vm) {
      draft.value = JSON.parse(JSON.stringify(data.vm))
    }
    if (section === 'notes') notesDirty.value = false
    if (section === 'permissions') permsDirty.value = false
    await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
    pushSuccess(note || 'Queued in Task Queue.', draft.value?.name || 'Virtual Machine')
    emit('updated')
    return true
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Save failed'
    return false
  } finally {
    saving.value = false
  }
}

async function runPowerActionRequest(action: 'start' | 'shutdown' | 'stop' | 'reboot' | 'pause' | 'resume') {
  errMsg.value = ''
  await withBusy(`power-${action}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/${action}`, {
        method: 'POST',
        credentials: 'include',
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `Action ${action} failed`)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      pushSuccess(`VM ${action} executed.`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : `Action ${action} failed`
    }
  })
}

async function powerAction(action: 'start' | 'shutdown' | 'stop' | 'reboot' | 'pause' | 'resume') {
  if (action === 'start' || action === 'resume') {
    await runPowerActionRequest(action)
    return
  }
  const vmName = draft.value?.name || 'Virtual Machine'
  const labelMap: Record<'shutdown' | 'stop' | 'reboot' | 'pause', { title: string; confirm: string; msg: string; variant: 'danger' | 'warning' }> = {
    shutdown: {
      title: `Shutdown "${vmName}"`,
      confirm: 'Shutdown',
      msg: `Send ACPI shutdown signal to "${vmName}"?`,
      variant: 'warning',
    },
    stop: {
      title: `Force Stop "${vmName}"`,
      confirm: 'Force Stop',
      msg: `Force power off "${vmName}" immediately? Unsaved guest data may be lost.`,
      variant: 'danger',
    },
    reboot: {
      title: `Reboot "${vmName}"`,
      confirm: 'Reboot',
      msg: `Restart "${vmName}"? Active guest sessions will be interrupted.`,
      variant: 'warning',
    },
    pause: {
      title: `Pause "${vmName}"`,
      confirm: 'Pause',
      msg: `Pause execution of "${vmName}"?`,
      variant: 'warning',
    },
  }
  const meta = labelMap[action]
  confirmAction.value = {
    title: meta.title,
    message: meta.msg,
    confirmLabel: meta.confirm,
    variant: meta.variant,
    run: async () => {
      await runPowerActionRequest(action)
    },
  }
}

const cloneMode = ref<'full' | 'linked'>('full')
const vmPools = ref<Array<{ id: string; name: string }>>([])
const ciSnippets = ref<Array<{ id: string; name: string; kind: string; content: string }>>([])
const selectedSnippetId = ref('')

async function loadPoolsAndSnippets() {
  try {
    const [pr, sr] = await Promise.all([
      fetch('/api/v1/vmm/pools', { credentials: 'include' }),
      fetch('/api/v1/vms/cloudinit/snippets', { credentials: 'include' }),
    ])
    if (pr.ok) vmPools.value = (await pr.json()).pools || []
    if (sr.ok) ciSnippets.value = (await sr.json()).snippets || []
  } catch {
    // ignore
  }
}

function applySelectedSnippet() {
  const sn = ciSnippets.value.find((s) => s.id === selectedSnippetId.value)
  if (!sn || !draft.value?.hardware.cloud_init) return
  ciCustomMode.value = true
  draft.value.hardware.cloud_init.custom_user_data = sn.content
  selectedSnippetId.value = ''
}

async function convertVMToTemplate() {
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/template`, { method: 'POST', credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to convert VM to template')
    pushSuccess('Converted to Template', 'VM is now a read-only template for linked clones.')
    await loadAll(true)
    emit('updated')
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function flattenLinkedVM() {
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/flatten`, { method: 'POST', credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to flatten linked disks')
    if (data.operation) vmTaskStore.upsertOperation(data.operation)
    pushSuccess('Flattening Disks', 'Converting linked qcow2 overlays to standalone disks.')
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function assignVMPool(poolId: string) {
  try {
    const targetPool = poolId || 'none'
    const res = await fetch(`/api/v1/vmm/pools/${encodeURIComponent(targetPool)}/members`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ vm_uuid: props.vmUuid, detach: !poolId }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to update pool membership')
    await loadAll(true)
    emit('updated')
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function openCloneModal() {
  cloneName.value = `${draft.value?.name || 'vm'}-clone`
  cloneTargetStorage.value = draft.value?.storage_id || imageDatastores.value[0]?.id || ''
  cloneMode.value = draft.value?.template ? 'linked' : 'full'
  cloneDiskFormat.value = 'same'
  cloneRegenerateMacs.value = true
  cloneStartAfter.value = false
  cloneModalOpen.value = true
}

const cloneNameError = computed(() => (cloneName.value.trim() ? validateVMName(cloneName.value) : 'VM name is required.'))

async function submitCloneVM() {
  if (!cloneName.value.trim() || cloneNameError.value || isBusy('clone-vm')) return
  await withBusy('clone-vm', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/clone`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: cloneName.value.trim(),
          target_storage_id: cloneTargetStorage.value,
          mode: cloneMode.value,
          disk_format: cloneDiskFormat.value,
          regenerate_macs: cloneRegenerateMacs.value,
          start_after: cloneStartAfter.value,
          async: true,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Clone failed')
      if (data.operation) {
        vmTaskStore.upsertOperation(data.operation)
      }
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      cloneModalOpen.value = false
      pushSuccess(
        data.operation ? `Cloning to "${cloneName.value.trim()}" started.` : `Cloned to "${data.vm?.name || cloneName.value.trim()}".`,
        draft.value?.name || 'Virtual Machine'
      )
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Clone failed'
    }
  })
}

function openDeleteVMModal() {
  if (isRunning.value) {
    errMsg.value = 'Stop the virtual machine before deleting it.'
    return
  }
  deleteVMModalOpen.value = true
}

async function executeDeleteVM(opts: { purgeDisks: boolean; purgeBackups: boolean }) {
  const vmName = draft.value?.name || 'Virtual Machine'
  deleteVMModalOpen.value = false
  try {
    const res = await fetch(
      `/api/v1/vms/${encodeURIComponent(props.vmUuid)}?purge=${opts.purgeDisks ? 'true' : 'false'}&purge_backups=${opts.purgeBackups ? 'true' : 'false'}&async=1`,
      {
        method: 'DELETE',
        credentials: 'include',
      },
    )
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Delete failed')
    if (data.operation) {
      vmTaskStore.upsertOperation(data.operation)
      void vmTaskStore.refreshOperations()
      emit('updated')
      emit('close')
      return
    }
    pushSuccess(
      opts.purgeDisks ? `Deleted "${vmName}" and its disks.` : `Deleted "${vmName}" (disks preserved in storage).`,
      'Virtual Machine Manager',
    )
    emit('updated')
    emit('close')
  } catch (err) {
    const msg = err instanceof Error ? err.message : 'Delete failed'
    errMsg.value = msg
    pushToast({ title: 'Virtual Machine Manager', message: msg, kind: 'warning' })
  }
}

async function runConfirmModal() {
  if (!confirmAction.value || confirmBusy.value) return
  confirmBusy.value = true
  try {
    await confirmAction.value.run()
    confirmAction.value = null
  } finally {
    confirmBusy.value = false
  }
}

// Hardware helpers
function nextControllerSlot(ctrl: string): string {
  const disks = draft.value?.hardware.disks || []
  const prefix = ctrl === 'virtio-blk' ? 'virtio' : ctrl === 'sata' ? 'sata' : ctrl === 'ide' ? 'ide' : 'scsi'
  for (let i = 0; i < 16; i++) {
    const cand = `${prefix}${i}`
    if (!disks.some((d) => d.id === cand)) return cand
  }
  return `${prefix}${disks.length}`
}

function openAddDisk() {
  hwAddOpen.value = false
  diskModalMode.value = 'add'
  diskModalTab.value = 'disk'
  diskSizeGiB.value = 32
  diskForm.value = {
    id: nextControllerSlot('virtio-scsi-single'),
    storage_id: imageDatastores.value[0]?.id || '',
    format: 'qcow2',
    size_bytes: 32 * 1024 * 1024 * 1024,
    controller: 'virtio-scsi-single',
    discard: true,
    iothread: true,
    ssd_emulation: false,
    cache: 'none',
    aio: '',
    readonly: false,
    backup: true,
    read_mbps: 0,
    write_mbps: 0,
    read_max_burst_mb: 0,
    write_max_burst_mb: 0,
    read_iops: 0,
    write_iops: 0,
    read_max_burst_iops: 0,
    write_max_burst_iops: 0,
    max_iops: 0,
  }
  diskModalOpen.value = true
}

function openEditDisk(d: VMDisk) {
  diskModalMode.value = 'edit'
  diskModalTab.value = 'disk'
  diskSizeGiB.value = Math.max(1, Math.round(d.size_bytes / (1024 * 1024 * 1024)))
  diskForm.value = {
    aio: '',
    readonly: false,
    read_mbps: 0,
    write_mbps: 0,
    read_max_burst_mb: 0,
    write_max_burst_mb: 0,
    read_iops: 0,
    write_iops: 0,
    read_max_burst_iops: 0,
    write_max_burst_iops: 0,
    max_iops: 0,
    ...JSON.parse(JSON.stringify(d)),
  }
  diskModalOpen.value = true
}

function resetDiskBandwidth() {
  diskForm.value.read_mbps = 0
  diskForm.value.write_mbps = 0
  diskForm.value.read_max_burst_mb = 0
  diskForm.value.write_max_burst_mb = 0
  diskForm.value.read_iops = 0
  diskForm.value.write_iops = 0
  diskForm.value.read_max_burst_iops = 0
  diskForm.value.write_max_burst_iops = 0
  diskForm.value.max_iops = 0
}

async function saveDiskModal() {
  if (!draft.value) return
  errMsg.value = ''
  const targetBytes = Math.max(1, diskSizeGiB.value) * 1024 * 1024 * 1024
  if (diskModalMode.value === 'add') {
    const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
    diskForm.value.size_bytes = targetBytes
    diskForm.value.id = nextControllerSlot(diskForm.value.controller)
    next.hardware.disks.push({ ...diskForm.value })
    if (await saveDraft(next, `Added disk ${diskForm.value.id}.`)) {
      diskModalOpen.value = false
    }
    return
  }

  await withBusy('save-disk', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/disks/${encodeURIComponent(diskForm.value.id)}`, {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          controller: isRunning.value ? undefined : diskForm.value.controller,
          size_bytes: targetBytes,
          cache: isRunning.value ? undefined : diskForm.value.cache,
          aio: isRunning.value ? undefined : (diskForm.value.aio || 'default'),
          discard: isRunning.value ? undefined : diskForm.value.discard,
          iothread: isRunning.value ? undefined : diskForm.value.iothread,
          ssd_emulation: isRunning.value ? undefined : diskForm.value.ssd_emulation,
          readonly: isRunning.value ? undefined : diskForm.value.readonly,
          backup: diskForm.value.backup,
          read_mbps: diskForm.value.read_mbps || 0,
          write_mbps: diskForm.value.write_mbps || 0,
          read_max_burst_mb: diskForm.value.read_max_burst_mb || 0,
          write_max_burst_mb: diskForm.value.write_max_burst_mb || 0,
          read_iops: diskForm.value.read_iops || 0,
          write_iops: diskForm.value.write_iops || 0,
          read_max_burst_iops: diskForm.value.read_max_burst_iops || 0,
          write_max_burst_iops: diskForm.value.write_max_burst_iops || 0,
          max_iops: diskForm.value.max_iops || 0,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      diskModalOpen.value = false
      pushSuccess(`Disk ${diskForm.value.id} updated.`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Disk update failed'
    }
  })
}

async function confirmDetachDisk() {
  if (!detachDiskTarget.value) return
  const diskID = detachDiskTarget.value.id
  await withBusy(`detach-${diskID}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/disks/${encodeURIComponent(diskID)}/detach`, {
        method: 'POST',
        credentials: 'include',
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Detach disk failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      detachDiskTarget.value = null
      pushSuccess(`Detached ${diskID} to Unused Disks.`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Detach disk failed'
    }
  })
}

function openAttachUnused(u: VMUnusedDisk) {
  attachUnusedTarget.value = u
  attachForm.value = {
    controller: 'virtio-scsi-single',
    cache: 'none',
    discard: true,
    iothread: true,
    backup: true,
  }
}

async function confirmAttachUnused() {
  if (!attachUnusedTarget.value) return
  const uid = attachUnusedTarget.value.id
  await withBusy(`attach-${uid}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/unused-disks/${encodeURIComponent(uid)}/attach`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(attachForm.value),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Attach disk failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      attachUnusedTarget.value = null
      pushSuccess(`Attached ${uid} to "${draft.value?.name || 'VM'}".`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Attach disk failed'
    }
  })
}

async function confirmDeleteUnused() {
  if (!deleteUnusedTarget.value) return
  const uid = deleteUnusedTarget.value.id
  await withBusy(`del-unused-${uid}`, async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/unused-disks/${encodeURIComponent(uid)}`, {
        method: 'DELETE',
        credentials: 'include',
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Delete unused disk failed')
      if (data.operation) {
        vmTaskStore.upsertOperation(data.operation)
        void vmTaskStore.refreshOperations()
      } else {
        vmTaskStore.markTargetRecentlyDeleted(`${props.vmUuid}:${uid}`)
        if (draft.value?.hardware?.unused_disks) {
          draft.value.hardware.unused_disks = draft.value.hardware.unused_disks.filter((u) => u.id !== uid)
        }
        void loadAll(true)
      }
      deleteUnusedTarget.value = null
      pushSuccess(`Deleting ${uid} from storage...`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Delete unused disk failed'
    }
  })
}

async function submitResizeDisk() {
  if (!resizeDiskTarget.value) return
  const diskID = resizeDiskTarget.value.id
  const newBytes = resizeDiskTarget.value.size_bytes + Math.max(1, resizeAddGiB.value) * 1024 * 1024 * 1024
  await withBusy('resize-disk', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/disks/resize`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ disk_id: diskID, new_size_bytes: newBytes }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Resize failed')
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      resizeDiskTarget.value = null
      pushSuccess(`Resized ${diskID}.`, draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Resize failed'
    }
  })
}

const moveDiskSameTarget = computed(() => {
  if (!moveDiskTarget.value) return false
  const srcStore = moveDiskTarget.value.storage_id || draft.value?.storage_id || ''
  const srcFmt = (moveDiskTarget.value.format || 'qcow2') === 'raw' ? 'raw' : 'qcow2'
  return moveTargetStorage.value === srcStore && moveTargetFormat.value === srcFmt
})

function openMoveDiskModal(d: { id: string; storage_id?: string; format?: string }) {
  moveDiskTarget.value = { id: d.id, storage_id: d.storage_id || draft.value?.storage_id || '', format: d.format || 'qcow2' }
  const curStore = d.storage_id || draft.value?.storage_id || ''
  const altStore = imageDatastores.value.find((x) => x.id !== curStore)?.id
  moveTargetStorage.value = altStore || curStore || imageDatastores.value[0]?.id || ''
  moveTargetFormat.value = altStore ? ((d.format === 'raw' ? 'raw' : 'qcow2')) : (d.format === 'raw' ? 'qcow2' : 'raw')
  moveDeleteSource.value = true
}

async function submitMoveDisk() {
  if (!moveDiskTarget.value || !moveTargetStorage.value || moveDiskSameTarget.value) return
  const diskID = moveDiskTarget.value.id
  await withBusy('move-disk', async () => {
    try {
      const res = await fetch('/api/v1/vms/storage-content/move', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          kind: 'disk',
          vm_uuid: props.vmUuid,
          disk_id: diskID,
          source_storage_id: moveDiskTarget.value?.storage_id || '',
          target_storage_id: moveTargetStorage.value,
          target_format: moveTargetFormat.value,
          delete_source: moveDeleteSource.value,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Move disk failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      moveDiskTarget.value = null
      pushSuccess(`Started migrating ${diskID} (${moveTargetFormat.value}) in Task Queue.`, draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Move disk failed'
    }
  })
}

const otherVMs = computed(() => allVMs.value.filter((v) => v.config.uuid !== props.vmUuid))

function openReassignModal(u: VMUnusedDisk) {
  reassignTarget.value = u
  reassignForm.value = {
    target_vm_uuid: otherVMs.value[0]?.config.uuid || '',
    attach: true,
    controller: 'virtio-scsi-single',
    backup: true,
  }
}

async function submitReassignDisk() {
  if (!reassignTarget.value || !reassignForm.value.target_vm_uuid) return
  const uid = reassignTarget.value.id
  const targetName = otherVMs.value.find((v) => v.config.uuid === reassignForm.value.target_vm_uuid)?.config.name || 'target VM'
  await withBusy(`reassign-${uid}`, async () => {
    try {
      const res = await fetch('/api/v1/vms/disks/reassign', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          source_vm_uuid: props.vmUuid,
          unused_id: uid,
          target_vm_uuid: reassignForm.value.target_vm_uuid,
          attach: reassignForm.value.attach,
          controller: reassignForm.value.controller,
          backup: reassignForm.value.backup,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Reassign disk failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      reassignTarget.value = null
      pushSuccess(`Reassigning ${uid} to "${targetName}".`, draft.value?.name || 'Virtual Machine')
      emit('updated')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Reassign disk failed'
    }
  })
}

function openAddNIC() {
  hwAddOpen.value = false
  const nics = draft.value?.hardware.networks || []
  let idx = nics.length
  while (nics.some((n) => n.id === `net${idx}`)) idx++
  nicModalMode.value = 'add'
  nicForm.value = {
    id: `net${idx}`,
    bridge: bridges.value[0]?.name || '',
    vlan_tag: 0,
    model: 'virtio',
    mac: '',
    disconnected: false,
    firewall: false,
    rate_limit_mbps: 0,
    mtu: 0,
    multiqueues: 0,
  }
  nicModalOpen.value = true
}

function openEditNIC(n: VMNIC) {
  nicModalMode.value = 'edit'
  nicForm.value = {
    rate_limit_mbps: 0,
    mtu: 0,
    multiqueues: 0,
    ...JSON.parse(JSON.stringify(n)),
  }
  nicModalOpen.value = true
}

async function saveNICModal() {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  if (!next.hardware.networks) next.hardware.networks = []
  if (nicModalMode.value === 'add') {
    next.hardware.networks.push({ ...nicForm.value })
  } else {
    const idx = next.hardware.networks.findIndex((n) => n.id === nicForm.value.id)
    if (idx >= 0) next.hardware.networks[idx] = { ...nicForm.value }
  }
  if (await saveDraft(next, 'Network device updated.')) {
    nicModalOpen.value = false
  }
}

const cdSelectedRef = computed({
  get(): string {
    if (!cdForm.value.iso_path) return ''
    if (cdForm.value.storage_id && !cdForm.value.iso_path.startsWith('/')) {
      return `${cdForm.value.storage_id}:${cdForm.value.iso_path}`
    }
    const matched = isoImages.value.find(
      (i) => i.full_path === cdForm.value.iso_path || i.id === cdForm.value.iso_path
    )
    return matched ? matched.id : cdForm.value.iso_path
  },
  set(val: string) {
    if (!val) {
      cdForm.value.storage_id = ''
      cdForm.value.iso_path = ''
      return
    }
    const matched = isoImages.value.find((i) => i.id === val || i.full_path === val)
    if (matched) {
      cdForm.value.storage_id = matched.storage_id
      cdForm.value.iso_path = matched.rel_path
      return
    }
    const parsed = parsePortableRef(val)
    cdForm.value.storage_id = parsed.storage_id
    cdForm.value.iso_path = parsed.rel_path
  },
})

function openEditCD(slot = 'ide2', isNew = false) {
  hwAddOpen.value = false
  const cur = (draft.value?.hardware.cdroms || []).find((c) => c.slot === slot)
  let targetSlot = slot
  if (isNew && cur) {
    const used = new Set((draft.value?.hardware.cdroms || []).map((c) => c.slot))
    targetSlot = ['ide2', 'ide3', 'sata2', 'ide0', 'ide1'].find((s) => !used.has(s)) || slot
  }
  cdModalIsNew.value = isNew && !cur
  cdForm.value = {
    slot: targetSlot,
    storage_id: cur?.storage_id || '',
    iso_path: cur?.iso_path || '',
    role: cur?.role || 'boot',
  }
  cdModalOpen.value = true
}

async function onPickedCDISO(path: string) {
  cdIsoPickerOpen.value = false
  const matched = isoImages.value.find((i) => i.full_path === path)
  if (matched) {
    cdForm.value.storage_id = matched.storage_id
    cdForm.value.iso_path = matched.rel_path
    return
  }
  const isoStore =
    datastores.value.find((d) => d.id === draft.value?.storage_id && (!d.content_types?.length || d.content_types.includes('iso'))) ||
    datastores.value.find((d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('iso')))
  if (!isoStore) {
    errMsg.value = 'No VMM Storage configured with ISO support.'
    return
  }
  await withBusy('import-cd-iso', async () => {
    try {
      const res = await fetch('/api/v1/vms/images/import-nas', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          source_path: path,
          target_storage_id: isoStore.id,
          delete_source: false,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
      const fileName = path.split('/').filter(Boolean).pop() || ''
      cdForm.value.storage_id = isoStore.id
      cdForm.value.iso_path = `isos/${fileName}`
      await loadAll(true)
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Failed to import ISO into VM Storage'
    }
  })
}

async function quickEjectCD(slot: string) {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  if (!next.hardware.cdroms) return
  const idx = next.hardware.cdroms.findIndex((c) => c.slot === slot)
  if (idx < 0 || !next.hardware.cdroms[idx].iso_path) return
  next.hardware.cdroms[idx] = { ...next.hardware.cdroms[idx], storage_id: '', iso_path: '' }
  await saveDraft(next, `Ejected ISO from CD/DVD drive (${slot}).`)
}

async function saveCDModal() {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  if (!next.hardware.cdroms) next.hardware.cdroms = []
  const idx = next.hardware.cdroms.findIndex((c) => c.slot === cdForm.value.slot)
  const item = { ...cdForm.value }
  if (idx >= 0) next.hardware.cdroms[idx] = item
  else next.hardware.cdroms.push(item)
  if (item.iso_path && item.role === 'boot' && Array.isArray(next.options.boot_order) && next.options.boot_order.length > 0) {
    const bootEntry = next.options.boot_order.find((b) => b.device === item.slot)
    if (bootEntry) {
      bootEntry.enabled = true
    } else {
      next.options.boot_order.push({ device: item.slot, enabled: true })
    }
  }
  if (await saveDraft(next, 'CD/DVD drive updated.')) {
    cdModalOpen.value = false
  }
}

function openSimpleHwModal(kind: typeof hwSimpleModal.value) {
  hwAddOpen.value = false
  if (!draft.value) return
  hwSimpleModal.value = kind
  simpleMemMB.value = draft.value.hardware.memory_mb
  simpleBalloon.value = draft.value.hardware.balloon_enabled !== false
  simpleBalloonMinMB.value = draft.value.hardware.balloon_min_mb || 0
  simpleMemShares.value = draft.value.hardware.memory_shares || 0
  simpleAllowKSM.value = draft.value.hardware.allow_ksm !== false
  simpleSockets.value = draft.value.hardware.sockets || 1
  simpleCores.value = draft.value.hardware.cores || 2
  simpleVCPUs.value = draft.value.hardware.vcpus || 0
  simpleCPUType.value = draft.value.hardware.cpu_type || 'host'
  simpleCPUUnits.value = draft.value.hardware.cpu_units || 0
  simpleCPULimit.value = draft.value.hardware.cpu_limit || 0
  simpleNUMA.value = Boolean(draft.value.hardware.numa)
  simpleHyperV.value = Boolean(draft.value.hardware.hyperv)
  simpleCPUPinning.value = draft.value.hardware.cpu_pinning || ''
  const flags: Record<string, 'on' | 'off' | ''> = {}
  for (const f of PROXMOX_CPU_FLAGS) {
    const val = draft.value.hardware.cpu_flags?.[f.name]
    flags[f.name] = val === 'on' || val === 'off' ? val : ''
  }
  simpleCPUFlags.value = flags
  simpleBIOS.value = (draft.value.hardware.bios as 'seabios' | 'ovmf') || 'ovmf'
  simpleDisplay.value = draft.value.hardware.display?.type || 'std'
  simpleVRAM.value = draft.value.hardware.display?.vram_mb || 16
  simpleMachine.value = draft.value.hardware.machine || 'q35'
  simpleSCSIHW.value = draft.value.hardware.scsi_hw || 'virtio-scsi-single'
  if (kind === 'pci') {
    pciSearch.value = ''
    const firstPCI = hostDevices.value.find((x) => x.kind === 'pci')
    simplePCI.value = firstPCI?.id || ''
    simplePCIAllFunctions.value = true
    simplePCIPrimaryGPU.value = false
    simplePCIRomBar.value = true
    simplePCIPCIExpress.value = true
  }
  if (kind === 'usb') {
    usbModalEditID.value = ''
    const firstUSB = hostDevices.value.find((x) => x.kind === 'usb')
    usbForm.value = {
      mode: 'vendor_product',
      vendor_product: firstUSB?.vendor_product || firstUSB?.id || '',
      host_bus_port: firstUSB?.bus_port || '',
      usb3: true,
    }
  }
}

function openEditUSB(u: VMUSBDevice) {
  if (!draft.value) return
  hwAddOpen.value = false
  hwSimpleModal.value = 'usb'
  usbModalEditID.value = u.id
  usbForm.value = {
    mode: (u.mode as 'spice' | 'vendor_product' | 'port') || 'vendor_product',
    vendor_product: u.vendor_product || '',
    host_bus_port: u.host_bus_port || '',
    usb3: u.usb3 !== false,
  }
}

async function saveSimpleHwModal() {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  switch (hwSimpleModal.value) {
    case 'memory':
      next.hardware.memory_mb = simpleMemMB.value
      next.hardware.balloon_enabled = simpleBalloon.value
      next.hardware.balloon_min_mb = simpleBalloon.value ? (simpleBalloonMinMB.value || 0) : 0
      next.hardware.memory_shares = simpleMemShares.value || 0
      next.hardware.allow_ksm = simpleAllowKSM.value
      break
    case 'cpu': {
      next.hardware.sockets = Math.max(1, simpleSockets.value || 1)
      next.hardware.cores = Math.max(1, simpleCores.value || 1)
      const total = next.hardware.sockets * next.hardware.cores
      next.hardware.vcpus = simpleVCPUs.value > 0 && simpleVCPUs.value < total ? simpleVCPUs.value : 0
      next.hardware.cpu_type = simpleCPUType.value
      next.hardware.cpu_units = simpleCPUUnits.value || 0
      next.hardware.cpu_limit = simpleCPULimit.value || 0
      next.hardware.numa = simpleNUMA.value
      next.hardware.hyperv = simpleHyperV.value
      next.hardware.cpu_pinning = simpleCPUPinning.value.trim()
      const cleanFlags: Record<string, string> = {}
      for (const [k, v] of Object.entries(simpleCPUFlags.value)) {
        if (v === 'on' || v === 'off') cleanFlags[k] = v
      }
      next.hardware.cpu_flags = Object.keys(cleanFlags).length > 0 ? cleanFlags : undefined
      break
    }
    case 'bios':
      next.hardware.bios = simpleBIOS.value
      break
    case 'display':
      next.hardware.display = { ...next.hardware.display, type: simpleDisplay.value, vram_mb: simpleVRAM.value }
      break
    case 'machine':
      next.hardware.machine = simpleMachine.value
      break
    case 'scsihw':
      next.hardware.scsi_hw = simpleSCSIHW.value
      break
    case 'usb': {
      if (!next.hardware.usb_devices) next.hardware.usb_devices = []
      const payload: VMUSBDevice = {
        id: usbModalEditID.value || `usb${next.hardware.usb_devices.length}`,
        mode: usbForm.value.mode,
        vendor_product: usbForm.value.mode === 'vendor_product' ? usbForm.value.vendor_product : '',
        host_bus_port: usbForm.value.mode === 'port' ? usbForm.value.host_bus_port : '',
        usb3: usbForm.value.usb3,
      }
      if (usbModalEditID.value) {
        const idx = next.hardware.usb_devices.findIndex((u) => u.id === usbModalEditID.value)
        if (idx >= 0) next.hardware.usb_devices[idx] = payload
      } else {
        next.hardware.usb_devices.push(payload)
      }
      break
    }
    case 'pci':
      if (simplePCI.value) {
        if (!next.hardware.pci_devices) next.hardware.pci_devices = []
        const sel = hostDevices.value.find((d) => d.kind === 'pci' && d.id === simplePCI.value)
        const devDesc = sel
          ? ([sel.vendor_name, sel.device_name].filter(Boolean).join(' ')
              ? `${sel.class_name ? sel.class_name + ': ' : ''}${[sel.vendor_name, sel.device_name].filter(Boolean).join(' ')}`
              : sel.label)
          : ''
        next.hardware.pci_devices.push({
          id: `hostpci${next.hardware.pci_devices.length}`,
          bdf: simplePCI.value,
          all_functions: simplePCIAllFunctions.value,
          primary_gpu: simplePCIPrimaryGPU.value,
          rom_bar: simplePCIRomBar.value,
          pci_express: simplePCIPCIExpress.value,
          label: devDesc,
        })
      }
      break
    case 'virtiofs':
      if (simpleVFS.value.host_path) {
        if (!next.hardware.virtiofs) next.hardware.virtiofs = []
        next.hardware.virtiofs.push({
          id: `vfs${next.hardware.virtiofs.length}`,
          host_path: simpleVFS.value.host_path,
          mount_tag: simpleVFS.value.mount_tag || 'share',
        })
      }
      break
  }
  if (await saveDraft(next, 'Hardware updated.')) {
    hwSimpleModal.value = ''
  }
}

async function addQuickHardware(kind: 'efi' | 'tpm' | 'serial' | 'cloudinit') {
  hwAddOpen.value = false
  if (!draft.value) return
  if (kind !== 'cloudinit' && isRunning.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  if (kind === 'efi') {
    next.hardware.bios = 'ovmf'
    next.hardware.efi_disk = { storage_id: next.storage_id, pre_enrolled_keys: false }
  } else if (kind === 'tpm') {
    next.hardware.tpm = { storage_id: next.storage_id, version: '2.0' }
  } else if (kind === 'serial') {
    if (!next.hardware.serial_ports) next.hardware.serial_ports = []
    if (!next.hardware.serial_ports.includes(0)) next.hardware.serial_ports.push(0)
  } else if (kind === 'cloudinit') {
    next.hardware.cloud_init = { enabled: true, slot: 'ide3', storage_id: next.storage_id, username: 'ubuntu' }
  }
  await saveDraft(next, 'Hardware device added.')
  if (kind === 'cloudinit') syncCloudInitForm()
}

const optionRows = computed<Array<{ key: OptionRowKey; label: string; value: string }>>(() => {
  if (!draft.value) return []
  const o = draft.value.options
  const sm = o.smbios || {}
  const smParts = [
    sm.uuid ? `uuid=${sm.uuid}` : '',
    sm.manufacturer ? `manufacturer=${sm.manufacturer}` : '',
    sm.product ? `product=${sm.product}` : '',
    sm.version ? `version=${sm.version}` : '',
    sm.serial ? `serial=${sm.serial}` : '',
    sm.sku ? `sku=${sm.sku}` : '',
    sm.family ? `family=${sm.family}` : '',
  ].filter(Boolean)
  const bootEnabled = (o.boot_order || []).filter((b) => b.enabled).map((b) => b.device)
  const localRtcText =
    o.local_time_rtc === true ? 'Yes' : o.local_time_rtc === false ? 'No' : 'Default (OS dependent)'
  const qgaText = o.guest_agent?.enabled
    ? `Enabled${o.guest_agent.run_trim ? ', fstrim_cloned_disks=1' : ''}${o.guest_agent.freeze_on_snapshot ? ', freeze-fs=1' : ''}`
    : 'Disabled'
  return [
    { key: 'name', label: 'Name', value: draft.value.name },
    {
      key: 'autostart',
      label: 'Start at boot',
      value: o.autostart === 'yes' ? 'Yes' : o.autostart === 'last_state' ? 'Restore last state' : 'No',
    },
    {
      key: 'start_order',
      label: 'Start/Shutdown order',
      value: `order=${o.start_order || 'any'}, up=${o.startup_delay_sec || 0}s, down=${o.shutdown_timeout_sec || 0}s`,
    },
    {
      key: 'os_type',
      label: 'OS Type',
      value:
        o.os_type === 'win11'
          ? 'Microsoft Windows 11/2022/2025'
          : o.os_type === 'win10'
            ? 'Microsoft Windows 10/2016/2019'
            : o.os_type === 'other'
              ? 'Other'
              : 'Linux 6.x - 2.6 Kernel',
    },
    {
      key: 'boot_order',
      label: 'Boot Order',
      value: bootEnabled.length > 0 ? bootEnabled.join('; ') : 'Auto (first disk, then CD-ROM)',
    },
    { key: 'tablet_pointer', label: 'Use tablet for pointer', value: o.tablet_pointer ? 'Yes' : 'No' },
    { key: 'hotplug', label: 'Hotplug', value: (o.hotplug && o.hotplug.length > 0) ? o.hotplug.join(', ') : 'disk, network, usb' },
    { key: 'acpi', label: 'ACPI support', value: o.acpi ? 'Yes' : 'No' },
    { key: 'kvm', label: 'KVM hardware virtualization', value: o.kvm ? 'Yes' : 'No' },
    { key: 'freeze_cpu', label: 'Freeze CPU at startup', value: o.freeze_cpu ? 'Yes' : 'No' },
    { key: 'local_time_rtc', label: 'Use local time for RTC', value: localRtcText },
    { key: 'rtc_start_date', label: 'RTC start date', value: o.rtc_start_date || 'now' },
    { key: 'smbios', label: 'SMBIOS settings (type1)', value: smParts.length > 0 ? smParts.join(', ') : 'uuid=' + (draft.value.uuid || 'auto') },
    { key: 'guest_agent', label: 'QEMU Guest Agent', value: qgaText },
    { key: 'protection', label: 'Protection', value: o.protection ? 'Yes' : 'No' },
    { key: 'boot_splash', label: 'BIOS Boot Logo', value: o.boot_splash || 'puq-lockup' },
  ]
})

function openEditOption(key: OptionRowKey) {
  if (!draft.value) return
  selectedOptionKey.value = key
  optDraftOptions.value = JSON.parse(JSON.stringify(draft.value.options))
  if (key === 'name') optDraftName.value = draft.value.name
  if (key === 'boot_order') {
    const existing = draft.value.options.boot_order ? [...draft.value.options.boot_order] : []
    const allDevs: string[] = [
      ...(draft.value.hardware.disks || []).map((d) => d.id),
      ...(draft.value.hardware.cdroms || []).map((c) => c.slot),
      ...(draft.value.hardware.networks || []).map((n) => n.id),
    ]
    const seen = new Set(existing.map((b) => b.device))
    for (const dev of allDevs) {
      if (!seen.has(dev)) existing.push({ device: dev, enabled: defaultBootOrderEnabled(dev) })
    }
    optDraftBootOrder.value = existing
    bootOrderTouched.value = true
  }
  if (key === 'hotplug') {
    optDraftHotplug.value = draft.value.options.hotplug?.length ? [...draft.value.options.hotplug] : ['disk', 'network', 'usb']
  }
  if (key === 'local_time_rtc') {
    optDraftLocalTimeRTC.value =
      draft.value.options.local_time_rtc === true ? 'yes' : draft.value.options.local_time_rtc === false ? 'no' : 'default'
  }
  if (key === 'smbios') {
    const sm = draft.value.options.smbios || {}
    optDraftSMBIOS.value = {
      uuid: sm.uuid || '',
      manufacturer: sm.manufacturer || '',
      product: sm.product || '',
      version: sm.version || '',
      serial: sm.serial || '',
      sku: sm.sku || '',
      family: sm.family || '',
    }
  }
  editOptionModal.value = key
}

function moveBootOrderRow(idx: number, delta: number) {
  const next = idx + delta
  if (next < 0 || next >= optDraftBootOrder.value.length) return
  const arr = [...optDraftBootOrder.value]
  const [item] = arr.splice(idx, 1)
  arr.splice(next, 0, item)
  optDraftBootOrder.value = arr
  bootOrderTouched.value = true
}

async function saveOptionsForm() {
  if (!draft.value || !optDraftOptions.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  next.options = JSON.parse(JSON.stringify(optDraftOptions.value))
  if (optDraftName.value.trim()) {
    next.name = resolvedOptionsVMName.value
  }
  const hasExplicitBootOrder = Boolean(draft.value.options.boot_order && draft.value.options.boot_order.length > 0)
  if (editOptionModal.value === 'boot_order' || bootOrderTouched.value || hasExplicitBootOrder) {
    next.options.boot_order = optDraftBootOrder.value
  } else {
    next.options.boot_order = draft.value.options.boot_order
  }
  next.options.hotplug = [...optDraftHotplug.value]
  next.options.local_time_rtc = optDraftLocalTimeRTC.value === 'default' ? undefined : optDraftLocalTimeRTC.value === 'yes'
  next.options.smbios = { ...optDraftSMBIOS.value }
  if (await saveDraft(next, 'Options updated.', 'options')) {
    optionsDirty.value = false
  }
}

async function removeHardwareDevice(kind: 'nic' | 'cdrom' | 'usb' | 'pci' | 'virtiofs' | 'serial' | 'efi' | 'tpm' | 'cloudinit', key?: string | number) {
  if (!draft.value) return
  const next = JSON.parse(JSON.stringify(draft.value)) as VMConfig
  switch (kind) {
    case 'nic':
      next.hardware.networks = (next.hardware.networks || []).filter((n) => n.id !== key)
      break
    case 'cdrom':
      next.hardware.cdroms = (next.hardware.cdroms || []).filter((c) => c.slot !== key)
      break
    case 'usb':
      next.hardware.usb_devices = (next.hardware.usb_devices || []).filter((u) => u.id !== key)
      break
    case 'pci':
      next.hardware.pci_devices = (next.hardware.pci_devices || []).filter((p) => p.id !== key)
      break
    case 'virtiofs':
      next.hardware.virtiofs = (next.hardware.virtiofs || []).filter((v) => v.id !== key)
      break
    case 'serial':
      next.hardware.serial_ports = (next.hardware.serial_ports || []).filter((p) => p !== key)
      break
    case 'efi':
      next.hardware.efi_disk = undefined
      break
    case 'tpm':
      next.hardware.tpm = undefined
      break
    case 'cloudinit':
      next.hardware.cloud_init = undefined
      break
  }
  await saveDraft(next, 'Hardware device removed.')
}

// Snapshots (async via Task Queue)
async function createSnapshot() {
  const trimmed = snapName.value.trim()
  if (!trimmed) {
    snapCreateErr.value = 'Snapshot name is required.'
    return
  }
  if (!/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,39}$/.test(trimmed)) {
    snapCreateErr.value = "Use 1–40 ASCII letters, digits, '.', '_' or '-' starting with a letter or digit."
    return
  }
  snapCreateErr.value = ''
  errMsg.value = ''
  await withBusy('create-snap', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/snapshots`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: trimmed,
          description: snapDesc.value.trim(),
          include_ram: isRunning.value && snapIncludeRAM.value,
          async: true,
        }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Snapshot failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      snapCreateOpen.value = false
      snapName.value = ''
      snapDesc.value = ''
      pushSuccess(`Snapshot "${trimmed}" queued in Task Queue.`, draft.value?.name || 'Virtual Machine')
    } catch (err) {
      snapCreateErr.value = err instanceof Error ? err.message : 'Snapshot failed'
    }
  })
}

function rollbackSnapshot(snap: VMSnapshotRecord) {
  const vmName = draft.value?.name || 'Virtual Machine'
  const stopNote = isRunning.value && !snap.include_ram
    ? ' The running VM will be stopped before rolling back this disk-only snapshot.'
    : ''
  confirmAction.value = {
    title: `Rollback to Snapshot "${snap.name}"`,
    message: `Rollback "${vmName}" to snapshot "${snap.name}"? Current unsaved disk changes will be lost.${stopNote}`,
    confirmLabel: 'Rollback',
    variant: 'warning',
    run: async () => {
      await withBusy(`rb-snap-${snap.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/snapshots/${encodeURIComponent(snap.id)}/rollback?async=true`, {
            method: 'POST',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Rollback failed')
          if (data.operation) vmTaskStore.upsertOperation(data.operation)
          await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
          emit('updated')
          pushSuccess(`Rollback to "${snap.name}" queued.`, vmName)
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Rollback failed'
        }
      })
    },
  }
}

async function saveSnapshotEdit() {
  if (!snapEditTarget.value) return
  await withBusy('edit-snap', async () => {
    try {
      const res = await fetch(
        `/api/v1/vms/${encodeURIComponent(props.vmUuid)}/snapshots/${encodeURIComponent(snapEditTarget.value!.id)}`,
        {
          method: 'PUT',
          credentials: 'include',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ description: snapEditDesc.value }),
        }
      )
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Update failed')
      await loadAll(true)
      snapEditTarget.value = null
      pushSuccess('Snapshot description updated.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Update failed'
    }
  })
}

function deleteSnapshot(snap: VMSnapshotRecord) {
  const vmName = draft.value?.name || 'Virtual Machine'
  confirmAction.value = {
    title: `Delete Snapshot "${snap.name}"`,
    message: `Permanently delete snapshot "${snap.name}" from "${vmName}"?`,
    confirmLabel: 'Delete Snapshot',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-snap-${snap.id}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/snapshots/${encodeURIComponent(snap.id)}?async=true`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Delete snapshot failed')
          if (data.operation) vmTaskStore.upsertOperation(data.operation)
          await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
          pushSuccess(`Deleting snapshot "${snap.name}".`, vmName)
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete snapshot failed'
        }
      })
    },
  }
}

// Backups
function openBackupNowModal() {
  backupForm.value = {
    storage_id: backupDatastores.value[0]?.id || '',
    mode: 'snapshot',
    compress: 'zstd',
    protected: false,
    notes: '',
  }
  backupNowOpen.value = true
}

async function startBackupNow() {
  if (isBusy('start-backup')) return
  errMsg.value = ''
  await withBusy('start-backup', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/backups`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...backupForm.value, async: true }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Backup start failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      backupNowOpen.value = false
      pushSuccess('Backup started in background task queue.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Backup failed'
    }
  })
}

async function toggleBackupProtect(b: VMBackupRecord) {
  await withBusy(`protect-${b.file_path}`, async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/protect', {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_path: b.file_path, protected: !b.protected }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || 'Protect toggle failed')
      await loadAll(true)
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Protect toggle failed'
    }
  })
}

async function saveBackupNotes() {
  if (!backupNotesTarget.value || isBusy('save-bkp-notes')) return
  await withBusy('save-bkp-notes', async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/notes', {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_path: backupNotesTarget.value!.file_path, notes: backupNotesText.value }),
      })
      if (!res.ok) throw new Error('Update notes failed')
      backupNotesTarget.value = null
      await loadAll(true)
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Update notes failed'
    }
  })
}

function deleteBackup(b: VMBackupRecord) {
  if (b.protected) {
    errMsg.value = 'Backup is protected. Remove protection lock first.'
    return
  }
  confirmAction.value = {
    title: 'Delete Backup Archive',
    message: `Permanently delete backup "${b.file_name}"?`,
    confirmLabel: 'Delete Backup',
    variant: 'danger',
    run: async () => {
      await withBusy(`del-bkp-${b.file_path}`, async () => {
        try {
          const res = await fetch(`/api/v1/vms/backups?file_path=${encodeURIComponent(b.file_path)}`, {
            method: 'DELETE',
            credentials: 'include',
          })
          const data = await res.json().catch(() => ({}))
          if (!res.ok) throw new Error(data.error || 'Delete backup failed')
          if (data.operation) {
            vmTaskStore.upsertOperation(data.operation)
            void vmTaskStore.refreshOperations()
          } else {
            vmTaskStore.markTargetRecentlyDeleted(b.file_path)
            backups.value = backups.value.filter((item) => item.file_path !== b.file_path)
            void loadAll(true)
          }
          pushSuccess(`Deleting backup ${b.file_name}...`, draft.value?.name || 'Virtual Machine')
        } catch (err) {
          errMsg.value = err instanceof Error ? err.message : 'Delete backup failed'
        }
      })
    },
  }
}

const restoreTargetVM = computed(() =>
  restoreForm.value.target_vm_uuid
    ? allVMs.value.find((v) => v.config.uuid === restoreForm.value.target_vm_uuid) || (vmView.value?.config.uuid === restoreForm.value.target_vm_uuid ? vmView.value : null)
    : null,
)
const restoreTargetMustStop = computed(() =>
  Boolean(restoreTargetVM.value && restoreTargetVM.value.status !== 'stopped'),
)

function openRestoreModal(b: VMBackupRecord) {
  restoreTarget.value = b
  restoreForm.value = {
    target_vm_uuid: props.vmUuid,
    storage_id: draft.value?.storage_id || b.storage_id || imageDatastores.value[0]?.id || '',
    start_after: false,
  }
}

async function startRestore() {
  if (!restoreTarget.value) return
  await withBusy('start-restore', async () => {
    try {
      const res = await fetch('/api/v1/vms/backups/restore', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          file_path: restoreTarget.value!.file_path,
          target_vm_uuid: restoreForm.value.target_vm_uuid || '',
          storage_id: restoreForm.value.storage_id,
          start_after: restoreForm.value.start_after,
          async: true,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Restore failed')
      if (data.operation) vmTaskStore.upsertOperation(data.operation)
      await vmTaskStore.refreshOperations()
      restoreTarget.value = null
      pushSuccess('Restore started in background task queue.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Restore failed'
    }
  })
}

// Cloud-Init save & preview
async function saveCloudInit() {
  if (!draft.value) return
  errMsg.value = ''
  const ci = draft.value.hardware.cloud_init || { enabled: true, slot: 'ide3', storage_id: draft.value.storage_id }
  ci.enabled = true
  const ipMap: Record<string, string> = {}
  for (const [nicID, cfg] of Object.entries(ciPerNIC.value)) {
    ipMap[nicID] =
      cfg.mode === 'static' && cfg.cidr.trim()
        ? `ip=${cfg.cidr.trim()}${cfg.gw.trim() ? `,gw=${cfg.gw.trim()}` : ''}`
        : 'ip=dhcp'
  }
  ci.ip_configs = ipMap
  if (!ciCustomMode.value) ci.custom_user_data = ''
  draft.value.hardware.cloud_init = ci

  await withBusy('save-cloudinit', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/cloudinit`, {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ cloud_init: ci, password: ciPassword.value || undefined }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Cloud-Init save failed')
      ciPassword.value = ''
      cloudInitDirty.value = false
      draft.value!.hardware.cloud_init = data.cloud_init || ci
      await Promise.all([loadAll(true), vmTaskStore.refreshOperations()])
      pushSuccess('Cloud-Init NoCloud ISO regenerated & saved.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Cloud-Init save failed'
    }
  })
}

async function openCloudInitPreview() {
  errMsg.value = ''
  await withBusy('preview-cloudinit', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/cloudinit/preview`, { credentials: 'include' })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || 'Preview failed')
      ciPreview.value = data
      ciPreviewOpen.value = true
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Preview failed'
    }
  })
}

// Firewall save
async function saveFirewall() {
  if (!draft.value) return
  await withBusy('save-fw', async () => {
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/firewall`, {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(draft.value!.firewall),
      })
      if (!res.ok) throw new Error('Save firewall failed')
      firewallDirty.value = false
      await loadAll(true)
      pushSuccess('Firewall rules saved.', draft.value?.name || 'Virtual Machine')
    } catch (err) {
      errMsg.value = err instanceof Error ? err.message : 'Firewall save failed'
    }
  })
}

function addFirewallRule() {
  if (!draft.value) return
  if (!draft.value.firewall.rules) draft.value.firewall.rules = []
  draft.value.firewall.rules.push({
    id: `r-${Date.now()}`,
    enabled: true,
    direction: fwRuleDraft.value.direction as 'IN' | 'OUT',
    action: fwRuleDraft.value.action as 'ACCEPT' | 'DROP' | 'REJECT',
    protocol: fwRuleDraft.value.protocol,
    dport: fwRuleDraft.value.dport,
    source: fwRuleDraft.value.source,
    comment: fwRuleDraft.value.comment,
  })
}

function formatBytes(b: number): string {
  if (!b) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  let v = b
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

watch(
  () => props.initialTab,
  (t) => {
    if (t) activeTab.value = t as DetailTab
  }
)

watch(
  () => vmTaskStore.state.lastCompletedSeq,
  () => {
    void loadAll(true)
  }
)

let unsubOpFinished: (() => void) | null = null

interface QGASummaryView {
  configured?: boolean
  vm_running?: boolean
  connected?: boolean
  version?: string
  hostname?: string
  timezone?: string
  os_info?: { pretty_name?: string; 'pretty-name'?: string; name?: string; kernel_release?: string; 'kernel-release'?: string }
  filesystems?: { name?: string; mountpoint: string; type: string; 'total-bytes'?: number; 'used-bytes'?: number }[]
  users?: { user: string; domain?: string }[]
}
const qgaSummary = ref<QGASummaryView | null>(null)
const qgaLoading = ref(false)
const qgaModal = ref<'password' | 'exec' | 'file' | null>(null)
const qgaBusy = ref(false)
const qgaPasswordForm = ref({ username: 'root', password: '', crypted: false })
const qgaExecForm = ref({ path: '/bin/sh', argsText: '-c "uname -a"', timeoutSec: 15 })
const qgaExecOutput = ref<{ exited?: boolean; exit_code?: number; stdout?: string; stderr?: string; timed_out?: boolean } | null>(null)
const qgaFileForm = ref({ path: '/etc/os-release', maxBytes: 65536 })
const qgaFileOutput = ref<{ content?: string; bytes?: number; truncated?: boolean } | null>(null)

async function loadQGAInfo() {
  if (!props.vmUuid) return
  qgaLoading.value = true
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/info`, { credentials: 'include' })
    if (res.ok) {
      qgaSummary.value = await res.json()
    }
  } catch {
    // ignore
  } finally {
    qgaLoading.value = false
  }
}

async function runQGASyncTime() {
  qgaBusy.value = true
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/sync-time`, { method: 'POST', credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to sync guest time')
    pushSuccess('Guest Clock Synced', 'Host UTC time applied via QEMU Guest Agent.')
  } catch (e: unknown) {
    pushToast({ kind: 'warning', title: 'QGA Sync Time', message: e instanceof Error ? e.message : String(e) })
  } finally {
    qgaBusy.value = false
  }
}

async function runQGAFSTrim() {
  qgaBusy.value = true
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/fstrim`, { method: 'POST', credentials: 'include' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to run fstrim')
    pushSuccess('Guest TRIM Completed', 'Discarded unused blocks on guest filesystems.')
  } catch (e: unknown) {
    pushToast({ kind: 'warning', title: 'QGA TRIM', message: e instanceof Error ? e.message : String(e) })
  } finally {
    qgaBusy.value = false
  }
}

async function submitQGASetPassword() {
  qgaBusy.value = true
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/set-password`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(qgaPasswordForm.value),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to set guest user password')
    pushSuccess('Guest Password Updated', `Updated password for ${qgaPasswordForm.value.username}.`)
    qgaPasswordForm.value.password = ''
    qgaModal.value = null
  } catch (e: unknown) {
    pushToast({ kind: 'warning', title: 'QGA Set Password', message: e instanceof Error ? e.message : String(e) })
  } finally {
    qgaBusy.value = false
  }
}

function parseShellArgs(raw: string): string[] {
  const out: string[] = []
  const re = /"([^"]*)"|'([^']*)'|(\S+)/g
  let m: RegExpExecArray | null
  while ((m = re.exec(raw)) !== null) {
    out.push(m[1] ?? m[2] ?? m[3] ?? '')
  }
  return out
}

async function submitQGAExec() {
  qgaBusy.value = true
  qgaExecOutput.value = null
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/exec`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: qgaExecForm.value.path,
        args: parseShellArgs(qgaExecForm.value.argsText),
        timeout_sec: qgaExecForm.value.timeoutSec || 15,
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to execute guest command')
    qgaExecOutput.value = data
  } catch (e: unknown) {
    pushToast({ kind: 'warning', title: 'QGA Exec', message: e instanceof Error ? e.message : String(e) })
  } finally {
    qgaBusy.value = false
  }
}

async function submitQGAReadFile() {
  qgaBusy.value = true
  qgaFileOutput.value = null
  try {
    const res = await fetch(`/api/v1/vms/${encodeURIComponent(props.vmUuid)}/qga/file-read`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: qgaFileForm.value.path, max_bytes: qgaFileForm.value.maxBytes }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || 'Failed to read guest file')
    qgaFileOutput.value = data
  } catch (e: unknown) {
    pushToast({ kind: 'warning', title: 'QGA Read File', message: e instanceof Error ? e.message : String(e) })
  } finally {
    qgaBusy.value = false
  }
}

onMounted(() => {
  vmTaskStore.startStream()
  void loadAll()
  void loadQGAInfo()
  void loadPoolsAndSnippets()
  void loadUsersAndGroups()
  pollTimer = window.setInterval(() => void loadAll(true), 3000)
  unsubOpFinished = vmTaskStore.onOperationFinished((op) => {
    if (op.vm_uuid !== props.vmUuid && op.target_id !== props.vmUuid) return
    void loadAll(true)
    if (op.status !== 'completed') return
    if (op.kind === 'vm_snapshot_delete' && op.target_id) {
      snapshots.value = snapshots.value.filter((s) => s.id !== op.target_id && s.name !== op.target_id)
    } else if (op.kind === 'disk_delete' && op.target_id && draft.value?.hardware) {
      draft.value.hardware.unused_disks = (draft.value.hardware.unused_disks || []).filter((u) => u.id !== op.target_id)
      draft.value.hardware.disks = (draft.value.hardware.disks || []).filter((d) => d.id !== op.target_id)
    } else if (op.kind === 'vm_delete') {
      emit('close')
    }
  })
})

onBeforeUnmount(() => {
  if (pollTimer) window.clearInterval(pollTimer)
  if (unsubOpFinished) {
    unsubOpFinished()
    unsubOpFinished = null
  }
})
</script>

<template>
  <div
    class="flex h-full flex-col text-xs"
    style="background-color: var(--puq-bg-window); color: var(--puq-text);"
  >
    <!-- Top VM Header Toolbar -->
    <div
      class="flex flex-wrap items-center justify-between gap-2 border-b px-3 py-2"
      style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
    >
      <div class="flex items-center gap-2 min-w-0">
        <span class="font-semibold text-sm truncate">{{ vmView?.config.name || 'Virtual Machine' }}</span>
        <span
          class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
          :class="
            effectiveDetailStatus === 'backing_up'
              ? 'bg-indigo-500/20 text-indigo-300'
              : effectiveDetailStatus === 'restoring'
                ? 'bg-amber-500/20 text-amber-300'
                : effectiveDetailStatus === 'cloning'
                  ? 'bg-cyan-500/20 text-cyan-300'
                  : effectiveDetailStatus === 'deleting'
                    ? 'bg-rose-500/20 text-rose-400'
                    : effectiveDetailStatus === 'running'
                      ? 'bg-emerald-500/20 text-emerald-400'
                      : 'bg-slate-500/20 text-slate-400'
          "
        >
          {{ effectiveDetailStatus.replace('_', ' ') }}
        </span>
        <PuqLoader v-if="loading" variant="spinner" size="xs" />
        <button
          v-if="vmActiveTasks.length > 0"
          type="button"
          class="inline-flex items-center gap-1.5 rounded-full bg-sky-500/20 px-2.5 py-0.5 text-[10px] font-semibold text-sky-400 hover:bg-sky-500/30 cursor-pointer"
          @click="activeTab = 'tasks'"
        >
          <PuqLoader variant="spinner" size="xs" />
          <span>{{ vmActiveTasks[0].phase || vmActiveTasks[0].title }} ({{ Math.round(vmActiveTasks[0].percent) }}%)</span>
        </button>
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <button
          v-if="!isRunning"
          type="button"
          :disabled="isBusy('power-start') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 text-white font-medium hover:bg-emerald-500 disabled:opacity-55 cursor-pointer"
          @click="powerAction('start')"
        >
          <PuqLoader v-if="isBusy('power-start')" variant="spinner" size="xs" />
          <Play v-else class="h-3.5 w-3.5" />
          <span>Start</span>
        </button>
        <button
          v-if="isRunning"
          type="button"
          :disabled="isBusy('power-shutdown') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md border px-2.5 py-1 font-medium disabled:opacity-55 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="powerAction('shutdown')"
        >
          <PuqLoader v-if="isBusy('power-shutdown')" variant="spinner" size="xs" />
          <Power v-else class="h-3.5 w-3.5 text-amber-400" />
          <span>Shutdown</span>
        </button>
        <button
          v-if="isRunning"
          type="button"
          :disabled="isBusy('power-stop') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md border px-2.5 py-1 font-medium disabled:opacity-55 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="powerAction('stop')"
        >
          <PuqLoader v-if="isBusy('power-stop')" variant="spinner" size="xs" />
          <Square v-else class="h-3.5 w-3.5 text-rose-400" />
          <span>Stop</span>
        </button>
        <button
          v-if="isPaused"
          type="button"
          :disabled="isBusy('power-resume') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 text-white font-medium disabled:opacity-55 cursor-pointer"
          @click="powerAction('resume')"
        >
          <PuqLoader v-if="isBusy('power-resume')" variant="spinner" size="xs" />
          <span>Resume</span>
        </button>
        <button
          v-if="isRunning"
          type="button"
          :disabled="isBusy('power-reboot') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md border px-2.5 py-1 font-medium disabled:opacity-55 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="powerAction('reboot')"
        >
          <PuqLoader v-if="isBusy('power-reboot')" variant="spinner" size="xs" />
          <RotateCcw v-else class="h-3.5 w-3.5" />
          <span>Reboot</span>
        </button>
        <button
          v-if="isAdmin"
          type="button"
          :disabled="isBusy('clone-vm') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md border px-2.5 py-1 font-medium disabled:opacity-55 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="openCloneModal"
        >
          <PuqLoader v-if="isBusy('clone-vm')" variant="spinner" size="xs" />
          <span>Clone</span>
        </button>
        <button
          v-if="isAdmin && !isRunning"
          type="button"
          :disabled="isBusy('delete-vm') || isVMLockedForEdit"
          class="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-500/15 px-2.5 py-1 text-rose-400 font-medium disabled:opacity-55 cursor-pointer"
          @click="openDeleteVMModal"
        >
          <PuqLoader v-if="isBusy('delete-vm')" variant="spinner" size="xs" />
          <Trash2 v-else class="h-3.5 w-3.5" />
          <span>Delete</span>
        </button>
        <button
          type="button"
          :disabled="isBusy('refresh-all')"
          class="rounded-md border p-1 disabled:opacity-55 cursor-pointer"
          style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          @click="withBusy('refresh-all', () => loadAll(true))"
        >
          <PuqLoader v-if="isBusy('refresh-all')" variant="spinner" size="xs" />
          <RefreshCw v-else class="h-3.5 w-3.5" />
        </button>
      </div>
    </div>

    <div v-if="canResetStuckLock && lockStatusBannerText" class="border-b border-amber-500/30 bg-amber-500/15 px-3 py-1.5 text-amber-300 flex items-center justify-between gap-2">
      <div class="flex items-center gap-2">
        <PuqLoader variant="spinner" size="xs" />
        <span>{{ lockStatusBannerText }}</span>
      </div>
      <button
        v-if="canResetStuckLock"
        type="button"
        :disabled="isBusy('reset-vm-lock')"
        class="rounded border border-amber-400/50 bg-amber-500/20 px-2 py-0.5 text-[11px] font-medium text-amber-200 hover:bg-amber-500/30 disabled:opacity-50 cursor-pointer"
        @click="resetStuckLock"
      >
        Reset Status / Unlock
      </button>
    </div>

    <div v-if="errMsg" class="border-b border-rose-500/30 bg-rose-500/15 px-3 py-1.5 text-rose-300 flex justify-between">
      <span>{{ errMsg }}</span>
      <button type="button" class="underline cursor-pointer" @click="errMsg = ''">Dismiss</button>
    </div>

    <!-- Body: Proxmox-style Left Tab Strip + Content -->
    <div class="flex flex-1 min-h-0">
      <aside
        class="w-44 shrink-0 overflow-y-auto border-r p-2 space-y-0.5"
        style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);"
      >
        <button
          v-for="item in [
            { id: 'summary', label: 'Summary', icon: Activity },
            { id: 'console', label: 'Console', icon: Monitor },
            { id: 'hardware', label: 'Hardware', icon: Cpu },
            { id: 'options', label: 'Options', icon: Sliders },
            { id: 'cloudinit', label: 'Cloud-Init', icon: Cloud },
            { id: 'tasks', label: 'Task History', icon: History },
            { id: 'snapshots', label: 'Snapshots', icon: Camera },
            { id: 'backup', label: 'Backup', icon: Archive },
            { id: 'firewall', label: 'Firewall', icon: Shield },
            { id: 'permissions', label: 'Permissions', icon: Users },
          ]"
          :key="item.id"
          type="button"
          class="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-left text-xs font-medium transition cursor-pointer"
          :class="activeTab === item.id ? 'bg-[#0077e6] text-white' : 'hover:opacity-85'"
          @click="activeTab = item.id as DetailTab"
        >
          <component :is="item.icon" class="h-3.5 w-3.5 shrink-0" />
          <span>{{ item.label }}</span>
        </button>
      </aside>

      <main class="flex-1 overflow-y-auto p-4 min-w-0">
        <div v-if="loading && !draft" class="p-8 flex flex-col items-center justify-center gap-2" style="color: var(--puq-text-muted);">
          <PuqLoader variant="spinner" size="md" />
          <span>Loading VM configuration...</span>
        </div>

        <!-- SUMMARY -->
        <div v-else-if="activeTab === 'summary' && draft && vmView" class="space-y-4">
          <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div class="rounded-xl border p-4 space-y-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="font-semibold text-sm">Resource Usage</div>
              <div class="space-y-1">
                <div class="flex justify-between">
                  <span style="color: var(--puq-text-muted);">CPU usage</span>
                  <span class="font-mono" :class="pctTextClass(vmView.host_cpu_percent || 0, cpuAlertThreshold)">{{ (vmView.host_cpu_percent || 0).toFixed(1) }}% of {{ (draft.hardware.sockets || 1) * (draft.hardware.cores || 1) }} vCPU(s)</span>
                </div>
                <div class="h-2 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                  <div class="h-full transition-all duration-300" :class="barColorClass(vmView.host_cpu_percent || 0, cpuAlertThreshold, 'bg-[#0077e6]')" :style="{ width: `${Math.min(100, vmView.host_cpu_percent || 0)}%` }" />
                </div>
              </div>
              <div class="space-y-1">
                <div class="flex justify-between">
                  <span style="color: var(--puq-text-muted);">Memory usage</span>
                  <span class="font-mono" :class="pctTextClass(((vmView.host_mem_bytes || 0) / ((draft.hardware.memory_mb || 1) * 1024 * 1024)) * 100, memAlertThreshold)">
                    {{ Math.round((vmView.host_mem_bytes || 0) / (1024 * 1024)) }} MiB / {{ draft.hardware.memory_mb }} MiB
                  </span>
                </div>
                <div class="h-2 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
                  <div
                    class="h-full transition-all duration-300"
                    :class="barColorClass(((vmView.host_mem_bytes || 0) / ((draft.hardware.memory_mb || 1) * 1024 * 1024)) * 100, memAlertThreshold, 'bg-emerald-500')"
                    :style="{ width: `${Math.min(100, ((vmView.host_mem_bytes || 0) / ((draft.hardware.memory_mb || 1) * 1024 * 1024)) * 100)}%` }"
                  />
                </div>
              </div>
              <div class="flex justify-between pt-1">
                <span style="color: var(--puq-text-muted);">IP Address(es)</span>
                <span class="font-mono">{{ vmView.guest_ips?.length ? vmView.guest_ips.join(', ') : '—' }}</span>
              </div>
              <div class="flex justify-between items-center">
                <span style="color: var(--puq-text-muted);">QEMU Guest Agent</span>
                <span
                  class="rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase"
                  :class="qgaSummary?.connected
                    ? 'bg-emerald-500/20 text-emerald-400'
                    : vmView.guest_agent_state === 'not_configured' || !draft.options.guest_agent?.enabled
                      ? 'bg-slate-500/20 text-slate-400'
                      : 'bg-amber-500/20 text-amber-400'"
                >
                  {{
                    qgaSummary?.connected
                      ? `Connected${qgaSummary.version ? ` · v${qgaSummary.version}` : ''}`
                      : !draft.options.guest_agent?.enabled
                        ? 'Not Configured'
                        : 'Offline'
                  }}
                </span>
              </div>
              <div class="rounded-lg border p-2.5 space-y-2 text-[11px]" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                <div v-if="qgaSummary?.connected" class="space-y-1">
                  <div v-if="qgaSummary.os_info?.['pretty-name'] || qgaSummary.os_info?.pretty_name" class="flex justify-between gap-2">
                    <span style="color: var(--puq-text-muted);">Guest OS</span>
                    <span class="font-medium truncate">{{ qgaSummary.os_info['pretty-name'] || qgaSummary.os_info.pretty_name }}</span>
                  </div>
                  <div v-if="qgaSummary.hostname" class="flex justify-between gap-2">
                    <span style="color: var(--puq-text-muted);">Hostname</span>
                    <span class="font-mono">{{ qgaSummary.hostname }}<span v-if="qgaSummary.timezone"> · {{ qgaSummary.timezone }}</span></span>
                  </div>
                  <div v-if="qgaSummary.users?.length" class="flex justify-between gap-2">
                    <span style="color: var(--puq-text-muted);">Active Users</span>
                    <span class="font-mono">{{ qgaSummary.users.map((u) => u.user).join(', ') }}</span>
                  </div>
                  <div v-if="qgaSummary.filesystems?.length" class="pt-1 space-y-1">
                    <div class="font-medium" style="color: var(--puq-text-muted);">Guest Filesystems</div>
                    <div v-for="fs in qgaSummary.filesystems.slice(0, 4)" :key="fs.mountpoint" class="flex justify-between font-mono text-[10px]">
                      <span>{{ fs.mountpoint }} ({{ fs.type }})</span>
                      <span v-if="fs['total-bytes']">{{ formatBytes(fs['used-bytes'] || 0) }} / {{ formatBytes(fs['total-bytes']) }}</span>
                    </div>
                  </div>
                </div>
                <div v-else style="color: var(--puq-text-muted);">
                  {{ !draft.options.guest_agent?.enabled
                    ? 'Enable QEMU Guest Agent in Options to unlock guest telemetry, fs-freeze, and commands.'
                    : 'Linux: install & start qemu-guest-agent · Windows: mount virtio-win.iso from VMM → ISO and install qemu-ga.' }}
                </div>
                <div class="flex flex-wrap gap-1.5 pt-1">
                  <button type="button" class="rounded border px-2 py-0.5 text-[10px] hover:opacity-85 cursor-pointer" style="border-color: var(--puq-border);" @click="loadQGAInfo">
                    {{ qgaLoading ? 'Checking...' : 'Refresh QGA' }}
                  </button>
                  <button type="button" :disabled="!qgaSummary?.connected || qgaBusy" class="rounded border px-2 py-0.5 text-[10px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="runQGASyncTime">
                    Sync Time
                  </button>
                  <button type="button" :disabled="!qgaSummary?.connected || qgaBusy" class="rounded border px-2 py-0.5 text-[10px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="runQGAFSTrim">
                    Run TRIM
                  </button>
                  <button v-if="isAdmin" type="button" :disabled="!qgaSummary?.connected" class="rounded border px-2 py-0.5 text-[10px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaModal = 'password'">
                    Set Password
                  </button>
                  <button v-if="isAdmin" type="button" :disabled="!qgaSummary?.connected" class="rounded border px-2 py-0.5 text-[10px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaExecOutput = null; qgaModal = 'exec'">
                    Run Command
                  </button>
                  <button v-if="isAdmin" type="button" :disabled="!qgaSummary?.connected" class="rounded border px-2 py-0.5 text-[10px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaFileOutput = null; qgaModal = 'file'">
                    Read File
                  </button>
                </div>
              </div>
            </div>

            <div class="rounded-xl border p-4 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="font-semibold text-sm">Status &amp; Configuration</div>
              <div class="flex justify-between gap-2"><span style="color: var(--puq-text-muted);">UUID</span><span class="font-mono text-[11px] select-all truncate">{{ draft.uuid }}</span></div>
              <div class="flex justify-between items-center gap-2">
                <span style="color: var(--puq-text-muted);">Config Storage</span>
                <div class="flex items-center gap-2">
                  <span class="font-medium text-[11px]">{{ storageDisplayName(vmView.config.storage_id || draft.storage_id) }}</span>
                  <button
                    v-if="isAdmin && imageDatastores.length > 1"
                    type="button"
                    :disabled="isVMLockedForEdit"
                    class="rounded border px-1.5 py-0.5 text-[10px] font-medium hover:bg-[#0077e6] hover:text-white disabled:opacity-45 cursor-pointer"
                    style="border-color: var(--puq-border);"
                    @click="openMoveStorageModal"
                  >
                    Move
                  </button>
                </div>
              </div>
              <div class="flex justify-between items-center gap-2">
                <span style="color: var(--puq-text-muted);">Resource Pool</span>
                <select
                  :value="draft.pool_id || ''"
                  :disabled="!isAdmin"
                  class="rounded border px-2 py-0.5 text-[11px]"
                  style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  @change="assignVMPool(($event.target as HTMLSelectElement).value)"
                >
                  <option value="">Unassigned</option>
                  <option v-for="p in vmPools" :key="p.id" :value="p.id">{{ p.name }}</option>
                </select>
              </div>
              <div class="flex justify-between items-center gap-2">
                <span style="color: var(--puq-text-muted);">Lifecycle</span>
                <div class="flex items-center gap-1.5">
                  <span v-if="draft.template" class="rounded bg-indigo-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-indigo-400">TEMPLATE</span>
                  <span v-if="draft.template_parent_uuid" class="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-400">LINKED CLONE</span>
                  <span v-if="draft.options.protection" class="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-400">PROTECTED</span>
                  <button v-if="isAdmin && !draft.template && !isRunning" type="button" class="rounded border px-1.5 py-0.5 text-[10px] hover:opacity-85 cursor-pointer" style="border-color: var(--puq-border);" @click="convertVMToTemplate">
                    Convert to Template
                  </button>
                  <button v-if="isAdmin && draft.template_parent_uuid && !isRunning" type="button" class="rounded border px-1.5 py-0.5 text-[10px] hover:opacity-85 cursor-pointer" style="border-color: var(--puq-border);" @click="flattenLinkedVM">
                    Flatten
                  </button>
                </div>
              </div>
              <div class="flex justify-between"><span style="color: var(--puq-text-muted);">BIOS / Machine</span><span class="font-mono">{{ draft.hardware.bios }} / {{ draft.hardware.machine }}</span></div>
              <div class="flex justify-between"><span style="color: var(--puq-text-muted);">SCSI Controller</span><span class="font-mono">{{ draft.hardware.scsi_hw }}</span></div>
              <div class="flex justify-between"><span style="color: var(--puq-text-muted);">Disks</span><span class="font-mono">{{ (draft.hardware.disks || []).length }}</span></div>
              <div class="flex justify-between"><span style="color: var(--puq-text-muted);">Network Interfaces</span><span class="font-mono">{{ draft.hardware.networks?.length || 0 }}</span></div>
              <div class="flex justify-between"><span style="color: var(--puq-text-muted);">Snapshots</span><span class="font-mono">{{ snapshots.length }}</span></div>
            </div>
          </div>

          <VMMMetricsCharts
            :vm-uuid="vmUuid"
            :vm-name="draft.name"
            :is-admin="isAdmin"
            :stats-mode="draft.options.stats_mode || 'inherit'"
            @update-stats-mode="onUpdateStatsMode"
          />

          <div class="rounded-xl border p-4 space-y-2" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <div class="flex items-center justify-between">
              <span class="font-semibold">Notes</span>
              <button
                v-if="isAdmin"
                type="button"
                :disabled="saving || Boolean(notesOp) || isVMLockedForEdit"
                class="inline-flex items-center gap-1.5 rounded bg-[#0077e6] px-3 py-1 text-white font-medium hover:bg-[#0066cc] disabled:opacity-55 cursor-pointer"
                @click="saveDraft(draft, 'Notes queued.', 'notes')"
              >
                <PuqLoader v-if="saving || Boolean(notesOp)" variant="spinner" size="xs" />
                <Save v-else class="h-3.5 w-3.5" />
                <span>{{ notesOp ? 'Saving...' : 'Save Notes' }}</span>
              </button>
            </div>
            <textarea
              v-model="draft.description"
              :disabled="isVMLockedForEdit"
              rows="4"
              class="w-full rounded-lg border p-2 text-xs"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              placeholder="VM notes..."
              @input="notesDirty = true"
            />
          </div>
        </div>

        <!-- CONSOLE -->
        <div v-else-if="activeTab === 'console' && draft" class="h-full min-h-[460px] flex flex-col">
          <div v-if="!isRunning" class="rounded-xl border p-6 text-center" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            VM is currently stopped. Click <strong>Start</strong> above to connect to Console.
          </div>
          <VMMNoVNCConsole
            v-else
            :vm-uuid="vmUuid"
            :vm-name="draft.name"
            :has-serial="(draft.hardware.serial_ports?.length || 0) > 0"
            class="flex-1 rounded-xl overflow-hidden border border-[var(--puq-border)]"
          />
        </div>

        <!-- HARDWARE (Modern Icon-Rich PUQ-NAS Layout + Live Hotplug + Unused Disks) -->
        <div v-else-if="activeTab === 'hardware' && draft" class="space-y-3" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div
            v-if="isRunning"
            class="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-amber-300 text-[11px] flex items-center justify-between gap-2"
          >
            <span>
              VM is running. <strong>Hotplug supported:</strong> VirtIO/VirtIO-SCSI disks (add/grow/throttle/detach), Network adapters (add/bridge/VLAN/link/remove), CD/DVD media swap, and Cloud-Init. Cold-only hardware requires shutdown.
            </span>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="relative">
              <button
                v-if="isAdmin"
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-3.5 py-1.5 text-white font-semibold hover:bg-[#0066cc] shadow-sm cursor-pointer"
                @click="hwAddOpen = !hwAddOpen"
              >
                <Plus class="h-3.5 w-3.5" />
                <span>Add Hardware</span>
              </button>
              <div
                v-if="hwAddOpen"
                class="absolute left-0 top-9 z-40 w-64 rounded-xl border py-1.5 shadow-2xl"
                style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
              >
                <button
                  type="button"
                  class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer"
                  @click="openAddDisk"
                >
                  <span class="flex items-center gap-2"><HardDrive class="h-3.5 w-3.5 text-sky-400" /><span>Hard Disk</span></span>
                  <span v-if="isRunning" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[9px] text-emerald-400">Hotplug</span>
                </button>
                <button
                  type="button"
                  class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer"
                  @click="openEditCD('ide2', true)"
                >
                  <span class="flex items-center gap-2"><Disc class="h-3.5 w-3.5 text-indigo-400" /><span>CD/DVD Drive</span></span>
                  <span v-if="isRunning" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[9px] text-emerald-400">Hotplug</span>
                </button>
                <button
                  type="button"
                  class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer"
                  @click="openAddNIC"
                >
                  <span class="flex items-center gap-2"><Network class="h-3.5 w-3.5 text-emerald-400" /><span>Network Device</span></span>
                  <span v-if="isRunning" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[9px] text-emerald-400">Hotplug</span>
                </button>
                <button
                  type="button"
                  class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 cursor-pointer"
                  @click="addQuickHardware('cloudinit')"
                >
                  <span class="flex items-center gap-2"><Cloud class="h-3.5 w-3.5 text-cyan-400" /><span>Cloud-Init Drive</span></span>
                </button>
                <div class="my-1 border-t" style="border-color: var(--puq-border);" />
                <button type="button" :disabled="isRunning" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="addQuickHardware('efi')">
                  <span class="flex items-center gap-2"><KeyRound class="h-3.5 w-3.5 text-amber-400" /><span>EFI Disk</span></span>
                  <span v-if="isRunning" class="text-[9px]" style="color: var(--puq-text-muted);">Stopped</span>
                </button>
                <button type="button" :disabled="isRunning" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="addQuickHardware('tpm')">
                  <span class="flex items-center gap-2"><ShieldCheck class="h-3.5 w-3.5 text-amber-400" /><span>TPM State</span></span>
                  <span v-if="isRunning" class="text-[9px]" style="color: var(--puq-text-muted);">Stopped</span>
                </button>
                <button type="button" :disabled="isRunning && (!draft.hardware.usb_controller || draft.hardware.usb_controller === 'disabled')" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="openSimpleHwModal('usb')">
                  <span class="flex items-center gap-2"><Usb class="h-3.5 w-3.5 text-purple-400" /><span>USB Device</span></span>
                  <span v-if="isRunning && draft.hardware.usb_controller && draft.hardware.usb_controller !== 'disabled'" class="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[9px] text-emerald-400">Hotplug</span>
                </button>
                <button type="button" :disabled="isRunning" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="openSimpleHwModal('pci')">
                  <span class="flex items-center gap-2"><CircuitBoard class="h-3.5 w-3.5 text-rose-400" /><span>PCI Device</span></span>
                  <span v-if="isRunning" class="text-[9px]" style="color: var(--puq-text-muted);">Stopped</span>
                </button>
                <button type="button" :disabled="isRunning" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="addQuickHardware('serial')">
                  <span class="flex items-center gap-2"><Terminal class="h-3.5 w-3.5 text-slate-400" /><span>Serial Port</span></span>
                </button>
                <button type="button" :disabled="isRunning" class="flex w-full items-center justify-between px-3 py-1.5 text-left hover:bg-[#0077e6]/15 disabled:opacity-40 cursor-pointer" @click="openSimpleHwModal('virtiofs')">
                  <span class="flex items-center gap-2"><FolderOpen class="h-3.5 w-3.5 text-teal-400" /><span>VirtioFS Shared Folder</span></span>
                </button>
              </div>
            </div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              Double-click a hardware row to edit
            </div>
          </div>

          <!-- Modern Card-Style Hardware List -->
          <div class="rounded-xl border divide-y overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <!-- Memory -->
            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('memory', isRunning || Boolean(hwOp('hardware', 'memory')))" @click="selectedHwKey = 'memory'" @dblclick="!isRunning && !hwOp('hardware', 'memory') && openSimpleHwModal('memory')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-emerald-500/15 text-emerald-400"><Server class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2 font-semibold">
                    <span>Memory</span>
                    <span v-if="hwOp('hardware', 'memory')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" /><span>Configuring...</span>
                    </span>
                  </div>
                  <div class="flex flex-wrap gap-1.5 text-[11px]" style="color: var(--puq-text-muted);">
                    <span class="font-mono">{{ draft.hardware.memory_mb }} MiB</span>
                    <span v-if="draft.hardware.balloon_enabled !== false && draft.hardware.balloon_min_mb" class="font-mono">(min {{ draft.hardware.balloon_min_mb }} MiB)</span>
                    <span>·</span>
                    <span>Ballooning: {{ draft.hardware.balloon_enabled !== false ? 'Yes' : 'No' }}</span>
                    <span v-if="draft.hardware.allow_ksm === false">· KSM: No</span>
                  </div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'memory'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('memory')">Edit</button>
            </div>

            <!-- Processors -->
            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('cpu', isRunning || Boolean(hwOp('hardware', 'cpu')))" @click="selectedHwKey = 'cpu'" @dblclick="!isRunning && !hwOp('hardware', 'cpu') && openSimpleHwModal('cpu')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-sky-500/15 text-sky-400"><Cpu class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2 font-semibold">
                    <span>Processors</span>
                    <span v-if="hwOp('hardware', 'cpu')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" /><span>Configuring...</span>
                    </span>
                  </div>
                  <div class="flex flex-wrap gap-1.5 text-[11px]" style="color: var(--puq-text-muted);">
                    <span class="font-mono">{{ (draft.hardware.sockets || 1) * (draft.hardware.cores || 1) }} vCPU</span>
                    <span>({{ draft.hardware.sockets }} socket, {{ draft.hardware.cores }} core<span v-if="draft.hardware.vcpus">, vcpus={{ draft.hardware.vcpus }}</span>)</span>
                    <span class="rounded px-1.5 font-mono text-[10px]" style="background-color: var(--puq-bg-muted);">{{ draft.hardware.cpu_type }}</span>
                    <span v-if="draft.hardware.numa" class="rounded px-1.5 font-mono text-[10px]" style="background-color: var(--puq-bg-muted);">numa</span>
                    <span v-if="draft.hardware.cpu_limit" class="rounded px-1.5 font-mono text-[10px]" style="background-color: var(--puq-bg-muted);">cpulimit={{ draft.hardware.cpu_limit }}</span>
                  </div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'cpu'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('cpu')">Edit</button>
            </div>

            <!-- BIOS / Machine / Display / SCSI Controller -->
            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('bios', isRunning || Boolean(hwOp('hardware', 'bios')))" @click="selectedHwKey = 'bios'" @dblclick="!isRunning && !hwOp('hardware', 'bios') && openSimpleHwModal('bios')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-amber-500/15 text-amber-400"><ShieldCheck class="h-4 w-4" /></div>
                <div>
                  <div class="flex items-center gap-2 font-semibold">
                    <span>BIOS</span>
                    <span v-if="hwOp('hardware', 'bios')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ draft.hardware.bios === 'ovmf' ? 'OVMF (UEFI)' : 'SeaBIOS' }}</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'bios'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('bios')">Edit</button>
            </div>

            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('display', isRunning || Boolean(hwOp('hardware', 'display')))" @click="selectedHwKey = 'display'" @dblclick="!isRunning && !hwOp('hardware', 'display') && openSimpleHwModal('display')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-indigo-500/15 text-indigo-400"><Monitor class="h-4 w-4" /></div>
                <div>
                  <div class="flex items-center gap-2 font-semibold">
                    <span>Display</span>
                    <span v-if="hwOp('hardware', 'display')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ draft.hardware.display?.type || 'std' }} ({{ draft.hardware.display?.vram_mb || 16 }} MiB)</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'display'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('display')">Edit</button>
            </div>

            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('machine', isRunning || Boolean(hwOp('hardware', 'machine')))" @click="selectedHwKey = 'machine'" @dblclick="!isRunning && !hwOp('hardware', 'machine') && openSimpleHwModal('machine')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-slate-500/15 text-slate-300"><Layers class="h-4 w-4" /></div>
                <div>
                  <div class="flex items-center gap-2 font-semibold">
                    <span>Machine</span>
                    <span v-if="hwOp('hardware', 'machine')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ draft.hardware.machine }}</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'machine'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('machine')">Edit</button>
            </div>

            <div class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('scsihw', isRunning || Boolean(hwOp('hardware', 'scsihw')))" @click="selectedHwKey = 'scsihw'" @dblclick="!isRunning && !hwOp('hardware', 'scsihw') && openSimpleHwModal('scsihw')">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-slate-500/15 text-slate-300"><Sliders class="h-4 w-4" /></div>
                <div>
                  <div class="flex items-center gap-2 font-semibold">
                    <span>SCSI Controller</span>
                    <span v-if="hwOp('hardware', 'scsihw')" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ draft.hardware.scsi_hw }}</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning || Boolean(hwOp('hardware', 'scsihw'))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openSimpleHwModal('scsihw')">Edit</button>
            </div>

            <!-- EFI / TPM -->
            <div v-if="draft.hardware.efi_disk" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="isRunning ? 'opacity-65' : ''">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-amber-500/15 text-amber-400"><KeyRound class="h-4 w-4" /></div>
                <div>
                  <div class="font-semibold">EFI Disk</div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ storageDisplayName(draft.hardware.efi_disk.storage_id || draft.storage_id) }} · pre-enrolled-keys={{ draft.hardware.efi_disk.pre_enrolled_keys ? '1' : '0' }}</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('efi')">Remove</button>
            </div>

            <div v-if="draft.hardware.tpm" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="isRunning ? 'opacity-65' : ''">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-amber-500/15 text-amber-400"><ShieldCheck class="h-4 w-4" /></div>
                <div>
                  <div class="font-semibold">TPM State</div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ storageDisplayName(draft.hardware.tpm.storage_id || draft.storage_id) }} · v{{ draft.hardware.tpm.version }}</div>
                </div>
              </div>
              <button type="button" :disabled="isRunning" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('tpm')">Remove</button>
            </div>

            <!-- Hard Disks -->
            <div
              v-for="d in (draft.hardware.disks || [])"
              :key="d.id"
              class="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5"
              :class="hwRowClass(`disk-${d.id}`, Boolean(hwOp('disk', d.id)))"
              @click="selectedHwKey = `disk-${d.id}`"
              @dblclick="!hwOp('disk', d.id) && openEditDisk(d)"
            >
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-[#0077e6]/15 text-[#0077e6]"><HardDrive class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2">
                    <span class="font-semibold font-mono">Hard Disk ({{ d.id }})</span>
                    <span v-if="hwOp('disk', d.id)" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ hwOp('disk', d.id)?.phase }} ({{ Math.round(hwOp('disk', d.id)?.percent || 0) }}%)</span>
                    </span>
                  </div>
                  <div class="flex flex-wrap items-center gap-1.5 text-[11px] font-mono" style="color: var(--puq-text-muted);">
                    <span>{{ storageDisplayName(d.storage_id, 'custom') }}</span>
                    <span>·</span>
                    <span class="font-semibold" style="color: var(--puq-text);">{{ formatBytes(d.size_bytes) }}</span>
                    <span class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">{{ d.format }}</span>
                    <span class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">{{ d.controller }}</span>
                    <span v-if="d.discard" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">discard</span>
                    <span v-if="d.iothread" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">iothread</span>
                    <span v-if="d.ssd_emulation" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">ssd</span>
                    <span v-if="d.readonly" class="rounded bg-amber-500/15 px-1 text-[10px] text-amber-300">ro</span>
                    <span v-if="!d.backup" class="rounded bg-amber-500/15 px-1 text-[10px] text-amber-400">no-backup</span>
                  </div>
                </div>
              </div>
              <div class="flex flex-wrap items-center gap-1">
                <button type="button" :disabled="Boolean(hwOp('disk', d.id))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openEditDisk(d)">Edit</button>
                <button type="button" :disabled="Boolean(hwOp('disk', d.id))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="resizeDiskTarget = d; resizeAddGiB = 10">Resize</button>
                <button type="button" :disabled="Boolean(hwOp('disk', d.id))" class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openMoveDiskModal(d)">
                  <ArrowRightLeft class="h-3 w-3" />
                  <span>Migrate</span>
                </button>
                <button
                  type="button"
                  :disabled="Boolean(hwOp('disk', d.id)) || (isRunning && d.controller !== 'virtio-blk' && !d.controller.startsWith('virtio-scsi'))"
                  :title="isRunning && d.controller !== 'virtio-blk' && !d.controller.startsWith('virtio-scsi') ? 'Stop VM to detach IDE/SATA disks' : 'Detach disk to Unused Disks (keeps file)'"
                  class="rounded-lg border border-amber-500/40 px-2.5 py-1 text-[11px] text-amber-400 disabled:opacity-40 cursor-pointer"
                  @click="detachDiskTarget = d"
                >
                  Detach
                </button>
              </div>
            </div>

            <!-- CD/DVD Drives -->
            <div
              v-for="cd in (draft.hardware.cdroms || [])"
              :key="cd.slot"
              class="flex items-center justify-between gap-3 px-4 py-2.5"
              :class="hwRowClass(`cd-${cd.slot}`, Boolean(hwOp('cdrom', cd.slot)))"
              @click="selectedHwKey = `cd-${cd.slot}`"
              @dblclick="!hwOp('cdrom', cd.slot) && openEditCD(cd.slot)"
            >
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-indigo-500/15 text-indigo-400"><Disc class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2 font-semibold font-mono">
                    <span>CD/DVD Drive ({{ cd.slot }})</span>
                    <span v-if="hwOp('cdrom', cd.slot)" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="font-mono text-[11px] truncate" style="color: var(--puq-text-muted);">{{ cd.iso_path ? (cd.storage_id ? `${storageDisplayName(cd.storage_id)} · ${cd.iso_path}` : cd.iso_path) : 'No media inserted' }}</div>
                </div>
              </div>
              <div class="flex items-center gap-1">
                <button
                  v-if="cd.iso_path"
                  type="button"
                  :disabled="Boolean(hwOp('cdrom', cd.slot))"
                  class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-300 hover:bg-amber-500/20 disabled:opacity-40 cursor-pointer"
                  @click="quickEjectCD(cd.slot)"
                >
                  Eject ISO
                </button>
                <button type="button" :disabled="Boolean(hwOp('cdrom', cd.slot))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openEditCD(cd.slot)">Edit / Swap ISO</button>
                <button type="button" :disabled="isRunning || Boolean(hwOp('cdrom', cd.slot))" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('cdrom', cd.slot)">Remove</button>
              </div>
            </div>

            <!-- Cloud-Init Drive -->
            <div v-if="draft.hardware.cloud_init?.enabled" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass('cloudinit', Boolean(cloudInitOp))" @click="selectedHwKey = 'cloudinit'" @dblclick="activeTab = 'cloudinit'">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-cyan-500/15 text-cyan-400"><Cloud class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2 font-semibold font-mono">
                    <span>Cloud-Init Drive ({{ draft.hardware.cloud_init.slot || 'ide3' }})</span>
                    <span v-if="cloudInitOp" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Regenerating...</span></span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    NoCloud cidata ISO · user={{ draft.hardware.cloud_init.username || 'ubuntu' }}
                  </div>
                </div>
              </div>
              <div class="flex items-center gap-1">
                <button type="button" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="activeTab = 'cloudinit'">Configure</button>
                <button type="button" :disabled="isRunning || Boolean(cloudInitOp)" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('cloudinit')">Remove</button>
              </div>
            </div>

            <!-- Network Devices -->
            <div
              v-for="nic in (draft.hardware.networks || [])"
              :key="nic.id"
              class="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5"
              :class="hwRowClass(`nic-${nic.id}`, Boolean(hwOp('nic', nic.id)))"
              @click="selectedHwKey = `nic-${nic.id}`"
              @dblclick="!hwOp('nic', nic.id) && openEditNIC(nic)"
            >
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-emerald-500/15 text-emerald-400"><Network class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2 font-semibold font-mono">
                    <span>Network Device ({{ nic.id }})</span>
                    <span v-if="hwOp('nic', nic.id)" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400"><PuqLoader variant="spinner" size="xs" /><span>Configuring...</span></span>
                  </div>
                  <div class="flex flex-wrap items-center gap-1.5 font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    <span>{{ nic.model }}</span>
                    <span>·</span>
                    <span>{{ nic.bridge || 'No bridge' }}</span>
                    <span v-if="nic.vlan_tag" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">VLAN {{ nic.vlan_tag }}</span>
                    <span>·</span>
                    <span>{{ nic.mac }}</span>
                    <span v-if="nic.rate_limit_mbps" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">rate={{ nic.rate_limit_mbps }} MB/s</span>
                    <span v-if="nic.mtu" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">mtu={{ nic.mtu }}</span>
                    <span v-if="nic.multiqueues && nic.multiqueues > 1" class="rounded px-1 text-[10px]" style="background-color: var(--puq-bg-muted);">queues={{ nic.multiqueues }}</span>
                    <span v-if="nic.disconnected" class="rounded bg-rose-500/15 px-1 text-[10px] text-rose-400">link down</span>
                  </div>
                </div>
              </div>
              <div class="flex items-center gap-1">
                <button type="button" :disabled="Boolean(hwOp('nic', nic.id))" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openEditNIC(nic)">Edit</button>
                <button type="button" :disabled="Boolean(hwOp('nic', nic.id))" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('nic', nic.id)">Remove</button>
              </div>
            </div>

            <!-- USB / PCI / VirtioFS / Serial -->
            <div v-for="u in (draft.hardware.usb_devices || [])" :key="u.id" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass(`usb-${u.id}`)" @click="selectedHwKey = `usb-${u.id}`" @dblclick="openEditUSB(u)">
              <div class="flex items-center gap-3">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-purple-500/15 text-purple-400"><Usb class="h-4 w-4" /></div>
                <div>
                  <div class="font-semibold font-mono">USB Device ({{ u.id }})</div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    {{ u.mode === 'spice' ? 'spice' : (u.mode === 'port' ? `host=${u.host_bus_port}` : `host=${u.vendor_product}`) }}<span v-if="u.usb3 !== false">,usb3=1</span>
                  </div>
                </div>
              </div>
              <div class="flex items-center gap-1">
                <button type="button" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openEditUSB(u)">Edit</button>
                <button type="button" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 cursor-pointer" @click="removeHardwareDevice('usb', u.id)">Remove</button>
              </div>
            </div>
            <div v-for="p in (draft.hardware.pci_devices || [])" :key="p.id" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass(`pci-${p.id}`, isRunning)" @click="selectedHwKey = `pci-${p.id}`">
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-rose-500/15 text-rose-400"><CircuitBoard class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="font-semibold font-mono">PCI Device ({{ p.id }})</div>
                  <div class="text-[11px] truncate" style="color: var(--puq-text-muted);">
                    <span class="font-mono">{{ p.bdf }}</span>
                    <span> · {{ pciDisplayLabel(p) }}</span>
                    <span v-if="p.primary_gpu" class="ml-1 rounded bg-rose-500/15 px-1 text-[10px] text-rose-300">Primary GPU</span>
                  </div>
                </div>
              </div>
              <button type="button" :disabled="isRunning" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer shrink-0" @click="removeHardwareDevice('pci', p.id)">Remove</button>
            </div>
            <div v-for="v in (draft.hardware.virtiofs || [])" :key="v.id" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass(`vfs-${v.id}`, isRunning)" @click="selectedHwKey = `vfs-${v.id}`">
              <div class="flex items-center gap-3">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-teal-500/15 text-teal-400"><FolderOpen class="h-4 w-4" /></div>
                <div><div class="font-semibold font-mono">VirtioFS ({{ v.mount_tag }})</div><div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">{{ v.host_path }}</div></div>
              </div>
              <button type="button" :disabled="isRunning" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('virtiofs', v.id)">Remove</button>
            </div>
            <div v-for="sp in (draft.hardware.serial_ports || [])" :key="sp" class="flex items-center justify-between gap-3 px-4 py-2.5" :class="hwRowClass(`serial-${sp}`, isRunning)" @click="selectedHwKey = `serial-${sp}`">
              <div class="flex items-center gap-3">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-slate-500/15 text-slate-300"><Terminal class="h-4 w-4" /></div>
                <div><div class="font-semibold font-mono">Serial Port (serial{{ sp }})</div><div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">socket</div></div>
              </div>
              <button type="button" :disabled="isRunning" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="removeHardwareDevice('serial', sp)">Remove</button>
            </div>

            <!-- Unused Disks (Proxmox-style detached disks) -->
            <div
              v-for="u in (draft.hardware.unused_disks || [])"
              :key="u.id"
              class="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 bg-amber-500/[0.04]"
              :class="hwRowClass(`unused-${u.id}`, Boolean(hwOp('disk', u.id)))"
              @click="selectedHwKey = `unused-${u.id}`"
            >
              <div class="flex items-center gap-3 min-w-0">
                <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-amber-500/15 text-amber-400"><HardDrive class="h-4 w-4" /></div>
                <div class="min-w-0">
                  <div class="flex items-center gap-2">
                    <span class="font-semibold font-mono text-amber-300">Unused Disk ({{ u.id }})</span>
                    <span v-if="hwOp('disk', u.id)" class="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ hwOp('disk', u.id)?.phase }} ({{ Math.round(hwOp('disk', u.id)?.percent || 0) }}%)</span>
                    </span>
                  </div>
                  <div class="font-mono text-[11px]" style="color: var(--puq-text-muted);">
                    {{ storageDisplayName(u.storage_id, 'custom') }} · {{ formatBytes(u.size_bytes) }} · {{ u.format }} · {{ u.volume_ref || u.custom_path }}
                  </div>
                </div>
              </div>
              <div class="flex flex-wrap items-center gap-1">
                <button type="button" :disabled="Boolean(hwOp('disk', u.id))" class="rounded-lg bg-emerald-600/20 border border-emerald-500/40 px-2.5 py-1 text-[11px] font-medium text-emerald-300 disabled:opacity-40 cursor-pointer" @click="openAttachUnused(u)">Attach</button>
                <button type="button" :disabled="Boolean(hwOp('disk', u.id)) || otherVMs.length === 0" :title="otherVMs.length === 0 ? 'Create another VM first' : 'Move disk to another VM'" class="rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openReassignModal(u)">Reassign to VM</button>
                <button type="button" :disabled="Boolean(hwOp('disk', u.id))" class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="openMoveDiskModal(u)">
                  <ArrowRightLeft class="h-3 w-3" />
                  <span>Migrate</span>
                </button>
                <button type="button" :disabled="Boolean(hwOp('disk', u.id))" class="rounded-lg border border-rose-500/40 px-2.5 py-1 text-[11px] text-rose-400 disabled:opacity-40 cursor-pointer" @click="deleteUnusedTarget = u">Remove</button>
              </div>
            </div>
          </div>
        </div>

        <!-- OPTIONS (Native PUQ-NAS Grouped Settings Cards) -->
        <div v-else-if="activeTab === 'options' && draft && optDraftOptions" class="space-y-4" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-4 py-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <div>
              <div class="text-xs font-semibold">Virtual Machine Options</div>
              <div class="text-[11px]" style="color: var(--puq-text-muted);">Configure general behavior, power sequence, boot order, and firmware options.</div>
            </div>
            <div v-if="isAdmin" class="flex items-center gap-2">
              <button
                type="button"
                :disabled="!optionsDirty || saving || Boolean(optionsOp)"
                class="rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-40 cursor-pointer"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                @click="syncOptionsFormFromDraft"
              >
                Reset
              </button>
              <button
                type="button"
                :disabled="saving || Boolean(optionsOp)"
                class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-xs font-semibold text-white disabled:opacity-50 cursor-pointer"
                @click="saveOptionsForm"
              >
                <PuqLoader v-if="saving || Boolean(optionsOp)" variant="spinner" size="xs" />
                <Save v-else class="h-3.5 w-3.5" />
                <span>Apply Options</span>
              </button>
            </div>
          </div>

          <div class="grid grid-cols-1 lg:grid-cols-2 gap-4" :class="optionsOp || saving ? 'pointer-events-none opacity-60' : ''">
            <!-- General & Protection -->
            <div class="puq-card p-4 space-y-3 text-xs">
              <div class="text-xs font-semibold border-b pb-2" style="border-color: var(--puq-border);">General &amp; Protection</div>
              <div class="space-y-2.5">
                <label class="block">
                  <span class="font-medium">VM Name</span>
                  <input v-model="optDraftName" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2.5 py-1.5 puq-input" @input="optionsDirty = true" />
                  <span v-if="resolvedOptionsVMName !== optDraftName.trim() && optDraftName.trim()" class="mt-1 block text-[10px] text-amber-400">
                    Name already exists; will be saved as "{{ resolvedOptionsVMName }}".
                  </span>
                </label>
                <div class="grid grid-cols-2 gap-2.5">
                  <label class="block">
                    <span class="font-medium">OS Type</span>
                    <select v-model="optDraftOptions.os_type" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-select" @change="optionsDirty = true">
                      <option value="linux">Linux 6.x - 2.6 Kernel</option>
                      <option value="win11">Windows 11 / 2022 / 2025</option>
                      <option value="win10">Windows 10 / 2016 / 2019</option>
                      <option value="other">Other</option>
                    </select>
                  </label>
                  <label class="block">
                    <span class="font-medium">BIOS Boot Logo</span>
                    <select v-model="optDraftOptions.boot_splash" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-select" @change="optionsDirty = true">
                      <option value="puq-lockup">PUQ-NAS Lockup</option>
                      <option value="puq-cube">PUQ Cube</option>
                      <option value="standard">Standard (None)</option>
                    </select>
                  </label>
                </div>
                <label class="block">
                  <span class="font-medium">Historical Statistics</span>
                  <select
                    :value="optDraftOptions.stats_mode || 'inherit'"
                    :disabled="!isAdmin"
                    class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-select"
                    @change="optDraftOptions.stats_mode = ($event.target as HTMLSelectElement).value; optionsDirty = true"
                  >
                    <option value="inherit">Inherit Global Setting</option>
                    <option value="enabled">Force Enable on this VM</option>
                    <option value="disabled">Force Disable on this VM</option>
                  </select>
                </label>
                <label class="flex items-center justify-between rounded-lg border px-3 py-2 cursor-pointer" style="border-color: var(--puq-border);">
                  <div>
                    <div class="font-medium">Deletion Protection</div>
                    <div class="text-[11px]" style="color: var(--puq-text-muted);">Prevent accidental removal of VM and its disks</div>
                  </div>
                  <input v-model="optDraftOptions.protection" :disabled="!isAdmin" type="checkbox" class="accent-[#0077e6]" @change="optionsDirty = true" />
                </label>
              </div>
            </div>

            <!-- Autostart & Power Sequence -->
            <div class="puq-card p-4 space-y-3 text-xs">
              <div class="text-xs font-semibold border-b pb-2" style="border-color: var(--puq-border);">Autostart &amp; Power Sequence</div>
              <div class="space-y-2.5">
                <label class="block">
                  <span class="font-medium">Start at Boot</span>
                  <select v-model="optDraftOptions.autostart" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-select" @change="optionsDirty = true">
                    <option value="no">No</option>
                    <option value="yes">Yes (always start)</option>
                    <option value="last_state">Restore last state</option>
                  </select>
                </label>
                <div class="grid grid-cols-3 gap-2">
                  <label class="block">
                    <span class="font-medium">Start Order</span>
                    <input v-model.number="optDraftOptions.start_order" :disabled="!isAdmin" type="number" min="0" placeholder="any" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-input" @input="optionsDirty = true" />
                  </label>
                  <label class="block">
                    <span class="font-medium">Startup Delay (s)</span>
                    <input v-model.number="optDraftOptions.startup_delay_sec" :disabled="!isAdmin" type="number" min="0" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-input" @input="optionsDirty = true" />
                  </label>
                  <label class="block">
                    <span class="font-medium">Shutdown Wait (s)</span>
                    <input v-model.number="optDraftOptions.shutdown_timeout_sec" :disabled="!isAdmin" type="number" min="0" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-input" @input="optionsDirty = true" />
                  </label>
                </div>
              </div>
            </div>

            <!-- Boot Device Priority -->
            <div class="puq-card p-4 space-y-3 text-xs">
              <div class="text-xs font-semibold border-b pb-2" style="border-color: var(--puq-border);">Boot Device Priority</div>
              <div class="rounded-lg border overflow-hidden" style="border-color: var(--puq-border);">
                <table class="w-full text-xs">
                  <thead class="puq-table-head">
                    <tr>
                      <th class="px-2.5 py-1.5 text-center w-14">Enabled</th>
                      <th class="px-2.5 py-1.5 text-left">Device</th>
                      <th class="px-2.5 py-1.5 text-right w-24">Priority</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y" style="border-color: var(--puq-border);">
                    <tr v-for="(be, idx) in optDraftBootOrder" :key="be.device" class="puq-table-row">
                      <td class="px-2.5 py-1.5 text-center"><input v-model="be.enabled" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /></td>
                      <td class="px-2.5 py-1.5">
                        <div class="flex items-center gap-2">
                          <HardDrive v-if="describeBootDevice(be.device).kind === 'Disk'" class="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                          <Disc v-else-if="describeBootDevice(be.device).kind === 'CD-ROM'" class="h-3.5 w-3.5 shrink-0 text-amber-500" />
                          <Network v-else class="h-3.5 w-3.5 shrink-0 text-sky-500" />
                          <span class="font-mono font-medium">{{ be.device }}</span>
                          <span
                            class="inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-semibold"
                            :class="describeBootDevice(be.device).badgeClass"
                          >
                            {{ describeBootDevice(be.device).kind }}
                          </span>
                          <span class="text-[11px] truncate" style="color: var(--puq-text-muted);">
                            {{ describeBootDevice(be.device).detail }}
                          </span>
                        </div>
                      </td>
                      <td class="px-2.5 py-1.5 text-right space-x-1">
                        <button type="button" :disabled="!isAdmin || idx === 0" class="rounded border px-1.5 py-0.5 text-[10px] disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border);" @click="moveBootOrderRow(idx, -1); optionsDirty = true">Up</button>
                        <button type="button" :disabled="!isAdmin || idx === optDraftBootOrder.length - 1" class="rounded border px-1.5 py-0.5 text-[10px] disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border);" @click="moveBootOrderRow(idx, 1); optionsDirty = true">Down</button>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>

            <!-- Guest Integration & Virtualization -->
            <div class="puq-card p-4 space-y-2.5 text-xs">
              <div class="text-xs font-semibold border-b pb-2" style="border-color: var(--puq-border);">Guest Integration &amp; Virtualization</div>
              <div class="grid grid-cols-2 gap-2">
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.guest_agent.enabled" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>QEMU Guest Agent</span></label>
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.guest_agent.freeze_on_snapshot" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>Freeze FS on snapshot</span></label>
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.tablet_pointer" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>USB Tablet Pointer</span></label>
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.acpi" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>ACPI Support</span></label>
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.kvm" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>KVM Acceleration</span></label>
                <label class="flex items-center gap-2 cursor-pointer"><input v-model="optDraftOptions.freeze_cpu" :disabled="!isAdmin" type="checkbox" @change="optionsDirty = true" /><span>Freeze CPU at Start</span></label>
              </div>
              <div class="pt-1 border-t flex flex-wrap items-center gap-3" style="border-color: var(--puq-border);">
                <span class="font-medium" style="color: var(--puq-text-muted);">Hotplug:</span>
                <label v-for="hp in ['disk', 'network', 'usb']" :key="hp" class="flex items-center gap-1.5 cursor-pointer capitalize">
                  <input v-model="optDraftHotplug" :disabled="!isAdmin" type="checkbox" :value="hp" @change="optionsDirty = true" />
                  <span>{{ hp }}</span>
                </label>
              </div>
            </div>
          </div>

          <!-- Collapsible Advanced Firmware: RTC & SMBIOS -->
          <div class="puq-card overflow-hidden text-xs">
            <button
              type="button"
              class="flex w-full items-center justify-between px-4 py-2.5 text-left font-semibold cursor-pointer"
              @click="optionsAdvancedOpen = !optionsAdvancedOpen"
            >
              <span>Advanced Firmware (RTC &amp; SMBIOS Type 1)</span>
              <ChevronDown v-if="optionsAdvancedOpen" class="h-4 w-4" />
              <ChevronRight v-else class="h-4 w-4" />
            </button>
            <div v-if="optionsAdvancedOpen" class="border-t p-4 space-y-3" style="border-color: var(--puq-border);">
              <div class="grid grid-cols-2 gap-3">
                <label class="block">
                  <span class="font-medium">Use Local Time for RTC</span>
                  <select v-model="optDraftLocalTimeRTC" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1.5 puq-select" @change="optionsDirty = true">
                    <option value="default">Default (OS dependent)</option>
                    <option value="yes">Yes</option>
                    <option value="no">No</option>
                  </select>
                </label>
                <label class="block">
                  <span class="font-medium">RTC Start Date</span>
                  <input v-model="optDraftOptions.rtc_start_date" :disabled="!isAdmin" placeholder="now (or YYYY-MM-DD)" class="mt-1 w-full rounded-lg border px-2.5 py-1.5 font-mono puq-input" @input="optionsDirty = true" />
                </label>
              </div>
              <div class="grid grid-cols-2 sm:grid-cols-3 gap-2.5">
                <label class="col-span-2 sm:col-span-3 block">SMBIOS UUID <input v-model="optDraftSMBIOS.uuid" :disabled="!isAdmin" placeholder="auto" class="mt-1 w-full rounded-lg border px-2 py-1 font-mono puq-input" @input="optionsDirty = true" /></label>
                <label class="block">Manufacturer <input v-model="optDraftSMBIOS.manufacturer" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 puq-input" @input="optionsDirty = true" /></label>
                <label class="block">Product <input v-model="optDraftSMBIOS.product" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 puq-input" @input="optionsDirty = true" /></label>
                <label class="block">Version <input v-model="optDraftSMBIOS.version" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 puq-input" @input="optionsDirty = true" /></label>
                <label class="block">Serial <input v-model="optDraftSMBIOS.serial" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 font-mono puq-input" @input="optionsDirty = true" /></label>
                <label class="block">SKU <input v-model="optDraftSMBIOS.sku" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 puq-input" @input="optionsDirty = true" /></label>
                <label class="block">Family <input v-model="optDraftSMBIOS.family" :disabled="!isAdmin" class="mt-1 w-full rounded-lg border px-2 py-1 puq-input" @input="optionsDirty = true" /></label>
              </div>
            </div>
          </div>
        </div>

        <!-- CLOUD-INIT -->
        <div v-else-if="activeTab === 'cloudinit' && draft" class="space-y-4" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div
            v-if="!draft.hardware.cloud_init?.enabled"
            class="rounded-xl border p-6 text-center space-y-3"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          >
            <Cloud class="h-8 w-8 mx-auto text-cyan-400" />
            <div class="font-semibold text-sm">Cloud-Init Drive Not Attached</div>
            <p class="max-w-lg mx-auto text-xs" style="color: var(--puq-text-muted);">
              Cloud-Init injects hostname, user account, password/SSH keys, and static/DHCP network settings into official Cloud Images (Ubuntu Cloud, Debian GenericCloud, Rocky/Alma/Fedora) via a virtual <span class="font-mono">cidata</span> ISO9660 CD-ROM.
            </p>
            <button
              v-if="isAdmin"
              type="button"
              :disabled="saving"
              class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold cursor-pointer"
              @click="addQuickHardware('cloudinit')"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Attach Cloud-Init Drive</span>
            </button>
          </div>

          <template v-else>
            <div class="rounded-xl border p-4 space-y-4" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="flex flex-wrap items-center justify-between gap-2 border-b pb-3" style="border-color: var(--puq-border);">
                <div class="flex items-center gap-2">
                  <Cloud class="h-4 w-4 text-cyan-400" />
                  <span class="font-semibold">NoCloud Drive ({{ draft.hardware.cloud_init.slot || 'ide3' }})</span>
                  <span v-if="draft.hardware.cloud_init.password_set" class="rounded bg-emerald-500/15 px-2 py-0.5 text-[10px] font-semibold text-emerald-400">Password Set</span>
                </div>
                <button
                  type="button"
                  :disabled="isBusy('preview-cloudinit')"
                  class="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[11px] font-medium cursor-pointer"
                  style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
                  @click="openCloudInitPreview"
                >
                  <PuqLoader v-if="isBusy('preview-cloudinit')" variant="spinner" size="xs" />
                  <Eye v-else class="h-3 w-3" />
                  <span>Preview Generated Config</span>
                </button>
              </div>

              <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
                <div>
                  <label class="block font-medium mb-1">Hostname (optional)</label>
                  <input
                    v-model="draft.hardware.cloud_init.hostname"
                    type="text"
                    :placeholder="draft.name"
                    class="w-full rounded border px-2.5 py-1.5"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  />
                </div>
                <div>
                  <label class="block font-medium mb-1">Default User</label>
                  <input
                    v-model="draft.hardware.cloud_init.username"
                    type="text"
                    placeholder="ubuntu"
                    class="w-full rounded border px-2.5 py-1.5"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  />
                </div>
                <div>
                  <label class="block font-medium mb-1">Password (leave blank to keep)</label>
                  <input
                    v-model="ciPassword"
                    type="password"
                    class="w-full rounded border px-2.5 py-1.5"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  />
                </div>
                <div class="flex items-end pb-1.5">
                  <label class="flex items-center gap-2 cursor-pointer">
                    <input v-model="draft.hardware.cloud_init.package_upgrade" type="checkbox" />
                    <span>Upgrade packages on first boot</span>
                  </label>
                </div>
                <div>
                  <label class="block font-medium mb-1">DNS Domain</label>
                  <input
                    v-model="draft.hardware.cloud_init.dns_domain"
                    type="text"
                    placeholder="example.local"
                    class="w-full rounded border px-2.5 py-1.5"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  />
                </div>
                <div>
                  <label class="block font-medium mb-1">DNS Servers (space or comma separated)</label>
                  <input
                    v-model="draft.hardware.cloud_init.dns_servers"
                    type="text"
                    placeholder="1.1.1.1 8.8.8.8"
                    class="w-full rounded border px-2.5 py-1.5 font-mono"
                    style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                  />
                </div>
              </div>

              <!-- Per-NIC IP Config -->
              <div class="space-y-2 border-t pt-3" style="border-color: var(--puq-border);">
                <div class="font-semibold">Network IP Configuration</div>
                <div v-for="(cfg, nicID) in ciPerNIC" :key="nicID" class="grid grid-cols-1 md:grid-cols-3 gap-2 items-center rounded-lg border p-2.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
                  <div class="font-mono font-semibold">{{ nicID }}</div>
                  <select v-model="cfg.mode" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
                    <option value="dhcp">DHCP</option>
                    <option value="static">Static IPv4</option>
                  </select>
                  <div v-if="cfg.mode === 'static'" class="flex gap-1.5">
                    <input v-model="cfg.cidr" placeholder="192.168.1.50/24" class="w-1/2 rounded border px-2 py-1 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
                    <input v-model="cfg.gw" placeholder="192.168.1.1" class="w-1/2 rounded border px-2 py-1 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
                  </div>
                </div>
              </div>

              <div>
                <label class="block font-medium mb-1">SSH Public Keys</label>
                <textarea
                  v-model="draft.hardware.cloud_init.ssh_public_keys"
                  rows="3"
                  placeholder="ssh-ed25519 AAAA..."
                  class="w-full rounded border p-2 font-mono text-[11px]"
                  style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                />
              </div>

              <div class="space-y-2 border-t pt-3" style="border-color: var(--puq-border);">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <label class="flex items-center gap-2 cursor-pointer">
                    <input v-model="ciCustomMode" type="checkbox" />
                    <span>Override with custom <span class="font-mono">user-data</span> YAML</span>
                  </label>
                  <div v-if="ciSnippets.length > 0" class="flex items-center gap-1.5">
                    <select v-model="selectedSnippetId" class="rounded border px-2 py-1 text-[11px]" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
                      <option value="">Insert Snippet...</option>
                      <option v-for="sn in ciSnippets" :key="sn.id" :value="sn.id">{{ sn.name }}</option>
                    </select>
                    <button type="button" :disabled="!selectedSnippetId" class="rounded border px-2 py-1 text-[11px] disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border);" @click="applySelectedSnippet">Apply</button>
                  </div>
                </div>
                <textarea
                  v-if="ciCustomMode"
                  v-model="draft.hardware.cloud_init.custom_user_data"
                  rows="5"
                  placeholder="#cloud-config&#10;..."
                  class="w-full rounded border p-2 font-mono text-[11px]"
                  style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
                />
              </div>
            </div>
            <div class="flex justify-end">
              <button type="button" :disabled="isBusy('save-cloudinit') || Boolean(cloudInitOp)" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveCloudInit">
                <PuqLoader v-if="isBusy('save-cloudinit') || Boolean(cloudInitOp)" variant="spinner" size="xs" />
                <span>Regenerate &amp; Save Cloud-Init</span>
              </button>
            </div>
          </template>
        </div>

        <!-- TASK HISTORY -->
        <div v-else-if="activeTab === 'tasks'" class="space-y-2">
          <div v-if="vmTasks.length === 0" class="rounded-xl border p-6 text-center" style="border-color: var(--puq-border); background-color: var(--puq-bg-card); color: var(--puq-text-muted);">
            No background tasks recorded for "{{ draft?.name || 'this VM' }}" yet.
          </div>
          <div
            v-for="op in vmTasks"
            :key="op.id"
            class="rounded-xl border p-3 space-y-2"
            style="border-color: var(--puq-border); background-color: var(--puq-bg-card);"
          >
            <div class="flex items-center justify-between gap-2">
              <button
                type="button"
                class="flex items-center gap-1.5 font-semibold text-left cursor-pointer"
                @click="expandedTaskIDs[op.id] = !expandedTaskIDs[op.id]"
              >
                <ChevronDown v-if="expandedTaskIDs[op.id]" class="h-3.5 w-3.5 shrink-0" />
                <ChevronRight v-else class="h-3.5 w-3.5 shrink-0" />
                <PuqLoader v-if="op.status === 'running' || op.status === 'queued'" variant="spinner" size="xs" />
                <span>{{ op.title }}</span>
              </button>
              <div class="flex items-center gap-2">
                <span class="font-mono text-[10px]" style="color: var(--puq-text-muted);">{{ op.actor || 'SYSTEM' }} · {{ op.started_at }}</span>
                <span
                  class="rounded px-2 py-0.5 text-[10px] font-semibold uppercase"
                  :class="op.status === 'completed' ? 'bg-emerald-500/20 text-emerald-400' : op.status === 'failed' ? 'bg-rose-500/20 text-rose-400' : 'bg-sky-500/20 text-sky-400'"
                >
                  {{ op.status }}
                </span>
                <button
                  v-if="(op.status === 'running' || op.status === 'queued') && op.can_cancel"
                  type="button"
                  class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer"
                  @click="vmTaskStore.cancelOperation(op.id)"
                >
                  Cancel
                </button>
              </div>
            </div>
            <div v-if="op.status === 'running' || op.status === 'queued'" class="h-1.5 rounded-full overflow-hidden" style="background-color: var(--puq-bg-muted);">
              <div class="h-full bg-[#0077e6] transition-all" :style="{ width: `${Math.min(100, op.percent)}%` }" />
            </div>
            <div class="text-[11px]" style="color: var(--puq-text-muted);">
              {{ op.error || op.result_summary || op.phase || op.action }} · {{ Math.round(op.percent) }}%
            </div>
            <pre
              v-if="expandedTaskIDs[op.id] && op.lines?.length"
              class="rounded-lg border p-2 font-mono text-[10px] overflow-x-auto max-h-40"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);"
            >{{ op.lines.join('\n') }}</pre>
          </div>
        </div>

        <!-- SNAPSHOTS -->
        <div v-else-if="activeTab === 'snapshots'" class="space-y-3" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div class="flex items-center justify-between">
            <div class="font-semibold">Snapshots</div>
            <button
              v-if="isAdmin"
              type="button"
              :disabled="isVMLockedForEdit"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-medium disabled:opacity-50 cursor-pointer"
              @click="snapCreateOpen = true"
            >
              <Plus class="h-3.5 w-3.5" />
              <span>Take Snapshot</span>
            </button>
          </div>
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Name</th>
                  <th class="px-3 py-2 text-left">RAM</th>
                  <th class="px-3 py-2 text-left">Date</th>
                  <th class="px-3 py-2 text-left">Description</th>
                  <th class="px-3 py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-for="op in activeSnapshotOps" :key="op.id" class="bg-sky-500/[0.06]">
                  <td class="px-3 py-2 font-mono font-semibold flex items-center gap-1.5">
                    <PuqLoader variant="spinner" size="xs" />
                    <span>{{ op.target_id }}</span>
                  </td>
                  <td class="px-3 py-2">—</td>
                  <td class="px-3 py-2 font-mono text-[11px]">{{ op.started_at }}</td>
                  <td class="px-3 py-2 text-sky-400">{{ op.phase || 'Creating snapshot...' }} ({{ Math.round(op.percent) }}%)</td>
                  <td class="px-3 py-2 text-right">
                    <span class="rounded bg-sky-500/20 px-2 py-0.5 text-[10px] font-semibold uppercase text-sky-300">{{ op.status }}</span>
                  </td>
                </tr>
                <tr v-if="snapshots.length === 0 && activeSnapshotOps.length === 0">
                  <td colspan="5" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">No snapshots created yet.</td>
                </tr>
                <tr v-for="s in snapshots" :key="s.id">
                  <td class="px-3 py-2 font-mono font-semibold">{{ s.name }}</td>
                  <td class="px-3 py-2">{{ s.include_ram ? 'Yes' : 'No' }}</td>
                  <td class="px-3 py-2 font-mono text-[11px]">{{ s.created_at }}</td>
                  <td class="px-3 py-2">{{ s.description || '—' }}</td>
                  <td class="px-3 py-2 text-right space-x-1">
                    <button type="button" :disabled="isBusy(`rb-snap-${s.id}`) || Boolean(hwOp('snapshot', s.id))" class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer" style="border-color: var(--puq-border);" @click="rollbackSnapshot(s)">
                      <PuqLoader v-if="isBusy(`rb-snap-${s.id}`) || Boolean(hwOp('snapshot', s.id))" variant="spinner" size="xs" />
                      <span>Rollback</span>
                    </button>
                    <button type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="snapEditTarget = s; snapEditDesc = s.description || ''">Edit</button>
                    <button type="button" :disabled="isBusy(`del-snap-${s.id}`) || Boolean(hwOp('snapshot', s.id))" class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 disabled:opacity-45 cursor-pointer" @click="deleteSnapshot(s)">
                      <PuqLoader v-if="isBusy(`del-snap-${s.id}`)" variant="spinner" size="xs" />
                      <span>Delete</span>
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- BACKUP -->
        <div v-else-if="activeTab === 'backup'" class="space-y-3">
          <div class="flex items-center justify-between">
            <div class="font-semibold">VM Backups</div>
            <button
              v-if="isAdmin"
              type="button"
              :disabled="isVMLockedForEdit"
              class="inline-flex items-center gap-1 rounded-lg bg-[#0077e6] px-3 py-1.5 text-white font-medium disabled:opacity-50 cursor-pointer"
              @click="openBackupNowModal"
            >
              <Archive class="h-3.5 w-3.5" />
              <span>Backup Now</span>
            </button>
          </div>
          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Name</th>
                  <th class="px-3 py-2 text-left">Date</th>
                  <th class="px-3 py-2 text-left">Storage</th>
                  <th class="px-3 py-2 text-left">Size</th>
                  <th class="px-3 py-2 text-left">Notes</th>
                  <th class="px-3 py-2 text-center">Protected</th>
                  <th class="px-3 py-2 text-right">Actions</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-for="op in activeBackupOps" :key="op.id" class="bg-sky-500/[0.06]">
                  <td class="px-3 py-2 font-mono text-[11px]">
                    <div class="truncate max-w-[260px]" :title="op.target_id || op.title">{{ op.target_id || op.title }}</div>
                    <div class="mt-0.5 inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] text-sky-400">
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(op) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2 font-mono text-[11px]">{{ op.started_at }}</td>
                  <td class="px-3 py-2">{{ storageDisplayName(op.target_storage_id || op.storage_id, 'auto') }}</td>
                  <td class="px-3 py-2 font-mono">{{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}</td>
                  <td class="px-3 py-2">{{ op.vm_name || draft?.name || '—' }}</td>
                  <td class="px-3 py-2 text-center">—</td>
                  <td class="px-3 py-2 text-right">
                    <button v-if="op.can_cancel" type="button" class="rounded border border-rose-500/40 px-2 py-0.5 text-[10px] text-rose-400 cursor-pointer" @click="vmTaskStore.cancelOperation(op.id)">Cancel</button>
                  </td>
                </tr>
                <tr v-for="op in visibleOptimisticBackups" :key="`done-${op.id}`">
                  <td class="px-3 py-2 font-mono text-[11px]">{{ op.target_id || op.title }}</td>
                  <td class="px-3 py-2 font-mono text-[11px]">{{ op.finished_at || op.started_at }}</td>
                  <td class="px-3 py-2">{{ storageDisplayName(op.target_storage_id || op.storage_id, 'auto') }}</td>
                  <td class="px-3 py-2 font-mono">{{ op.bytes_total ? formatBytes(op.bytes_total) : '—' }}</td>
                  <td class="px-3 py-2">{{ op.vm_name || draft?.name || '—' }}</td>
                  <td class="px-3 py-2 text-center">—</td>
                  <td class="px-3 py-2 text-right text-[11px]" style="color: var(--puq-text-muted);">Syncing...</td>
                </tr>
                <tr v-if="visibleBackups.length === 0 && activeBackupOps.length === 0 && visibleOptimisticBackups.length === 0">
                  <td colspan="7" class="px-3 py-6 text-center" style="color: var(--puq-text-muted);">No backups found for "{{ draft?.name || 'this VM' }}".</td>
                </tr>
                <tr v-for="b in visibleBackups" :key="b.file_path">
                  <td class="px-3 py-2 font-mono text-[11px]">
                    <div>{{ b.file_name }}</div>
                    <div
                      v-if="vmTaskStore.runningOpForBackupPath(b.file_path)"
                      class="mt-0.5 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px]"
                      :class="vmTaskStore.runningOpForBackupPath(b.file_path)?.action === 'delete' ? 'bg-rose-500/15 text-rose-400' : 'bg-sky-500/15 text-sky-400'"
                    >
                      <PuqLoader variant="spinner" size="xs" />
                      <span>{{ vmTaskStore.formatVMOpLabel(vmTaskStore.runningOpForBackupPath(b.file_path)!) }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2 font-mono text-[11px]">{{ b.created_at }}</td>
                  <td class="px-3 py-2">{{ b.storage_name || b.storage_id || 'local' }}</td>
                  <td class="px-3 py-2 font-mono">{{ formatBytes(b.size_bytes) }}</td>
                  <td class="px-3 py-2">{{ b.notes || '—' }}</td>
                  <td class="px-3 py-2 text-center">
                    <button
                      type="button"
                      :disabled="isBusy(`protect-${b.file_path}`)"
                      class="inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] disabled:opacity-45 cursor-pointer"
                      :class="b.protected ? 'border-amber-500/50 bg-amber-500/20 text-amber-300' : ''"
                      :style="!b.protected ? { borderColor: 'var(--puq-border)' } : undefined"
                      @click="toggleBackupProtect(b)"
                    >
                      <PuqLoader v-if="isBusy(`protect-${b.file_path}`)" variant="spinner" size="xs" />
                      <Lock v-else-if="b.protected" class="h-3 w-3" />
                      <Unlock v-else class="h-3 w-3" />
                      <span>{{ b.protected ? 'Protected' : 'Protect' }}</span>
                    </button>
                  </td>
                  <td class="px-3 py-2 text-right space-x-1">
                    <button type="button" :disabled="isVMLockedForEdit" class="rounded border px-2 py-0.5 text-[11px] disabled:opacity-40 cursor-pointer" style="border-color: var(--puq-border);" @click="openRestoreModal(b)">Restore</button>
                    <button type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="backupNotesTarget = b; backupNotesText = b.notes || ''">
                      <Edit3 class="h-3 w-3 inline" />
                    </button>
                    <button
                      type="button"
                      :disabled="b.protected || isBusy(`del-bkp-${b.file_path}`) || Boolean(vmTaskStore.runningOpForBackupPath(b.file_path))"
                      :title="b.protected ? 'Remove protection lock before deleting' : 'Delete backup'"
                      class="inline-flex items-center gap-1 rounded border border-rose-500/40 px-2 py-0.5 text-[11px] text-rose-400 disabled:opacity-35 cursor-pointer"
                      @click="deleteBackup(b)"
                    >
                      <PuqLoader v-if="isBusy(`del-bkp-${b.file_path}`)" variant="spinner" size="xs" />
                      <span>Delete</span>
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- FIREWALL -->
        <div v-else-if="activeTab === 'firewall' && draft" class="space-y-3" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div class="rounded-xl border p-4 flex flex-wrap items-center justify-between gap-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <label class="flex items-center gap-2 font-medium cursor-pointer">
              <input v-model="draft.firewall.options.enabled" type="checkbox" />
              <span>Enable VM Firewall</span>
            </label>
            <div class="flex items-center gap-3">
              <label>Input:
                <select v-model="draft.firewall.options.input_policy" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
                  <option value="DROP">DROP</option>
                  <option value="ACCEPT">ACCEPT</option>
                </select>
              </label>
              <label>Output:
                <select v-model="draft.firewall.options.output_policy" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
                  <option value="ACCEPT">ACCEPT</option>
                  <option value="DROP">DROP</option>
                </select>
              </label>
              <button type="button" :disabled="isBusy('save-fw') || Boolean(firewallOp)" class="inline-flex items-center gap-1.5 rounded bg-[#0077e6] px-3 py-1 text-white font-medium disabled:opacity-55 cursor-pointer" @click="saveFirewall">
                <PuqLoader v-if="isBusy('save-fw') || Boolean(firewallOp)" variant="spinner" size="xs" />
                <span>Save Firewall</span>
              </button>
            </div>
          </div>

          <div class="rounded-xl border p-3 flex flex-wrap gap-2 items-center" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <select v-model="fwRuleDraft.direction" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"><option value="IN">IN</option><option value="OUT">OUT</option></select>
            <select v-model="fwRuleDraft.action" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"><option value="ACCEPT">ACCEPT</option><option value="DROP">DROP</option></select>
            <select v-model="fwRuleDraft.protocol" class="rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"><option value="tcp">tcp</option><option value="udp">udp</option><option value="icmp">icmp</option></select>
            <input v-model="fwRuleDraft.dport" placeholder="Port (e.g. 22)" class="w-28 rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <input v-model="fwRuleDraft.source" placeholder="Source CIDR" class="w-36 rounded border px-2 py-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <button type="button" class="rounded border px-3 py-1 font-medium cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="addFirewallRule">Add Rule</button>
          </div>

          <div class="rounded-xl border overflow-hidden" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="px-3 py-2 text-left">Dir</th>
                  <th class="px-3 py-2 text-left">Action</th>
                  <th class="px-3 py-2 text-left">Proto</th>
                  <th class="px-3 py-2 text-left">Port</th>
                  <th class="px-3 py-2 text-left">Source</th>
                  <th class="px-3 py-2 text-right">Remove</th>
                </tr>
              </thead>
              <tbody class="divide-y" style="border-color: var(--puq-border);">
                <tr v-for="(r, idx) in (draft.firewall.rules || [])" :key="r.id || idx">
                  <td class="px-3 py-2">{{ r.direction }}</td>
                  <td class="px-3 py-2">{{ r.action }}</td>
                  <td class="px-3 py-2">{{ r.protocol }}</td>
                  <td class="px-3 py-2 font-mono">{{ r.dport || 'any' }}</td>
                  <td class="px-3 py-2 font-mono">{{ r.source || 'any' }}</td>
                  <td class="px-3 py-2 text-right">
                    <button type="button" class="text-rose-400 underline cursor-pointer" @click="draft.firewall.rules?.splice(idx, 1)">Remove</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- PERMISSIONS -->
        <div v-else-if="activeTab === 'permissions' && draft" class="space-y-4" :class="isVMLockedForEdit ? 'opacity-60' : ''" :inert="isVMLockedForEdit">
          <div class="grid grid-cols-1 md:grid-cols-2 gap-4" :class="permsOp ? 'pointer-events-none opacity-60' : ''">
            <div class="rounded-xl border p-4 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="font-semibold">Allowed Users</div>
              <label v-for="u in allUsers" :key="u" class="flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  :disabled="Boolean(permsOp)"
                  :checked="(draft.permissions.allowed_users || []).includes(u)"
                  @change="() => {
                    const arr = draft!.permissions.allowed_users || []
                    const i = arr.indexOf(u)
                    if (i >= 0) arr.splice(i, 1)
                    else arr.push(u)
                    draft!.permissions.allowed_users = [...arr]
                    permsDirty = true
                  }"
                />
                <span>{{ u }}</span>
              </label>
            </div>
            <div class="rounded-xl border p-4 space-y-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-card);">
              <div class="font-semibold">Allowed Groups</div>
              <label v-for="g in allGroups" :key="g" class="flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  :disabled="Boolean(permsOp)"
                  :checked="(draft.permissions.allowed_groups || []).includes(g)"
                  @change="() => {
                    const arr = draft!.permissions.allowed_groups || []
                    const i = arr.indexOf(g)
                    if (i >= 0) arr.splice(i, 1)
                    else arr.push(g)
                    draft!.permissions.allowed_groups = [...arr]
                    permsDirty = true
                  }"
                />
                <span>{{ g }}</span>
              </label>
            </div>
          </div>
          <div class="flex justify-end">
            <button type="button" :disabled="saving || Boolean(permsOp)" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveDraft(draft, 'Permissions queued in Task Queue.', 'permissions')">
              <PuqLoader v-if="saving || Boolean(permsOp)" variant="spinner" size="xs" />
              <span>{{ permsOp ? 'Saving...' : 'Save Permissions' }}</span>
            </button>
          </div>
        </div>
      </main>
    </div>

    <!-- MODAL: Add / Edit Hard Disk -->
    <div v-if="diskModalOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!(saving || isBusy('save-disk')) && (diskModalOpen = false)">
      <div class="relative w-full max-w-xl overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="saving || isBusy('save-disk')" class="space-y-3">
        <div class="font-semibold text-sm">{{ diskModalMode === 'add' ? 'Add: Hard Disk' : `Edit: Hard Disk (${diskForm.id})` }}</div>
        <div class="flex gap-1 border-b pb-2" style="border-color: var(--puq-border);">
          <button type="button" class="rounded px-3 py-1 text-xs font-medium cursor-pointer" :class="diskModalTab === 'disk' ? 'bg-[#0077e6] text-white' : ''" @click="diskModalTab = 'disk'">Disk</button>
          <button type="button" class="rounded px-3 py-1 text-xs font-medium cursor-pointer" :class="diskModalTab === 'bandwidth' ? 'bg-[#0077e6] text-white' : ''" @click="diskModalTab = 'bandwidth'">Bandwidth</button>
        </div>
        <div v-if="diskModalTab === 'disk'" class="grid grid-cols-2 gap-3 text-xs">
          <div>
            <label class="block mb-1 font-medium">Bus / Device</label>
            <select v-model="diskForm.controller" :disabled="isRunning && diskModalMode === 'edit'" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="virtio-scsi-single">SCSI (VirtIO SCSI Single)</option>
              <option value="virtio-scsi">VirtIO SCSI</option>
              <option value="virtio-blk">VirtIO Block</option>
              <option value="sata" :disabled="isRunning">SATA {{ isRunning ? '(Stopped only)' : '' }}</option>
              <option value="ide" :disabled="isRunning">IDE {{ isRunning ? '(Stopped only)' : '' }}</option>
            </select>
          </div>
          <div v-if="diskModalMode === 'add'">
            <label class="block mb-1 font-medium">Storage</label>
            <select v-model="diskForm.storage_id" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}</option>
            </select>
          </div>
          <div v-else>
            <label class="block mb-1 font-medium">Disk image</label>
            <div class="rounded border px-2 py-1.5 font-mono text-[11px] truncate opacity-80" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" :title="diskForm.volume_ref || diskForm.custom_path">
              {{ diskForm.storage_id ? `${storageDisplayName(diskForm.storage_id)}: ${diskForm.volume_ref || diskForm.id}` : (diskForm.custom_path || diskForm.id) }}
            </div>
          </div>
          <div>
            <label class="block mb-1 font-medium">Disk size (GiB) {{ diskModalMode === 'edit' ? '(grow)' : '' }}</label>
            <input v-model.number="diskSizeGiB" :min="diskModalMode === 'edit' ? Math.max(1, Math.round(diskForm.size_bytes / (1024 * 1024 * 1024))) : 1" type="number" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <div>
            <label class="block mb-1 font-medium">Format</label>
            <select v-model="diskForm.format" :disabled="diskModalMode === 'edit'" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="qcow2">qcow2</option>
              <option value="raw">raw</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Cache</label>
            <select v-model="diskForm.cache" :disabled="isRunning && diskModalMode === 'edit'" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="none">Default (No cache)</option>
              <option value="directsync">Direct sync</option>
              <option value="writethrough">Write through</option>
              <option value="writeback">Write back</option>
              <option value="unsafe">Write back (unsafe)</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Async IO</label>
            <select v-model="diskForm.aio" :disabled="isRunning && diskModalMode === 'edit'" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">Default (io_uring)</option>
              <option value="io_uring">io_uring</option>
              <option value="native">native</option>
              <option value="threads">threads</option>
            </select>
          </div>
          <div class="col-span-2 grid grid-cols-3 gap-2 pt-1">
            <label class="flex items-center gap-2" :class="isRunning && diskModalMode === 'edit' ? 'opacity-50' : ''"><input v-model="diskForm.discard" :disabled="isRunning && diskModalMode === 'edit'" type="checkbox" /><span>Discard</span></label>
            <label class="flex items-center gap-2" :class="isRunning && diskModalMode === 'edit' ? 'opacity-50' : ''"><input v-model="diskForm.iothread" :disabled="isRunning && diskModalMode === 'edit'" type="checkbox" /><span>IO thread</span></label>
            <label class="flex items-center gap-2" :class="isRunning && diskModalMode === 'edit' ? 'opacity-50' : ''"><input v-model="diskForm.ssd_emulation" :disabled="isRunning && diskModalMode === 'edit'" type="checkbox" /><span>SSD emulation</span></label>
            <label class="flex items-center gap-2"><input v-model="diskForm.backup" type="checkbox" /><span>Backup</span></label>
            <label class="flex items-center gap-2" :class="isRunning && diskModalMode === 'edit' ? 'opacity-50' : ''"><input v-model="diskForm.readonly" :disabled="isRunning && diskModalMode === 'edit'" type="checkbox" /><span>Read-only</span></label>
          </div>
          <div v-if="isRunning && diskModalMode === 'edit'" class="col-span-2 text-[11px] text-amber-400">
            VM is running: you can grow Disk size, toggle Backup, and adjust Bandwidth/IOPS live. Shut down the VM to change Bus, Cache, AIO, or flags.
          </div>
        </div>
        <div v-else class="space-y-3 text-xs">
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block mb-1 font-medium">Read limit (MB/s)</label>
              <input :value="diskForm.read_mbps || ''" type="number" min="0" step="0.1" placeholder="unlimited" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.read_mbps = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Read max burst (MB)</label>
              <input :value="diskForm.read_max_burst_mb || ''" type="number" min="0" step="0.1" placeholder="default" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.read_max_burst_mb = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Write limit (MB/s)</label>
              <input :value="diskForm.write_mbps || ''" type="number" min="0" step="0.1" placeholder="unlimited" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.write_mbps = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Write max burst (MB)</label>
              <input :value="diskForm.write_max_burst_mb || ''" type="number" min="0" step="0.1" placeholder="default" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.write_max_burst_mb = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Read limit (ops/s)</label>
              <input :value="diskForm.read_iops || ''" type="number" min="0" placeholder="unlimited" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.read_iops = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Read max burst (ops)</label>
              <input :value="diskForm.read_max_burst_iops || ''" type="number" min="0" placeholder="default" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.read_max_burst_iops = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Write limit (ops/s)</label>
              <input :value="diskForm.write_iops || ''" type="number" min="0" placeholder="unlimited" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.write_iops = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </div>
            <div>
              <label class="block mb-1 font-medium">Write max burst (ops)</label>
              <input :value="diskForm.write_max_burst_iops || ''" type="number" min="0" placeholder="default" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="diskForm.write_max_burst_iops = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </div>
          </div>
          <div class="flex justify-end">
            <button type="button" class="rounded border px-2.5 py-1 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="resetDiskBandwidth">Reset Bandwidth</button>
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="diskModalOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('save-disk') || saving" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveDiskModal">
            <PuqLoader v-if="isBusy('save-disk') || saving" variant="spinner" size="xs" />
            <span>{{ diskModalMode === 'add' ? 'Add' : 'OK' }}</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Detach Disk (moves to Unused Disks, keeps file) -->
    <div v-if="detachDiskTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy(`detach-${detachDiskTarget.id}`) && (detachDiskTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy(`detach-${detachDiskTarget.id}`)" class="space-y-3">
        <div class="font-semibold text-sm">Detach Disk {{ detachDiskTarget.id }}</div>
        <p style="color: var(--puq-text-muted);">
          Detach <span class="font-mono">{{ detachDiskTarget.id }}</span> from "{{ draft?.name || 'VM' }}"? The disk image file will remain safely on storage as an <strong>Unused Disk</strong> so you can re-attach, move, or permanently delete it later.
        </p>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy(`detach-${detachDiskTarget.id}`)" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="detachDiskTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy(`detach-${detachDiskTarget.id}`)" class="inline-flex items-center gap-1.5 rounded-lg bg-amber-600 px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="confirmDetachDisk">
            <PuqLoader v-if="isBusy(`detach-${detachDiskTarget.id}`)" variant="spinner" size="xs" />
            <span>Detach</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Attach Unused Disk -->
    <div v-if="attachUnusedTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy(`attach-${attachUnusedTarget.id}`) && (attachUnusedTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy(`attach-${attachUnusedTarget.id}`)" class="space-y-3">
        <div class="font-semibold text-sm">Attach Unused Disk ({{ attachUnusedTarget.id }})</div>
        <div class="grid grid-cols-2 gap-3 text-xs">
          <div>
            <label class="block mb-1 font-medium">Bus / Controller</label>
            <select v-model="attachForm.controller" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="virtio-scsi-single">SCSI (VirtIO SCSI Single)</option>
              <option value="virtio-blk">VirtIO Block</option>
              <option value="sata" :disabled="isRunning">SATA {{ isRunning ? '(Stopped only)' : '' }}</option>
              <option value="ide" :disabled="isRunning">IDE {{ isRunning ? '(Stopped only)' : '' }}</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Cache</label>
            <select v-model="attachForm.cache" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="none">Default (No cache)</option>
              <option value="writeback">Write back</option>
              <option value="writethrough">Write through</option>
            </select>
          </div>
          <label class="flex items-center gap-2"><input v-model="attachForm.discard" type="checkbox" /><span>Discard</span></label>
          <label class="flex items-center gap-2"><input v-model="attachForm.backup" type="checkbox" /><span>Include in Backups</span></label>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="isBusy(`attach-${attachUnusedTarget.id}`)" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="attachUnusedTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy(`attach-${attachUnusedTarget.id}`)" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="confirmAttachUnused">
            <PuqLoader v-if="isBusy(`attach-${attachUnusedTarget.id}`)" variant="spinner" size="xs" />
            <span>Attach</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Delete Unused Disk Permanently -->
    <div v-if="deleteUnusedTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy(`del-unused-${deleteUnusedTarget.id}`) && (deleteUnusedTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy(`del-unused-${deleteUnusedTarget.id}`)" class="space-y-3">
        <div class="font-semibold text-sm text-rose-400">Delete Unused Disk {{ deleteUnusedTarget.id }}</div>
        <p style="color: var(--puq-text-muted);">
          Permanently delete <span class="font-mono">{{ deleteUnusedTarget.volume_ref || deleteUnusedTarget.custom_path }}</span> from storage? This action cannot be undone.
        </p>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy(`del-unused-${deleteUnusedTarget.id}`)" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="deleteUnusedTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy(`del-unused-${deleteUnusedTarget.id}`)" class="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="confirmDeleteUnused">
            <PuqLoader v-if="isBusy(`del-unused-${deleteUnusedTarget.id}`)" variant="spinner" size="xs" />
            <span>Delete Permanently</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Resize / Migrate Disk / Reassign Disk -->
    <div v-if="resizeDiskTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('resize-disk') && (resizeDiskTarget = null)">
      <div class="relative w-full max-w-sm overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('resize-disk')" class="space-y-3">
        <div class="font-semibold text-sm">Resize Disk {{ resizeDiskTarget.id }}</div>
        <label class="block">Size increment (GiB):
          <input v-model.number="resizeAddGiB" type="number" min="1" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </label>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('resize-disk')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="resizeDiskTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy('resize-disk')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="submitResizeDisk">
            <PuqLoader v-if="isBusy('resize-disk')" variant="spinner" size="xs" />
            <span>Resize</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="moveDiskTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('move-disk') && (moveDiskTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('move-disk')" class="space-y-3">
        <div class="font-semibold text-sm">Migrate / Convert Disk ({{ moveDiskTarget.id }})</div>
        <div class="text-[11px]" style="color: var(--puq-text-muted);">
          Current: <span class="font-medium">{{ storageDisplayName(moveDiskTarget.storage_id || draft?.storage_id) }}</span> · <span class="font-mono uppercase">{{ moveDiskTarget.format || 'qcow2' }}</span>
        </div>
        <div v-if="isRunning" class="rounded-lg border border-sky-500/35 bg-sky-500/10 px-3 py-2 text-[11px] text-sky-300">
          Live online storage migration (QEMU drive-mirror) will run without stopping the VM.
        </div>
        <label class="block">Target Storage:
          <select v-model="moveTargetStorage" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">{{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free</option>
          </select>
        </label>
        <label class="block">Target Format:
          <select v-model="moveTargetFormat" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="qcow2">qcow2 (Thin + Snapshots)</option>
            <option value="raw">raw (Max IOPS)</option>
          </select>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="moveDeleteSource" type="checkbox" />
          <span>Delete source disk after migration</span>
        </label>
        <div v-if="moveDiskSameTarget" class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-300">
          Select a different storage or change the disk format to migrate.
        </div>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('move-disk')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="moveDiskTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy('move-disk') || !moveTargetStorage || moveDiskSameTarget" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitMoveDisk">
            <PuqLoader v-if="isBusy('move-disk')" variant="spinner" size="xs" />
            <span>Start Migration</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="reassignTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy(`reassign-${reassignTarget.id}`) && (reassignTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy(`reassign-${reassignTarget.id}`)" class="space-y-3">
        <div class="font-semibold text-sm">Reassign Unused Disk ({{ reassignTarget.id }})</div>
        <div class="text-[11px] font-mono" style="color: var(--puq-text-muted);">
          {{ formatBytes(reassignTarget.size_bytes) }} · {{ reassignTarget.format }} · {{ reassignTarget.volume_ref || reassignTarget.custom_path }}
        </div>
        <label class="block">Target Virtual Machine:
          <select v-model="reassignForm.target_vm_uuid" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="v in otherVMs" :key="v.config.uuid" :value="v.config.uuid">{{ v.config.name }} — {{ v.status }}</option>
          </select>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="reassignForm.attach" type="checkbox" />
          <span>Attach directly to target VM</span>
        </label>
        <div v-if="reassignForm.attach" class="grid grid-cols-2 gap-2">
          <label class="block">Controller:
            <select v-model="reassignForm.controller" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="virtio-scsi-single">VirtIO SCSI Single</option>
              <option value="virtio-blk">VirtIO Block</option>
              <option value="sata">SATA</option>
              <option value="ide">IDE</option>
            </select>
          </label>
          <label class="flex items-center gap-2 mt-5 cursor-pointer">
            <input v-model="reassignForm.backup" type="checkbox" />
            <span>Include in Backups</span>
          </label>
        </div>
        <div class="flex justify-end gap-2 pt-1">
          <button type="button" :disabled="isBusy(`reassign-${reassignTarget.id}`)" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="reassignTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy(`reassign-${reassignTarget.id}`) || !reassignForm.target_vm_uuid" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitReassignDisk">
            <PuqLoader v-if="isBusy(`reassign-${reassignTarget.id}`)" variant="spinner" size="xs" />
            <span>Reassign Disk</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="cloneModalOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('clone-vm') && (cloneModalOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('clone-vm')" class="space-y-3">
        <div class="font-semibold text-sm">Clone "{{ draft?.name || 'Virtual Machine' }}"</div>
        <label class="block">New VM Name:
          <input v-model="cloneName" type="text" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          <div v-if="cloneName.trim() && cloneNameError" class="mt-1 text-[10px] text-rose-400">{{ cloneNameError }}</div>
        </label>
        <label class="block">Target Storage:
          <select v-model="cloneTargetStorage" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">{{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free</option>
          </select>
        </label>
        <label v-if="draft?.template" class="block">Clone Mode:
          <select v-model="cloneMode" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="linked">Linked Clone (fast qcow2 backing file)</option>
            <option value="full">Full Independent Clone</option>
          </select>
        </label>
        <label class="block">Disk Format:
          <select v-model="cloneDiskFormat" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="same">Same as source</option>
            <option value="qcow2">QCOW2</option>
            <option value="raw">RAW</option>
          </select>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="cloneRegenerateMacs" type="checkbox" />
          <span>Regenerate network MAC addresses</span>
        </label>
        <label class="flex items-center gap-2 cursor-pointer">
          <input v-model="cloneStartAfter" type="checkbox" />
          <span>Start cloned VM after completion</span>
        </label>
        <div v-if="isRunning" class="rounded-lg border border-sky-500/35 bg-sky-500/10 px-3 py-2 text-[11px] text-sky-300">
          Live online cloning will copy running disks without stopping the source VM.
        </div>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('clone-vm')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="cloneModalOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('clone-vm') || Boolean(cloneNameError)" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer" @click="submitCloneVM">
            <PuqLoader v-if="isBusy('clone-vm')" variant="spinner" size="xs" />
            <span>Clone VM</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: NIC (Proxmox Edit: Network Device parity) -->
    <div v-if="nicModalOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!saving && (nicModalOpen = false)">
      <div class="relative w-full max-w-lg overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="saving" class="space-y-3">
        <div class="font-semibold text-sm">{{ nicModalMode === 'add' ? 'Add: Network Device' : `Edit: Network Device (${nicForm.id})` }}</div>
        <div class="grid grid-cols-2 gap-3 text-xs">
          <div>
            <label class="block mb-1 font-medium">Bridge</label>
            <select v-model="nicForm.bridge" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">No bridge</option>
              <option v-for="b in bridges" :key="b.name" :value="b.name">{{ b.name }}{{ b.ipv4_address ? ` (${b.ipv4_address})` : '' }}</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">Model</label>
            <select v-model="nicForm.model" :disabled="isRunning && nicModalMode === 'edit'" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="virtio">VirtIO (paravirtualized)</option>
              <option value="e1000">Intel E1000</option>
              <option value="e1000e">Intel E1000E</option>
              <option value="rtl8139">Realtek RTL8139</option>
              <option value="vmxnet3">VMware vmxnet3</option>
            </select>
          </div>
          <div>
            <label class="block mb-1 font-medium">VLAN Tag</label>
            <input :value="nicForm.vlan_tag || ''" type="number" min="0" max="4094" placeholder="no VLAN" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="nicForm.vlan_tag = Math.max(0, Math.min(4094, Math.round(Number(($event.target as HTMLInputElement).value) || 0)))" />
          </div>
          <div>
            <label class="block mb-1 font-medium">MAC address</label>
            <input v-model="nicForm.mac" :disabled="isRunning && nicModalMode === 'edit'" placeholder="auto" class="w-full rounded border px-2 py-1.5 font-mono disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
          </div>
          <label class="flex items-center gap-2"><input v-model="nicForm.firewall" type="checkbox" /><span>Firewall</span></label>
          <label class="flex items-center gap-2"><input v-model="nicForm.disconnected" type="checkbox" /><span>Disconnect</span></label>
          <div class="col-span-2 border-t pt-2" style="border-color: var(--puq-border);" />
          <div>
            <label class="block mb-1 font-medium">Rate limit (MB/s)</label>
            <input :value="nicForm.rate_limit_mbps || ''" type="number" min="0" step="0.1" placeholder="unlimited" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="nicForm.rate_limit_mbps = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
          </div>
          <div>
            <label class="block mb-1 font-medium">MTU</label>
            <input :value="nicForm.mtu || ''" type="number" min="0" max="65520" :disabled="isRunning && nicModalMode === 'edit'" placeholder="Same as bridge" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="nicForm.mtu = Math.max(0, Math.min(65520, Math.round(Number(($event.target as HTMLInputElement).value) || 0)))" />
          </div>
          <div>
            <label class="block mb-1 font-medium">Multiqueue</label>
            <input :value="nicForm.multiqueues || ''" type="number" min="0" max="64" :disabled="isRunning && nicModalMode === 'edit'" placeholder="disabled" class="w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="nicForm.multiqueues = Math.max(0, Math.min(64, Math.round(Number(($event.target as HTMLInputElement).value) || 0)))" />
          </div>
          <div class="flex items-end text-[10px]" style="color: var(--puq-text-muted);">
            Rate limit applies via Linux tc immediately; MTU=1 inherits bridge MTU for VirtIO.
          </div>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="saving" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="nicModalOpen = false">Cancel</button>
          <button type="button" :disabled="saving" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveNICModal">
            <PuqLoader v-if="saving" variant="spinner" size="xs" />
            <span>{{ nicModalMode === 'add' ? 'Add' : 'OK' }}</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: CD/DVD (with Portable Storage ISOs + Import from NAS) -->
    <div v-if="cdModalOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!(saving || isBusy('import-cd-iso')) && (cdModalOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="saving || isBusy('import-cd-iso')" class="space-y-3">
        <div class="font-semibold text-sm">{{ cdModalIsNew ? 'Add: CD/DVD Drive' : `Edit: CD/DVD Drive (${cdForm.slot})` }}</div>
        <label v-if="cdModalIsNew" class="block text-xs">Bus / Slot:
          <select v-model="cdForm.slot" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="ide2">IDE 2 (ide2)</option>
            <option value="ide3">IDE 3 (ide3)</option>
            <option value="sata2">SATA 2 (sata2)</option>
          </select>
        </label>
        <div class="space-y-1 text-xs">
          <label class="block font-medium">ISO Image:</label>
          <div class="flex gap-2">
            <select v-model="cdSelectedRef" class="flex-1 min-w-0 rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">(Do not use any media)</option>
              <option v-if="cdSelectedRef && !isoImages.some((i) => i.id === cdSelectedRef)" :value="cdSelectedRef">
                {{ cdSelectedRef }}
              </option>
              <option v-for="img in isoImages" :key="img.id" :value="img.id">{{ img.name }} ({{ img.storage_name || storageDisplayName(img.storage_id) }})</option>
            </select>
            <button type="button" class="inline-flex items-center gap-1 rounded border px-2.5 py-1.5 shrink-0 cursor-pointer" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);" @click="cdIsoPickerOpen = true">
              <FolderOpen class="h-3.5 w-3.5" />
              <span>Import from NAS...</span>
            </button>
          </div>
        </div>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="saving || isBusy('import-cd-iso')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="cdModalOpen = false">Cancel</button>
          <button type="button" :disabled="saving || isBusy('import-cd-iso')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveCDModal">
            <PuqLoader v-if="saving" variant="spinner" size="xs" />
            <span>OK</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <NasFilePickerModal
      :open="cdIsoPickerOpen"
      mode="file"
      :extensions="['.iso', '.img']"
      title="Select ISO Image from NAS"
      @close="cdIsoPickerOpen = false"
      @select="onPickedCDISO"
    />

    <!-- MODAL: Simple Hardware Editors -->
    <div v-if="hwSimpleModal" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!saving && (hwSimpleModal = '')">
      <div
        class="relative w-full overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3"
        :class="hwSimpleModal === 'cpu' || hwSimpleModal === 'pci' ? 'max-w-2xl' : hwSimpleModal === 'usb' ? 'max-w-xl' : 'max-w-md'"
        style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);"
      >
        <div :inert="saving" class="space-y-3">
        <div class="font-semibold text-sm">
          {{
            hwSimpleModal === 'cpu'
              ? 'Edit: Processors'
              : hwSimpleModal === 'memory'
                ? 'Edit: Memory'
                : hwSimpleModal === 'pci'
                  ? 'Add: PCI Passthrough Device'
                  : hwSimpleModal === 'usb'
                    ? (usbModalEditID ? `Edit: USB Device (${usbModalEditID})` : 'Add: USB Device')
                    : `Edit ${hwSimpleModal.toUpperCase()}`
          }}
        </div>
        <template v-if="hwSimpleModal === 'memory'">
          <div class="grid grid-cols-2 gap-3 text-xs">
            <label class="block">Memory (MiB):
              <input v-model.number="simpleMemMB" type="number" min="128" step="128" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            </label>
            <label class="block">Minimum memory (MiB):
              <input :value="simpleBalloonMinMB || ''" :disabled="!simpleBalloon" type="number" min="0" step="128" placeholder="same as Memory" class="mt-1 w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="simpleBalloonMinMB = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </label>
            <label class="block">Shares:
              <input :value="simpleMemShares || ''" :disabled="!simpleBalloon" type="number" min="0" max="50000" placeholder="default (1000)" class="mt-1 w-full rounded border px-2 py-1.5 disabled:opacity-50" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="simpleMemShares = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </label>
            <div class="flex flex-col justify-end gap-1.5">
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simpleBalloon" type="checkbox" /><span>Ballooning Device</span></label>
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simpleAllowKSM" type="checkbox" /><span>Allow KSM</span></label>
            </div>
          </div>
        </template>
        <template v-else-if="hwSimpleModal === 'cpu'">
          <div class="grid grid-cols-2 gap-3 text-xs">
            <label>Sockets: <input v-model.number="simpleSockets" type="number" min="1" max="8" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
            <label>Type:
              <select v-model="simpleCPUType" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
                <option value="host">host</option>
                <option value="x86-64-v2-AES">x86-64-v2-AES</option>
                <option value="x86-64-v3">x86-64-v3</option>
                <option value="x86-64-v4">x86-64-v4</option>
                <option value="kvm64">kvm64</option>
                <option value="qemu64">qemu64</option>
                <option value="max">max</option>
              </select>
            </label>
            <label>Cores: <input v-model.number="simpleCores" type="number" min="1" max="64" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
            <div class="flex items-end pb-1.5 font-mono text-xs" style="color: var(--puq-text-muted);">
              Total cores: <span class="ml-1.5 font-bold" style="color: var(--puq-text);">{{ Math.max(1, simpleSockets) * Math.max(1, simpleCores) }}</span>
            </div>
            <label>VCPUs:
              <input :value="simpleVCPUs || ''" type="number" min="1" :max="Math.max(1, simpleSockets) * Math.max(1, simpleCores)" :placeholder="String(Math.max(1, simpleSockets) * Math.max(1, simpleCores))" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="simpleVCPUs = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </label>
            <label>CPU units:
              <input :value="simpleCPUUnits || ''" type="number" min="1" max="10000" placeholder="100" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="simpleCPUUnits = Math.max(0, Math.round(Number(($event.target as HTMLInputElement).value) || 0))" />
            </label>
            <label>CPU limit:
              <input :value="simpleCPULimit || ''" type="number" min="0" step="0.5" placeholder="unlimited" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="simpleCPULimit = Math.max(0, Number(($event.target as HTMLInputElement).value) || 0)" />
            </label>
            <label>CPU Affinity:
              <input v-model="simpleCPUPinning" placeholder="All Cores (e.g. 0-3,6)" class="mt-1 w-full rounded border px-2 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            </label>
            <label class="flex items-center gap-2 cursor-pointer"><input v-model="simpleNUMA" type="checkbox" /><span>Enable NUMA</span></label>
            <label class="flex items-center gap-2 cursor-pointer"><input v-model="simpleHyperV" type="checkbox" /><span>Enable Hyper-V Enlightenments</span></label>
          </div>
          <div class="space-y-1">
            <div class="text-xs font-medium">Extra CPU Flags:</div>
            <div class="max-h-48 overflow-y-auto rounded-lg border" style="border-color: var(--puq-border);">
              <table class="w-full text-[11px]">
                <thead class="sticky top-0" style="background-color: var(--puq-bg-sidebar);">
                  <tr class="border-b" style="border-color: var(--puq-border);">
                    <th class="px-2 py-1 text-left w-28">State</th>
                    <th class="px-2 py-1 text-left w-28">Flag</th>
                    <th class="px-2 py-1 text-left">Description</th>
                  </tr>
                </thead>
                <tbody class="divide-y" style="border-color: var(--puq-border);">
                  <tr v-for="f in PROXMOX_CPU_FLAGS" :key="f.name">
                    <td class="px-2 py-1">
                      <div class="inline-flex rounded border overflow-hidden text-[10px]" style="border-color: var(--puq-border);">
                        <button type="button" class="px-1.5 py-0.5 cursor-pointer" :class="simpleCPUFlags[f.name] === 'off' ? 'bg-rose-600 text-white' : ''" @click="simpleCPUFlags[f.name] = 'off'">Off</button>
                        <button type="button" class="px-1.5 py-0.5 cursor-pointer" :class="!simpleCPUFlags[f.name] ? 'bg-[#0077e6] text-white' : ''" @click="simpleCPUFlags[f.name] = ''">Default</button>
                        <button type="button" class="px-1.5 py-0.5 cursor-pointer" :class="simpleCPUFlags[f.name] === 'on' ? 'bg-emerald-600 text-white' : ''" @click="simpleCPUFlags[f.name] = 'on'">On</button>
                      </div>
                    </td>
                    <td class="px-2 py-1 font-mono font-semibold">{{ f.name }}</td>
                    <td class="px-2 py-1" style="color: var(--puq-text-muted);">{{ f.desc }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </template>
        <template v-else-if="hwSimpleModal === 'bios'">
          <select v-model="simpleBIOS" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="ovmf">OVMF (UEFI)</option>
            <option value="seabios">SeaBIOS</option>
          </select>
        </template>
        <template v-else-if="hwSimpleModal === 'display'">
          <select v-model="simpleDisplay" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="std">Standard VGA</option>
            <option value="virtio-gpu">VirtIO-GPU</option>
            <option value="vmvga">VMware compatible</option>
            <option value="qxl">SPICE (QXL)</option>
            <option value="none">none</option>
          </select>
        </template>
        <template v-else-if="hwSimpleModal === 'machine'">
          <select v-model="simpleMachine" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="q35">q35</option>
            <option value="i440fx">i440fx</option>
          </select>
        </template>
        <template v-else-if="hwSimpleModal === 'scsihw'">
          <select v-model="simpleSCSIHW" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option value="virtio-scsi-single">VirtIO SCSI single</option>
            <option value="virtio-scsi-pci">VirtIO SCSI</option>
            <option value="lsi">LSI 53C895A</option>
          </select>
        </template>
        <template v-else-if="hwSimpleModal === 'usb'">
          <div class="space-y-3 text-xs">
            <div class="space-y-1.5">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="usbForm.mode" type="radio" value="spice" />
                <span>Spice Port</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="usbForm.mode" type="radio" value="vendor_product" />
                <span>Use USB Vendor/Device ID</span>
              </label>
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="usbForm.mode" type="radio" value="port" />
                <span>Use USB Port</span>
              </label>
            </div>
            <div v-if="usbForm.mode !== 'spice'" class="space-y-2">
              <div class="max-h-48 overflow-y-auto rounded-lg border" style="border-color: var(--puq-border);">
                <table class="w-full text-[11px]">
                  <thead class="sticky top-0" style="background-color: var(--puq-bg-sidebar);">
                    <tr class="border-b" style="border-color: var(--puq-border);">
                      <th class="px-2 py-1.5 text-left">{{ usbForm.mode === 'port' ? 'Port' : 'Device' }}</th>
                      <th class="px-2 py-1.5 text-left">Manufacturer</th>
                      <th class="px-2 py-1.5 text-left">Product</th>
                      <th class="px-2 py-1.5 text-left">Speed</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y" style="border-color: var(--puq-border);">
                    <tr v-if="hostDevices.filter((x) => x.kind === 'usb').length === 0">
                      <td colspan="4" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No passthrough USB devices detected.</td>
                    </tr>
                    <tr
                      v-for="d in hostDevices.filter((x) => x.kind === 'usb')"
                      :key="(d.bus_port || '') + d.id"
                      class="cursor-pointer transition-colors hover:bg-[#0077e6]/15"
                      :class="(usbForm.mode === 'port' ? usbForm.host_bus_port === d.bus_port : usbForm.vendor_product === (d.vendor_product || d.id)) ? 'bg-[#0077e6]/25 font-semibold' : ''"
                      @click="usbForm.mode === 'port' ? (usbForm.host_bus_port = d.bus_port || '') : (usbForm.vendor_product = d.vendor_product || d.id)"
                    >
                      <td class="px-2 py-1.5 font-mono">{{ usbForm.mode === 'port' ? (d.bus_port || d.id) : (d.vendor_product || d.id) }}</td>
                      <td class="px-2 py-1.5">{{ d.manufacturer || '—' }}</td>
                      <td class="px-2 py-1.5">{{ d.product || d.label }}</td>
                      <td class="px-2 py-1.5 font-mono text-[10px]">{{ d.speed || '—' }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <input
                v-if="usbForm.mode === 'vendor_product'"
                v-model="usbForm.vendor_product"
                placeholder="Vendor:Product (e.g. 046d:c52b)"
                class="w-full rounded border px-2 py-1.5 font-mono"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
              <input
                v-else
                v-model="usbForm.host_bus_port"
                placeholder="Host Bus-Port (e.g. 1-2.3)"
                class="w-full rounded border px-2 py-1.5 font-mono"
                style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
              />
            </div>
            <label class="flex items-center gap-2 cursor-pointer">
              <input v-model="usbForm.usb3" type="checkbox" />
              <span>Use USB3</span>
            </label>
          </div>
        </template>
        <template v-else-if="hwSimpleModal === 'pci'">
          <div class="space-y-2.5 text-xs">
            <input
              v-model="pciSearch"
              type="text"
              placeholder="Search PCI address, GPU, NIC, NVMe, USB controller..."
              class="w-full rounded-lg border px-2.5 py-1.5 puq-input"
            />
            <div class="max-h-60 overflow-y-auto rounded-lg border" style="border-color: var(--puq-border);">
              <table class="w-full text-[11px]">
                <thead class="sticky top-0 puq-table-head">
                  <tr>
                    <th class="px-2.5 py-1.5 text-left">BDF</th>
                    <th class="px-2.5 py-1.5 text-left">Type / Class</th>
                    <th class="px-2.5 py-1.5 text-left">Device</th>
                    <th class="px-2.5 py-1.5 text-left">IOMMU</th>
                    <th class="px-2.5 py-1.5 text-left">Driver</th>
                  </tr>
                </thead>
                <tbody class="divide-y" style="border-color: var(--puq-border);">
                  <tr v-if="filteredPCIDevices.length === 0">
                    <td colspan="5" class="px-3 py-4 text-center" style="color: var(--puq-text-muted);">No matching PCI devices found.</td>
                  </tr>
                  <tr
                    v-for="d in filteredPCIDevices"
                    :key="d.id"
                    class="cursor-pointer transition-colors hover:bg-[#0077e6]/15"
                    :class="simplePCI === d.id ? 'bg-[#0077e6]/25 font-semibold' : ''"
                    @click="simplePCI = d.id"
                  >
                    <td class="px-2.5 py-1.5 font-mono whitespace-nowrap">{{ d.id }}</td>
                    <td class="px-2.5 py-1.5 whitespace-nowrap">{{ d.class_name || 'PCI Device' }}</td>
                    <td class="px-2.5 py-1.5">
                      <div>{{ [d.vendor_name, d.device_name].filter(Boolean).join(' ') || d.label }}</div>
                      <span v-if="d.claimed_by" class="text-[10px] text-amber-400">Claimed: {{ d.claimed_by }}</span>
                    </td>
                    <td class="px-2.5 py-1.5 font-mono text-[10px]">{{ d.iommu_group || '—' }}</td>
                    <td class="px-2.5 py-1.5 font-mono text-[10px]">{{ d.driver || '—' }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="grid grid-cols-2 gap-2 pt-1">
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simplePCIAllFunctions" type="checkbox" /><span>All Functions</span></label>
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simplePCIRomBar" type="checkbox" /><span>ROM-Bar</span></label>
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simplePCIPCIExpress" type="checkbox" /><span>PCI-Express</span></label>
              <label class="flex items-center gap-2 cursor-pointer"><input v-model="simplePCIPrimaryGPU" type="checkbox" /><span>Primary GPU (x-vga)</span></label>
            </div>
          </div>
        </template>
        <template v-else-if="hwSimpleModal === 'virtiofs'">
          <div class="flex gap-2">
            <input v-model="simpleVFS.host_path" placeholder="/mnt/volumes/..." class="flex-1 rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
            <button type="button" class="rounded border px-2.5 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="pickerOpen = true">Browse</button>
          </div>
          <input v-model="simpleVFS.mount_tag" placeholder="Mount tag" class="w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        </template>
        <div class="flex justify-end gap-2 pt-2">
          <button type="button" :disabled="saving" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="hwSimpleModal = ''">Cancel</button>
          <button type="button" :disabled="saving" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveSimpleHwModal">
            <PuqLoader v-if="saving" variant="spinner" size="xs" />
            <span>Save</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Relocate VM Config Storage -->
    <div v-if="moveStorageModalOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('move-vm-storage') && (moveStorageModalOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('move-vm-storage')" class="space-y-3">
          <div class="font-semibold text-sm">Move "{{ draft?.name }}" Configuration Storage</div>
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            Current Config Storage: <span class="font-medium font-semibold">{{ storageDisplayName(vmView?.config.storage_id || draft?.storage_id) }}</span>
          </div>
          <label class="block text-xs">Target Storage:
            <select v-model="moveStorageTarget" class="mt-1 w-full rounded border px-2 py-1.5 puq-select">
              <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">{{ ds.name }} — {{ formatBytes(ds.free_bytes) }} free</option>
            </select>
          </label>
          <label class="flex items-center gap-2 text-xs cursor-pointer">
            <input v-model="moveStorageMoveDisks" type="checkbox" />
            <span>Also migrate all attached &amp; unused VM disks to target storage</span>
          </label>
          <div class="text-[11px] rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border); color: var(--puq-text-muted);">
            Running VMs (including UEFI / TPM 2.0) migrate online without stopping.
          </div>
          <div class="flex justify-end gap-2 pt-1">
            <button type="button" :disabled="isBusy('move-vm-storage')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="moveStorageModalOpen = false">Cancel</button>
            <button
              type="button"
              :disabled="isBusy('move-vm-storage') || !moveStorageTarget || (!moveStorageMoveDisks && moveStorageTarget === draft?.storage_id)"
              class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-50 cursor-pointer"
              @click="submitMoveStorage"
            >
              <PuqLoader v-if="isBusy('move-vm-storage')" variant="spinner" size="xs" />
              <span>Move VM</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Snapshot Create & Edit -->
    <div v-if="snapCreateOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('create-snap') && (snapCreateOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('create-snap')" class="space-y-3">
        <div class="font-semibold text-sm">Take Snapshot</div>
        <label class="block">Name: <input v-model="snapName" placeholder="pre-upgrade" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" @input="snapCreateErr = ''" /></label>
        <div v-if="snapCreateErr" class="rounded-lg border border-rose-500/40 bg-rose-500/15 px-3 py-1.5 text-[11px] text-rose-300">
          {{ snapCreateErr }}
        </div>
        <label v-if="isRunning" class="flex items-center gap-2"><input v-model="snapIncludeRAM" type="checkbox" /><span>Include RAM state</span></label>
        <label class="block">Description: <textarea v-model="snapDesc" rows="2" class="mt-1 w-full rounded border p-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('create-snap')" class="rounded-lg border px-3 py-1.5 disabled:opacity-50 cursor-pointer" style="border-color: var(--puq-border);" @click="snapCreateOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('create-snap')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="createSnapshot">
            <PuqLoader v-if="isBusy('create-snap')" variant="spinner" size="xs" />
            <span>Take Snapshot</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="snapEditTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('edit-snap') && (snapEditTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('edit-snap')" class="space-y-3">
        <div class="font-semibold text-sm">Edit Snapshot: {{ snapEditTarget.name }}</div>
        <textarea v-model="snapEditDesc" rows="3" class="w-full rounded border p-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('edit-snap')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="snapEditTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy('edit-snap')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveSnapshotEdit">
            <PuqLoader v-if="isBusy('edit-snap')" variant="spinner" size="xs" />
            <span>Save</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Backup Now / Notes / Restore -->
    <div v-if="backupNowOpen" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('start-backup') && (backupNowOpen = false)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('start-backup')" class="space-y-3">
        <div class="font-semibold text-sm">Backup "{{ draft?.name || 'Virtual Machine' }}"</div>
        <label class="block">Storage:
          <select v-model="backupForm.storage_id" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in backupDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}{{ ds.type === 'pbs' ? ' (PBS)' : '' }}</option>
          </select>
        </label>
        <div class="grid grid-cols-2 gap-2">
          <label>Mode:
            <select v-model="backupForm.mode" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="snapshot">Snapshot</option>
              <option value="suspend">Suspend</option>
              <option value="stop">Stop</option>
            </select>
          </label>
          <label>Compression:
            <input
              v-if="selectedBackupDatastore?.type === 'pbs'"
              type="text"
              value="Chunked ZSTD (PBS)"
              disabled
              class="mt-1 w-full rounded border px-2 py-1.5 opacity-70"
              style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);"
            />
            <select v-else v-model="backupForm.compress" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="zstd">ZSTD (fast &amp; good)</option>
              <option value="gzip">GZIP</option>
              <option value="none">None</option>
            </select>
          </label>
        </div>
        <label class="flex items-center gap-2"><input v-model="backupForm.protected" type="checkbox" /><span>Protected (lock against deletion)</span></label>
        <label class="block">Notes: <textarea v-model="backupForm.notes" rows="2" class="mt-1 w-full rounded border p-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" /></label>
        <div class="flex justify-end gap-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="backupNowOpen = false">Cancel</button>
          <button type="button" :disabled="isBusy('start-backup')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="startBackupNow">
            <PuqLoader v-if="isBusy('start-backup')" variant="spinner" size="xs" />
            <span>Start Backup</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="backupNotesTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('save-bkp-notes') && (backupNotesTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('save-bkp-notes')" class="space-y-3">
        <div class="font-semibold text-sm">Edit Backup Notes</div>
        <textarea v-model="backupNotesText" rows="3" class="w-full rounded border p-2" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);" />
        <div class="flex justify-end gap-2">
          <button type="button" :disabled="isBusy('save-bkp-notes')" class="rounded-lg border px-3 py-1.5 cursor-pointer disabled:opacity-40" style="border-color: var(--puq-border);" @click="backupNotesTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy('save-bkp-notes')" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="saveBackupNotes">
            <PuqLoader v-if="isBusy('save-bkp-notes')" variant="spinner" size="xs" />
            <span>Save</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <div v-if="restoreTarget" class="fixed inset-0 z-[65] flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!isBusy('start-restore') && (restoreTarget = null)">
      <div class="relative w-full max-w-md overflow-hidden rounded-xl border p-4 shadow-2xl space-y-3" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div :inert="isBusy('start-restore')" class="space-y-3">
        <div class="font-semibold text-sm">Restore Backup: {{ restoreTarget.file_name }}</div>
        <label class="block">Restore Destination:
          <select v-model="restoreForm.target_vm_uuid" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-if="vmView" :value="props.vmUuid">Current VM: {{ vmView.config.name }} ({{ vmView.status }})</option>
            <option value="">Create new Virtual Machine</option>
            <option v-for="v in allVMs.filter((x) => x.config.uuid !== props.vmUuid)" :key="v.config.uuid" :value="v.config.uuid">Overwrite: {{ v.config.name }} ({{ v.status }})</option>
          </select>
        </label>
        <div v-if="restoreTargetMustStop && restoreTargetVM" class="rounded-lg border border-amber-500/40 bg-amber-500/15 px-3 py-2 text-[11px] text-amber-200 flex items-center justify-between gap-2">
          <span>VM "{{ restoreTargetVM.config.name }}" is {{ restoreTargetVM.status }}. It must be powered off (stopped) before restoring over it.</span>
          <button type="button" :disabled="isBusy('power-stop')" class="shrink-0 inline-flex items-center gap-1 rounded bg-amber-600 px-2.5 py-1 font-semibold text-white hover:bg-amber-500 disabled:opacity-50 cursor-pointer" @click="powerAction('stop')">
            <PuqLoader v-if="isBusy('power-stop')" variant="spinner" size="xs" />
            <span>Stop VM Now</span>
          </button>
        </div>
        <label class="block">Target Storage:
          <select v-model="restoreForm.storage_id" class="mt-1 w-full rounded border px-2 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
            <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">{{ ds.name }}</option>
          </select>
        </label>
        <label class="flex items-center gap-2"><input v-model="restoreForm.start_after" type="checkbox" /><span>Start VM after restore</span></label>
        <div class="flex justify-end gap-2">
          <button type="button" class="rounded-lg border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="restoreTarget = null">Cancel</button>
          <button type="button" :disabled="isBusy('start-restore') || restoreTargetMustStop" class="inline-flex items-center gap-1.5 rounded-lg bg-[#0077e6] px-4 py-1.5 text-white font-semibold disabled:opacity-55 cursor-pointer" @click="startRestore">
            <PuqLoader v-if="isBusy('start-restore')" variant="spinner" size="xs" />
            <span>Restore</span>
          </button>
        </div>
        </div>
      </div>
    </div>

    <!-- MODAL: Cloud-Init Preview -->
    <div v-if="ciPreviewOpen && ciPreview" class="fixed inset-0 z-[65] flex items-center justify-center bg-black/60 p-4">
      <div class="flex max-h-[82vh] w-full max-w-2xl flex-col overflow-hidden rounded-xl border shadow-2xl" style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong);">
        <div class="flex items-center justify-between border-b px-4 py-3" style="border-color: var(--puq-border); background-color: var(--puq-bg-sidebar);">
          <div class="font-semibold text-sm">Cloud-Init Rendered Configuration (cidata)</div>
          <button type="button" class="rounded border px-2 py-1 text-xs cursor-pointer" style="border-color: var(--puq-border);" @click="ciPreviewOpen = false">Close</button>
        </div>
        <div class="flex-1 overflow-y-auto p-4 space-y-3 text-xs">
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            ISO: <span class="font-mono">{{ ciPreview.iso_path || 'Not generated yet' }}</span>
            <span v-if="ciPreview.iso_exists"> ({{ formatBytes(ciPreview.iso_size_bytes || 0) }})</span>
          </div>
          <div>
            <div class="font-semibold mb-1">user-data</div>
            <pre class="rounded-lg border p-2.5 font-mono text-[11px] overflow-x-auto" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">{{ ciPreview.user_data }}</pre>
          </div>
          <div>
            <div class="font-semibold mb-1">network-config</div>
            <pre class="rounded-lg border p-2.5 font-mono text-[11px] overflow-x-auto" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">{{ ciPreview.network_config }}</pre>
          </div>
          <div>
            <div class="font-semibold mb-1">meta-data</div>
            <pre class="rounded-lg border p-2.5 font-mono text-[11px] overflow-x-auto" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">{{ ciPreview.meta_data }}</pre>
          </div>
        </div>
      </div>
    </div>

    <div v-if="qgaModal" class="fixed inset-0 z-[70] flex items-center justify-center bg-black/60 p-4" @click.self="qgaModal = null">
      <div class="w-full max-w-lg rounded-xl border p-4 space-y-3 text-xs" style="border-color: var(--puq-border); background-color: var(--puq-bg-card); color: var(--puq-text);">
        <div class="flex items-center justify-between">
          <div class="font-semibold text-sm">
            {{ qgaModal === 'password' ? 'Set Guest User Password (QGA)' : qgaModal === 'exec' ? 'Run Guest Command (QGA)' : 'Read Guest File (QGA)' }}
          </div>
          <button type="button" class="rounded border px-2 py-0.5 text-[11px] cursor-pointer" style="border-color: var(--puq-border);" @click="qgaModal = null">Close</button>
        </div>

        <div v-if="qgaModal === 'password'" class="space-y-2.5">
          <div>
            <label class="block mb-1 font-medium">Guest Username</label>
            <input v-model="qgaPasswordForm.username" type="text" class="w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </div>
          <div>
            <label class="block mb-1 font-medium">New Password</label>
            <input v-model="qgaPasswordForm.password" type="password" class="w-full rounded border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </div>
          <div class="flex justify-end gap-2 pt-1">
            <button type="button" class="rounded border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaModal = null">Cancel</button>
            <button type="button" :disabled="qgaBusy || !qgaPasswordForm.username || !qgaPasswordForm.password" class="rounded bg-[#0077e6] px-3 py-1.5 font-semibold text-white disabled:opacity-45 cursor-pointer" @click="submitQGASetPassword">
              {{ qgaBusy ? 'Applying...' : 'Set Password' }}
            </button>
          </div>
        </div>

        <div v-else-if="qgaModal === 'exec'" class="space-y-2.5">
          <div class="flex flex-wrap gap-1.5">
            <button type="button" class="rounded border px-2 py-0.5 text-[10px] cursor-pointer" style="border-color: var(--puq-border);" @click="qgaExecForm.path = '/bin/sh'; qgaExecForm.argsText = '-c &quot;uname -a&quot;'">uname -a</button>
            <button type="button" class="rounded border px-2 py-0.5 text-[10px] cursor-pointer" style="border-color: var(--puq-border);" @click="qgaExecForm.path = '/bin/sh'; qgaExecForm.argsText = '-c &quot;ip addr&quot;'">ip addr</button>
            <button type="button" class="rounded border px-2 py-0.5 text-[10px] cursor-pointer" style="border-color: var(--puq-border);" @click="qgaExecForm.path = '/bin/sh'; qgaExecForm.argsText = '-c &quot;df -h&quot;'">df -h</button>
            <button type="button" class="rounded border px-2 py-0.5 text-[10px] cursor-pointer" style="border-color: var(--puq-border);" @click="qgaExecForm.path = '/bin/sh'; qgaExecForm.argsText = '-c &quot;systemctl --failed&quot;'">systemctl --failed</button>
          </div>
          <div class="grid grid-cols-3 gap-2">
            <div>
              <label class="block mb-1 font-medium">Executable</label>
              <input v-model="qgaExecForm.path" type="text" class="w-full rounded border px-2 py-1 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </div>
            <div class="col-span-2">
              <label class="block mb-1 font-medium">Arguments</label>
              <input v-model="qgaExecForm.argsText" type="text" class="w-full rounded border px-2 py-1 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
            </div>
          </div>
          <div v-if="qgaExecOutput" class="rounded border p-2 font-mono text-[11px] max-h-48 overflow-auto space-y-1" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div>Exit Code: {{ qgaExecOutput.exit_code }} <span v-if="qgaExecOutput.timed_out">(Timed Out)</span></div>
            <pre v-if="qgaExecOutput.stdout" class="whitespace-pre-wrap">{{ qgaExecOutput.stdout }}</pre>
            <pre v-if="qgaExecOutput.stderr" class="whitespace-pre-wrap text-rose-400">{{ qgaExecOutput.stderr }}</pre>
          </div>
          <div class="flex justify-end gap-2 pt-1">
            <button type="button" class="rounded border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaModal = null">Close</button>
            <button type="button" :disabled="qgaBusy || !qgaExecForm.path" class="rounded bg-[#0077e6] px-3 py-1.5 font-semibold text-white disabled:opacity-45 cursor-pointer" @click="submitQGAExec">
              {{ qgaBusy ? 'Running...' : 'Execute' }}
            </button>
          </div>
        </div>

        <div v-else-if="qgaModal === 'file'" class="space-y-2.5">
          <div>
            <label class="block mb-1 font-medium">Guest File Path (max 256 KiB)</label>
            <input v-model="qgaFileForm.path" type="text" class="w-full rounded border px-2.5 py-1.5 font-mono" style="border-color: var(--puq-border); background-color: var(--puq-bg-input);" />
          </div>
          <div v-if="qgaFileOutput" class="rounded border p-2 font-mono text-[11px] max-h-56 overflow-auto" style="border-color: var(--puq-border); background-color: var(--puq-bg-muted);">
            <div class="mb-1 text-[10px]" style="color: var(--puq-text-muted);">{{ qgaFileOutput.bytes }} bytes{{ qgaFileOutput.truncated ? ' (truncated)' : '' }}</div>
            <pre class="whitespace-pre-wrap">{{ qgaFileOutput.content }}</pre>
          </div>
          <div class="flex justify-end gap-2 pt-1">
            <button type="button" class="rounded border px-3 py-1.5 cursor-pointer" style="border-color: var(--puq-border);" @click="qgaModal = null">Close</button>
            <button type="button" :disabled="qgaBusy || !qgaFileForm.path" class="rounded bg-[#0077e6] px-3 py-1.5 font-semibold text-white disabled:opacity-45 cursor-pointer" @click="submitQGAReadFile">
              {{ qgaBusy ? 'Reading...' : 'Read File' }}
            </button>
          </div>
        </div>
      </div>
    </div>

    <DeleteVMModal
      :open="deleteVMModalOpen"
      :vm-uuid="vmUuid"
      :vm-name="draft?.name || 'Virtual Machine'"
      :loading="isBusy('delete-vm')"
      @cancel="deleteVMModalOpen = false"
      @confirm="executeDeleteVM"
    />

    <PuqConfirmModal
      :open="Boolean(confirmAction)"
      :title="confirmAction?.title || ''"
      :message="confirmAction?.message || ''"
      :confirm-label="confirmAction?.confirmLabel || 'Confirm'"
      :variant="confirmAction?.variant || 'danger'"
      :loading="confirmBusy"
      :default-cancel="true"
      @cancel="confirmAction = null"
      @confirm="runConfirmModal"
    />

    <NasFilePickerModal
      :open="pickerOpen"
      mode="dir"
      title="Select Shared Host Folder"
      @close="pickerOpen = false"
      @select="(p) => { simpleVFS.host_path = p; pickerOpen = false }"
    />
  </div>
</template>
