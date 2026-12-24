<script setup lang="ts">
// SPDX-License-Identifier: GPL-3.0-or-later
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ChevronDown, ChevronRight, RefreshCw, X } from 'lucide-vue-next'
import { fetchWithTimeout } from '../utils/fetchWithTimeout'
import ActionButton from './ActionButton.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import type {
  IdentityUserView,
  PoolView,
  ScheduledTask,
  SchedulerSettings,
  SharedFolderView,
  StorageOverview,
  TaskListResponse,
  TaskRunResult,
  VolumeView,
} from '../desktop/types'

const loading = ref(true)
const saving = ref(false)
const runningTaskID = ref<string | null>(null)
const err = ref<string | null>(null)
const modalErr = ref<string | null>(null)
const notice = ref<string | null>(null)

const tasks = ref<ScheduledTask[]>([])
const enabledDraft = ref<Record<string, boolean>>({})
const settings = ref<SchedulerSettings>({ save_output_results: false, save_output_path: '' })
const settingsDraft = ref<SchedulerSettings>({ save_output_results: false, save_output_path: '' })

const users = ref<IdentityUserView[]>([])
const folders = ref<SharedFolderView[]>([])
const pools = ref<PoolView[]>([])
const volumes = ref<VolumeView[]>([])

const selectedTaskID = ref<string | null>(null)
const createMenuOpen = ref(false)
const createSubmenu = ref<'scheduled' | 'triggered'>('scheduled')
const actionMenuOpen = ref(false)

// Task editor modal
const editorOpen = ref(false)
const editorMode = ref<'create' | 'edit'>('create')
const editorTab = ref<'general' | 'schedule' | 'settings'>('general')
const taskForm = ref<ScheduledTask>(makeEmptyTask('scheduled', 'user_script'))

// Settings modal
const settingsModalOpen = ref(false)

// View Result modal
const resultsModalOpen = ref(false)
const resultsTask = ref<ScheduledTask | null>(null)
const resultsLoading = ref(false)
const resultsList = ref<TaskRunResult[]>([])
const selectedRunID = ref<string | null>(null)

let pollTimer: ReturnType<typeof setInterval> | null = null

const WEEKDAY_OPTIONS = [
  { val: 1, label: 'Mon' },
  { val: 2, label: 'Tue' },
  { val: 3, label: 'Wed' },
  { val: 4, label: 'Thu' },
  { val: 5, label: 'Fri' },
  { val: 6, label: 'Sat' },
  { val: 0, label: 'Sun' },
]

const REPEAT_INTERVALS = [
  { min: 5, label: 'Every 5 minutes' },
  { min: 10, label: 'Every 10 minutes' },
  { min: 15, label: 'Every 15 minutes' },
  { min: 30, label: 'Every 30 minutes' },
  { min: 60, label: 'Every hour' },
  { min: 120, label: 'Every 2 hours' },
  { min: 180, label: 'Every 3 hours' },
  { min: 240, label: 'Every 4 hours' },
  { min: 360, label: 'Every 6 hours' },
  { min: 480, label: 'Every 8 hours' },
  { min: 720, label: 'Every 12 hours' },
]

const FILE_SERVICE_OPTIONS = [
  { id: 'smb', label: 'SMB' },
  { id: 'nfs', label: 'NFS' },
  { id: 'ftp', label: 'FTP' },
  { id: 'ftps', label: 'FTPS' },
  { id: 'sftp', label: 'SFTP' },
]

const MAINTENANCE_TYPES = [
  { id: 'log_rotation', label: 'Log Center Rotation & Prune' },
  { id: 'app_image_prune', label: 'Unused App Container Images Cleanup' },
  { id: 'docker_image_prune', label: 'Unused User Container Images Cleanup' },
  { id: 'docker_volume_trim', label: 'Container Quota Volumes TRIM (fstrim)' },
  { id: 'app_auto_update', label: 'App Center Update Check & Auto-Update' },
  { id: 'os_update_check', label: 'Online OS Update Check' },
  { id: 'data_scrubbing', label: 'Btrfs Data Scrubbing (2-phase)' },
  { id: 'ssd_trim', label: 'SSD TRIM Maintenance (fstrim)' },
  { id: 'btrfs_balance', label: 'Btrfs Balance (filtered)' },
  { id: 'volume_defrag', label: 'Btrfs Volume Defragmentation' },
]

function makeEmptyTask(category: 'scheduled' | 'triggered', type: string): ScheduledTask {
  const today = new Date().toISOString().slice(0, 10)
  return {
    id: '',
    name: nextDefaultName(),
    category,
    type,
    owner: 'root',
    enabled: true,
    schedule: {
      frequency: 'daily',
      weekdays: [0],
      day_of_month: 1,
      run_date: today,
      start_time: '00:00',
      repeat_within_day: false,
      repeat_interval_min: 60,
      last_run_time: '23:59',
    },
    trigger_event: category === 'triggered' ? 'boot_up' : '',
    pre_task_id: '',
    script: type === 'user_script' ? '#!/bin/sh\necho "Task executed at $(date)"' : '',
    notify_email: false,
    email: '',
    notify_on_error_only: false,
    recycle_scope: 'all',
    recycle_folder_ids: [],
    recycle_policy: 'delete_all',
    recycle_retention_days: 30,
    recycle_max_size_mb: 1024,
    recycle_size_order: 'oldest_first',
    beep_duration_sec: 5,
    service_action: 'stop',
    services: ['ftp'],
    target_id: 'all',
  }
}

function nextDefaultName(): string {
  const nums = new Set(tasks.value.map((t) => t.name))
  for (let i = 1; i < 999; i++) {
    const candidate = `Task ${i}`
    if (!nums.has(candidate)) return candidate
  }
  return 'New Task'
}

const selectedTask = computed(() => tasks.value.find((t) => t.id === selectedTaskID.value) || null)

const allEnabledChecked = computed(() => tasks.value.length > 0 && tasks.value.every((t) => !!enabledDraft.value[t.id]))

const enabledDirty = computed(() => tasks.value.some((t) => !!enabledDraft.value[t.id] !== t.enabled))

const anyRunning = computed(() => tasks.value.some((t) => t.running))

const triggeredPreTaskOptions = computed(() =>
  tasks.value.filter((t) => t.category === 'triggered' && t.id !== taskForm.value.id && t.trigger_event === taskForm.value.trigger_event),
)

const selectedRun = computed(() => resultsList.value.find((r) => r.run_id === selectedRunID.value) || resultsList.value[0] || null)

