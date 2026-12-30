// SPDX-License-Identifier: GPL-3.0-or-later

const VM_NAME_ALLOWED_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/

/**
 * Validates a VM name synchronously on Step 1 / input change.
 * Returns null when valid, or a user-facing validation error string.
 */
export function validateVMName(raw: string): string | null {
  const name = raw.trim()
  if (!name) {
    return 'VM name is required.'
  }
  if (name.length > 64) {
    return 'VM name must be 64 characters or fewer.'
  }
  for (let i = 0; i < name.length; i++) {
    if (name.charCodeAt(i) > 0x7f) {
      return 'VM name must contain only ASCII characters (A-Z, a-z, 0-9, ., _, -).'
    }
  }
  if (name.startsWith('-') || name.startsWith('.')) {
    return 'VM name must start with a letter or digit.'
  }
  if (!VM_NAME_ALLOWED_RE.test(name)) {
    return 'VM name may only contain letters, digits, dots (.), underscores (_), and hyphens (-).'
  }
  return null
}

/**
 * Builds an ASCII-safe VM name suggestion from arbitrary input (e.g., archive filename).
 */
export function sanitizeVMNameSuggestion(raw: string, fallback = 'vm-1'): string {
  const cleaned = raw
    .trim()
    .replace(/[^A-Za-z0-9._-]+/g, '-')
    .replace(/^[._-]+/, '')
    .replace(/[._-]+$/, '')
    .slice(0, 64)
  if (!cleaned || validateVMName(cleaned) !== null) {
    return fallback
  }
  return cleaned
}
