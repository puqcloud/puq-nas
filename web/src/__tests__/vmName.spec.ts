// SPDX-License-Identifier: GPL-3.0-or-later
import { describe, expect, it } from 'vitest'
import { sanitizeVMNameSuggestion, validateVMName } from '../utils/vmName'

describe('validateVMName', () => {
  it('accepts valid ASCII VM names', () => {
    expect(validateVMName('puq-vm-1')).toBeNull()
    expect(validateVMName('db_node.01')).toBeNull()
    expect(validateVMName('A')).toBeNull()
  })

  it('rejects empty, non-ASCII/Cyrillic, spaces, leading punctuation, and >64 chars', () => {
    expect(validateVMName('')).not.toBeNull()
    expect(validateVMName('   ')).not.toBeNull()
    expect(validateVMName('\u0442\u0435\u0441\u0442-vm')).not.toBeNull()
    expect(validateVMName('vm name')).not.toBeNull()
    expect(validateVMName('vm/slash')).not.toBeNull()
    expect(validateVMName('-leading-dash')).not.toBeNull()
    expect(validateVMName('.leading-dot')).not.toBeNull()
    expect(validateVMName('a'.repeat(65))).not.toBeNull()
  })

  it('sanitizes arbitrary strings into valid ASCII suggestions', () => {
    expect(sanitizeVMNameSuggestion('  \u041c\u043e\u0439 \u0421\u0435\u0440\u0432\u0435\u0440 (1)  ', 'restored-vm')).toBe('1')
    expect(sanitizeVMNameSuggestion('---', 'restored-vm')).toBe('restored-vm')
    expect(sanitizeVMNameSuggestion('ubuntu-24.04_srv')).toBe('ubuntu-24.04_srv')
  })
})
