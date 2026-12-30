<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { X, FolderOpen } from 'lucide-vue-next'
import PuqLoader from '../PuqLoader.vue'
import WindowLoaderOverlay from '../WindowLoaderOverlay.vue'
import { deduplicateVMName, type VMBridge, type VMDatastore } from '../../desktop/vmmTypes'
import { validateVMName } from '../../utils/vmName'
import NasFilePickerModal from './NasFilePickerModal.vue'

const props = defineProps<{
  open: boolean
  datastores: VMDatastore[]
  bridges: VMBridge[]
  existingNames?: string[]
}>()

const resolvedImportName = computed(() => deduplicateVMName(vmName.value || 'imported-vm', props.existingNames || []))

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'imported'): void
}>()

const step = ref(1)
const method = ref<'vma' | 'ova' | 'disk' | 'folder'>('vma')
const filePath = ref('')
const vmName = ref('')
const importNameError = computed(() => (vmName.value.trim() ? validateVMName(vmName.value) : null))
const targetStorageID = ref(props.datastores[0]?.id || 'ds-default')
const targetBridge = ref(props.bridges[0]?.name || '')
const diskFormat = ref<'qcow2' | 'raw'>('qcow2')
const startAfter = ref(false)
const inspectInfo = ref<any>(null)
const jobStatus = ref<any>(null)
const errMsg = ref('')
const busy = ref(false)
const pickerOpen = ref(false)

function resetImportWizard() {
  step.value = 1
  method.value = 'vma'
  filePath.value = ''
  vmName.value = ''
  targetStorageID.value = props.datastores.find((d) => d.enabled && (!d.content_types?.length || d.content_types.includes('images')))?.id || props.datastores[0]?.id || 'ds-default'
  targetBridge.value = props.bridges[0]?.name || ''
  diskFormat.value = 'qcow2'
  startAfter.value = false
  inspectInfo.value = null
  jobStatus.value = null
  errMsg.value = ''
  busy.value = false
  pickerOpen.value = false
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) resetImportWizard()
  },
)

async function inspectSource() {
  if (!filePath.value.trim()) {
    errMsg.value = 'Select a source file first.'
    return
  }
  busy.value = true
  errMsg.value = ''
  try {
    const res = await fetch('/api/v1/vms/import/inspect', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ method: method.value, file_path: filePath.value.trim() }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
    inspectInfo.value = data
    if (data.vm?.name && !vmName.value) vmName.value = deduplicateVMName(data.vm.name, props.existingNames || [])
    step.value = 3
  } catch (e: any) {
    errMsg.value = e?.message || 'Failed to inspect archive.'
  } finally {
    busy.value = false
  }
}

async function startImport() {
  busy.value = true
  errMsg.value = ''
  try {
    const res = await fetch('/api/v1/vms/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        method: method.value,
        file_path: filePath.value.trim(),
        name: vmName.value.trim() ? resolvedImportName.value : '',
        target_storage_id: targetStorageID.value,
        target_bridge: targetBridge.value,
        disk_format: diskFormat.value,
        start_after: startAfter.value,
      }),
    })
    const job = await res.json()
    if (!res.ok) throw new Error(job.error || `HTTP ${res.status}`)
    jobStatus.value = job
    pollJob(job.id)
  } catch (e: any) {
    errMsg.value = e?.message || 'Failed to start import.'
    busy.value = false
  }
}

let activePollTimer: number | null = null

function clearPollTimer() {
  if (activePollTimer !== null) {
    window.clearInterval(activePollTimer)
    activePollTimer = null
  }
}

watch(
  () => props.open,
  (isOpen) => {
    if (!isOpen) {
      clearPollTimer()
    }
  },
)

onBeforeUnmount(clearPollTimer)

async function pollJob(id: string) {
  clearPollTimer()
  activePollTimer = window.setInterval(async () => {
    try {
      const res = await fetch(`/api/v1/vms/jobs/${id}`, { cache: 'no-store' })
      if (!res.ok) return
      const job = await res.json()
      jobStatus.value = job
      if (job.status === 'completed') {
        clearPollTimer()
        busy.value = false
        emit('imported')
      } else if (job.status === 'failed') {
        clearPollTimer()
        busy.value = false
        errMsg.value = job.error || 'Import failed.'
      }
    } catch {}
  }, 1000)
}
</script>

