// SPDX-License-Identifier: GPL-3.0-or-later

const DOMAIN_LABEL_RE = /^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/
const LOCAL_PART_RE = /^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+$/

// isValidEmail checks strict RFC-aligned email syntax matching backend ValidateEmail rules.
export function isValidEmail(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > 254 || /\s/.test(trimmed)) {
    return false
  }
  const at = trimmed.indexOf('@')
  if (at <= 0 || at !== trimmed.lastIndexOf('@') || at >= trimmed.length - 1) {
    return false
  }
  const local = trimmed.slice(0, at)
  const domain = trimmed.slice(at + 1)
  if (
    local.length > 64 ||
    local.startsWith('.') ||
    local.endsWith('.') ||
    local.includes('..') ||
    !LOCAL_PART_RE.test(local)
  ) {
    return false
  }
  if (!domain.includes('.') || domain.includes('..')) {
    return false
  }
  const labels = domain.split('.')
  if (labels.length < 2 || labels[labels.length - 1].length < 2) {
    return false
  }
  return labels.every((lbl) => DOMAIN_LABEL_RE.test(lbl))
}

// normalizeTotpCode strips whitespace and non-digit characters from an authenticator code input.
export function normalizeTotpCode(raw: string): string {
  return raw.replace(/\D/g, '').slice(0, 6)
}