const isMaintenanceType = (t: string) =>
  ['log_rotation', 'app_image_prune', 'docker_image_prune', 'docker_volume_trim', 'app_auto_update', 'os_update_check', 'data_scrubbing', 'volume_defrag', 'btrfs_balance', 'ssd_trim'].includes(t)

function taskTypeLabel(t: string): string {
  switch (t) {
    case 'user_script':
      return 'User-defined script'
    case 'recycle_bin':
      return 'Recycle Bin'
    case 'beep_control':
      return 'Beep Control'
    case 'service':
      return 'Service'
    case 'log_rotation':
      return 'Log Rotation'
    case 'app_image_prune':
      return 'App Image Cleanup'
    case 'docker_image_prune':
      return 'Container Image Cleanup'
    case 'docker_volume_trim':
      return 'Quota Volume TRIM'
    case 'app_auto_update':
      return 'App Auto-Update'
    case 'os_update_check':
      return 'OS Update Check'
    case 'data_scrubbing':
      return 'Data Scrubbing'
    case 'volume_defrag':
      return 'Defragmentation'
    case 'btrfs_balance':
      return 'Btrfs Balance'
    case 'ssd_trim':
      return 'SSD TRIM'
    default:
      return t
  }
}

function ownerOptions(): string[] {
  const list = ['root']
  for (const u of users.value) {
    if (u.username && u.username !== 'root' && u.username !== 'guest' && !list.includes(u.username)) {
      list.push(u.username)
    }
  }
  return list
}

function syncEnabledDraft(list: ScheduledTask[]) {
  const map: Record<string, boolean> = {}
  for (const t of list) map[t.id] = t.enabled
  enabledDraft.value = map
}

async function fetchTasksQuietly() {
  const res = await fetch('/api/v1/jobs/tasks', { cache: 'no-store' })
  const payload = (await res.json()) as TaskListResponse & { error?: string }
  if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
  const list = payload.tasks || []
  tasks.value = list
  settings.value = payload.settings || { save_output_results: false, save_output_path: '' }
  if (!enabledDirty.value) {
    syncEnabledDraft(list)
  }
  if (selectedTaskID.value && !list.some((t) => t.id === selectedTaskID.value)) {
    selectedTaskID.value = null
  }
  managePolling()
}

function managePolling() {
  if (anyRunning.value) {
    if (!pollTimer) {
      pollTimer = setInterval(() => {
        fetchTasksQuietly().catch(() => undefined)
      }, 2000)
    }
  } else if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

async function loadAll() {
  if (tasks.value.length === 0) loading.value = true
  err.value = null
  try {
    const [tasksRes, usersRes, sfRes, ovRes] = await Promise.allSettled([
      fetchWithTimeout('/api/v1/jobs/tasks', { cache: 'no-store' }, 8000),
      fetchWithTimeout('/api/v1/users', { cache: 'no-store' }, 8000),
      fetchWithTimeout('/api/v1/storage/shared-folders', { cache: 'no-store' }, 8000),
      fetchWithTimeout('/api/v1/storage/overview', { cache: 'no-store' }, 8000),
    ])
    if (tasksRes.status !== 'fulfilled') {
      throw tasksRes.reason instanceof Error ? tasksRes.reason : new Error('Failed to load Task Scheduler')
    }
    const tPayload = (await tasksRes.value.json()) as TaskListResponse & { error?: string }
    if (!tasksRes.value.ok) throw new Error(tPayload.error || `HTTP ${tasksRes.value.status}`)
    tasks.value = tPayload.tasks || []
    settings.value = tPayload.settings || { save_output_results: false, save_output_path: '' }
    syncEnabledDraft(tasks.value)

    if (usersRes.status === 'fulfilled' && usersRes.value.ok) {
      const uPayload = (await usersRes.value.json()) as { users?: IdentityUserView[] }
      users.value = uPayload.users || []
    }
    if (sfRes.status === 'fulfilled' && sfRes.value.ok) {
      const sfPayload = (await sfRes.value.json()) as { folders?: SharedFolderView[] }
      folders.value = (sfPayload.folders || []).filter((f) => f.status !== 'locked' && f.status !== 'missing')
    }
    if (ovRes.status === 'fulfilled' && ovRes.value.ok) {
      const ov = (await ovRes.value.json()) as StorageOverview
      pools.value = ov.pools || []
      volumes.value = ov.volumes || []
    }
    managePolling()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to load Task Scheduler'
  } finally {
    loading.value = false
  }
}

function toggleAllEnabled(checked: boolean) {
  const next: Record<string, boolean> = {}
  for (const t of tasks.value) next[t.id] = checked
  enabledDraft.value = next
}

function resetEnabledBatch() {
  syncEnabledDraft(tasks.value)
  err.value = null
  notice.value = null
}

async function applyEnabledBatch() {
  saving.value = true
  err.value = null
  notice.value = null
  try {
    const res = await fetch('/api/v1/jobs/tasks/batch', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: enabledDraft.value }),
    })
    const payload = (await res.json()) as TaskListResponse & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    tasks.value = payload.tasks || []
    syncEnabledDraft(tasks.value)
    notice.value = 'Task schedule activation states updated.'
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to apply task changes'
  } finally {
    saving.value = false
  }
}

function openCreate(category: 'scheduled' | 'triggered', type: string) {
  createMenuOpen.value = false
  actionMenuOpen.value = false
  modalErr.value = null
  editorMode.value = 'create'
  editorTab.value = 'general'
  taskForm.value = makeEmptyTask(category, type)
  if (type === 'recycle_bin' && folders.value.length > 0) {
    taskForm.value.recycle_folder_ids = [folders.value[0].id]
  }
  editorOpen.value = true
}

function openEdit(t?: ScheduledTask) {
  const target = t || selectedTask.value
  if (!target) return
  createMenuOpen.value = false
  actionMenuOpen.value = false
  modalErr.value = null
  editorMode.value = 'edit'
  editorTab.value = 'general'
  const copy = JSON.parse(JSON.stringify(target)) as ScheduledTask
  if (!copy.schedule) copy.schedule = makeEmptyTask('scheduled', copy.type).schedule
  if (!copy.schedule.weekdays) copy.schedule.weekdays = [0]
  if (!copy.schedule.day_of_month) copy.schedule.day_of_month = 1
  if (!copy.schedule.run_date) copy.schedule.run_date = new Date().toISOString().slice(0, 10)
  if (!copy.schedule.start_time) copy.schedule.start_time = '00:00'
  if (!copy.schedule.repeat_interval_min) copy.schedule.repeat_interval_min = 60
  if (!copy.schedule.last_run_time) copy.schedule.last_run_time = '23:59'
  if (!copy.recycle_folder_ids) copy.recycle_folder_ids = []
  if (!copy.services) copy.services = []
  if (!copy.target_id) copy.target_id = 'all'
  taskForm.value = copy
  editorOpen.value = true
}

