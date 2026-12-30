<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { AlertTriangle, ExternalLink, X } from 'lucide-vue-next'
import WindowLoaderOverlay from './WindowLoaderOverlay.vue'
import InlineErrorAlert from './InlineErrorAlert.vue'

export interface RemoveStorageTarget {
  kind: 'pool' | 'volume'
  id: string
  name: string
  childVolumes?: string[]
}

export interface BlockingSystemRole {
  role: string
  label: string
  subvolume: string
  volume_id?: string
  volume_name?: string
}

const props = defineProps<{
  target: RemoveStorageTarget | null
  blockingRoles?: BlockingSystemRole[]
  isCrashed?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'removed', message: string): void
  (e: 'open-storage-locations'): void
}>()

const hasBlockingRoles = computed(() => (props.blockingRoles?.length ?? 0) > 0)
const canForceRemoveCrashed = computed(() => Boolean(props.isCrashed))

const step = ref<1 | 2 | 3>(1)
const password = ref('')
const removing = ref(false)
const errMsg = ref<string | null>(null)
const invalidPassword = ref(false)
const passwordInputRef = ref<HTMLInputElement | null>(null)

watch(
  () => props.target,
  (val) => {
    if (val) {
      step.value = 1
      password.value = ''
      removing.value = false
      errMsg.value = null
      invalidPassword.value = false
    }
  },
)

async function advanceFromStep1() {
  if (!props.target) return
  if (props.target.kind === 'pool' && (!props.target.childVolumes || props.target.childVolumes.length === 0)) {
    step.value = 3
    await nextTick()
    passwordInputRef.value?.focus()
    return
  }
  step.value = 2
}

async function advanceToPasswordStep() {
  step.value = 3
  errMsg.value = null
  invalidPassword.value = false
  await nextTick()
  passwordInputRef.value?.focus()
}

