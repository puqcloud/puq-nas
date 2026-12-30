<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { Plus, Trash2, Cpu, HardDrive, FolderOpen, Network, Shield, Eye, EyeOff, Activity } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import VolumePickerModal from './VolumePickerModal.vue'
import QuotaVolumeModal from './QuotaVolumeModal.vue'

export interface VisualPort {
  host_ip?: string
  host_port: string
  container_port: string
  protocol?: string
}

export interface VisualMount {
  mount_id?: string
  volume_uuid?: string
  storage_id?: string
  source: string
  target: string
  read_only?: boolean
  type?: string
  backup?: boolean
}

export interface VisualService {
  name: string
  image: string
  container_name?: string
  restart?: string
  network_mode?: string
  mount_timezone?: boolean
  ports?: VisualPort[]
  volumes?: VisualMount[]
  environment?: Record<string, string>
  labels?: Record<string, string>
  networks?: string[]
  depends_on?: Array<{ service: string; condition?: string }>
  command?: string
  entrypoint?: string
  healthcheck?: { disable?: boolean; test?: string; interval?: string; timeout?: string; retries?: number; start_period?: string; start_interval?: string }
  gpu_ids?: string[]
  devices?: string[]
  group_add?: string[]
  cpu_limit?: number
  cpu_shares?: number
  mem_limit?: string
  cpuset?: string
  mem_reservation?: string
  memswap_limit?: string
  shm_size?: string
  pids_limit?: number
  oom_kill_disable?: boolean
  oom_score_adj?: number
  cap_add?: string[]
  cap_drop?: string[]
  privileged?: boolean
  read_only?: boolean
  user?: string
  log_driver?: string
  log_max_size?: string
  log_max_file?: string
}

export interface VisualModel {
  name?: string
  services: VisualService[]
  networks?: Record<string, { external?: boolean; internal?: boolean; driver?: string; name?: string }>
}

interface HostDevice {
  id: string
  category: string
  name: string
  host_path: string
  container_path: string
  vendor?: string
  details?: string
  cdi_target?: string
  in_use_by?: string[]
}

interface DockerNetworkItem {
  id: string
  name: string
  driver: string
  internal: boolean
  subnet?: string
  system?: boolean
}

const props = defineProps<{
  modelValue: VisualModel
  projectName?: string
  projectPath?: string
}>()

const emit = defineEmits<{
  'update:modelValue': [val: VisualModel]
}>()

const selectedIdx = ref(0)
const showAdvanced = ref(false)
const showVolumePicker = ref(false)
const volumeBrowseIdx = ref<number | null>(null)
const volumePickerMode = ref<'mount' | 'directory'>('mount')
const showQuotaModal = ref(false)
const hostDevices = ref<HostDevice[]>([])
const devicesLoading = ref(false)
const dockerNetworks = ref<DockerNetworkItem[]>([])
const selectedExternalNet = ref('')
const revealSecrets = ref(false)
const newEnvKey = ref('')
const newEnvVal = ref('')
const newNetName = ref('')
const newNetExternal = ref(false)
const newNetInternal = ref(false)
const customDevHost = ref('')
const customDevCont = ref('')
const customDevError = ref('')

const model = computed({
  get: () => props.modelValue,
  set: (v) => emit('update:modelValue', v),
})

const svc = computed<VisualService | undefined>(() => model.value.services[selectedIdx.value])

function sanitizeServicePart(raw: string): string {
  return (raw || '')
    .toLowerCase()
    .trim()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[-_.]+|[-_.]+$/g, '')
    .slice(0, 63)
}

const projectPrefix = computed(() => {
  const p = sanitizeServicePart(props.projectName || '')
  return p ? `${p}_` : ''
})

const svcSuffix = computed({
  get: () => {
    const full = svc.value?.name || ''
    if (projectPrefix.value && full.startsWith(projectPrefix.value)) {
      return full.slice(projectPrefix.value.length)
    }
    return full
  },
  set: (val: string) => {
    if (!svc.value) return
    const suffix = sanitizeServicePart(val)
    svc.value.name = projectPrefix.value + suffix
  },
})

const fullServiceName = computed(() => {
  const suffix = svcSuffix.value
  if (!suffix) return projectPrefix.value ? `${projectPrefix.value}service` : ''
  return `${projectPrefix.value}${suffix}`
})

function isServiceHealthcheck(s: VisualService): boolean {
  const hc = s.healthcheck
  if (!hc) return false
  return Boolean(hc.disable || hc.test?.trim() || hc.interval || hc.timeout || hc.retries || hc.start_period || hc.start_interval)
}

const healthcheckConfigured = computed(() => (svc.value ? isServiceHealthcheck(svc.value) : false))

