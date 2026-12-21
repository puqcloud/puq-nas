// SPDX-License-Identifier: GPL-3.0-or-later

interface DragOffset {
  x: number
  y: number
}

const INTERACTIVE_SELECTOR =
  'button, a, input, textarea, select, option, label, [role="button"], [contenteditable="true"], [data-no-drag]'

const cardOffsets = new WeakMap<HTMLElement, DragOffset>()
let installed = false

function isEligibleBackdrop(el: HTMLElement): boolean {
  if (!el.classList.contains('fixed') || !el.classList.contains('inset-0')) return false
  if (el.classList.contains('top-11')) return false
  if (el.hasAttribute('data-no-modal-drag') || el.closest('[data-no-modal-drag]')) return false
  const card = el.firstElementChild as HTMLElement | null
  if (!card) return false
  return card.tagName === 'DIV' || card.tagName === 'FORM' || card.tagName === 'SECTION'
}

function resolveCardHandle(backdrop: HTMLElement, card: HTMLElement): HTMLElement {
  const belongsToCard = (cand: Element | null): cand is HTMLElement =>
    Boolean(cand && cand instanceof HTMLElement && cand.closest('.fixed.inset-0') === backdrop)

  const explicit = card.querySelector('[data-drag-handle]')
  if (belongsToCard(explicit)) return explicit

  const headerOrWizard = card.querySelector('header, .puq-wizard-header')
  if (belongsToCard(headerOrWizard)) return headerOrWizard

  for (const child of Array.from(card.children)) {
    if (!(child instanceof HTMLElement)) continue
    if (child.tagName === 'DIV' && (child.classList.contains('border-b') || child.querySelector('h2, h3, h4'))) {
      return child
    }
  }

  return card
}

function decorateModal(backdrop: HTMLElement): void {
  if (!isEligibleBackdrop(backdrop)) return
  backdrop.classList.add('puq-draggable-modal-backdrop')
  const card = backdrop.firstElementChild as HTMLElement | null
  if (!card) return
  const handle = resolveCardHandle(backdrop, card)
  handle.setAttribute('data-puq-drag-active-handle', 'true')
}

function scanModals(root: ParentNode = document): void {
  const candidates = root.querySelectorAll('.fixed.inset-0')
  for (const el of Array.from(candidates)) {
    if (el instanceof HTMLElement) {
      decorateModal(el)
    }
  }
}

function suppressNextClick(): void {
  let active = true
  const blocker = (evt: MouseEvent) => {
    if (!active) return
    active = false
    evt.stopPropagation()
    evt.preventDefault()
    window.removeEventListener('click', blocker, true)
  }
  window.addEventListener('click', blocker, true)
  window.setTimeout(() => {
    if (!active) return
    active = false
    window.removeEventListener('click', blocker, true)
  }, 80)
}

export function installDraggableModals(): void {
  if (installed || typeof window === 'undefined' || typeof document === 'undefined') return
  installed = true

  scanModals(document.body)

  const observer = new MutationObserver((mutations) => {
    for (const mut of mutations) {
      for (const node of Array.from(mut.addedNodes)) {
        if (!(node instanceof HTMLElement)) continue
        if (node.matches('.fixed.inset-0')) {
          decorateModal(node)
        }
        scanModals(node)
      }
    }
  })
  observer.observe(document.body, { childList: true, subtree: true })

  let activeCard: HTMLElement | null = null
  let startX = 0
  let startY = 0
  let origOffset: DragOffset = { x: 0, y: 0 }
  let baseRect = { left: 0, top: 0, right: 0, bottom: 0 }
  let moved = false
  let prevBodyUserSelect = ''

  const onPointerMove = (evt: PointerEvent) => {
    if (!activeCard) return
    const dx = evt.clientX - startX
    const dy = evt.clientY - startY
    if (!moved && Math.hypot(dx, dy) >= 4) {
      moved = true
    }
    if (!moved) return

    const minX = 96 - baseRect.right
    const maxX = window.innerWidth - 96 - baseRect.left
    const minY = 8 - baseRect.top
    const maxY = window.innerHeight - 56 - baseRect.top

    const nextX = Math.min(maxX, Math.max(minX, origOffset.x + dx))
    const nextY = Math.min(maxY, Math.max(minY, origOffset.y + dy))

    cardOffsets.set(activeCard, { x: nextX, y: nextY })
    activeCard.style.transform = `translate3d(${Math.round(nextX)}px, ${Math.round(nextY)}px, 0)`
  }

  const onPointerUp = () => {
    if (!activeCard) return
    activeCard.style.willChange = ''
    document.body.style.userSelect = prevBodyUserSelect
    if (moved) {
      suppressNextClick()
    }
    activeCard = null
    moved = false
    window.removeEventListener('pointermove', onPointerMove)
    window.removeEventListener('pointerup', onPointerUp)
    window.removeEventListener('pointercancel', onPointerUp)
  }

  document.addEventListener('pointerdown', (evt: PointerEvent) => {
    if (evt.button !== 0) return
    const target = evt.target as HTMLElement | null
    if (!target) return
    if (target.closest(INTERACTIVE_SELECTOR)) return

    const handle = target.closest('[data-puq-drag-active-handle="true"]') as HTMLElement | null
    if (!handle) return

    const backdrop = handle.closest('.fixed.inset-0') as HTMLElement | null
    if (!backdrop || !isEligibleBackdrop(backdrop)) return

    const card = backdrop.firstElementChild as HTMLElement | null
    if (!card) return

    // For compact dialogs where the whole card is the fallback handle, only drag from top bar/title or padding
    if (handle === card) {
      const cardRect = card.getBoundingClientRect()
      const nearTop = evt.clientY - cardRect.top <= 52
      const isHeading = Boolean(target.closest('h1, h2, h3, h4, .font-semibold'))
      if (!nearTop && !isHeading && target !== card) return
    }

    const cur = cardOffsets.get(card) ?? { x: 0, y: 0 }
    const rect = card.getBoundingClientRect()
    baseRect = {
      left: rect.left - cur.x,
      top: rect.top - cur.y,
      right: rect.right - cur.x,
      bottom: rect.bottom - cur.y,
    }
    activeCard = card
    startX = evt.clientX
    startY = evt.clientY
    origOffset = cur
    moved = false
    prevBodyUserSelect = document.body.style.userSelect
    document.body.style.userSelect = 'none'
    card.style.willChange = 'transform'

    window.addEventListener('pointermove', onPointerMove)
    window.addEventListener('pointerup', onPointerUp)
    window.addEventListener('pointercancel', onPointerUp)
  })
}