<template>
  <div v-if="open" class="fixed inset-0 z-40 flex items-center justify-center p-4 puq-modal-backdrop" @click.self="!busy && emit('close')">
    <div class="relative w-full max-w-xl rounded-xl border border-[var(--puq-border)] bg-[var(--puq-bg-window)] text-[var(--puq-text)] shadow-2xl overflow-hidden flex flex-col">
      <WindowLoaderOverlay
        :loading="busy"
        :label="step === 2 ? 'Inspecting archive...' : jobStatus ? `${jobStatus.message || 'Importing'} (${Math.round(jobStatus.percent || 0)}%)` : 'Importing virtual machine...'"
      />
      <div :inert="busy" class="flex flex-col">
      <div class="bg-[#0b6bcb] text-white px-5 py-3 flex items-start justify-between">
        <div>
          <div class="text-[11px] opacity-80">Import / Restore Virtual Machine (Step {{ step }} of 3)</div>
          <h2 class="text-lg font-semibold mt-0.5">
            {{ step === 1 ? 'Select import method' : step === 2 ? 'Select source file' : 'Review & Restore' }}
          </h2>
        </div>
        <button type="button" :disabled="busy" class="p-1 rounded hover:bg-white/20 disabled:opacity-40" @click="!busy && emit('close')"><X class="w-4 h-4" /></button>
      </div>

      <div v-if="errMsg" class="mx-5 mt-3 p-2.5 rounded-lg bg-rose-500/10 border border-rose-500/30 text-xs text-rose-500">{{ errMsg }}</div>

      <div class="p-5 text-xs space-y-3">
        <template v-if="step === 1">
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer" :class="{ 'border-blue-500 bg-blue-500/5': method === 'vma' }">
            <input v-model="method" type="radio" value="vma" class="mt-0.5" />
            <div>
              <div class="font-semibold">Restore Proxmox VE Backup (.vma / .vma.zst / .vma.gz / .vma.lzo)</div>
              <div class="text-[var(--puq-text-muted)]">Automatically restores CPU, RAM, UEFI/TPM, disks, networks, and firewall rules.</div>
            </div>
          </label>
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer" :class="{ 'border-blue-500 bg-blue-500/5': method === 'ova' }">
            <input v-model="method" type="radio" value="ova" class="mt-0.5" />
            <div>
              <div class="font-semibold">Import from OVA files</div>
              <div class="text-[var(--puq-text-muted)]">Import virtual appliances (.ova) stored on PUQ-NAS.</div>
            </div>
          </label>
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer" :class="{ 'border-blue-500 bg-blue-500/5': method === 'disk' }">
            <input v-model="method" type="radio" value="disk" class="mt-0.5" />
            <div>
              <div class="font-semibold">Import from disk images (.qcow2 / .raw / .vmdk / .vdi / .vhdx)</div>
              <div class="text-[var(--puq-text-muted)]">Convert and create a VM directly from an existing virtual disk image.</div>
            </div>
          </label>
          <label class="flex items-start gap-3 p-3 rounded-lg border border-[var(--puq-border)] cursor-pointer" :class="{ 'border-blue-500 bg-blue-500/5': method === 'folder' }">
            <input v-model="method" type="radio" value="folder" class="mt-0.5" />
            <div>
              <div class="font-semibold">Import copied VM folder (vm.json / .conf)</div>
              <div class="text-[var(--puq-text-muted)]">Import a complete VM directory copied from another storage or node into a VMM Storage pool.</div>
            </div>
          </label>
        </template>

        <template v-if="step === 2">
          <div class="font-medium">{{ method === 'folder' ? 'Select VM folder from PUQ-NAS:' : 'Select a file from PUQ-NAS:' }}</div>
          <div class="flex items-center gap-2">
            <input v-model="filePath" type="text" :placeholder="method === 'folder' ? '/mnt/volumes/.../vms/<uuid>' : '/mnt/volumes/.../@shares/backups/vzdump-qemu-100.vma.zst'" class="flex-1 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-window)] px-3 py-1.5" />
            <button type="button" class="px-3 py-1.5 rounded border border-[var(--puq-border)] bg-[var(--puq-bg-muted)] flex items-center gap-1 cursor-pointer" @click="pickerOpen = true">
              <FolderOpen class="w-3.5 h-3.5" /> Browse
            </button>
          </div>
        </template>

        <template v-if="step === 3">
          <div class="grid grid-cols-[140px_1fr] items-center gap-2.5">
            <label class="font-medium">VM Name:</label>
            <div class="space-y-1">
              <input v-model="vmName" type="text" class="w-full rounded border border-[var(--puq-border)] px-2.5 py-1.5" />
              <div v-if="importNameError" class="text-[10px] text-rose-400">{{ importNameError }}</div>
            </div>

            <label class="font-medium">Target Datastore:</label>
            <select v-model="targetStorageID" class="rounded border border-[var(--puq-border)] px-2 py-1.5">
              <option v-for="ds in datastores" :key="ds.id" :value="ds.id">{{ ds.name }}</option>
            </select>

            <label class="font-medium">Target Bridge:</label>
            <select v-model="targetBridge" class="rounded border border-[var(--puq-border)] px-2 py-1.5">
              <option value="">Keep original / Disconnected</option>
              <option v-for="br in bridges" :key="br.name" :value="br.name">{{ br.display_name }} ({{ br.name }})</option>
            </select>

            <label class="font-medium">Disk Format:</label>
            <select v-model="diskFormat" class="rounded border border-[var(--puq-border)] px-2 py-1.5">
              <option value="qcow2">qcow2 (Thin + Snapshots)</option>
              <option value="raw">raw (Max IOPS)</option>
            </select>
          </div>

          <div v-if="inspectInfo?.devices?.length" class="p-2.5 rounded bg-[var(--puq-bg-muted)] space-y-1">
            <div class="font-medium">Detected Disks ({{ inspectInfo.devices.length }}):</div>
            <div v-for="d in inspectInfo.devices" :key="d.dev_id" class="font-mono text-[11px]">
              • {{ d.name }} ({{ (d.size / (1024 ** 3)).toFixed(2) }} GB)
            </div>
          </div>
        </template>
      </div>

      <div class="flex items-center justify-end gap-2 px-5 py-3 border-t border-[var(--puq-border)] bg-[var(--puq-bg-muted)] text-xs">
        <button v-if="step > 1 && !busy" type="button" class="px-4 py-1.5 rounded-full border border-[var(--puq-border)] bg-[var(--puq-bg-window)]" @click="step--">Back</button>
        <button v-if="step === 1" type="button" class="px-5 py-1.5 rounded-full bg-blue-600 text-white font-medium" @click="step = 2">Next</button>
        <button v-else-if="step === 2" type="button" class="inline-flex items-center gap-1.5 px-5 py-1.5 rounded-full bg-blue-600 text-white font-medium disabled:opacity-50" :disabled="busy" @click="inspectSource">
          <PuqLoader v-if="busy" variant="spinner" size="xs" />
          <span>{{ busy ? 'Inspecting...' : 'Next' }}</span>
        </button>
        <button v-else type="button" class="inline-flex items-center gap-1.5 px-5 py-1.5 rounded-full bg-blue-600 text-white font-medium disabled:opacity-50" :disabled="busy || Boolean(importNameError)" @click="startImport">
          <PuqLoader v-if="busy" variant="spinner" size="xs" />
          <span>{{ busy ? 'Importing...' : 'Restore / Import' }}</span>
        </button>
      </div>
      </div>
    </div>

    <NasFilePickerModal
      :open="pickerOpen"
      :mode="method === 'folder' ? 'dir' : 'file'"
      :title="method === 'folder' ? 'Select Copied VM Folder' : 'Select Import Archive or Disk'"
      @close="pickerOpen = false"
      @select="(p) => { filePath = p; pickerOpen = false }"
    />
  </div>
</template>