function toggleHealthcheck(enabled: boolean) {
  if (!svc.value) return
  if (enabled) {
    svc.value.healthcheck = {
      test: svc.value.healthcheck?.test || '',
      interval: svc.value.healthcheck?.interval || '30s',
      timeout: svc.value.healthcheck?.timeout || '10s',
      retries: svc.value.healthcheck?.retries || 3,
      start_period: svc.value.healthcheck?.start_period || '',
      start_interval: svc.value.healthcheck?.start_interval || '',
      disable: false,
    }
  } else {
    delete svc.value.healthcheck
  }
}

watch(
  () => props.projectName,
  (newName, oldName) => {
    const oldPart = sanitizeServicePart(oldName || '')
    const newPart = sanitizeServicePart(newName || '')
    const oldPrefix = oldPart ? `${oldPart}_` : ''
    const newPrefix = newPart ? `${newPart}_` : ''
    if (oldPrefix === newPrefix) return
    for (const s of model.value.services || []) {
      let suffix = (s.name || '').trim()
      if (oldPrefix && suffix.startsWith(oldPrefix)) suffix = suffix.slice(oldPrefix.length)
      if (newPrefix && suffix.startsWith(newPrefix)) suffix = suffix.slice(newPrefix.length)
      suffix = sanitizeServicePart(suffix)
      if (suffix) s.name = newPrefix + suffix
    }
  },
)

function addService() {
  let idx = model.value.services.length + 1
  const existing = new Set((model.value.services || []).map((s) => s.name))
  while (existing.has(`${projectPrefix.value}service-${idx}`)) idx++
  model.value.services.push({
    name: `${projectPrefix.value}service-${idx}`,
    image: 'nginx:alpine',
    restart: 'unless-stopped',
    ports: [],
    volumes: [],
    environment: {},
    labels: {},
    networks: [],
    gpu_ids: [],
    devices: [],
  })
  selectedIdx.value = model.value.services.length - 1
}

function removeService(i: number) {
  if (model.value.services.length <= 1) return
  model.value.services.splice(i, 1)
  selectedIdx.value = Math.max(0, selectedIdx.value - 1)
}

function addPort() {
  if (!svc.value) return
  svc.value.ports = svc.value.ports || []
  svc.value.ports.push({ host_port: '8080', container_port: '80', protocol: 'tcp' })
}

function openAddVolumePicker() {
  volumeBrowseIdx.value = null
  volumePickerMode.value = 'mount'
  showVolumePicker.value = true
}

function openRowDirectoryPicker(idx: number) {
  volumeBrowseIdx.value = idx
  volumePickerMode.value = 'directory'
  showVolumePicker.value = true
}

function addEmptyVolumeRow() {
  if (!svc.value) return
  svc.value.volumes = svc.value.volumes || []
  svc.value.volumes.push({ source: '', target: '/data', read_only: false, type: 'bind' })
}

function hasVolumeTarget(target: string): boolean {
  return Boolean(svc.value?.volumes?.some((v) => v.target === target))
}

const hasHostTimezone = computed(() =>
  Boolean(svc.value?.mount_timezone) || hasVolumeTarget('/etc/localtime') || hasVolumeTarget('/usr/share/zoneinfo'),
)

function defaultMountBackup(source: string, target: string): boolean {
  const s = (source || '').trim()
  const t = (target || '').trim()
  for (const sysPath of ['/etc/localtime', '/usr/share/zoneinfo', '/var/run/docker.sock', '/run/docker.sock']) {
    if (s === sysPath || s.startsWith(sysPath + '/') || t === sysPath) return false
  }
  return true
}

function toggleHostTimezone(checked: boolean) {
  if (!svc.value) return
  svc.value.volumes = svc.value.volumes || []
  svc.value.mount_timezone = checked
  if (checked) {
    if (!hasVolumeTarget('/etc/localtime')) {
      svc.value.volumes.push({ source: '/etc/localtime', target: '/etc/localtime', read_only: true, type: 'bind', backup: false })
    }
    if (!hasVolumeTarget('/usr/share/zoneinfo')) {
      svc.value.volumes.push({ source: '/usr/share/zoneinfo', target: '/usr/share/zoneinfo', read_only: true, type: 'bind', backup: false })
    }
  } else {
    svc.value.volumes = svc.value.volumes.filter((v) => v.target !== '/etc/localtime' && v.target !== '/usr/share/zoneinfo')
  }
}

function togglePresetMount(source: string, target: string, checked: boolean) {
  if (!svc.value) return
  svc.value.volumes = svc.value.volumes || []
  if (checked) {
    if (!hasVolumeTarget(target)) {
      svc.value.volumes.push({ source, target, read_only: true, type: 'bind', backup: defaultMountBackup(source, target) })
    }
  } else {
    svc.value.volumes = svc.value.volumes.filter((v) => v.target !== target)
  }
}

