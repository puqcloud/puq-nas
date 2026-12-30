<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Settings, Plus, Minus, X, FolderOpen } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import WindowLoaderOverlay from '../WindowLoaderOverlay.vue'
import PuqOccupancyBar from '../ui/PuqOccupancyBar.vue'
import { deduplicateVMName, formatNFSTypeLabel, parsePortableRef, type VMBridge, type VMConfig, type VMDatastore, type VMImage } from '../../desktop/vmmTypes'
import { validateVMName } from '../../utils/vmName'
import NasFilePickerModal from './NasFilePickerModal.vue'

const props = defineProps<{
  open: boolean
  datastores: VMDatastore[]
  bridges: VMBridge[]
  images: VMImage[]
  existingNames?: string[]
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'created', vm: VMConfig): void
  (e: 'datastores-changed'): void
}>()

const step = ref(1)
const busy = ref(false)
const busyLabel = ref('Creating virtual machine...')
const errMsg = ref('')
const startAfter = ref(false)
const localDatastores = ref<VMDatastore[]>([])

watch(
  () => props.datastores,
  (list) => {
    localDatastores.value = Array.isArray(list) ? [...list] : []
  },
  { immediate: true }
)

const imageDatastores = computed(() =>
  localDatastores.value.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('images'))
  )
)

const isoDatastores = computed(() =>
  localDatastores.value.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('iso'))
  )
)

const isoImages = computed(() => props.images.filter((i) => i.kind === 'iso'))

// Step 1: OS Preset
const osFamily = ref<'windows' | 'linux' | 'other'>('linux')

// Step 2: Storage (strictly configured VMM Storage pools)
const storageID = ref('')

// Step 3: General
const vmName = ref('puq-vm-1')
const vmNameError = computed(() => validateVMName(vmName.value))
const sockets = ref(1)
const cores = ref(2)
const memoryVal = ref(2)
const memoryUnit = ref<'GB' | 'MB'>('GB')
const videoCard = ref('virtio-gpu')
const machineType = ref<'i440fx' | 'q35'>('q35')
const cpuWeight = ref('normal')
const description = ref('')

const resolvedVMName = computed(() => deduplicateVMName(vmName.value, props.existingNames || []))

// CPU Advanced modal
const showCPUAdv = ref(false)

function preferredBridgeName(): string {
  const br0 = props.bridges.find((b) => b.name === 'br0')
  return br0?.name || props.bridges[0]?.name || ''
}

function resetWizardState() {
  step.value = 1
  busy.value = false
  busyLabel.value = 'Creating virtual machine...'
  errMsg.value = ''
  startAfter.value = false
  vmName.value = deduplicateVMName('puq-vm-1', props.existingNames || [])
  sockets.value = 1
  cores.value = 2
  memoryVal.value = 2
  memoryUnit.value = 'GB'
  cpuWeight.value = 'normal'
  description.value = ''
  cpuCompat.value = false
  reservedThreads.value = 0
  bootISO.value = ''
  extraISO.value = ''
  autostart.value = 'no'
  keymap.value = 'Default (en-us)'
  serialEnabled.value = true
  usbController.value = 'usb3'
  showCPUAdv.value = false
  editingDiskIdx.value = null
  editingNICIdx.value = null
  applyOSPreset('linux')
  const imgStore = imageDatastores.value.find((d) => d.is_default) || imageDatastores.value[0]
  storageID.value = imgStore?.id || ''
  disks.value = [
    {
      id: 'scsi0',
      storageId: storageID.value,
      storageOverridden: false,
      sizeVal: 32,
      unit: 'GB',
      format: 'qcow2',
      controller: 'virtio-scsi-single',
      discard: true,
      iothread: true,
      ssdEmulation: true,
      cache: 'none',
      aio: 'io_uring',
      iopsRange: false,
      minIops: 0,
      maxIops: 0,
    },
  ]
  nics.value = [
    {
      id: 'net0',
      bridge: preferredBridgeName(),
      vlanTag: 0,
      model: 'virtio',
      mac: randomMAC(),
      firewall: false,
      disconnected: false,
      rateLimitMBps: 0,
      mtu: 0,
      multiqueues: 0,
      sriov: false,
    },
  ]
}

const poolID = ref('')
const availablePools = ref<Array<{ id: string; name: string }>>([])

async function loadAvailablePools() {
  try {
    const res = await fetch('/api/v1/vmm/pools', { credentials: 'include' })
    if (res.ok) {
      availablePools.value = ((await res.json()).pools || []) as Array<{ id: string; name: string }>
    }
  } catch {
    // ignore
  }
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      poolID.value = ''
      resetWizardState()
      void loadAvailablePools()
    }
  },
)
const cpuCompat = ref(false)
const cpuHyperV = ref(false)
const reservedThreads = ref(0)

// Step 4: Disks
interface DraftDisk {
  id: string
  storageId: string
  storageOverridden: boolean
  sizeVal: number
  unit: 'GB' | 'TB'
  format: 'qcow2' | 'raw'
  controller: string
  discard: boolean
  iothread: boolean
  ssdEmulation: boolean
  cache: string
  aio: string
  iopsRange: boolean
  minIops: number
  maxIops: number
}
const disks = ref<DraftDisk[]>([
  { id: 'scsi0', storageId: '', storageOverridden: false, sizeVal: 32, unit: 'GB', format: 'qcow2', controller: 'virtio-scsi-single', discard: true, iothread: true, ssdEmulation: true, cache: 'none', aio: 'io_uring', iopsRange: false, minIops: 0, maxIops: 0 },
])
const editingDiskIdx = ref<number | null>(null)

