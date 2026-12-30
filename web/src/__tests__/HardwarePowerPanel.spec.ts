import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import HardwarePowerPanel from '../components/HardwarePowerPanel.vue'
import PowerStateOverlay from '../components/PowerStateOverlay.vue'

describe('HardwarePowerPanel (TASK-042)', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/api/v1/system/hardware-power')) {
          return new Response(
            JSON.stringify({
              config: {
                wol_enabled_interfaces: [],
                internal_hdd_spindown_min: 0,
                external_hdd_spindown_min: 0,
                led_brightness: {},
                power_recovery_mode: 'last_state',
                beep: { muted: false, system_boot: false, storage_degraded: true, thermal_critical: true, ups_on_battery: true },
                power_schedule: [],
                ups: { enabled: false, mode: 'disabled', ups_name: 'ups', safe_mode_policy: 'low_battery', safe_mode_wait_sec: 300, shutdown_ups_on_safe_mode: false, network_server_enabled: false },
              },
              nics: [],
              leds: [],
              hibernation: { internal_eligible_hdd_count: 0, external_eligible_hdd_count: 0, flash_protected_count: 0, active_sync_paused: false },
            }),
            { status: 200 },
          )
        }
        return new Response(JSON.stringify({ capabilities: { platform: 'Test', detected_backend: 'read-only', zones: [] }, sensors: { temperatures: [], fans: [], power: [], voltages: [], psus: [] }, zones: [] }), { status: 200 })
      }),
    )
  })

  it('renders General, Power Schedule, and UPS (NUT) tabs', async () => {
    const wrapper = mount(HardwarePowerPanel, {
      global: { stubs: { PuqModal: true, WindowLoaderOverlay: true, ActionButton: true, InlineErrorAlert: true } },
    })
    await new Promise((r) => setTimeout(r, 20))
    expect(wrapper.text()).toContain('Power Schedule')
    expect(wrapper.text()).toContain('UPS (NUT)')
  })

  it('renders 10:00 countdown and full-screen z-[9999] lock in PowerStateOverlay', () => {
    const wrapper = mount(PowerStateOverlay, {
      props: {
        mode: 'restarting',
        hostname: 'hp-zbook',
        remainingSeconds: 600,
        statusNote: 'Waiting for system reboot...',
      },
      global: {
        stubs: {
          Teleport: true,
        },
      },
    })
    expect(wrapper.text()).toContain('10:00')
    expect(wrapper.text()).toContain('Restarting hp-zbook')
    expect(wrapper.html()).toContain('z-[9999]')
  })
})