function onVolumePicked(p: { hostPath: string; containerPath: string; readOnly: boolean; type: 'bind' }) {
  if (!svc.value) return
  svc.value.volumes = svc.value.volumes || []
  if (volumeBrowseIdx.value !== null && svc.value.volumes[volumeBrowseIdx.value]) {
    svc.value.volumes[volumeBrowseIdx.value].source = p.hostPath
  } else {
    svc.value.volumes.push({
      source: p.hostPath,
      target: p.containerPath,
      read_only: p.readOnly,
      type: 'bind',
    })
  }
  volumeBrowseIdx.value = null
  showVolumePicker.value = false
}

function onQuotaCreated(created?: { mount_point: string; name: string }) {
  showQuotaModal.value = false
  showVolumePicker.value = false
  if (created && svc.value) {
    svc.value.volumes = svc.value.volumes || []
    svc.value.volumes.push({
      source: created.mount_point,
      target: '/data/' + created.name,
      read_only: false,
      type: 'quota',
    })
  }
}

function addEnv() {
  if (!svc.value || !newEnvKey.value.trim()) return
  svc.value.environment = svc.value.environment || {}
  svc.value.environment[newEnvKey.value.trim()] = newEnvVal.value
  newEnvKey.value = ''
  newEnvVal.value = ''
}

function removeEnv(k: string) {
  if (!svc.value?.environment) return
  delete svc.value.environment[k]
}

function toggleGPU(cdi: string) {
  if (!svc.value) return
  svc.value.gpu_ids = svc.value.gpu_ids || []
  const idx = svc.value.gpu_ids.indexOf(cdi)
  if (idx >= 0) svc.value.gpu_ids.splice(idx, 1)
  else svc.value.gpu_ids.push(cdi)
}

function toggleDevice(dev: HostDevice) {
  if (!svc.value) return
  if (dev.cdi_target) {
    toggleGPU(dev.cdi_target)
    return
  }
  const spec = `${dev.host_path}:${dev.container_path}:rwm`
  svc.value.devices = svc.value.devices || []
  const idx = svc.value.devices.indexOf(spec)
  if (idx >= 0) svc.value.devices.splice(idx, 1)
  else svc.value.devices.push(spec)
}

function isDeviceSelected(dev: HostDevice): boolean {
  if (!svc.value) return false
  if (dev.cdi_target) return (svc.value.gpu_ids || []).includes(dev.cdi_target)
  const spec = `${dev.host_path}:${dev.container_path}:rwm`
  return (svc.value.devices || []).includes(spec)
}

function addCustomDevice() {
  if (!svc.value) return
  const hp = customDevHost.value.trim()
  if (!hp) return
  if (!hp.startsWith('/dev/')) {
    customDevError.value = 'Host device path must start with /dev/ (for example /dev/ttyUSB0).'
    return
  }
  customDevError.value = ''
  const cp = customDevCont.value.trim() || hp
  svc.value.devices = svc.value.devices || []
  svc.value.devices.push(`${hp}:${cp}:rwm`)
  customDevHost.value = ''
  customDevCont.value = ''
}

function attachExistingNetwork(netName?: string) {
  const n = (netName || selectedExternalNet.value).trim()
  if (!n || !svc.value) return
  svc.value.network_mode = ''
  model.value.networks = model.value.networks || {}
  model.value.networks[n] = { external: true }
  svc.value.networks = svc.value.networks || []
  if (!svc.value.networks.includes(n)) svc.value.networks.push(n)
  if (!netName) selectedExternalNet.value = ''
}

function addProjectNetwork() {
  const n = newNetName.value.trim()
  if (!n || !svc.value) return
  svc.value.network_mode = ''
  model.value.networks = model.value.networks || {}
  model.value.networks[n] = {
    external: newNetExternal.value,
    internal: !newNetExternal.value && newNetInternal.value,
    driver: newNetExternal.value ? undefined : 'bridge',
  }
  svc.value.networks = svc.value.networks || []
  if (!svc.value.networks.includes(n)) svc.value.networks.push(n)
  newNetName.value = ''
}

function toggleServiceNetwork(name: string) {
  if (!svc.value) return
  svc.value.network_mode = ''
  svc.value.networks = svc.value.networks || []
  const idx = svc.value.networks.indexOf(name)
  if (idx >= 0) {
    svc.value.networks.splice(idx, 1)
  } else {
    attachExistingNetwork(name)
  }
}

function isSecretKey(k: string): boolean {
  return /pass|secret|token|key|pwd/i.test(k)
}

onMounted(async () => {
  devicesLoading.value = true
  try {
    const [devRes, netRes] = await Promise.all([
      fetch('/api/v1/docker/devices', { credentials: 'include' }),
      fetch('/api/v1/docker/networks', { credentials: 'include' }),
    ])
    if (devRes.ok) {
      const data = await devRes.json()
      hostDevices.value = data.devices || []
    }
    if (netRes.ok) {
      const data = await netRes.json()
      dockerNetworks.value = (data.networks || []).filter((n: DockerNetworkItem) => n.name !== 'host' && n.name !== 'none')
    }
  } catch {
    // ignore
  } finally {
    devicesLoading.value = false
  }
})
</script>

