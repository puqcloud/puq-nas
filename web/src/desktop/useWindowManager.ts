import { ref } from 'vue'
import type { AppId, DesktopAppDef, WindowState } from './types'

export const DESKTOP_APPS: DesktopAppDef[] = [
  {
    id: 'control-panel',
    title: 'Control Panel',
    subtitle: 'System, network, updates & file sharing settings',
    accent: 'from-sky-500 to-blue-600',
    defaultWidth: 960,
    defaultHeight: 620,
  },
  {
    id: 'storage-manager',
    title: 'Storage Manager',
    subtitle: 'Physical disks, PUQ-HR1 RAID pools & Btrfs volumes',
    accent: 'from-emerald-500 to-teal-600',
    defaultWidth: 940,
    defaultHeight: 600,
  },
  {
    id: 'resource-monitor',
    title: 'Resource Monitor',
    subtitle: 'Live CPU, memory, swap & network telemetry',
    accent: 'from-indigo-500 to-violet-600',
    defaultWidth: 880,
    defaultHeight: 580,
  },
  {
    id: 'file-manager',
    title: 'File Manager',
    subtitle: 'Browse shared folders & Btrfs snapshots',
    accent: 'from-amber-500 to-orange-600',
    defaultWidth: 820,
    defaultHeight: 540,
  },
  {
    id: 'app-center',
    title: 'App Center',
    subtitle: 'Curated containerized PUQ Apps',
    accent: 'from-cyan-500 to-sky-600',
    defaultWidth: 1060,
    defaultHeight: 660,
  },
  {
    id: 'container-manager',
    title: 'Container Manager',
    subtitle: 'User Docker containers, stacks & images',
    accent: 'from-blue-500 to-indigo-600',
    defaultWidth: 1100,
    defaultHeight: 680,
  },
  {
    id: 'virtual-machine-manager',
    title: 'Virtual Machine Manager',
    subtitle: 'KVM/QEMU virtual machines, networks & backups',
    accent: 'from-cyan-500 to-indigo-600',
    defaultWidth: 1140,
    defaultHeight: 720,
  },
  {
    id: 'log-center',
    title: 'Log Center',
    subtitle: 'Audit, auth & storage system logs',
    accent: 'from-slate-500 to-slate-700',
    defaultWidth: 820,
    defaultHeight: 540,
  },
  {
    id: 'personal',
    title: 'Personal',
    subtitle: 'Account, 2FA, theme & desktop preferences',
    accent: 'from-sky-500 to-indigo-600',
    defaultWidth: 780,
    defaultHeight: 580,
    inMainMenu: false,
    minWidth: 540,
    minHeight: 400,
    defaultPosition: 'center',
  },
  {
    id: 'notifications',
    title: 'Notifications',
    subtitle: 'System notification history & filters',
    accent: 'from-amber-500 to-rose-600',
    defaultWidth: 880,
    defaultHeight: 560,
    inMainMenu: false,
    minWidth: 560,
    minHeight: 380,
    defaultPosition: 'center',
  },
  {
    id: 'file-tasks',
    title: 'File Task Monitor',
    subtitle: 'Uploads, downloads & background file jobs',
    accent: 'from-sky-500 to-cyan-600',
    defaultWidth: 820,
    defaultHeight: 540,
    inMainMenu: false,
    minWidth: 680,
    minHeight: 360,
    defaultPosition: 'top-right',
  },
  {
    id: 'docker-tasks',
    title: 'Container Task Monitor',
    subtitle: 'Compose, virtual disk & image background tasks',
    accent: 'from-blue-500 to-cyan-600',
    defaultWidth: 820,
    defaultHeight: 540,
    inMainMenu: false,
    minWidth: 680,
    minHeight: 360,
    defaultPosition: 'top-right',
  },
  {
    id: 'vm-tasks',
    title: 'VM Task Monitor',
    subtitle: 'Backups, restores, snapshots & background VM tasks',
    accent: 'from-indigo-500 to-blue-600',
    defaultWidth: 820,
    defaultHeight: 540,
    inMainMenu: false,
    minWidth: 680,
    minHeight: 360,
    defaultPosition: 'top-right',
  },
  {
    id: 'system-tasks',
    title: 'Task Monitor',
    subtitle: 'Storage, apps, backup & system background tasks',
    accent: 'from-sky-500 to-blue-600',
    defaultWidth: 820,
    defaultHeight: 540,
    inMainMenu: false,
    minWidth: 680,
    minHeight: 360,
    defaultPosition: 'top-right',
  },
  {
    id: 'about',
    title: 'About PUQ-NAS',
    subtitle: 'OS version, active A/B slot & GPLv3 license',
    accent: 'from-blue-600 to-sky-500',
    defaultWidth: 460,
    defaultHeight: 340,
    inMainMenu: false,
    minWidth: 400,
    minHeight: 290,
    maximizable: false,
    resizable: false,
    defaultPosition: 'center',
  },
  {
    id: 'web-shell',
    title: 'NAS Web Shell',
    subtitle: 'Interactive host root console over HTTPS',
    accent: 'from-slate-700 to-slate-900',
    defaultWidth: 920,
    defaultHeight: 560,
    inMainMenu: false,
    minWidth: 560,
    minHeight: 360,
    defaultPosition: 'center',
  },
]

