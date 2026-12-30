// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, it, expect } from 'vitest'
import { DESKTOP_APPS } from '../desktop/useWindowManager'

describe('Task Monitor Window Uniform Sizing', () => {
  it('sets all task monitor windows to uniform wide dimensions (820x540, min 680x360)', () => {
    const taskIds = ['file-tasks', 'docker-tasks', 'vm-tasks', 'system-tasks'] as const
    for (const id of taskIds) {
      const def = DESKTOP_APPS.find((a) => a.id === id)
      expect(def, `missing app def for ${id}`).toBeTruthy()
      expect(def?.defaultWidth).toBe(820)
      expect(def?.defaultHeight).toBe(540)
      expect(def?.minWidth).toBe(680)
      expect(def?.minHeight).toBe(360)
      expect(def?.defaultPosition).toBe('top-right')
    }
  })
})