<template>
  <div class="rounded-2xl border p-4 space-y-4 text-xs" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border-strong); color: var(--puq-text);">
    <!-- Service Selector Bar -->
    <div class="flex flex-wrap items-center gap-2 pb-3 border-b" style="border-color: var(--puq-border-strong);">
      <button
        v-for="(s, idx) in model.services"
        :key="idx"
        type="button"
        class="flex items-center gap-1.5 px-3 py-1.5 rounded-lg border transition cursor-pointer"
        :class="selectedIdx === idx ? 'bg-sky-500/20 border-sky-500 text-sky-500 font-semibold shadow-sm' : 'hover:bg-sky-500/10'"
        :style="selectedIdx === idx ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-card)', color: 'var(--puq-text)' }"
        @click="selectedIdx = idx"
      >
        <span>{{ s.name || `${projectPrefix}service-${idx + 1}` }}</span>
        <Activity v-if="isServiceHealthcheck(s)" class="w-3 h-3 text-emerald-500 shrink-0" title="Healthcheck configured" />
        <Trash2 v-if="model.services.length > 1" class="w-3 h-3 opacity-60 hover:text-rose-500" @click.stop="removeService(idx)" />
      </button>
      <button type="button" class="flex items-center gap-1 px-2.5 py-1.5 rounded-lg border border-dashed hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); color: var(--puq-text-muted);" @click="addService">
        <Plus class="w-3.5 h-3.5" />
        <span>Add Service</span>
      </button>
    </div>

    <div v-if="svc" class="space-y-4">
      <!-- General -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2 border-b flex items-center justify-between" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold">General Service Settings</span>
        </div>
        <div class="p-3.5 grid grid-cols-1 md:grid-cols-4 gap-3">
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Service Name</label>
            <div class="flex items-stretch rounded-lg border overflow-hidden focus-within:border-sky-500 focus-within:ring-2 focus-within:ring-sky-500/20" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);">
              <span v-if="projectPrefix" class="px-2 py-1.5 font-mono text-[11px] select-none border-r flex items-center" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text-muted);">{{ projectPrefix }}</span>
              <input v-model="svcSuffix" type="text" placeholder="web" class="flex-1 min-w-0 px-2.5 py-1.5 font-mono focus:outline-none" style="background-color: transparent; color: var(--puq-text);" />
            </div>
            <div class="mt-1 text-[10px] font-mono" style="color: var(--puq-text-subtle);">Full service key: {{ fullServiceName || '—' }}</div>
          </div>
          <div class="md:col-span-2">
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Image</label>
            <input v-model="svc.image" type="text" placeholder="nginx:alpine" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
          </div>
          <div>
            <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Restart Policy</label>
            <select v-model="svc.restart" class="w-full rounded-lg border px-2.5 py-1.5 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
              <option value="unless-stopped">unless-stopped</option>
              <option value="always">always</option>
              <option value="on-failure">on-failure</option>
              <option value="no">no</option>
            </select>
          </div>
        </div>
      </div>

      <!-- Ports -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex items-center justify-between" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold">Port Mappings (Host NAS → Container)</span>
          <button type="button" class="flex items-center gap-1 text-sky-500 hover:underline font-medium cursor-pointer" @click="addPort">
            <Plus class="w-3.5 h-3.5" /> Add Port
          </button>
        </div>
        <div class="p-3.5 space-y-2">
          <div v-if="!svc.ports?.length" class="text-[11px]" style="color: var(--puq-text-subtle);">No port mappings configured.</div>
          <div v-if="svc.ports?.length" class="grid grid-cols-12 gap-2 text-[10px] uppercase tracking-wider px-0.5 font-semibold" style="color: var(--puq-text-muted);">
            <div class="col-span-4">Host Port (NAS)</div>
            <div class="col-span-1 text-center">→</div>
            <div class="col-span-4">Container Port</div>
            <div class="col-span-2">Protocol</div>
            <div class="col-span-1" />
          </div>
          <div v-for="(p, pi) in svc.ports" :key="pi" class="grid grid-cols-12 gap-2 items-center">
            <input v-model="p.host_port" type="text" placeholder="e.g. 8080" class="col-span-4 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <div class="col-span-1 text-center font-bold" style="color: var(--puq-text-muted);">→</div>
            <input v-model="p.container_port" type="text" placeholder="e.g. 80" class="col-span-4 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <select v-model="p.protocol" class="col-span-2 rounded-lg border px-2 py-1 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
            </select>
            <button type="button" class="col-span-1 text-rose-500 hover:text-rose-400 cursor-pointer flex justify-center" @click="svc.ports?.splice(pi, 1)"><Trash2 class="w-3.5 h-3.5" /></button>
          </div>
        </div>
      </div>

      <!-- Volumes + Quick Host Mounts -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex flex-wrap items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold flex items-center gap-1.5"><FolderOpen class="w-3.5 h-3.5 text-amber-500" /> Volumes & Storage (Host NAS → Container)</span>
          <div class="flex flex-wrap items-center gap-2.5">
            <button type="button" class="flex items-center gap-1 px-2 py-1 rounded-md border text-[11px] font-medium hover:border-sky-500 cursor-pointer" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-input);" @click="addEmptyVolumeRow">
              <Plus class="w-3 h-3" /> Add Row
            </button>
            <button type="button" class="flex items-center gap-1 text-sky-500 hover:underline font-medium cursor-pointer" @click="openAddVolumePicker">
              <Plus class="w-3.5 h-3.5" /> Add Folder / Quota Volume
            </button>
          </div>
        </div>
        <div class="px-3.5 py-2 border-b flex flex-wrap items-center gap-4 text-[11px]" style="background-color: var(--puq-bg-muted); border-color: var(--puq-border);">
          <span class="font-semibold uppercase tracking-wider text-[10px]" style="color: var(--puq-text-muted);">Quick Host Mounts:</span>
          <label class="flex items-center gap-1.5 cursor-pointer" title="Mounts /etc/localtime and /usr/share/zoneinfo (read-only)">
            <input type="checkbox" :checked="hasHostTimezone" class="rounded" @change="toggleHostTimezone(($event.target as HTMLInputElement).checked)" />
            <span>Host Timezone</span>
          </label>
          <label class="flex items-center gap-1.5 cursor-pointer" title="Mounts /var/run/docker.sock (read-only) for Docker management tools">
            <input type="checkbox" :checked="hasVolumeTarget('/var/run/docker.sock')" class="rounded" @change="togglePresetMount('/var/run/docker.sock', '/var/run/docker.sock', ($event.target as HTMLInputElement).checked)" />
            <span>Docker Socket (ro)</span>
          </label>
          <label class="flex items-center gap-1.5 cursor-pointer" title="Mounts /etc/ssl/certs (read-only) for trusting host CA certificates">
            <input type="checkbox" :checked="hasVolumeTarget('/etc/ssl/certs')" class="rounded" @change="togglePresetMount('/etc/ssl/certs', '/etc/ssl/certs', ($event.target as HTMLInputElement).checked)" />
            <span>Host CA Certs (ro)</span>
          </label>
        </div>
        <div class="p-3.5 space-y-2">
          <div v-if="!svc.volumes?.length" class="text-[11px]" style="color: var(--puq-text-subtle);">No volume mounts configured.</div>
          <div v-if="svc.volumes?.length" class="grid grid-cols-12 gap-2 text-[10px] uppercase tracking-wider px-0.5 font-semibold" style="color: var(--puq-text-muted);">
            <div class="col-span-4">Host Path (NAS)</div>
            <div class="col-span-1 text-center">→</div>
            <div class="col-span-3">Container Path</div>
            <div class="col-span-2">Access</div>
            <div class="col-span-1 text-center">Backup</div>
            <div class="col-span-1" />
          </div>
          <div v-for="(v, vi) in svc.volumes" :key="vi" class="grid grid-cols-12 gap-2 items-center">
            <div class="col-span-4 flex items-center gap-1">
              <input v-model="v.source" type="text" placeholder="/mnt/volumes/.../@shares/..." class="flex-1 min-w-0 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              <button
                type="button"
                class="shrink-0 px-2 py-1 rounded-lg border hover:border-sky-500 cursor-pointer flex items-center gap-1"
                style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted); color: var(--puq-text);"
                title="Browse NAS directory tree"
                @click="openRowDirectoryPicker(vi)"
              >
                <FolderOpen class="w-3.5 h-3.5 text-amber-500" />
              </button>
            </div>
            <div class="col-span-1 text-center font-bold" style="color: var(--puq-text-muted);">→</div>
            <input v-model="v.target" type="text" placeholder="/data" class="col-span-3 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <select
              :value="String(Boolean(v.read_only))"
              class="col-span-2 rounded-lg border px-2 py-1 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              @change="v.read_only = ($event.target as HTMLSelectElement).value === 'true'"
            >
              <option value="false">Read/Write (rw)</option>
              <option value="true">Read-Only (ro)</option>
            </select>
            <label class="col-span-1 flex items-center justify-center gap-1 cursor-pointer" title="Include this mount in container project backups">
              <input
                type="checkbox"
                :checked="v.backup !== undefined ? v.backup : defaultMountBackup(v.source, v.target)"
                @change="v.backup = ($event.target as HTMLInputElement).checked"
              />
            </label>
            <button type="button" class="col-span-1 text-rose-500 hover:text-rose-400 cursor-pointer flex justify-center" @click="svc.volumes?.splice(vi, 1)">
              <Trash2 class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      </div>

      <!-- Environment -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex items-center justify-between" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold">Environment Variables</span>
          <button type="button" class="flex items-center gap-1 cursor-pointer hover:underline" style="color: var(--puq-text-muted);" @click="revealSecrets = !revealSecrets">
            <component :is="revealSecrets ? EyeOff : Eye" class="w-3.5 h-3.5" />
            <span>{{ revealSecrets ? 'Hide Secrets' : 'Reveal Secrets' }}</span>
          </button>
        </div>
        <div class="p-3.5 space-y-2">
          <div v-for="(val, key) in svc.environment" :key="key" class="grid grid-cols-12 gap-2 items-center">
            <span class="col-span-4 font-mono truncate text-sky-500 font-medium">{{ key }}</span>
            <input
              :value="val"
              :type="isSecretKey(String(key)) && !revealSecrets ? 'password' : 'text'"
              class="col-span-7 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
              @input="svc.environment && (svc.environment[String(key)] = ($event.target as HTMLInputElement).value)"
            />
            <button type="button" class="col-span-1 text-rose-500 hover:text-rose-400 cursor-pointer flex justify-center" @click="removeEnv(String(key))"><Trash2 class="w-3.5 h-3.5" /></button>
          </div>
          <div class="grid grid-cols-12 gap-2 items-center pt-1.5 border-t" style="border-color: var(--puq-border);">
            <input v-model="newEnvKey" type="text" placeholder="KEY" class="col-span-4 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <input v-model="newEnvVal" type="text" placeholder="VALUE" class="col-span-6 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <button type="button" class="col-span-2 px-2 py-1 rounded-lg bg-sky-600/15 border border-sky-500/50 text-sky-500 font-medium cursor-pointer hover:bg-sky-600/25" @click="addEnv">Add</button>
          </div>
        </div>
      </div>

      <!-- Devices & Hardware Picker -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex items-center justify-between" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold flex items-center gap-1.5"><HardDrive class="w-3.5 h-3.5 text-indigo-500" /> Devices & Hardware (GPU, Input, USB, Serial, Audio/Video)</span>
          <span class="inline-flex items-center gap-1.5 text-[11px]" style="color: var(--puq-text-muted);">
            <PuqLoader variant="spinner" v-if="devicesLoading" class="w-3.5 h-3.5" />
            <span>{{ devicesLoading ? 'Scanning...' : `${hostDevices.length} detected` }}</span>
          </span>
        </div>
        <div class="p-3.5 space-y-2.5">
          <div v-if="!devicesLoading && hostDevices.length === 0" class="text-[11px]" style="color: var(--puq-text-subtle);">
            No passthrough hardware devices detected.
          </div>
          <div v-else class="grid grid-cols-1 sm:grid-cols-2 gap-2 max-h-40 overflow-y-auto pr-1">
            <label
              v-for="d in hostDevices"
              :key="d.id"
              class="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg border cursor-pointer transition"
              :class="isDeviceSelected(d) ? 'border-indigo-500 bg-indigo-500/15' : 'hover:bg-sky-500/5'"
              :style="isDeviceSelected(d) ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-input)' }"
            >
              <div class="flex items-center gap-2 min-w-0">
                <input type="checkbox" :checked="isDeviceSelected(d)" @change="toggleDevice(d)" />
                <div class="min-w-0">
                  <div class="truncate font-medium">{{ d.name }}</div>
                  <div class="truncate text-[10px] font-mono" style="color: var(--puq-text-muted);">{{ d.category }} · {{ d.host_path }}</div>
                </div>
              </div>
              <span v-if="d.in_use_by?.length" class="text-[10px] px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-500 shrink-0">
                In use ({{ d.in_use_by.length }})
              </span>
            </label>
          </div>
          <div class="flex items-center gap-2 pt-1">
            <input v-model="customDevHost" type="text" placeholder="Host Device (NAS): /dev/..." class="flex-1 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" @input="customDevError = ''" />
            <span class="font-bold" style="color: var(--puq-text-muted);">→</span>
            <input v-model="customDevCont" type="text" placeholder="Container Path: /dev/..." class="flex-1 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <button type="button" class="px-2.5 py-1 rounded-lg border hover:border-sky-500 cursor-pointer font-medium" style="border-color: var(--puq-border-strong); background-color: var(--puq-bg-muted);" @click="addCustomDevice">+ Custom Device</button>
          </div>
          <div v-if="customDevError" class="text-[11px] text-rose-500">{{ customDevError }}</div>
        </div>
      </div>

      <!-- Networks -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex flex-wrap items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold flex items-center gap-1.5"><Network class="w-3.5 h-3.5 text-emerald-500" /> Network Configuration</span>
          <select
            :value="svc.network_mode || ''"
            class="rounded-lg border px-2.5 py-1 text-xs focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
            style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
            @change="svc.network_mode = ($event.target as HTMLSelectElement).value"
          >
            <option value="">Compose Networks (Bridge / Internal / External)</option>
            <option value="host">Host Network (network_mode: host)</option>
            <option value="none">Isolated / No Network (network_mode: none)</option>
          </select>
        </div>

        <div v-if="!svc.network_mode" class="p-3.5 space-y-2.5">
          <!-- Quick Graphical Network Picker from Existing Docker Networks -->
          <div class="space-y-1.5">
            <div class="text-[11px]" style="color: var(--puq-text-muted);">Available Docker Networks (click to attach/detach):</div>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="dn in dockerNetworks"
                :key="dn.id"
                type="button"
                class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border text-xs transition cursor-pointer"
                :class="(svc.networks || []).includes(dn.name) ? 'bg-emerald-500/20 border-emerald-500 text-emerald-500 font-semibold' : 'hover:border-sky-500'"
                :style="(svc.networks || []).includes(dn.name) ? undefined : { borderColor: 'var(--puq-border-strong)', backgroundColor: 'var(--puq-bg-input)', color: 'var(--puq-text)' }"
                @click="toggleServiceNetwork(dn.name)"
              >
                <span>{{ dn.name }}</span>
                <span class="text-[10px] opacity-75">{{ dn.driver }}{{ dn.subnet ? ` · ${dn.subnet}` : '' }}</span>
              </button>
            </div>
          </div>

          <!-- Dropdown + Custom/Internal Network Builder -->
          <div class="flex flex-wrap items-center gap-2 pt-1">
            <select
              v-model="selectedExternalNet"
              class="rounded-lg border px-2.5 py-1 text-xs focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20"
              style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);"
            >
              <option value="">Select existing network...</option>
              <option v-for="dn in dockerNetworks" :key="dn.id" :value="dn.name">
                {{ dn.name }} ({{ dn.driver }}{{ dn.subnet ? ` · ${dn.subnet}` : '' }})
              </option>
            </select>
            <button type="button" class="px-2.5 py-1 rounded-lg bg-sky-600/15 border border-sky-500/50 text-sky-500 font-medium cursor-pointer" @click="attachExistingNetwork()">
              Attach
            </button>
          </div>

          <div v-if="svc.networks?.length" class="flex flex-wrap gap-1.5">
            <span v-for="(n, ni) in svc.networks" :key="ni" class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-emerald-500/15 border border-emerald-500/50 text-emerald-500 font-medium">
              {{ n }}
              <span v-if="model.networks?.[n]?.external" class="text-[10px] opacity-75">(external)</span>
              <span v-else-if="model.networks?.[n]?.internal" class="text-[10px] opacity-75">(internal)</span>
              <button type="button" class="hover:text-rose-500 cursor-pointer" @click="svc.networks?.splice(ni, 1)">×</button>
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-2 pt-2 border-t" style="border-color: var(--puq-border);">
            <input v-model="newNetName" type="text" placeholder="New stack network (e.g. app_internal)" class="flex-1 rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            <label class="flex items-center gap-1 cursor-pointer"><input v-model="newNetExternal" type="checkbox" /> External</label>
            <label v-if="!newNetExternal" class="flex items-center gap-1 cursor-pointer"><input v-model="newNetInternal" type="checkbox" /> Internal</label>
            <button type="button" class="px-2.5 py-1 rounded-lg bg-emerald-600/15 border border-emerald-500/50 text-emerald-500 font-medium cursor-pointer" @click="addProjectNetwork">+ Add Network</button>
          </div>
        </div>
      </div>

      <!-- Healthcheck -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex flex-wrap items-center justify-between gap-2" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold flex items-center gap-1.5"><Activity class="w-3.5 h-3.5 text-emerald-500" /> Healthcheck</span>
          <label class="flex items-center gap-1.5 cursor-pointer select-none">
            <input type="checkbox" :checked="Boolean(svc.healthcheck)" @change="toggleHealthcheck(($event.target as HTMLInputElement).checked)" />
            <span>Configure healthcheck</span>
          </label>
        </div>
        <div v-if="svc.healthcheck" class="p-3.5 space-y-3">
          <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div class="md:col-span-2">
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Test command (CMD-SHELL)</label>
              <input v-model="svc.healthcheck.test" type="text" placeholder="curl -f http://localhost/ || exit 1" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Interval</label>
              <input v-model="svc.healthcheck.interval" type="text" placeholder="30s" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Timeout</label>
              <input v-model="svc.healthcheck.timeout" type="text" placeholder="10s" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Retries</label>
              <input v-model.number="svc.healthcheck.retries" type="number" min="0" placeholder="3" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Start Period</label>
              <input v-model="svc.healthcheck.start_period" type="text" placeholder="20s" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Start Interval</label>
              <input v-model="svc.healthcheck.start_interval" type="text" placeholder="5s" class="w-full rounded-lg border px-2.5 py-1.5 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
          </div>
          <div class="flex flex-wrap items-center gap-4">
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input v-model="svc.healthcheck.disable" type="checkbox" />
              <span>Disable inherited image healthcheck (disable: true)</span>
            </label>
            <span class="text-[11px]" style="color: var(--puq-text-muted);">A container with a configured healthcheck reports <code class="font-mono">healthy</code> / <code class="font-mono">unhealthy</code> / <code class="font-mono">starting</code> status.</span>
          </div>
        </div>
        <div v-else class="px-3.5 py-2.5 text-[11px]" style="color: var(--puq-text-subtle);">
          No healthcheck configured for this service.
        </div>
      </div>

      <!-- Basic Resource Limits -->
      <div class="rounded-xl border shadow-sm overflow-hidden" style="background-color: var(--puq-bg-card); border-color: var(--puq-border-strong);">
        <div class="px-3.5 py-2.5 border-b flex items-center justify-between" style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border-strong);">
          <span class="font-semibold flex items-center gap-1.5"><Cpu class="w-3.5 h-3.5 text-sky-500" /> Resource Limits (Basic & Advanced)</span>
          <button type="button" class="text-sky-500 hover:underline font-medium cursor-pointer" @click="showAdvanced = !showAdvanced">
            {{ showAdvanced ? 'Hide Advanced Limits' : 'Show Advanced Limits & Security' }}
          </button>
        </div>
        <div class="p-3.5 space-y-3">
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">CPU Limit (cores, e.g. 2.0)</label>
              <input v-model.number="svc.cpu_limit" type="number" min="0" step="0.25" class="w-full rounded-lg border px-2.5 py-1 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">CPU Priority (shares)</label>
              <select v-model.number="svc.cpu_shares" class="w-full rounded-lg border px-2.5 py-1 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
                <option :value="0">Default</option>
                <option :value="512">Low (512)</option>
                <option :value="1024">Medium (1024)</option>
                <option :value="2048">High (2048)</option>
              </select>
            </div>
            <div>
              <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Memory Limit (e.g. 512m, 4g)</label>
              <input v-model="svc.mem_limit" type="text" placeholder="2g" class="w-full rounded-lg border px-2.5 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
            </div>
          </div>

          <div v-if="showAdvanced" class="pt-3 border-t space-y-3" style="border-color: var(--puq-border);">
            <div class="grid grid-cols-2 sm:grid-cols-4 gap-3">
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">CPU Pinning (cpuset)</label>
                <input v-model="svc.cpuset" type="text" placeholder="0-3" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Mem Reservation</label>
                <input v-model="svc.mem_reservation" type="text" placeholder="512m" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Shared Memory (shm_size)</label>
                <input v-model="svc.shm_size" type="text" placeholder="256m" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">PIDs Limit</label>
                <input v-model.number="svc.pids_limit" type="number" min="0" placeholder="256" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
            </div>
            <div class="grid grid-cols-2 sm:grid-cols-4 gap-3">
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">User (UID:GID)</label>
                <input v-model="svc.user" type="text" placeholder="1000:1000" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Log Driver</label>
                <select v-model="svc.log_driver" class="w-full rounded-lg border px-2 py-1 focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);">
                  <option value="">Default (json-file)</option>
                  <option value="json-file">json-file</option>
                  <option value="local">local</option>
                </select>
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Log Max Size</label>
                <input v-model="svc.log_max_size" type="text" placeholder="50m" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
              <div>
                <label class="block mb-1 font-medium" style="color: var(--puq-text-muted);">Log Max Files</label>
                <input v-model="svc.log_max_file" type="text" placeholder="3" class="w-full rounded-lg border px-2 py-1 font-mono focus:outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20" style="background-color: var(--puq-bg-input); border-color: var(--puq-border-strong); color: var(--puq-text);" />
              </div>
            </div>
            <div class="flex flex-wrap items-center gap-4">
              <label class="flex items-center gap-1.5 cursor-pointer text-amber-500 font-medium">
                <input v-model="svc.privileged" type="checkbox" />
                <Shield class="w-3.5 h-3.5" />
                <span>Execute container using high privilege (privileged: true)</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input v-model="svc.read_only" type="checkbox" />
                <span>Read-Only Root Filesystem</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input v-model="svc.oom_kill_disable" type="checkbox" />
                <span>Disable OOM Killer</span>
              </label>
            </div>
          </div>
        </div>
      </div>
    </div>

    <VolumePickerModal
      v-if="showVolumePicker"
      :project-path="projectPath"
      :mode="volumePickerMode"
      @close="showVolumePicker = false; volumeBrowseIdx = null"
      @select="onVolumePicked"
      @open-quota-volume="showQuotaModal = true"
    />

    <QuotaVolumeModal
      v-if="showQuotaModal"
      mode="create"
      :project-name="projectName"
      @close="showQuotaModal = false"
      @done="onQuotaCreated"
    />
  </div>
</template>
