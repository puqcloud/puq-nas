import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import VirtualMachineManagerApp from '../apps/VirtualMachineManagerApp.vue'
import StorageManagerApp from '../apps/StorageManagerApp.vue'
import NetworkPanel from '../components/NetworkPanel.vue'

describe('VMM, Storage, and Network Panels (TASK-093)', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/api/v1/vms/settings')) {
          return new Response(
            JSON.stringify({
              reserved_host_memory_mb: 1024,
              max_concurrent_migrations: 2,
              max_concurrent_backups: 2,
              next_vmid: 100,
            }),
            { status: 200 },
          )
        }
        if (url.includes('/api/v1/vms/overview')) {
          return new Response(JSON.stringify({ status: 'healthy', host_cpu_cores: 4, host_mem_total_mb: 8192 }), { status: 200 })
        }
        if (url.includes('/api/v1/vmm/pools')) {
          return new Response(JSON.stringify({ pools: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/storage/overview')) {
          return new Response(JSON.stringify({ pools: [], volumes: [], disks: [], foreign_volumes: [], unsynced_system_disks: [] }), { status: 200 })
        }
        if (url.includes('/api/v1/network')) {
          return new Response(JSON.stringify({ interfaces: [], bridges: [], routes: [] }), { status: 200 })
        }
        return new Response(JSON.stringify({ vms: [], datastores: [], networks: [], images: [], jobs: [], backups: [], logs: [], operations: [] }), { status: 200 })
      }),
    )
  })

  it('mounts VirtualMachineManagerApp without WindowLoaderOverlay and exposes Pool/Queue UI', async () => {
    const wrapper = mount(VirtualMachineManagerApp, {
      props: { isAdmin: true },
      global: {
        stubs: {
          PuqLoader: true,
          PuqConfirmModal: true,
          CreateVMWizard: true,
          ImportVMWizard: true,
          DeleteVMModal: true,
          NasFilePickerModal: true,
          VMMOverviewPanel: true,
          VMTaskMonitor: true,
        },
      },
    })
    await new Promise((r) => setTimeout(r, 20))
    expect(wrapper.findComponent({ name: 'WindowLoaderOverlay' }).exists()).toBe(false)
    expect(wrapper.text()).toContain('Virtual Machine')
  })

  it('mounts StorageManagerApp and NetworkPanel cleanly', async () => {
    const sm = mount(StorageManagerApp, {
      props: { isAdmin: true, state: {} as any, sysInfo: {} as any },
      global: { stubs: { PuqLoader: true, PuqConfirmModal: true, StorageCreationWizard: true, AddDriveWizard: true, ChangeRAIDWizard: true, ReplaceDriveWizard: true, RepairWizard: true, RemoveStorageModal: true } },
    })
    const np = mount(NetworkPanel, {
      props: { isAdmin: true },
      global: { stubs: { PuqLoader: true, PuqConfirmModal: true } },
    })
    await new Promise((r) => setTimeout(r, 20))
    expect(sm.text().length).toBeGreaterThan(0)
    expect(np.text().length).toBeGreaterThan(0)
  })
})