watch(storageID, (newSid) => {
  if (!newSid) return
  for (const d of disks.value) {
    if (!d.storageOverridden || !d.storageId) {
      d.storageId = newSid
    }
  }
})

// Step 5: Networks
interface DraftNIC {
  id: string
  bridge: string
  vlanTag: number
  model: string
  mac: string
  firewall: boolean
  disconnected: boolean
  rateLimitMBps: number
  mtu: number
  multiqueues: number
  sriov: boolean
}
const nics = ref<DraftNIC[]>([
  { id: 'net0', bridge: '', vlanTag: 0, model: 'virtio', mac: randomMAC(), firewall: false, disconnected: false, rateLimitMBps: 0, mtu: 0, multiqueues: 0, sriov: false },
])
const editingNICIdx = ref<number | null>(null)

// Step 6: Other Settings
const bootISO = ref('')
const extraISO = ref('')
const autostart = ref<'no' | 'yes' | 'last_state'>('no')
const firmware = ref<'seabios' | 'ovmf'>('seabios')
const enableTPM = ref(false)
const keymap = ref('Default (en-us)')
const serialEnabled = ref(true)
const usbController = ref<'disabled' | 'usb2' | 'usb3'>('usb3')

// Step 7: Permissions
const permFilter = ref<'users' | 'groups'>('users')
const permSearch = ref('')
const usersList = ref<string[]>(['admin'])
const groupsList = ref<string[]>(['administrators', 'users'])
const allowedUsers = ref<string[]>(['admin'])
const allowedGroups = ref<string[]>(['administrators'])

// NAS File Picker (used only to import ISO into a configured VMM Storage)
const pickerOpen = ref(false)
const pickerTarget = ref<'bootISO' | 'extraISO'>('bootISO')

function randomMAC(): string {
  const b = [0, 0, 0].map(() => Math.floor(Math.random() * 256).toString(16).padStart(2, '0'))
  return `02:50:51:${b[0]}:${b[1]}:${b[2]}`
}

function applyOSPreset(fam: 'windows' | 'linux' | 'other') {
  osFamily.value = fam
  if (fam === 'windows') {
    cpuHyperV.value = true
    firmware.value = 'ovmf'
    enableTPM.value = true
    machineType.value = 'q35'
    videoCard.value = 'std'
    disks.value.forEach((d) => (d.controller = 'virtio-scsi-single'))
    nics.value.forEach((n) => (n.model = 'virtio'))
  } else if (fam === 'linux') {
    cpuHyperV.value = false
    firmware.value = 'seabios'
    enableTPM.value = false
    machineType.value = 'q35'
    videoCard.value = 'virtio-gpu'
    disks.value.forEach((d) => (d.controller = 'virtio-scsi-single'))
    nics.value.forEach((n) => (n.model = 'virtio'))
  } else {
    cpuHyperV.value = false
    firmware.value = 'seabios'
    enableTPM.value = false
    machineType.value = 'i440fx'
    videoCard.value = 'std'
    disks.value.forEach((d) => (d.controller = 'ide'))
    nics.value.forEach((n) => (n.model = 'e1000'))
  }
}

function openPicker(target: 'bootISO' | 'extraISO') {
  pickerTarget.value = target
  pickerOpen.value = true
}

async function onPickedFile(path: string) {
  pickerOpen.value = false
  const targetDS = isoDatastores.value.find((d) => d.id === storageID.value) || isoDatastores.value[0]
  if (!targetDS) {
    errMsg.value = 'No VMM Storage configured with ISO support. Add a Storage in Virtual Machine Manager first.'
    return
  }
  busy.value = true
  busyLabel.value = 'Importing ISO to VM Storage...'
  errMsg.value = ''
  try {
    const res = await fetch('/api/v1/vms/images/import-nas', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        source_path: path,
        target_storage_id: targetDS.id,
        delete_source: false,
      }),
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    const fileName = path.split('/').filter(Boolean).pop() || ''
    const portableRef = `${targetDS.id}:isos/${fileName}`
    if (pickerTarget.value === 'bootISO') bootISO.value = portableRef
    else extraISO.value = portableRef
    emit('datastores-changed')
  } catch (e: any) {
    errMsg.value = e?.message || 'Failed to import ISO into VM Storage.'
  } finally {
    busy.value = false
    busyLabel.value = 'Creating virtual machine...'
  }
}

function addDiskRow() {
  const idx = disks.value.length
  disks.value.push({
    id: `scsi${idx}`,
    storageId: storageID.value,
    storageOverridden: false,
    sizeVal: 32,
    unit: 'GB',
    format: 'qcow2',
    controller: osFamily.value === 'other' ? 'ide' : 'virtio-scsi-single',
    discard: true,
    iothread: true,
    ssdEmulation: true,
    cache: 'none',
    aio: 'io_uring',
    iopsRange: false,
    minIops: 0,
    maxIops: 0,
  })
}

function handleNextStep() {
  errMsg.value = ''
  if (step.value === 2 && !storageID.value) {
    errMsg.value = 'Select a configured VMM Storage pool.'
    return
  }
  step.value++
}

