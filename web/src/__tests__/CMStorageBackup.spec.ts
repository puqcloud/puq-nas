// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import CMStoragePanel from '../components/container-manager/CMStoragePanel.vue'
import CMBackupPanel from '../components/container-manager/CMBackupPanel.vue'
import CMStorageInspectModal from '../components/container-manager/CMStorageInspectModal.vue'

describe('CMStoragePanel and CMBackupPanel', () => {
  it('renders managed storage pools and emits inspect/setDefault/edit', async () => {
    const wrapper = mount(CMStoragePanel, {
      props: {
        loading: false,
        storages: [
          {
            id: 'cm-default',
            name: 'Default Container Storage',
            type: 'local',
            is_default: true,
            enabled: true,
            content_types: ['projects', 'volumes', 'backup'],
            path: '/mnt/volumes/vol1/@puq-docker-user',
            online: true,
            total_bytes: 100 * 1024 * 1024 * 1024,
            used_bytes: 10 * 1024 * 1024 * 1024,
            free_bytes: 90 * 1024 * 1024 * 1024,
            project_count: 2,
            volume_count: 1,
            backup_count: 3,
            status: 'online',
          },
          {
            id: 'pbs-1',
            name: 'pbs0',
            type: 'pbs',
            is_default: false,
            enabled: true,
            content_types: ['backup'],
            pbs_server: '192.168.131.8:8007',
            pbs_datastore: '1000',
            pbs_namespace: 'puqnas-test',
            online: true,
            total_bytes: 0,
            used_bytes: 0,
            free_bytes: 0,
            project_count: 0,
            volume_count: 0,
            backup_count: 1,
            status: 'online',
          },
        ],
      },
    })

    expect(wrapper.text()).toContain('Default Container Storage')
    expect(wrapper.text()).toContain('192.168.131.8:8007/1000 (ns:puqnas-test)')

    const inspectBtns = wrapper.findAll('button').filter((b) => b.text().includes('Inspect'))
    expect(inspectBtns.length).toBeGreaterThan(0)
    await inspectBtns[0].trigger('click')
    expect(wrapper.emitted('inspect')).toBeTruthy()
  })

  it('switches between Backup Schedule Jobs and All Backups tabs in CMBackupPanel', async () => {
    const wrapper = mount(CMBackupPanel, {
      props: {
        loading: false,
        projects: [{ id: 'p-1', name: 'nginx-stack' }],
        storages: [],
        backups: [
          {
            id: 'bkp-1',
            backup_uri: '/mnt/pool/backups/bkp-1.tar.zst',
            project_id: 'p-1',
            project_name: 'nginx-stack',
            storage_id: 'cm-default',
            storage_name: 'Default Pool',
            storage_type: 'local',
            format: 'tar.zst',
            size_bytes: 4096,
            protected: false,
            created_at: '2026-12-28T20:00:00Z',
          },
        ],
        jobs: [
          {
            id: 'job-1',
            name: 'Nightly Backup',
            enabled: true,
            all_projects: true,
            storage_id: 'cm-default',
            consistency_mode: 'stop',
            include_images: false,
            schedule_type: 'daily',
            schedule_time: '03:00',
            weekday: 0,
            retention: { keep_last: 7, keep_daily: 0, keep_weekly: 0, keep_monthly: 0 },
          },
        ],
      },
    })

    expect(wrapper.text()).toContain('Nightly Backup')
    expect(wrapper.text()).toContain('Keep last 7')

    const backupsTab = wrapper.findAll('button').find((b) => b.text().includes('All Backups'))
    expect(backupsTab).toBeTruthy()
    await backupsTab!.trigger('click')

    expect(wrapper.text()).toContain('nginx-stack')
    expect(wrapper.text()).toContain('tar.zst')
  })

  it('shows only Backups tab on PBS pools from frame 0 in CMStorageInspectModal', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        json: async () => ({
          pool: { id: 'pbs-1', name: 'pbs', type: 'pbs', content_types: ['backup'] },
          projects: [],
          volumes: [],
          data_dirs: [],
          backups: [],
          orphans: [],
        }),
      }),
    )

    const wrapper = mount(CMStorageInspectModal, {
      props: {
        open: true,
        pool: {
          id: 'pbs-1',
          name: 'pbs',
          type: 'pbs',
          is_default: false,
          enabled: true,
          content_types: ['backup'],
          online: true,
          total_bytes: 0,
          used_bytes: 0,
          free_bytes: 0,
          project_count: 0,
          volume_count: 0,
          backup_count: 0,
          status: 'online',
        },
        storages: [],
      },
      global: {
        stubs: {
          Teleport: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('Backups')
    expect(wrapper.text()).not.toContain('Projects (')
    expect(wrapper.text()).not.toContain('Quota Volumes (')
    expect(wrapper.text()).not.toContain('Orphans (')
  })
})
