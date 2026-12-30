import { describe, it, expect } from 'vitest'
import { mount } from '@vue/test-utils'
import PuqLoader from '../components/PuqLoader.vue'
import { formatBytes, formatRate, formatDuration, formatPercent } from '../utils/format'

describe('PuqLoader & format helpers', () => {
  it('renders crisp vector SVG spinner for compact sizes (<48px)', () => {
    const sm = mount(PuqLoader, { props: { variant: 'spinner', size: 'xs' } })
    expect(sm.find('svg').exists()).toBe(true)
    expect(sm.find('img').exists()).toBe(false)

    const xl = mount(PuqLoader, { props: { variant: 'spinner', size: 'xl' } })
    expect(xl.find('img').exists()).toBe(true)
    expect(xl.find('svg').exists()).toBe(false)
  })

  it('formats bytes, rates, durations, and percentages consistently', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(1536)).toBe('1.5 KiB')
    expect(formatRate(2048)).toBe('2.0 KiB/s')
    expect(formatDuration(125)).toBe('2m 5s')
    expect(formatPercent(142)).toBe('100%')
  })
})
