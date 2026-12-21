// SPDX-License-Identifier: GPL-3.0-or-later
import QRCode from 'qrcode'

// generateQRCodeDataURL renders a crisp offline PNG data URI for a TOTP otpauth:// URL.
export async function generateQRCodeDataURL(text: string): Promise<string> {
  if (!text) return ''
  return QRCode.toDataURL(text, {
    width: 200,
    margin: 2,
    errorCorrectionLevel: 'M',
    color: {
      dark: '#0f172a',
      light: '#ffffff',
    },
  })
}