export function getAppDef(appId: AppId): DesktopAppDef {
  return DESKTOP_APPS.find((a) => a.id === appId) || DESKTOP_APPS[0]
}

let globalTopZ = 30

export function allocateGlobalTopZ(): number {
  globalTopZ += 1
  return globalTopZ
}

export function useWindowManager() {
  const windows = ref<WindowState[]>([])

  function allocateTopZ(): number {
    return allocateGlobalTopZ()
  }

  function openApp(appId: AppId, section?: string) {
    const existing = windows.value.find((w) => w.appId === appId)
    if (existing) {
      existing.minimized = false
      if (section) {
        existing.section = section
      }
      focusWindow(existing.id)
      return
    }

    const def = getAppDef(appId)
    const idx = windows.value.length
    const innerW = typeof window !== 'undefined' ? window.innerWidth : 1280
    const innerH = typeof window !== 'undefined' ? window.innerHeight : 720
    const minW = def.minWidth ?? 520
    const minH = def.minHeight ?? 360
    const maxW = appId.endsWith('-tasks') ? Math.max(minW, innerW - 48) : Math.max(minW, innerW - 360)
    const maxH = Math.max(minH, innerH - 90)
    const w = Math.min(def.defaultWidth, maxW)
    const h = Math.min(def.defaultHeight, maxH)
    const offset = (idx % 5) * 28

    let x = 140 + offset
    let y = 28 + offset
    if (def.defaultPosition === 'top-right') {
      x = Math.max(24, innerW - w - 24)
      y = 16
    } else if (def.defaultPosition === 'center') {
      x = Math.max(24, Math.round((innerW - w) / 2))
      y = Math.max(20, Math.round((innerH - h - 44) / 2))
    }

    windows.value.push({
      id: `${appId}-${Date.now()}`,
      appId,
      title: def.title,
      x,
      y,
      w,
      h,
      zIndex: allocateTopZ(),
      minimized: false,
      maximized: false,
      section,
      minWidth: minW,
      minHeight: minH,
      maximizable: def.maximizable !== false,
      resizable: def.resizable !== false,
    })
  }

  function focusWindow(id: string) {
    const win = windows.value.find((w) => w.id === id)
    if (!win) return
    win.zIndex = allocateTopZ()
    win.minimized = false
  }

  function minimizeWindow(id: string) {
    const win = windows.value.find((w) => w.id === id)
    if (win) win.minimized = true
  }

  function toggleMaximize(id: string) {
    const win = windows.value.find((w) => w.id === id)
    if (win) {
      if (win.maximizable === false) return
      win.maximized = !win.maximized
      focusWindow(id)
    }
  }

  function closeWindow(id: string) {
    windows.value = windows.value.filter((w) => w.id !== id)
  }

  function moveWindow(id: string, x: number, y: number) {
    const win = windows.value.find((w) => w.id === id)
    if (win) {
      const innerW = typeof window !== 'undefined' ? window.innerWidth : 1280
      const innerH = typeof window !== 'undefined' ? window.innerHeight : 720
      const minX = Math.min(0, -(win.w - 96))
      const maxX = Math.max(0, innerW - 96)
      const maxY = Math.max(0, innerH - 84)
      win.x = Math.min(maxX, Math.max(minX, x))
      win.y = Math.min(maxY, Math.max(0, y))
    }
  }

  function resizeWindow(id: string, w: number, h: number) {
    const win = windows.value.find((winItem) => winItem.id === id)
    if (win) {
      if (win.resizable === false) return
      win.w = Math.max(win.minWidth ?? 520, w)
      win.h = Math.max(win.minHeight ?? 360, h)
    }
  }

  function setWindowSection(id: string, section: string) {
    const win = windows.value.find((w) => w.id === id)
    if (win) win.section = section
  }

  return {
    windows,
    allocateTopZ,
    openApp,
    focusWindow,
    minimizeWindow,
    toggleMaximize,
    closeWindow,
    moveWindow,
    resizeWindow,
    setWindowSection,
  }
}