async function submitPasswordAndRemove() {
  if (!props.target || removing.value) return
  errMsg.value = null
  invalidPassword.value = false

  if (!password.value) {
    errMsg.value = 'Please enter the password of your account to continue.'
    invalidPassword.value = true
    return
  }

  removing.value = true
  try {
    const url =
      props.target.kind === 'volume'
        ? `/api/v1/storage/volumes/${encodeURIComponent(props.target.id)}?async=1`
        : `/api/v1/storage/pools/${encodeURIComponent(props.target.id)}?async=1`

    const body: Record<string, unknown> = {
      confirm_password: password.value,
    }
    if (props.target.kind === 'pool') {
      body.cascade_volumes = true
    }
    if (canForceRemoveCrashed.value) {
      body.force = true
    }

    const res = await fetch(url, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const payload = (await res.json()) as { error?: string; field?: string }
    if (!res.ok) {
      if (payload.field === 'password' || res.status === 403) {
        invalidPassword.value = true
      }
      throw new Error(payload.error || `Failed to remove ${props.target.kind} (HTTP ${res.status})`)
    }

    const label =
      res.status === 202
        ? `${props.target.kind === 'volume' ? 'Volume' : 'Storage Pool'} "${props.target.name}" removal queued in background.`
        : `${props.target.kind === 'volume' ? 'Volume' : 'Storage Pool'} "${props.target.name}" removed cleanly.`
    emit('removed', label)
  } catch (err) {
    errMsg.value = err instanceof Error ? err.message : 'Removal failed'
  } finally {
    removing.value = false
  }
}
</script>

<template>
  <div
    v-if="target"
    class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 backdrop-blur-[1px] p-4"
    @click.self="!removing && emit('close')"
  >
    <div
      class="relative w-full max-w-md rounded-2xl border shadow-2xl overflow-hidden"
      style="background-color: var(--puq-bg-window); border-color: var(--puq-border-strong); color: var(--puq-text);"
    >
      <WindowLoaderOverlay
        :loading="removing"
        :label="target.kind === 'volume' ? 'Removing volume &amp; wiping LUKS2 mapping...' : 'Removing storage pool...'"
      />

      <!-- Step 1: Initial Warning -->
      <div v-if="step === 1" class="p-6 space-y-4">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">
            Remove {{ target.kind === 'volume' ? target.name : target.name }}
          </h3>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
            <X class="h-4 w-4" />
          </button>
        </div>
        <p class="text-xs leading-relaxed">
          <strong class="text-[#0077e6]">Note:</strong> Do not shut down the system before the removal is complete.
        </p>
        <div
          v-if="hasBlockingRoles"
          class="rounded-xl border border-rose-500/40 bg-rose-500/10 p-3.5 text-xs space-y-2"
        >
          <div class="flex items-start gap-2 font-semibold text-rose-400">
            <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
            <span>{{ canForceRemoveCrashed ? 'Crashed storage: dependent services will be detached' : 'Removal blocked: active system folders assigned' }}</span>
          </div>
          <p class="leading-relaxed" style="color: var(--puq-text-muted);">
            <template v-if="canForceRemoveCrashed">
              This {{ target.kind === 'volume' ? 'volume' : 'storage pool' }} is crashed or read-only. Force removal will detach these system storage locations, stop dependent workloads, and clean up metadata:
            </template>
            <template v-else>
              This {{ target.kind === 'volume' ? 'volume' : 'storage pool' }} hosts critical system storage locations. Migrate them to another healthy volume or explicitly disable &amp; detach them in <strong>Control Panel &rarr; Storage Locations</strong> before removing:
            </template>
          </p>
          <ul class="space-y-1 font-mono text-[11px] pl-1">
            <li v-for="r in blockingRoles" :key="r.role">
              &bull; {{ r.label }} ({{ r.subvolume }})<span v-if="r.volume_name"> — {{ r.volume_name }}</span>
            </li>
          </ul>
        </div>
        <div
          v-else-if="canForceRemoveCrashed"
          class="rounded-xl border border-amber-500/40 bg-amber-500/10 p-3.5 text-xs space-y-1"
        >
          <div class="flex items-start gap-2 font-semibold text-amber-400">
            <AlertTriangle class="h-4 w-4 shrink-0 mt-0.5" />
            <span>Force Removal Mode</span>
          </div>
          <p class="leading-relaxed" style="color: var(--puq-text-muted);">
            This {{ target.kind === 'volume' ? 'volume' : 'storage pool' }} is crashed or unrecoverable. Force removal will clean up broken mounts, LVM/MD metadata, and orphaned references.
          </p>
        </div>
        <div class="flex flex-wrap justify-end gap-2.5 pt-2">
          <button
            v-if="hasBlockingRoles"
            type="button"
            class="inline-flex items-center gap-1.5 rounded-full bg-[#0077e6] px-4 py-1.5 text-xs font-semibold text-white hover:bg-[#0066cc] cursor-pointer"
            @click="emit('open-storage-locations'); emit('close')"
          >
            <ExternalLink class="h-3.5 w-3.5" />
            Open Storage Locations
          </button>
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="emit('close')"
          >
            Cancel
          </button>
          <button
            type="button"
            :disabled="hasBlockingRoles && !canForceRemoveCrashed"
            class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
            @click="advanceFromStep1"
          >
            {{ canForceRemoveCrashed ? 'Force Remove' : 'Remove' }}
          </button>
        </div>
      </div>

      <!-- Step 2: Impact / Child Volumes Confirmation -->
      <div v-else-if="step === 2" class="p-6 space-y-4">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold">
            Are you sure you want to remove {{ target.name }}?
          </h3>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
            <X class="h-4 w-4" />
          </button>
        </div>
        <div class="text-xs space-y-2 leading-relaxed" style="color: var(--puq-text-muted);">
          <p>If you choose to continue, all encrypted data on the following items will be permanently erased:</p>
          <div
            v-if="target.kind === 'pool' && target.childVolumes && target.childVolumes.length > 0"
            class="rounded-xl border p-3 space-y-1 font-mono text-[11px]"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border); color: var(--puq-text);"
          >
            <div v-for="cv in target.childVolumes" :key="cv">&bull; Volume: {{ cv }} (LUKS2 + Btrfs)</div>
          </div>
          <div
            v-else
            class="rounded-xl border p-3 text-[11px]"
            style="background-color: var(--puq-bg-muted); border-color: var(--puq-border); color: var(--puq-text);"
          >
            All Btrfs subvolumes, snapshots, shared folders, and container data stored on <strong>{{ target.name }}</strong>.
          </div>
        </div>
        <div class="flex justify-end gap-2.5 pt-2">
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="emit('close')"
          >
            Cancel
          </button>
          <button
            type="button"
            class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] cursor-pointer"
            @click="advanceToPasswordStep"
          >
            Erase All Data
          </button>
        </div>
      </div>

      <!-- Step 3: Enter Password -->
      <form v-else @submit.prevent="submitPasswordAndRemove">
        <div
          class="flex items-center justify-between border-b px-5 py-3.5"
          style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
        >
          <h3 class="text-sm font-semibold">Enter Password</h3>
          <button type="button" class="rounded p-1 hover:bg-black/5 cursor-pointer" style="color: var(--puq-text-muted);" @click="emit('close')">
            <X class="h-4 w-4" />
          </button>
        </div>

        <div class="p-5 space-y-3.5 text-xs">
          <p style="color: var(--puq-text-muted);">
            Please enter the password of your account to continue removing <strong>{{ target.name }}</strong>.
          </p>

          <InlineErrorAlert :message="errMsg" />

          <div class="grid grid-cols-[80px_1fr] items-center gap-3">
            <label for="puq-remove-confirm-pass" class="font-medium">Password:</label>
            <input
              id="puq-remove-confirm-pass"
              ref="passwordInputRef"
              v-model="password"
              type="password"
              autocomplete="current-password"
              class="w-full rounded-lg border px-3 py-2 focus:outline-none focus:ring-2"
              :class="invalidPassword ? 'border-rose-500 ring-rose-500/20' : 'focus:border-[#0077e6] focus:ring-[#0077e6]/20'"
              :style="{
                backgroundColor: 'var(--puq-bg-muted)',
                borderColor: invalidPassword ? '#ef4444' : 'var(--puq-border-strong)',
                color: 'var(--puq-text)',
              }"
            />
          </div>
        </div>

        <div
          class="flex justify-end gap-2.5 border-t px-5 py-3.5"
          style="background-color: var(--puq-bg-titlebar); border-color: var(--puq-border);"
        >
          <button
            type="button"
            class="rounded-full border px-4 py-1.5 text-xs font-medium hover:bg-black/5 cursor-pointer"
            style="border-color: var(--puq-border-strong);"
            @click="emit('close')"
          >
            Cancel
          </button>
          <button
            type="submit"
            :disabled="removing"
            class="rounded-full bg-[#cc2929] px-5 py-1.5 text-xs font-semibold text-white hover:bg-[#b52222] disabled:opacity-50 cursor-pointer"
          >
            Submit
          </button>
        </div>
      </form>
    </div>
  </div>
</template>
