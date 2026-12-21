// SPDX-License-Identifier: GPL-3.0-or-later

export function formatStorageSpeed(kbps?: number, fallback?: string): string {
  if (!kbps || kbps <= 0) return fallback || ''
  if (kbps >= 1024) return `${(kbps / 1024).toFixed(1)} MB/s`
  return `${kbps.toFixed(1)} KB/s`
}