function addNICRow() {
  const idx = nics.value.length
  nics.value.push({
    id: `net${idx}`,
    bridge: props.bridges[0]?.name || '',
    vlanTag: 0,
    model: osFamily.value === 'other' ? 'e1000' : 'virtio',
    mac: randomMAC(),
    firewall: false,
    disconnected: false,
    rateLimitMBps: 0,
    mtu: 0,
    multiqueues: 0,
    sriov: false,
  })
}

const memoryMB = computed(() => (memoryUnit.value === 'GB' ? memoryVal.value * 1024 : memoryVal.value))

const filteredPermRows = computed(() => {
  const q = permSearch.value.trim().toLowerCase()
  const src = permFilter.value === 'users' ? usersList.value : groupsList.value
  return q ? src.filter((x) => x.toLowerCase().includes(q)) : src
})

function togglePerm(name: string) {
  const target = permFilter.value === 'users' ? allowedUsers : allowedGroups
  const i = target.value.indexOf(name)
  if (i >= 0) target.value.splice(i, 1)
  else target.value.push(name)
}

async function submitCreate() {
  busy.value = true
  busyLabel.value = 'Creating virtual machine...'
  errMsg.value = ''
  try {
    const cdroms = []
    if (bootISO.value) {
      const parsed = parsePortableRef(bootISO.value)
      cdroms.push({ slot: 'ide2', storage_id: parsed.storage_id || undefined, iso_path: parsed.rel_path, role: 'boot' })
    }
    if (extraISO.value) {
      const parsed = parsePortableRef(extraISO.value)
      cdroms.push({ slot: 'ide3', storage_id: parsed.storage_id || undefined, iso_path: parsed.rel_path, role: 'driver' })
    }

    const payload: VMConfig = {
      uuid: '',
      name: resolvedVMName.value,
      description: description.value.trim(),
      pool_id: poolID.value || undefined,
      path_mode: 'datastore',
      storage_id: storageID.value,
      hardware: {
        memory_mb: memoryMB.value,
        sockets: sockets.value,
        cores: cores.value,
        cpu_type: cpuCompat.value ? 'x86-64-v2-AES' : 'host',
        compat_mode: cpuCompat.value,
        hyperv: cpuHyperV.value,
        cpu_weight: cpuWeight.value,
        reserved_threads: reservedThreads.value,
        bios: firmware.value,
        machine: machineType.value,
        scsi_hw: 'virtio-scsi-single',
        efi_disk: firmware.value === 'ovmf' ? { storage_id: storageID.value, pre_enrolled_keys: osFamily.value === 'windows' } : undefined,
        tpm: enableTPM.value ? { storage_id: storageID.value, version: '2.0' } : undefined,
        display: { type: videoCard.value, keymap: keymap.value },
        disks: disks.value.map((d) => ({
          id: d.id,
          storage_id: d.storageId || storageID.value,
          format: d.format,
          size_bytes: d.sizeVal * (d.unit === 'TB' ? 1024 ** 4 : 1024 ** 3),
          controller: d.controller,
          discard: d.discard,
          iothread: d.iothread,
          ssd_emulation: d.ssdEmulation,
          cache: d.cache,
          aio: d.aio,
          backup: true,
          min_iops: d.iopsRange ? d.minIops : 0,
          max_iops: d.iopsRange ? d.maxIops : 0,
        })),
        cdroms,
        networks: nics.value.map((n) => ({
          id: n.id,
          bridge: n.bridge,
          vlan_tag: n.vlanTag || 0,
          model: n.model,
          mac: n.mac,
          firewall: n.firewall,
          disconnected: n.disconnected,
          rate_limit_mbps: n.rateLimitMBps || 0,
          mtu: n.mtu || 0,
          multiqueues: n.multiqueues || 0,
          sriov: n.sriov,
        })),
        usb_controller: usbController.value,
        serial_ports: serialEnabled.value ? [0] : [],
      },
      options: {
        autostart: autostart.value,
        os_type: osFamily.value === 'windows' ? (enableTPM.value ? 'win11' : 'win10') : osFamily.value,
        tablet_pointer: true,
        hotplug: ['disk', 'network', 'usb'],
        acpi: true,
        kvm: true,
        smbios: {},
        guest_agent: { enabled: true, freeze_on_snapshot: true },
      },
      permissions: {
        allowed_users: allowedUsers.value,
        allowed_groups: allowedGroups.value,
      },
      firewall: {
        options: { enabled: false, dhcp: true, ndp: true, mac_filter: true, input_policy: 'DROP', output_policy: 'ACCEPT' },
      },
    }

    const res = await fetch('/api/v1/vms', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ config: payload, start_after: startAfter.value }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    emit('created', data.vm)
  } catch (e: any) {
    errMsg.value = e?.message || 'Failed to create virtual machine.'
  } finally {
    busy.value = false
  }
}

function handleWizardEsc(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.open && !busy.value && !showCPUAdv.value && editingDiskIdx.value === null && editingNICIdx.value === null && !pickerOpen.value) {
    emit('close')
  }
}

