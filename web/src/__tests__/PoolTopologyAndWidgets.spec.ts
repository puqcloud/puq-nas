// SPDX-License-Identifier: GPL-3.0-or-later
import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import PoolTopologyModal from '../components/PoolTopologyModal.vue'
import RemoveStorageModal from '../components/RemoveStorageModal.vue'
import StorageLocationsPanel from '../components/StorageLocationsPanel.vue'
import type { StorageDiskView } from '../desktop/types'

const GIB = 1024 * 1024 * 1024

function makeDisk(name: string, bay: number, gib: number): StorageDiskView {
  return {
    name,
    dev_path: `/dev/${name}`,
    by_path: `/dev/disk/by-path/${name}`,
    path_label: name,
    size_bytes: gib * GIB,
    logical_block_size: 512,
    physical_block_size: 512,
    four_k_native: false,
    bus_type: 'SCSI',
    media_type: 'HDD',
    rotational: true,
    read_only: false,
    is_boot_usb: false,
    model: 'TestDisk',
    vendor: 'QEMU',
    firmware: '1.0',
    serial: `SER-${name}`,
    temp_celsius: 30,
    bay_number: bay,
    status: 'Initialized',
    allocation_role: 'free',
    free_data_bytes: (gib - 12) * GIB,
    in_system_raid: true,
  }
}

describe('PoolTopologyModal & RemoveStorageModal', () => {
  it('renders 3x30G + 3x40G + 3x50G PUQ-HR2 horizontal RAID6 layers and unallocated tail', () => {
    const disks: StorageDiskView[] = [
      makeDisk('sda', 1, 30),
      makeDisk('sdb', 2, 30),
      makeDisk('sdc', 3, 30),
      makeDisk('sdd', 4, 40),
      makeDisk('sde', 5, 40),
      makeDisk('sdf', 6, 40),
      makeDisk('sdg', 7, 50),
      makeDisk('sdh', 8, 50),
      makeDisk('sdi', 9, 50),
    ]

    const wrapper = mount(PoolTopologyModal, {
      global: {
        stubs: { teleport: true },
      },
      props: {
        open: true,
        disks,
        previewDisks: disks,
        raidType: 'puq-hr2',
        poolName: 'Mixed-HR2',
      },
    })

    const text = wrapper.text()
    expect(wrapper.html()).toContain('max-w-none')
    expect(text).toContain('Mixed-HR2 · PUQ-HR2')
    expect(text).toContain('2 Drives (Dual Parity P+Q)')
    expect(text).toContain('Layer 1')
    expect(text).toContain('Layer 2')
    expect(text).toContain('166 GiB')
    expect(text).toContain('30.0 GiB')
    expect(text).toContain('7 Data + 2 Redundancy')
    expect(text).toContain('4 Data + 2 Redundancy')
  })

  it('renders User Home configured-service-off status calmly without broken error alert', async () => {
    const fetchMock = (async () =>
      ({
        ok: true,
        json: async () => ({
          roles: [
            {
              role: 'user_home',
              label: 'User Home',
              description: 'Homes',
              subvolume: '@homes',
              volume_id: 'v1',
              volume_name: 'Volume 1',
              status: 'disabled',
              used_bytes: 0,
              free_bytes: 100 * GIB,
            },
          ],
          volumes: [],
          user_home_enabled: false,
          history: [],
        }),
      }) as Response) as unknown as typeof fetch
    const origFetch = globalThis.fetch
    globalThis.fetch = fetchMock
    try {
      const wrapper = mount(StorageLocationsPanel)
      await new Promise((r) => setTimeout(r, 20))
      const text = wrapper.text()
      expect(text).toContain('Configured (Service Off)')
      expect(text).not.toContain('Assigned volume is disabled')
    } finally {
      globalThis.fetch = origFetch
    }
  })

  it('allows Force Remove on crashed pool even when blocking roles are present', async () => {
    const wrapper = mount(RemoveStorageModal, {
      props: {
        target: { kind: 'pool', id: 'p1', name: 'Crashed Pool', childVolumes: ['vol1'] },
        blockingRoles: [{ role: 'default_apps', label: 'Default Apps', subvolume: '@puq-apps' }],
        isCrashed: true,
      },
    })

    expect(wrapper.text()).toContain('Crashed storage: dependent services will be detached')
    const btn = wrapper.findAll('button').find((b) => b.text().includes('Force Remove'))
    expect(btn).toBeTruthy()
    expect(btn!.attributes('disabled')).toBeUndefined()
  })
})