function toggleWeekday(wd: number) {
  const arr = taskForm.value.schedule.weekdays || []
  if (arr.includes(wd)) {
    taskForm.value.schedule.weekdays = arr.filter((x) => x !== wd)
  } else {
    taskForm.value.schedule.weekdays = [...arr, wd].sort((a, b) => a - b)
  }
}

function toggleServiceChoice(svcId: string) {
  const arr = taskForm.value.services || []
  if (arr.includes(svcId)) {
    taskForm.value.services = arr.filter((s) => s !== svcId)
  } else {
    taskForm.value.services = [...arr, svcId]
  }
}

function toggleRecycleFolderChoice(folderId: string) {
  const arr = taskForm.value.recycle_folder_ids || []
  if (arr.includes(folderId)) {
    taskForm.value.recycle_folder_ids = arr.filter((f) => f !== folderId)
  } else {
    taskForm.value.recycle_folder_ids = [...arr, folderId]
  }
}

async function saveTaskModal() {
  modalErr.value = null
  const form = taskForm.value
  if (!form.name.trim()) {
    modalErr.value = 'Task name is required.'
    editorTab.value = 'general'
    return
  }
  if (form.type === 'user_script' && !form.script?.trim()) {
    modalErr.value = 'User-defined script cannot be empty.'
    editorTab.value = 'settings'
    return
  }
  if (form.type === 'service' && (!form.services || form.services.length === 0)) {
    modalErr.value = 'Select at least one service to start or stop.'
    editorTab.value = 'settings'
    return
  }
  if (form.type === 'recycle_bin' && form.recycle_scope === 'selected' && (!form.recycle_folder_ids || form.recycle_folder_ids.length === 0)) {
    modalErr.value = 'Select at least one shared folder.'
    editorTab.value = 'settings'
    return
  }
  if (form.category === 'scheduled' && form.schedule.frequency === 'weekly' && (!form.schedule.weekdays || form.schedule.weekdays.length === 0)) {
    modalErr.value = 'Select at least one weekday.'
    editorTab.value = 'schedule'
    return
  }

  saving.value = true
  try {
    const isEdit = editorMode.value === 'edit' && form.id
    const url = isEdit ? `/api/v1/jobs/tasks/${encodeURIComponent(form.id)}` : '/api/v1/jobs/tasks'
    const res = await fetch(url, {
      method: isEdit ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(form),
    })
    const payload = (await res.json()) as { task?: ScheduledTask; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    editorOpen.value = false
    notice.value = isEdit ? `Task "${form.name}" updated.` : `Task "${form.name}" created.`
    await fetchTasksQuietly()
    if (payload.task?.id) {
      selectedTaskID.value = payload.task.id
      enabledDraft.value[payload.task.id] = payload.task.enabled
    }
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to save task'
  } finally {
    saving.value = false
  }
}

async function runSelectedTask(t?: ScheduledTask) {
  const target = t || selectedTask.value
  if (!target) return
  createMenuOpen.value = false
  actionMenuOpen.value = false
  runningTaskID.value = target.id
  err.value = null
  notice.value = null
  try {
    const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(target.id)}/run`, { method: 'POST' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    notice.value = `Started "${target.name}".`
    await fetchTasksQuietly()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to start task'
  } finally {
    runningTaskID.value = null
  }
}

async function setSelectedEnabled(enabled: boolean) {
  const target = selectedTask.value
  if (!target) return
  actionMenuOpen.value = false
  err.value = null
  try {
    const res = await fetch('/api/v1/jobs/tasks/batch', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: { [target.id]: enabled } }),
    })
    const payload = (await res.json()) as TaskListResponse & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    tasks.value = payload.tasks || []
    syncEnabledDraft(tasks.value)
    notice.value = `Task "${target.name}" ${enabled ? 'enabled' : 'disabled'}.`
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to update task state'
  }
}

async function deleteSelectedTask() {
  const target = selectedTask.value
  if (!target) return
  actionMenuOpen.value = false
  err.value = null
  notice.value = null
  try {
    const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(target.id)}`, { method: 'DELETE' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    if (selectedTaskID.value === target.id) selectedTaskID.value = null
    notice.value = `Task "${target.name}" deleted.`
    await fetchTasksQuietly()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Failed to delete task'
  }
}

function openSettingsModal() {
  createMenuOpen.value = false
  actionMenuOpen.value = false
  modalErr.value = null
  settingsDraft.value = { ...settings.value }
  settingsModalOpen.value = true
}

async function saveSettingsModal() {
  modalErr.value = null
  if (settingsDraft.value.save_output_results && !settingsDraft.value.save_output_path.trim()) {
    modalErr.value = 'Select a shared folder where script output results will be stored.'
    return
  }
  saving.value = true
  try {
    const res = await fetch('/api/v1/jobs/scheduler/settings', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(settingsDraft.value),
    })
    const payload = (await res.json()) as SchedulerSettings & { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    settings.value = payload
    settingsModalOpen.value = false
    notice.value = 'Task Scheduler output settings saved.'
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to save settings'
  } finally {
    saving.value = false
  }
}

async function openResultsModal(t?: ScheduledTask) {
  const target = t || selectedTask.value
  if (!target) return
  createMenuOpen.value = false
  actionMenuOpen.value = false
  modalErr.value = null
  resultsTask.value = target
  resultsModalOpen.value = true
  await refreshResults()
}

async function refreshResults() {
  if (!resultsTask.value) return
  resultsLoading.value = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(resultsTask.value.id)}/results`, { cache: 'no-store' })
    const payload = (await res.json()) as { results?: TaskRunResult[]; error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    resultsList.value = payload.results || []
    selectedRunID.value = resultsList.value[0]?.run_id || null
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to load task results'
  } finally {
    resultsLoading.value = false
  }
}

async function clearTaskResults() {
  if (!resultsTask.value) return
  resultsLoading.value = true
  modalErr.value = null
  try {
    const res = await fetch(`/api/v1/jobs/tasks/${encodeURIComponent(resultsTask.value.id)}/results`, { method: 'DELETE' })
    const payload = (await res.json()) as { error?: string }
    if (!res.ok) throw new Error(payload.error || `HTTP ${res.status}`)
    resultsList.value = []
    selectedRunID.value = null
    await fetchTasksQuietly()
  } catch (e) {
    modalErr.value = e instanceof Error ? e.message : 'Failed to clear task results'
  } finally {
    resultsLoading.value = false
  }
}

function closeDropdowns() {
  createMenuOpen.value = false
  actionMenuOpen.value = false
}

onMounted(() => {
  void loadAll()
  window.addEventListener('click', closeDropdowns)
})

onBeforeUnmount(() => {
  window.removeEventListener('click', closeDropdowns)
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
})
</script>

<template>
  <!-- SPDX-License-Identifier: GPL-3.0-or-later -->
  <div class="relative flex-1 min-h-full p-5 flex flex-col justify-between space-y-4">
    <WindowLoaderOverlay
      :loading="loading || saving || Boolean(runningTaskID)"
      :label="saving ? 'Saving task configuration...' : runningTaskID ? 'Starting task...' : 'Loading scheduled tasks...'"
    />

    <div class="space-y-3">
      <!-- Top Toolbar (ref-130..ref-133) -->
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-2">
          <!-- Create dropdown with cascading Scheduled / Triggered submenu -->
          <div class="relative" @click.stop>
            <ActionButton
              size="sm"
              @click="actionMenuOpen = false; createMenuOpen = !createMenuOpen"
            >
              <span class="inline-flex items-center gap-1">Create <ChevronDown class="h-3.5 w-3.5" /></span>
            </ActionButton>
            <div
              v-if="createMenuOpen"
              class="absolute left-0 mt-1 z-30 flex rounded-lg border border-slate-700 bg-slate-900 shadow-xl text-xs"
            >
              <div class="w-44 py-1 border-r border-slate-800">
                <button
                  type="button"
                  class="w-full flex items-center justify-between px-3 py-2 text-left transition-colors"
                  :class="createSubmenu === 'scheduled' ? 'bg-sky-600/20 text-sky-300 font-medium' : 'text-slate-200 hover:bg-slate-800'"
                  @mouseenter="createSubmenu = 'scheduled'"
                  @click="createSubmenu = 'scheduled'"
                >
                  <span>Scheduled Task</span>
                  <ChevronRight class="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  class="w-full flex items-center justify-between px-3 py-2 text-left transition-colors"
                  :class="createSubmenu === 'triggered' ? 'bg-sky-600/20 text-sky-300 font-medium' : 'text-slate-200 hover:bg-slate-800'"
                  @mouseenter="createSubmenu = 'triggered'"
                  @click="createSubmenu = 'triggered'"
                >
                  <span>Triggered Task</span>
                  <ChevronRight class="h-3.5 w-3.5" />
                </button>
              </div>
              <div class="w-48 py-1">
                <template v-if="createSubmenu === 'scheduled'">
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('scheduled', 'user_script')">
                    User-defined script
                  </button>
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('scheduled', 'recycle_bin')">
                    Recycle Bin
                  </button>
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('scheduled', 'beep_control')">
                    Beep Control
                  </button>
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('scheduled', 'service')">
                    Service
                  </button>
                  <div class="my-1 border-t border-slate-800" />
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('scheduled', 'data_scrubbing')">
                    System Maintenance
                  </button>
                </template>
                <template v-else>
                  <button type="button" class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800" @click="openCreate('triggered', 'user_script')">
                    User-defined script
                  </button>
                </template>
              </div>
            </div>
          </div>

          <ActionButton size="sm" :disabled="!selectedTask" @click="openEdit()">
            Edit
          </ActionButton>

          <ActionButton
            size="sm"
            :disabled="!selectedTask || selectedTask.running || runningTaskID === selectedTask?.id"
            :loading="Boolean(selectedTask && (selectedTask.running || runningTaskID === selectedTask.id))"
            @click="runSelectedTask()"
          >
            Run
          </ActionButton>

          <div class="relative" @click.stop>
            <ActionButton
              size="sm"
              :disabled="!selectedTask"
              @click="createMenuOpen = false; actionMenuOpen = !actionMenuOpen"
            >
              <span class="inline-flex items-center gap-1">Action <ChevronDown class="h-3.5 w-3.5" /></span>
            </ActionButton>
            <div
              v-if="actionMenuOpen && selectedTask"
              class="absolute left-0 mt-1 z-30 w-40 rounded-lg border border-slate-700 bg-slate-900 py-1 shadow-xl text-xs"
            >
              <button
                v-if="!selectedTask.enabled"
                type="button"
                class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
                @click="setSelectedEnabled(true)"
              >
                Enable
              </button>
              <button
                v-else
                type="button"
                class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
                @click="setSelectedEnabled(false)"
              >
                Disable
              </button>
              <button
                type="button"
                class="w-full px-3 py-2 text-left text-slate-200 hover:bg-slate-800"
                @click="openResultsModal()"
              >
                View Result
              </button>
              <div class="my-1 border-t border-slate-800" />
              <button
                type="button"
                class="w-full px-3 py-2 text-left text-rose-400 hover:bg-slate-800"
                :disabled="selectedTask.running"
                @click="deleteSelectedTask()"
              >
                Delete
              </button>
            </div>
          </div>

          <ActionButton size="sm" @click="openSettingsModal()">
            Settings
          </ActionButton>
        </div>

        <ActionButton size="sm" :loading="loading" @click="loadAll()">
          <span class="inline-flex items-center gap-1"><RefreshCw class="h-3.5 w-3.5" /> Refresh</span>
        </ActionButton>
      </div>

      <InlineErrorAlert v-if="err" :message="err" @dismiss="err = null" />
      <div
        v-if="notice"
        class="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-300 flex items-center justify-between"
      >
        <span>{{ notice }}</span>
        <button type="button" class="text-emerald-300/70 hover:text-emerald-200" @click="notice = null"><X class="h-3.5 w-3.5" /></button>
      </div>

      <!-- Task Table -->
      <div class="rounded-xl border border-slate-800 bg-slate-950/50 overflow-hidden">
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="puq-table-head border-b border-slate-800">
              <tr>
                <th class="px-3 py-2.5 w-24">
                  <label class="inline-flex items-center gap-1.5 cursor-pointer select-none">
                    <input
                      type="checkbox"
                      :checked="allEnabledChecked"
                      @change="toggleAllEnabled(($event.target as HTMLInputElement).checked)"
                    />
                    <span>Enabled</span>
                  </label>
                </th>
                <th class="px-3 py-2.5">Task</th>
                <th class="px-3 py-2.5">Type</th>
                <th class="px-3 py-2.5">Action</th>
                <th class="px-3 py-2.5">Next run time</th>
                <th class="px-3 py-2.5">Owner</th>
                <th class="px-3 py-2.5">Last Result</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-800/70">
              <tr
                v-for="t in tasks"
                :key="t.id"
                class="cursor-pointer transition-colors"
                :class="selectedTaskID === t.id ? 'bg-sky-600/20' : 'hover:bg-slate-800/40'"
                @click="selectedTaskID = t.id"
                @dblclick="selectedTaskID = t.id; openEdit(t)"
              >
                <td class="px-3 py-2" @click.stop>
                  <input v-model="enabledDraft[t.id]" type="checkbox" />
                </td>
                <td class="px-3 py-2 font-medium text-slate-100">
                  <div class="flex items-center gap-1.5">
                    <span>{{ t.name }}</span>
                    <span v-if="t.system_builtin" class="rounded px-1.5 py-0.5 text-[10px] bg-slate-800 text-slate-300 border border-slate-700">
                      System
                    </span>
                    <span v-if="t.category === 'triggered'" class="rounded px-1.5 py-0.5 text-[10px] bg-indigo-500/20 text-indigo-300 border border-indigo-500/30">
                      {{ t.trigger_event === 'shutdown' ? 'Shutdown' : 'Boot-up' }}
                    </span>
                  </div>
                </td>
                <td class="px-3 py-2 text-slate-300">{{ taskTypeLabel(t.type) }}</td>
                <td class="px-3 py-2 text-slate-300 max-w-xs truncate" :title="t.action_summary">{{ t.action_summary }}</td>
                <td class="px-3 py-2 font-mono text-slate-300">
                  <span v-if="t.category === 'triggered'">-</span>
                  <span v-else-if="!t.enabled" class="text-slate-500">Disabled</span>
                  <span v-else>{{ t.next_run_at || '-' }}</span>
                </td>
                <td class="px-3 py-2 text-slate-300">{{ t.owner }}</td>
                <td class="px-3 py-2" @click.stop="selectedTaskID = t.id; openResultsModal(t)">
                  <span
                    v-if="t.running"
                    class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium bg-sky-500/20 text-sky-300 border border-sky-500/40"
                  >
                    Running...
                  </span>
                  <button
                    v-else-if="t.last_status === 'completed'"
                    type="button"
                    class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium bg-emerald-500/15 text-emerald-300 border border-emerald-500/30 hover:bg-emerald-500/25"
                  >
                    Normal (0)
                  </button>
                  <button
                    v-else-if="t.last_status === 'failed'"
                    type="button"
                    class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium bg-rose-500/15 text-rose-300 border border-rose-500/30 hover:bg-rose-500/25"
                  >
                    Failed ({{ t.last_exit_code }})
                  </button>
                  <span v-else class="text-slate-500">Never run</span>
                </td>
              </tr>
              <tr v-if="!loading && tasks.length === 0">
                <td colspan="7" class="px-4 py-8 text-center text-slate-400">
                  No tasks configured. Click <strong>Create</strong> to add a scheduled or triggered task.
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div class="flex items-center justify-between border-t border-slate-800 px-3 py-2 text-xs text-slate-400 bg-slate-950/60">
          <span>{{ tasks.length }} {{ tasks.length === 1 ? 'item' : 'items' }}</span>
          <span v-if="settings.save_output_results && settings.save_output_path" class="truncate max-w-sm">
            Saving script output to: <strong class="text-slate-200">{{ settings.save_output_path }}</strong>
          </span>
        </div>
      </div>
    </div>

    <!-- Bottom Apply / Reset footer -->
    <div class="flex items-center justify-end gap-2 pt-2 border-t border-slate-800/80">
      <ActionButton size="sm" :disabled="!enabledDirty || saving" @click="resetEnabledBatch()">
        Reset
      </ActionButton>
      <ActionButton size="sm" variant="primary" :disabled="!enabledDirty || saving" :loading="saving" @click="applyEnabledBatch()">
        Apply
      </ActionButton>
    </div>

    <!-- MODAL: CREATE / EDIT TASK (ref-135..ref-147) -->
    <div v-if="editorOpen" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!saving && (editorOpen = false)">
      <div class="relative w-full max-w-xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="saving" label="Saving task..." />
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">
            {{ editorMode === 'edit' ? `Edit Task — ${taskForm.name}` : `Create task (${taskTypeLabel(taskForm.type)})` }}
          </h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="editorOpen = false"><X class="h-4 w-4" /></button>
        </header>

        <!-- Modal tabs -->
        <div class="flex items-center gap-6 border-b border-slate-800 px-5 bg-slate-950/40">
          <button
            type="button"
            class="py-2.5 border-b-2 font-medium transition-colors"
            :class="editorTab === 'general' ? 'border-sky-500 text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editorTab = 'general'"
          >
            General
          </button>
          <button
            v-if="taskForm.category === 'scheduled'"
            type="button"
            class="py-2.5 border-b-2 font-medium transition-colors"
            :class="editorTab === 'schedule' ? 'border-sky-500 text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editorTab = 'schedule'"
          >
            Schedule
          </button>
          <button
            v-if="taskForm.type !== 'beep_control'"
            type="button"
            class="py-2.5 border-b-2 font-medium transition-colors"
            :class="editorTab === 'settings' ? 'border-sky-500 text-sky-400' : 'border-transparent text-slate-400 hover:text-slate-200'"
            @click="editorTab = 'settings'"
          >
            Task Settings
          </button>
        </div>

        <div class="p-5 space-y-4 max-h-[65vh] overflow-y-auto">
          <InlineErrorAlert v-if="modalErr" :message="modalErr" @dismiss="modalErr = null" />

          <!-- TAB 1: GENERAL -->
          <template v-if="editorTab === 'general'">
            <section class="space-y-3">
              <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">General Settings</h4>
              <div class="grid gap-3 sm:grid-cols-[140px_1fr] items-center">
                <label class="text-slate-300">Task:</label>
                <input v-model="taskForm.name" type="text" maxlength="80" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100" />

                <label class="text-slate-300">User:</label>
                <select
                  v-model="taskForm.owner"
                  :disabled="taskForm.type !== 'user_script'"
                  class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                >
                  <option v-for="u in ownerOptions()" :key="u" :value="u">{{ u }}</option>
                </select>

                <template v-if="taskForm.category === 'triggered'">
                  <label class="text-slate-300">Event:</label>
                  <select v-model="taskForm.trigger_event" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
                    <option value="boot_up">Boot-up</option>
                    <option value="shutdown">Shutdown</option>
                  </select>

                  <label class="text-slate-300">Pre-task:</label>
                  <select v-model="taskForm.pre_task_id" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
                    <option value="">(None)</option>
                    <option v-for="pt in triggeredPreTaskOptions" :key="pt.id" :value="pt.id">{{ pt.name }}</option>
                  </select>
                </template>
              </div>

              <label class="flex items-center gap-2 cursor-pointer pt-1">
                <input v-model="taskForm.enabled" type="checkbox" />
                <span class="text-slate-200">Enabled</span>
              </label>
            </section>

            <!-- Beep Control sits right on General per ref-141 -->
            <section v-if="taskForm.type === 'beep_control'" class="space-y-3 pt-2">
              <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Beep Control</h4>
              <div class="grid gap-3 sm:grid-cols-[180px_1fr] items-center">
                <label class="text-slate-300">Beep duration (seconds):</label>
                <input v-model.number="taskForm.beep_duration_sec" type="number" min="1" max="300" class="w-28 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100" />
              </div>
            </section>
          </template>

          <!-- TAB 2: SCHEDULE (ref-136, ref-139) -->
          <template v-else-if="editorTab === 'schedule'">
            <section class="space-y-3">
              <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Date</h4>
              <div class="space-y-2.5">
                <label class="flex items-center gap-2 cursor-pointer">
                  <input
                    type="radio"
                    name="sched-date-mode"
                    :checked="taskForm.schedule.frequency !== 'once'"
                    @change="taskForm.schedule.frequency = taskForm.schedule.frequency === 'once' ? 'daily' : taskForm.schedule.frequency"
                  />
                  <span class="text-slate-200">Run on the following days</span>
                </label>
                <div class="pl-6 space-y-2.5">
                  <div class="flex items-center gap-3">
                    <span class="text-slate-400 w-20">Repeat:</span>
                    <select
                      :value="taskForm.schedule.frequency === 'once' ? 'daily' : taskForm.schedule.frequency"
                      :disabled="taskForm.schedule.frequency === 'once'"
                      class="w-48 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                      @change="taskForm.schedule.frequency = ($event.target as HTMLSelectElement).value"
                    >
                      <option value="daily">Daily</option>
                      <option value="weekly">Weekly</option>
                      <option value="monthly">Monthly</option>
                    </select>
                  </div>

                  <div v-if="taskForm.schedule.frequency === 'weekly'" class="flex flex-wrap gap-2">
                    <label
                      v-for="wd in WEEKDAY_OPTIONS"
                      :key="wd.val"
                      class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 px-2.5 py-1 cursor-pointer"
                      :class="(taskForm.schedule.weekdays || []).includes(wd.val) ? 'bg-sky-600/25 border-sky-500/60 text-sky-200' : 'text-slate-300'"
                    >
                      <input type="checkbox" :checked="(taskForm.schedule.weekdays || []).includes(wd.val)" @change="toggleWeekday(wd.val)" />
                      <span>{{ wd.label }}</span>
                    </label>
                  </div>

                  <div v-if="taskForm.schedule.frequency === 'monthly'" class="flex items-center gap-3">
                    <span class="text-slate-400 w-20">Day of month:</span>
                    <input
                      v-model.number="taskForm.schedule.day_of_month"
                      type="number"
                      min="1"
                      max="31"
                      class="w-24 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100"
                    />
                  </div>
                </div>

                <label class="flex items-center gap-2 cursor-pointer pt-1">
                  <input
                    type="radio"
                    name="sched-date-mode"
                    :checked="taskForm.schedule.frequency === 'once'"
                    @change="taskForm.schedule.frequency = 'once'"
                  />
                  <span class="text-slate-200">Run on the following date (Do not repeat)</span>
                </label>
                <div class="pl-6 flex items-center gap-3">
                  <span class="text-slate-400 w-20">Start date:</span>
                  <input
                    v-model="taskForm.schedule.run_date"
                    type="date"
                    :disabled="taskForm.schedule.frequency !== 'once'"
                    class="w-48 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                  />
                </div>
              </div>
            </section>

            <section class="space-y-3 pt-2">
              <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Time</h4>
              <div class="grid gap-3 sm:grid-cols-[140px_1fr] items-center">
                <label class="text-slate-300">Start time:</label>
                <input v-model="taskForm.schedule.start_time" type="time" class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100" />
              </div>

              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="taskForm.schedule.repeat_within_day" type="checkbox" />
                <span class="text-slate-200">Continue running within the same day</span>
              </label>

              <div class="pl-6 grid gap-3 sm:grid-cols-[116px_1fr] items-center">
                <span class="text-slate-400">Repeat:</span>
                <select
                  v-model.number="taskForm.schedule.repeat_interval_min"
                  :disabled="!taskForm.schedule.repeat_within_day"
                  class="w-48 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                >
                  <option v-for="iv in REPEAT_INTERVALS" :key="iv.min" :value="iv.min">{{ iv.label }}</option>
                </select>
                <span class="text-slate-400">Last run time:</span>
                <input
                  v-model="taskForm.schedule.last_run_time"
                  type="time"
                  :disabled="!taskForm.schedule.repeat_within_day"
                  class="w-36 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-slate-100 disabled:opacity-50"
                />
              </div>
            </section>
          </template>

          <!-- TAB 3: TASK SETTINGS -->
          <template v-else-if="editorTab === 'settings'">
            <!-- User-defined script (ref-137 / ref-147) -->
            <template v-if="taskForm.type === 'user_script'">
              <section class="space-y-2.5">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Notification</h4>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="taskForm.notify_email" type="checkbox" />
                  <span class="text-slate-200">Send run details by email</span>
                </label>
                <div class="pl-6 space-y-2">
                  <div class="flex items-center gap-3">
                    <span class="text-slate-400 w-16">Email:</span>
                    <input
                      v-model="taskForm.email"
                      type="email"
                      :disabled="!taskForm.notify_email"
                      placeholder="admin@example.com"
                      class="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                    />
                  </div>
                  <label class="flex items-center gap-2 cursor-pointer" :class="!taskForm.notify_email ? 'opacity-50' : ''">
                    <input v-model="taskForm.notify_on_error_only" type="checkbox" :disabled="!taskForm.notify_email" />
                    <span class="text-slate-300">Send run details only when the script terminates abnormally</span>
                  </label>
                </div>
              </section>

              <section class="space-y-2 pt-2">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Run command</h4>
                <div class="text-slate-300">User-defined script</div>
                <textarea
                  v-model="taskForm.script"
                  rows="7"
                  spellcheck="false"
                  placeholder="sh /mnt/volumes/.../job.sh"
                  class="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-100"
                />
              </section>
            </template>

            <!-- Recycle Bin (ref-140) -->
            <template v-else-if="taskForm.type === 'recycle_bin'">
              <section class="space-y-2.5">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Empty Recycle Bin</h4>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="taskForm.recycle_scope" type="radio" value="all" />
                  <span class="text-slate-200">Empty all Recycle Bins</span>
                </label>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="taskForm.recycle_scope" type="radio" value="selected" />
                  <span class="text-slate-200">Empty the Recycle Bin of the below shared folders</span>
                </label>
                <div v-if="taskForm.recycle_scope === 'selected'" class="pl-6 max-h-32 overflow-y-auto rounded-lg border border-slate-800 bg-slate-950/60 p-2 space-y-1">
                  <label v-for="sf in folders" :key="sf.id" class="flex items-center gap-2 cursor-pointer py-0.5">
                    <input
                      type="checkbox"
                      :checked="(taskForm.recycle_folder_ids || []).includes(sf.id)"
                      @change="toggleRecycleFolderChoice(sf.id)"
                    />
                    <span class="text-slate-200">{{ sf.name }}</span>
                    <span v-if="!sf.recycle_bin_enabled" class="text-[11px] text-slate-500">(Recycle Bin disabled)</span>
                  </label>
                  <div v-if="folders.length === 0" class="text-slate-500 py-1">No mounted shared folders available.</div>
                </div>
              </section>

              <section class="space-y-2.5 pt-2">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Retention Policy</h4>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="taskForm.recycle_policy" type="radio" value="delete_all" />
                  <span class="text-slate-200">Delete all files</span>
                </label>
                <label class="flex items-center gap-2 cursor-pointer">
                  <input v-model="taskForm.recycle_policy" type="radio" value="older_than_days" />
                  <span class="text-slate-200">Number of days to retain deleted files:</span>
                  <input
                    v-model.number="taskForm.recycle_retention_days"
                    type="number"
                    min="1"
                    :disabled="taskForm.recycle_policy !== 'older_than_days'"
                    class="w-20 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 font-mono text-slate-100 disabled:opacity-50"
                  />
                </label>
                <div class="space-y-2">
                  <label class="flex items-center gap-2 cursor-pointer">
                    <input v-model="taskForm.recycle_policy" type="radio" value="limit_size_mb" />
                    <span class="text-slate-200">Limit Recycle Bin size (MB):</span>
                    <input
                      v-model.number="taskForm.recycle_max_size_mb"
                      type="number"
                      min="1"
                      :disabled="taskForm.recycle_policy !== 'limit_size_mb'"
                      class="w-24 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 font-mono text-slate-100 disabled:opacity-50"
                    />
                  </label>
                  <div class="pl-6">
                    <select
                      v-model="taskForm.recycle_size_order"
                      :disabled="taskForm.recycle_policy !== 'limit_size_mb'"
                      class="w-56 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
                    >
                      <option value="largest_first">Delete large files first</option>
                      <option value="oldest_first">Delete older files first</option>
                    </select>
                  </div>
                </div>
              </section>
            </template>

            <!-- Service start/stop (ref-145) -->
            <template v-else-if="taskForm.type === 'service'">
              <section class="space-y-3">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">Service action</h4>
                <div class="flex items-center gap-6">
                  <label class="flex items-center gap-2 cursor-pointer">
                    <input v-model="taskForm.service_action" type="radio" value="stop" />
                    <span class="text-slate-200">Stop service</span>
                  </label>
                  <label class="flex items-center gap-2 cursor-pointer">
                    <input v-model="taskForm.service_action" type="radio" value="start" />
                    <span class="text-slate-200">Start service</span>
                  </label>
                </div>

                <div class="rounded-lg border border-slate-800 bg-slate-950/60 overflow-hidden">
                  <table class="w-full text-left text-xs">
                    <thead class="puq-table-head border-b border-slate-800">
                      <tr>
                        <th class="px-3 py-2">Service Name</th>
                        <th class="px-3 py-2 w-24 text-right">Selected</th>
                      </tr>
                    </thead>
                    <tbody class="divide-y divide-slate-800/70">
                      <tr
                        v-for="svcItem in FILE_SERVICE_OPTIONS"
                        :key="svcItem.id"
                        class="hover:bg-slate-800/40 cursor-pointer"
                        @click="toggleServiceChoice(svcItem.id)"
                      >
                        <td class="px-3 py-2 text-slate-200">{{ svcItem.label }}</td>
                        <td class="px-3 py-2 text-right" @click.stop>
                          <input
                            type="checkbox"
                            :checked="(taskForm.services || []).includes(svcItem.id)"
                            @change="toggleServiceChoice(svcItem.id)"
                          />
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </section>
            </template>

            <!-- Integrated System Maintenance -->
            <template v-else-if="isMaintenanceType(taskForm.type)">
              <section class="space-y-3">
                <h4 class="font-semibold text-sky-400 border-b border-slate-800/80 pb-1">System Maintenance Task</h4>
                <div class="grid gap-3 sm:grid-cols-[140px_1fr] items-center">
                  <label class="text-slate-300">Operation:</label>
                  <select v-model="taskForm.type" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
                    <option v-for="mt in MAINTENANCE_TYPES" :key="mt.id" :value="mt.id">{{ mt.label }}</option>
                  </select>

                  <template v-if="taskForm.type !== 'log_rotation' && taskForm.type !== 'app_image_prune' && taskForm.type !== 'app_auto_update'">
                    <label class="text-slate-300">Target:</label>
                    <select v-model="taskForm.target_id" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
                      <option value="all">All pools &amp; mounted Btrfs volumes</option>
                      <option v-for="v in volumes" :key="v.id" :value="v.id">Volume: {{ v.name }}</option>
                      <option v-for="p in pools" :key="p.id" :value="p.id">Pool: {{ p.name }}</option>
                    </select>
                  </template>
                </div>
                <p v-if="taskForm.type === 'app_image_prune'" class="text-[11px] text-slate-400">
                  Prunes unused PUQ App and dangling container images in @puq-docker while preserving active app images and Container Manager (puqnas.scope=user) images.
                </p>
                <p v-else-if="taskForm.type === 'app_auto_update'" class="text-[11px] text-slate-400">
                  Refreshes App Center remote catalogs and updates eligible installed PUQ Apps according to App Center Auto-update settings.
                </p>
                <p v-else class="text-[11px] text-slate-400">
                  Maintenance tasks execute synchronously inside the scheduler worker and record full command output in View Result.
                </p>
              </section>
            </template>
          </template>
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton size="sm" @click="editorOpen = false">Cancel</ActionButton>
          <ActionButton size="sm" variant="primary" :loading="saving" @click="saveTaskModal()">OK</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: GLOBAL SETTINGS (ref-134) -->
    <div v-if="settingsModalOpen" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="!saving && (settingsModalOpen = false)">
      <div class="relative w-full max-w-md rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <WindowLoaderOverlay :loading="saving" label="Saving settings..." />
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">Settings</h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="settingsModalOpen = false"><X class="h-4 w-4" /></button>
        </header>
        <div class="p-5 space-y-3.5">
          <InlineErrorAlert v-if="modalErr" :message="modalErr" @dismiss="modalErr = null" />
          <label class="flex items-center gap-2 cursor-pointer">
            <input v-model="settingsDraft.save_output_results" type="checkbox" />
            <span class="text-slate-200">Save output results</span>
          </label>
          <div class="pl-6 flex items-center gap-3">
            <span class="text-slate-300 shrink-0">Save to:</span>
            <select
              v-model="settingsDraft.save_output_path"
              :disabled="!settingsDraft.save_output_results"
              class="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 disabled:opacity-50"
            >
              <option value="">Select a shared folder...</option>
              <option v-for="sf in folders" :key="sf.id" :value="sf.name">{{ sf.name }}</option>
            </select>
          </div>
          <p class="text-[11px] text-slate-400">
            <span class="text-sky-400 font-medium">Note:</span> This function is applicable to user-defined scripts only.
          </p>
        </div>
        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton size="sm" @click="settingsModalOpen = false">Cancel</ActionButton>
          <ActionButton size="sm" variant="primary" :loading="saving" @click="saveSettingsModal()">OK</ActionButton>
        </footer>
      </div>
    </div>

    <!-- MODAL: VIEW RESULT -->
    <div v-if="resultsModalOpen" class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4" @click.self="resultsModalOpen = false">
      <div class="w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 shadow-2xl overflow-hidden text-xs">
        <header class="flex items-center justify-between border-b border-slate-800 px-5 py-3.5 bg-slate-950/70">
          <h3 class="text-sm font-semibold text-slate-100">
            Execution Result — {{ resultsTask?.name }}
          </h3>
          <button type="button" class="text-slate-400 hover:text-white" @click="resultsModalOpen = false"><X class="h-4 w-4" /></button>
        </header>

        <div class="p-5 space-y-4 max-h-[70vh] overflow-y-auto">
          <InlineErrorAlert v-if="modalErr" :message="modalErr" @dismiss="modalErr = null" />

          <div class="flex items-center justify-between">
            <span class="text-slate-400">Recorded runs (up to 20 latest):</span>
            <div class="flex items-center gap-2">
              <ActionButton size="xs" :disabled="resultsList.length === 0 || resultsLoading" @click="clearTaskResults()">Clear History</ActionButton>
              <ActionButton size="xs" :loading="resultsLoading" @click="refreshResults()">Refresh</ActionButton>
            </div>
          </div>

          <div v-if="resultsList.length === 0" class="rounded-lg border border-slate-800 bg-slate-950/50 p-6 text-center text-slate-400">
            No execution history recorded for this task yet.
          </div>

          <div v-else class="grid gap-4 md:grid-cols-[260px_1fr]">
            <div class="rounded-lg border border-slate-800 bg-slate-950/50 divide-y divide-slate-800 max-h-80 overflow-y-auto">
              <button
                v-for="r in resultsList"
                :key="r.run_id"
                type="button"
                class="w-full px-3 py-2 text-left transition-colors"
                :class="selectedRun?.run_id === r.run_id ? 'bg-sky-600/20' : 'hover:bg-slate-800/50'"
                @click="selectedRunID = r.run_id"
              >
                <div class="flex items-center justify-between gap-2">
                  <span class="font-medium text-slate-200">{{ r.trigger }}</span>
                  <span
                    class="rounded px-1.5 py-0.5 text-[10px] font-medium"
                    :class="r.status === 'completed' ? 'bg-emerald-500/20 text-emerald-300' : r.status === 'running' ? 'bg-sky-500/20 text-sky-300' : 'bg-rose-500/20 text-rose-300'"
                  >
                    {{ r.status }} ({{ r.exit_code }})
                  </span>
                </div>
                <div class="text-[11px] text-slate-400 font-mono mt-0.5">{{ r.started_at }}</div>
              </button>
            </div>

            <div v-if="selectedRun" class="space-y-3">
              <div class="grid gap-2 sm:grid-cols-2 rounded-lg border border-slate-800 bg-slate-950/60 p-3 text-[11px]">
                <div><span class="text-slate-400">Status:</span> <strong class="text-slate-100">{{ selectedRun.status }} (exit {{ selectedRun.exit_code }})</strong></div>
                <div><span class="text-slate-400">Duration:</span> <strong class="text-slate-100 font-mono">{{ selectedRun.duration_ms }} ms</strong></div>
                <div class="sm:col-span-2" v-if="selectedRun.output_file">
                  <span class="text-slate-400">Saved file:</span> <span class="font-mono text-sky-300">{{ selectedRun.output_file }}</span>
                </div>
                <div class="sm:col-span-2 text-rose-300" v-if="selectedRun.error">
                  <span class="text-slate-400">Error:</span> {{ selectedRun.error }}
                </div>
              </div>

              <div>
                <div class="text-[11px] font-semibold text-slate-300 mb-1">Standard output</div>
                <pre class="rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-[11px] text-slate-200 max-h-40 overflow-auto whitespace-pre-wrap">{{ selectedRun.stdout || '(empty)' }}</pre>
              </div>
              <div v-if="selectedRun.stderr">
                <div class="text-[11px] font-semibold text-rose-300 mb-1">Standard error</div>
                <pre class="rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-[11px] text-rose-200 max-h-32 overflow-auto whitespace-pre-wrap">{{ selectedRun.stderr }}</pre>
              </div>
            </div>
          </div>
        </div>

        <footer class="flex justify-end gap-2 border-t border-slate-800 px-5 py-3 bg-slate-950/60">
          <ActionButton size="sm" @click="resultsModalOpen = false">Close</ActionButton>
        </footer>
      </div>
    </div>
  </div>
</template>
