import { reactive } from 'vue'
import { allocateGlobalTopZ } from './useWindowManager'

export interface VMDetailWindowEntry {
  id: string
  appId: 'virtual-machine-manager'
  vmUuid: string
  title: string
  initialTab: string
  x: number
  y: number
  w: number
  h: number
  zIndex: number
  minimized: boolean
  maximized: boolean
  minWidth: number
  minHeight: number
  maximizable: boolean
  resizable: boolean
}

const state = reactive<{
  windows: VMDetailWindowEntry[]
}>({
  windows: [],
})

export function useVMDetailWindows() {
  function openVMWindow(vmUuid: string, vmName?: string, initialTab?: string, zAlloc?: () => number) {
    const existing = state.windows.find((w) => w.vmUuid === vmUuid)
    const alloc = () => (zAlloc ? zAlloc() : allocateGlobalTopZ())
    if (existing) {
      existing.minimized = false
      existing.zIndex = alloc()
      if (vmName) existing.title = vmName
      if (initialTab) existing.initialTab = initialTab
      queueMicrotask(() => {
        existing.zIndex = alloc()
      })
      return
    }
    const offset = (state.windows.length % 5) * 26
    const innerW = typeof window !== 'undefined' ? window.innerWidth : 1280
    const innerH = typeof window !== 'undefined' ? window.innerHeight : 760
    const w = Math.min(1040, Math.max(760, innerW - 120))
    const h = Math.min(680, Math.max(500, innerH - 100))
    const entry: VMDetailWindowEntry = {
      id: `vm-detail-${vmUuid}`,
      appId: 'virtual-machine-manager',
      vmUuid,
      title: vmName || 'Virtual Machine',
      initialTab: initialTab || 'summary',
      x: Math.max(24, 90 + offset),
      y: Math.max(20, 46 + offset),
      w,
      h,
      zIndex: alloc(),
      minimized: false,
      maximized: false,
      minWidth: 760,
      minHeight: 500,
      maximizable: true,
      resizable: true,
    }
    state.windows.push(entry)
    queueMicrotask(() => {
      entry.zIndex = alloc()
    })
  }

  function closeVMWindow(vmUuid: string) {
    const idx = state.windows.findIndex((w) => w.vmUuid === vmUuid)
    if (idx >= 0) state.windows.splice(idx, 1)
  }

  function updateVMWindowTitle(vmUuid: string, title: string) {
    const w = state.windows.find((x) => x.vmUuid === vmUuid)
    if (w && title && w.title !== title) {
      w.title = title
    }
  }

  function focusVMWindow(vmUuid: string, zAlloc?: () => number) {
    const w = state.windows.find((x) => x.vmUuid === vmUuid)
    if (w) {
      w.minimized = false
      w.zIndex = zAlloc ? zAlloc() : allocateGlobalTopZ()
    }
  }

  function minimizeVMWindow(vmUuid: string) {
    const w = state.windows.find((x) => x.vmUuid === vmUuid)
    if (w) w.minimized = true
  }

  function maximizeVMWindow(vmUuid: string) {
    const w = state.windows.find((x) => x.vmUuid === vmUuid)
    if (w) w.maximized = !w.maximized
  }

  function moveVMWindow(vmUuid: string, x: number, y: number) {
    const w = state.windows.find((item) => item.vmUuid === vmUuid)
    if (w) {
      w.x = x
      w.y = y
    }
  }

  function resizeVMWindow(vmUuid: string, width: number, height: number) {
    const w = state.windows.find((item) => item.vmUuid === vmUuid)
    if (w) {
      w.w = Math.max(w.minWidth, width)
      w.h = Math.max(w.minHeight, height)
    }
  }

  function closeAllVMWindows() {
    state.windows.splice(0, state.windows.length)
  }

  return {
    vmWindows: state.windows,
    openVMWindow,
    closeVMWindow,
    updateVMWindowTitle,
    closeAllVMWindows,
    focusVMWindow,
    minimizeVMWindow,
    maximizeVMWindow,
    moveVMWindow,
    resizeVMWindow,
  }
}