onMounted(async () => {
  window.addEventListener('keydown', handleWizardEsc)
  const imageStores = props.datastores.filter(
    (d) => d.enabled !== false && d.type !== 'pbs' && (!d.content_types?.length || d.content_types.includes('images'))
  )
  if (imageStores.length > 0 && !storageID.value) {
    storageID.value = imageStores.find((d) => d.is_default)?.id || imageStores[0].id
  }
  if (props.bridges.length > 0 && !nics.value[0].bridge) {
    nics.value[0].bridge = preferredBridgeName()
  }
  try {
    const [uRes, gRes] = await Promise.all([fetch('/api/v1/users'), fetch('/api/v1/groups')])
    if (uRes.ok) {
      const uData = await uRes.json()
      usersList.value = (uData.users || []).map((u: any) => u.username)
    }
    if (gRes.ok) {
      const gData = await gRes.json()
      groupsList.value = (gData.groups || []).map((g: any) => g.name)
    }
  } catch {}
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleWizardEsc)
})
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-40 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!busy && emit('close')">
    <div class="relative w-full max-w-2xl rounded-xl border border-[var(--puq-border)] bg-[var(--puq-bg-window)] text-[var(--puq-text)] shadow-2xl overflow-hidden flex flex-col max-h-[88vh]">
      <WindowLoaderOverlay :loading="busy" :label="busyLabel" />
      <div :inert="busy" class="flex flex-col flex-1 min-h-0">
      <!-- Solid Blue Wizard Header (ref-609..632) -->
      <div class="bg-[#0b6bcb] text-white px-5 py-3 flex items-start justify-between">
        <div>
          <div class="text-[11px] opacity-80">Create Virtual Machine (Step {{ step }} of 8)</div>
          <h2 class="text-lg font-semibold mt-0.5">
            {{
              step === 1 ? 'Choose Operating System' :
              step === 2 ? 'Select Storage' :
              step === 3 ? 'Configure General Specifications' :
              step === 4 ? 'Storage' :
              step === 5 ? 'Configure Network' :
              step === 6 ? 'Other Settings' :
              step === 7 ? 'Assign Power Management Permissions' : 'Summary'
            }}
          </h2>
        </div>
        <button type="button" :disabled="busy" class="p-1 rounded hover:bg-white/20 disabled:opacity-40" @click="!busy && emit('close')">
          <X class="w-4 h-4" />
        </button>
      </div>

      <div v-if="errMsg" class="mx-5 mt-3 p-2.5 rounded-lg bg-rose-500/10 border border-rose-500/30 text-xs text-rose-500">
        {{ errMsg }}
      </div>

      <div class="p-5 flex-1 overflow-y-auto text-xs space-y-4">
        <!-- Step 1: OS -->
        <div v-if="step === 1" class="space-y-3">
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer hover:bg-[var(--puq-bg-muted)]" :class="{ 'border-blue-500 bg-blue-500/5': osFamily === 'windows' }">
            <input type="radio" :checked="osFamily === 'windows'" class="mt-0.5" @change="applyOSPreset('windows')" />
            <div>
              <div class="font-semibold">Microsoft Windows</div>
              <div class="text-[var(--puq-text-muted)] mt-0.5">Recommended defaults for Windows 10/11/Server (UEFI, TPM 2.0, Hyper-V Enlightenments, VirtIO SCSI).</div>
            </div>
          </label>
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer hover:bg-[var(--puq-bg-muted)]" :class="{ 'border-blue-500 bg-blue-500/5': osFamily === 'linux' }">
            <input type="radio" :checked="osFamily === 'linux'" class="mt-0.5" @change="applyOSPreset('linux')" />
            <div>
              <div class="font-semibold">Linux</div>
              <div class="text-[var(--puq-text-muted)] mt-0.5">Create a Linux virtual machine (Debian, Ubuntu, Alpine, Fedora, etc.) with VirtIO SCSI &amp; VirtIO Network.</div>
            </div>
          </label>
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer hover:bg-[var(--puq-bg-muted)]" :class="{ 'border-blue-500 bg-blue-500/5': osFamily === 'other' }">
            <input type="radio" :checked="osFamily === 'other'" class="mt-0.5" @change="applyOSPreset('other')" />
            <div>
              <div class="font-semibold">Others</div>
              <div class="text-[var(--puq-text-muted)] mt-0.5">Provides IDE controller and Intel E1000 NIC by default for legacy operating systems.</div>
            </div>
          </label>
          <div v-if="availablePools.length > 0" class="pt-2">
            <label class="block font-medium mb-1">Resource Pool (optional)</label>
            <select v-model="poolID" class="w-full rounded-lg border px-2.5 py-1.5" style="border-color: var(--puq-border); background-color: var(--puq-bg-input); color: var(--puq-text);">
              <option value="">Unassigned</option>
              <option v-for="p in availablePools" :key="p.id" :value="p.id">{{ p.name }}</option>
            </select>
          </div>
        </div>

        <!-- Step 2: Storage (configured VMM Storages only) -->
        <div v-if="step === 2" class="space-y-3">
          <div class="text-[11px]" style="color: var(--puq-text-muted);">
            Choose a configured VMM Storage pool for this virtual machine's configuration and default disk location.
          </div>

          <div v-if="imageDatastores.length === 0" class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-amber-400">
            No VMM Storage pools with image support are available. Add a storage in the Storage tab first.
          </div>

          <div v-else class="border border-[var(--puq-border)] rounded-lg overflow-hidden">
            <table class="w-full text-xs">
              <thead class="puq-table-head">
                <tr>
                  <th class="text-left px-3 py-2">Storage</th>
                  <th class="text-left px-3 py-2">Type</th>
                  <th class="text-left px-3 py-2">Status</th>
                  <th class="text-left px-3 py-2 w-48">Capacity</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="ds in imageDatastores"
                  :key="ds.id"
                  class="puq-table-row cursor-pointer"
                  :style="storageID === ds.id ? { backgroundColor: 'var(--puq-bg-selected)' } : undefined"
                  @click="storageID = ds.id"
                >
                  <td class="px-3 py-2 font-medium">{{ ds.name }}</td>
                  <td class="px-3 py-2 uppercase text-[10px]">{{ formatNFSTypeLabel(ds) }}</td>
                  <td class="px-3 py-2" :class="ds.status === 'healthy' ? 'text-emerald-500' : 'text-amber-500'">{{ ds.status }}</td>
                  <td class="px-3 py-2">
                    <PuqOccupancyBar
                      :used-bytes="ds.used_bytes"
                      :total-bytes="ds.total_bytes"
                      :free-bytes="ds.free_bytes"
                      compact
                      :show-footer="false"
                    />
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- Step 3: General -->
        <div v-if="step === 3" class="space-y-3">
          <div class="grid grid-cols-[150px_1fr] items-center gap-3">
            <label class="font-medium">Name:</label>
            <div class="space-y-1">
              <input v-model="vmName" type="text" class="w-full rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2.5 py-1.5" />
              <div v-if="vmNameError" class="text-[10px] text-rose-400">{{ vmNameError }}</div>
              <div v-else-if="resolvedVMName !== vmName.trim() && vmName.trim()" class="text-[10px] text-amber-400">
                Name "{{ vmName.trim() }}" already exists; will be created as "{{ resolvedVMName }}".
              </div>
            </div>

            <label class="font-medium">CPU(s):</label>
            <div class="flex items-center gap-2">
              <select v-model.number="cores" class="w-28 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
                <option v-for="n in [1, 2, 4, 6, 8, 12, 16]" :key="n" :value="n">{{ n }}</option>
              </select>
              <button type="button" class="p-1.5 rounded border border-[var(--puq-border)] hover:bg-[var(--puq-bg-muted)]" title="CPU Advanced Options" @click="showCPUAdv = true">
                <Settings class="w-3.5 h-3.5" />
              </button>
            </div>

            <label class="font-medium">Memory:</label>
            <div class="flex items-center gap-2">
              <input v-model.number="memoryVal" type="number" min="1" class="w-28 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5" />
              <select v-model="memoryUnit" class="w-20 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
                <option value="GB">GB</option>
                <option value="MB">MB</option>
              </select>
            </div>

            <label class="font-medium">Video Card:</label>
            <select v-model="videoCard" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="vmvga">vmvga (VMware compatible)</option>
              <option value="std">std (Standard VGA)</option>
              <option value="virtio-gpu">virtio-gpu</option>
              <option value="qxl">qxl (SPICE)</option>
              <option value="cirrus">cirrus</option>
            </select>

            <label class="font-medium">Machine type:</label>
            <select v-model="machineType" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="i440fx">PC (i440fx)</option>
              <option value="q35">Q35 (PCIe)</option>
            </select>

            <label class="font-medium">VM Priority:</label>
            <select v-model="cpuWeight" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="low">Low</option>
              <option value="below_normal">Below normal</option>
              <option value="normal">Normal</option>
              <option value="above_normal">Above normal</option>
              <option value="high">High</option>
            </select>

            <label class="font-medium self-start pt-1">Description:</label>
            <textarea v-model="description" rows="2" placeholder="(optional)" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2.5 py-1.5" />
          </div>
        </div>

        <!-- Step 4: Virtual Disks (strictly within configured VMM Storages) -->
        <div v-if="step === 4" class="space-y-3">
          <div v-for="(d, idx) in disks" :key="d.id" class="p-3 rounded-lg border border-[var(--puq-border)] space-y-2">
            <div class="flex flex-wrap items-center gap-2">
              <span class="w-24 font-medium shrink-0">Virtual Disk {{ idx + 1 }}:</span>
              <select
                v-model="d.storageId"
                class="min-w-[160px] flex-1 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1"
                title="Target VM Storage"
                @change="d.storageOverridden = true"
              >
                <option v-for="ds in imageDatastores" :key="ds.id" :value="ds.id">
                  {{ ds.name }} ({{ (ds.free_bytes / (1024 ** 3)).toFixed(1) }} GiB free)
                </option>
              </select>
              <input v-model.number="d.sizeVal" type="number" min="1" class="w-16 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1" />
              <select v-model="d.unit" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1">
                <option value="GB">GB</option>
                <option value="TB">TB</option>
              </select>
              <select v-model="d.format" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1">
                <option value="qcow2">qcow2</option>
                <option value="raw">raw</option>
              </select>

              <button type="button" class="p-1 rounded border border-[var(--puq-border)] hover:bg-[var(--puq-bg-muted)]" title="Disk Advanced Options" @click="editingDiskIdx = idx">
                <Settings class="w-3.5 h-3.5" />
              </button>
              <button type="button" class="p-1 rounded border border-[var(--puq-border)] disabled:opacity-40" :disabled="disks.length <= 1" @click="disks.splice(idx, 1)">
                <Minus class="w-3.5 h-3.5" />
              </button>
              <button v-if="idx === disks.length - 1" type="button" class="p-1 rounded border border-[var(--puq-border)]" @click="addDiskRow">
                <Plus class="w-3.5 h-3.5" />
              </button>
            </div>
          </div>
        </div>

        <!-- Step 5: Network -->
        <div v-if="step === 5" class="space-y-3">
          <div v-for="(n, idx) in nics" :key="n.id" class="flex items-center gap-2">
            <span class="w-24 font-medium">Network {{ idx + 1 }}:</span>
            <select v-model="n.bridge" class="flex-1 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="">Not Connected</option>
              <option v-for="br in bridges" :key="br.name" :value="br.name">{{ br.display_name }} ({{ br.name }})</option>
            </select>
            <input v-model.number="n.vlanTag" type="number" min="0" max="4094" placeholder="VLAN" class="w-20 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5" title="Optional 802.1Q VLAN Tag (1-4094)" />
            <button type="button" class="p-1.5 rounded border border-[var(--puq-border)] hover:bg-[var(--puq-bg-muted)]" title="Network Advanced Options" @click="editingNICIdx = idx">
              <Settings class="w-3.5 h-3.5" />
            </button>
            <button type="button" class="p-1.5 rounded border border-[var(--puq-border)] disabled:opacity-40" :disabled="nics.length <= 1" @click="nics.splice(idx, 1)">
              <Minus class="w-3.5 h-3.5" />
            </button>
            <button v-if="idx === nics.length - 1" type="button" class="p-1.5 rounded border border-[var(--puq-border)]" @click="addNICRow">
              <Plus class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>

        <!-- Step 6: Other Settings -->
        <div v-if="step === 6" class="grid grid-cols-[170px_1fr] items-center gap-2.5">
          <label class="font-medium">ISO file for bootup:</label>
          <div class="flex items-center gap-2">
            <select v-model="bootISO" class="flex-1 min-w-0 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="">Unmounted</option>
              <option v-if="bootISO && !isoImages.some((i) => i.id === bootISO)" :value="bootISO">
                {{ bootISO }}
              </option>
              <option v-for="img in isoImages" :key="img.id" :value="img.id">
                {{ img.name }} ({{ img.storage_name || img.storage_id }})
              </option>
            </select>
            <button type="button" class="px-3 py-1.5 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-muted)] shrink-0 inline-flex items-center gap-1" @click="openPicker('bootISO')">
              <FolderOpen class="w-3.5 h-3.5" /> Import from NAS...
            </button>
          </div>

          <label class="font-medium">Additional ISO file:</label>
          <div class="flex items-center gap-2">
            <select v-model="extraISO" class="flex-1 min-w-0 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="">Unmounted</option>
              <option v-if="extraISO && !isoImages.some((i) => i.id === extraISO)" :value="extraISO">
                {{ extraISO }}
              </option>
              <option v-for="img in isoImages" :key="img.id" :value="img.id">
                {{ img.name }} ({{ img.storage_name || img.storage_id }})
              </option>
            </select>
            <button type="button" class="px-3 py-1.5 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-muted)] shrink-0 inline-flex items-center gap-1" @click="openPicker('extraISO')">
              <FolderOpen class="w-3.5 h-3.5" /> Import from NAS...
            </button>
          </div>

          <label class="font-medium">Autostart:</label>
          <select v-model="autostart" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
            <option value="no">No</option>
            <option value="yes">Yes</option>
            <option value="last_state">Last state</option>
          </select>

          <label class="font-medium">Firmware:</label>
          <select v-model="firmware" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
            <option value="seabios">Legacy BIOS (Recommended)</option>
            <option value="ovmf">UEFI (OVMF)</option>
          </select>

          <label class="font-medium">TPM 2.0 State:</label>
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="enableTPM" type="checkbox" />
            <span>Enable virtual TPM 2.0 (swtpm, required for Windows 11)</span>
          </label>

          <label class="font-medium">Keyboard Layout:</label>
          <select v-model="keymap" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
            <option>Default (en-us)</option>
            <option>en-gb</option>
            <option>de</option>
            <option>fr</option>
            <option>es</option>
            <option>ru</option>
            <option>pl</option>
          </select>

          <label class="font-medium">Serial port:</label>
          <select v-model="serialEnabled" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
            <option :value="true">Enable</option>
            <option :value="false">Disable</option>
          </select>

          <label class="font-medium">Virtual USB Controller:</label>
          <select v-model="usbController" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
            <option value="disabled">Disabled</option>
            <option value="usb2">USB 2.0</option>
            <option value="usb3">USB 3.0 (xHCI)</option>
          </select>
        </div>

        <!-- Step 7: Permissions -->
        <div v-if="step === 7" class="space-y-3">
          <div class="flex items-center justify-between gap-3">
            <select v-model="permFilter" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2 py-1.5">
              <option value="users">Local users</option>
              <option value="groups">Local groups</option>
            </select>
            <input v-model="permSearch" type="text" placeholder="Search" class="rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-2.5 py-1.5 w-48" />
          </div>
          <div class="border border-[var(--puq-border)] rounded-lg overflow-hidden max-h-56 overflow-y-auto">
            <table class="w-full text-xs">
              <thead class="bg-[var(--puq-bg-muted)] text-[var(--puq-text-muted)]">
                <tr>
                  <th class="text-left px-3 py-2">Name</th>
                  <th class="text-center px-3 py-2 w-24">Allow</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="name in filteredPermRows" :key="name" class="border-t border-[var(--puq-border)]">
                  <td class="px-3 py-2">{{ name }}</td>
                  <td class="px-3 py-2 text-center">
                    <input
                      type="checkbox"
                      :checked="(permFilter === 'users' ? allowedUsers : allowedGroups).includes(name)"
                      @change="togglePerm(name)"
                    />
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- Step 8: Summary -->
        <div v-if="step === 8" class="space-y-3">
          <div class="border border-[var(--puq-border)] rounded-lg overflow-hidden">
            <table class="w-full text-xs">
              <tbody>
                <tr class="border-b border-[var(--puq-border)]"><td class="px-3 py-1.5 font-medium w-48">Name</td><td class="px-3 py-1.5">{{ resolvedVMName }}</td></tr>
                <tr class="border-b border-[var(--puq-border)]"><td class="px-3 py-1.5 font-medium">CPU(s) / Memory</td><td class="px-3 py-1.5">{{ cores }} vCPU / {{ memoryVal }} {{ memoryUnit }}</td></tr>
                <tr class="border-b border-[var(--puq-border)]"><td class="px-3 py-1.5 font-medium">Machine / Firmware</td><td class="px-3 py-1.5">{{ machineType.toUpperCase() }} / {{ firmware === 'ovmf' ? 'UEFI (OVMF)' : 'Legacy BIOS' }}</td></tr>
                <tr class="border-b border-[var(--puq-border)]"><td class="px-3 py-1.5 font-medium">Disks</td><td class="px-3 py-1.5">{{ disks.map((d) => `${d.sizeVal} ${d.unit} on ${imageDatastores.find((s) => s.id === (d.storageId || storageID))?.name || d.storageId || storageID} (${d.format}, ${d.controller})`).join(', ') }}</td></tr>
                <tr><td class="px-3 py-1.5 font-medium">Network</td><td class="px-3 py-1.5">{{ nics.map((n) => `${n.bridge || 'Disconnected'} (${n.model}${n.vlanTag ? `, VLAN ${n.vlanTag}` : ''})`).join(', ') }}</td></tr>
              </tbody>
            </table>
          </div>
          <label class="flex items-center gap-2 cursor-pointer font-medium">
            <input v-model="startAfter" type="checkbox" />
            <span>Power on the virtual machine after creation</span>
          </label>
        </div>
      </div>

      <!-- Footer -->
      <div class="flex items-center justify-end gap-2 px-5 py-3 border-t border-[var(--puq-border)] bg-[var(--puq-bg-muted)] text-xs">
        <button v-if="step > 1" type="button" class="px-4 py-1.5 rounded-full border border-[var(--puq-border)] bg-[var(--puq-bg-window)]" @click="step--">Back</button>
        <button v-if="step < 8" type="button" :disabled="busy || (step === 3 && Boolean(vmNameError))" class="inline-flex items-center gap-1.5 px-5 py-1.5 rounded-full bg-blue-600 text-white font-medium disabled:opacity-50" @click="handleNextStep">
          <PuqLoader v-if="busy" variant="spinner" size="xs" />
          <span>Next</span>
        </button>
        <button v-else type="button" class="inline-flex items-center gap-1.5 px-5 py-1.5 rounded-full bg-blue-600 text-white font-medium disabled:opacity-50" :disabled="busy || Boolean(vmNameError)" @click="submitCreate">
          <PuqLoader v-if="busy" variant="spinner" size="xs" />
          <span>{{ busy ? 'Creating...' : 'Done' }}</span>
        </button>
      </div>
      </div>
    </div>

    <!-- CPU Advanced Sub-Modal -->
    <div v-if="showCPUAdv" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-md rounded-xl border border-[var(--puq-border)] bg-[var(--puq-bg-window)] p-4 text-xs space-y-3 shadow-2xl">
        <div class="flex items-center justify-between border-b border-[var(--puq-border)] pb-2">
          <span class="font-semibold text-sm">CPU Advanced Options</span>
          <button type="button" @click="showCPUAdv = false"><X class="w-4 h-4" /></button>
        </div>
        <label class="flex items-start gap-2 cursor-pointer">
          <input v-model="cpuCompat" type="checkbox" class="mt-0.5" />
          <div>
            <div class="font-medium">Enable CPU compatibility mode (x86-64-v2-AES)</div>
            <div class="text-[var(--puq-text-muted)]">Required for live migration between hosts with different CPU generations.</div>
          </div>
        </label>
        <label class="flex items-start gap-2 cursor-pointer">
          <input v-model="cpuHyperV" type="checkbox" class="mt-0.5" />
          <div>
            <div class="font-medium">Enable Hyper-V Enlightenments</div>
            <div class="text-[var(--puq-text-muted)]">Optimizes performance of Windows guest virtual machines.</div>
          </div>
        </label>
        <div class="flex items-center justify-between">
          <span>Reserved CPU Threads:</span>
          <input v-model.number="reservedThreads" type="number" min="0" :max="cores" class="w-20 rounded border border-[var(--puq-border)] px-2 py-1" />
        </div>
        <div class="flex justify-end pt-2">
          <button type="button" class="px-4 py-1.5 rounded-full bg-blue-600 text-white" @click="showCPUAdv = false">OK</button>
        </div>
      </div>
    </div>

    <!-- Disk Advanced Sub-Modal -->
    <div v-if="editingDiskIdx !== null && disks[editingDiskIdx]" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-md rounded-xl border border-[var(--puq-border)] bg-[var(--puq-bg-window)] p-4 text-xs space-y-3 shadow-2xl">
        <div class="flex items-center justify-between border-b border-[var(--puq-border)] pb-2">
          <span class="font-semibold text-sm">Disk Advanced Options</span>
          <button type="button" @click="editingDiskIdx = null"><X class="w-4 h-4" /></button>
        </div>
        <div class="space-y-1.5">
          <div class="font-medium text-blue-500">Virtual Disk Controller</div>
          <label v-for="c in ['virtio-scsi-single', 'virtio-scsi', 'virtio-blk', 'sata', 'ide']" :key="c" class="flex items-center gap-2">
            <input v-model="disks[editingDiskIdx].controller" type="radio" :value="c" />
            <span>{{ c }}</span>
          </label>
        </div>
        <label class="flex items-center gap-2">
          <input v-model="disks[editingDiskIdx].discard" type="checkbox" />
          <span>Space Reclamation (Discard / TRIM)</span>
        </label>
        <label class="flex items-center gap-2">
          <input v-model="disks[editingDiskIdx].iothread" type="checkbox" />
          <span>IO Thread</span>
        </label>
        <label class="flex items-center gap-2">
          <input v-model="disks[editingDiskIdx].iopsRange" type="checkbox" />
          <span>IOPS Range Limit</span>
        </label>
        <div v-if="disks[editingDiskIdx].iopsRange" class="grid grid-cols-2 gap-2">
          <input v-model.number="disks[editingDiskIdx].minIops" type="number" placeholder="Min IOPS" class="rounded border border-[var(--puq-border)] px-2 py-1" />
          <input v-model.number="disks[editingDiskIdx].maxIops" type="number" placeholder="Max IOPS" class="rounded border border-[var(--puq-border)] px-2 py-1" />
        </div>
        <div class="flex justify-end pt-2">
          <button type="button" class="px-4 py-1.5 rounded-full bg-blue-600 text-white" @click="editingDiskIdx = null">OK</button>
        </div>
      </div>
    </div>

    <!-- Network Advanced Sub-Modal -->
    <div v-if="editingNICIdx !== null && nics[editingNICIdx]" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-md rounded-xl border border-[var(--puq-border)] bg-[var(--puq-bg-window)] p-4 text-xs space-y-3 shadow-2xl">
        <div class="flex items-center justify-between border-b border-[var(--puq-border)] pb-2">
          <span class="font-semibold text-sm">Network Advanced Options</span>
          <button type="button" @click="editingNICIdx = null"><X class="w-4 h-4" /></button>
        </div>
        <div class="flex items-center gap-2">
          <span class="w-24">MAC address:</span>
          <input v-model="nics[editingNICIdx].mac" type="text" class="flex-1 rounded border border-[var(--puq-border)] px-2 py-1 font-mono" />
          <button type="button" class="px-2.5 py-1 rounded border border-[var(--puq-border)]" @click="nics[editingNICIdx].mac = randomMAC()">Re-generate</button>
        </div>
        <div class="flex items-center gap-2">
          <span class="w-24">Model:</span>
          <select v-model="nics[editingNICIdx].model" class="flex-1 rounded border border-[var(--puq-border)] px-2 py-1">
            <option value="virtio">virtio (paravirtualized)</option>
            <option value="e1000">Intel E1000</option>
            <option value="e1000e">Intel E1000E</option>
            <option value="rtl8139">Realtek RTL8139</option>
            <option value="vmxnet3">VMware vmxnet3</option>
          </select>
        </div>
        <label class="flex items-center gap-2">
          <input v-model="nics[editingNICIdx].firewall" type="checkbox" />
          <span>Enable VM Firewall on this interface</span>
        </label>
        <label class="flex items-center gap-2">
          <input v-model="nics[editingNICIdx].disconnected" type="checkbox" />
          <span>Disconnect link</span>
        </label>
        <div class="grid grid-cols-3 gap-2 pt-1">
          <div>
            <label class="block mb-1 font-medium">Rate limit (MB/s)</label>
            <input v-model.number="nics[editingNICIdx].rateLimitMBps" type="number" min="0" step="0.1" placeholder="unlimited" class="w-full rounded border border-[var(--puq-border)] px-2 py-1" />
          </div>
          <div>
            <label class="block mb-1 font-medium">MTU</label>
            <input v-model.number="nics[editingNICIdx].mtu" type="number" min="0" max="65520" placeholder="Same as bridge" class="w-full rounded border border-[var(--puq-border)] px-2 py-1" />
          </div>
          <div>
            <label class="block mb-1 font-medium">Multiqueue</label>
            <input v-model.number="nics[editingNICIdx].multiqueues" type="number" min="0" max="64" placeholder="disabled" class="w-full rounded border border-[var(--puq-border)] px-2 py-1" />
          </div>
        </div>
        <div class="flex justify-end pt-2">
          <button type="button" class="px-4 py-1.5 rounded-full bg-blue-600 text-white" @click="editingNICIdx = null">OK</button>
        </div>
      </div>
    </div>

    <NasFilePickerModal
      :open="pickerOpen"
      :pick-dirs="false"
      :extensions="['.iso', '.img']"
      @close="pickerOpen = false"
      @select="onPickedFile"
    />
  </div>
</template>
