// Chrome ignores Enter and the editing keys without their old key codes.
const codes: Record<string, number> = {
  Backspace: 8, Tab: 9, Enter: 13, Shift: 16, Control: 17, Alt: 18, Escape: 27, ' ': 32, PageUp: 33, PageDown: 34,
  End: 35, Home: 36, ArrowLeft: 37, ArrowUp: 38, ArrowRight: 39, ArrowDown: 40, Delete: 46,
}
// With Control held, everything else could be one of Chrome's own shortcuts,
// which open or close windows that nobody sees.
const editing = new Set(['a', 'x', 'z', 'y', 'b', 'i', 'u', 'enter', 'backspace', 'delete', 'home', 'end', 'arrowleft', 'arrowright', 'arrowup', 'arrowdown'])

export interface KeyEvent { event: 'down' | 'up'; key: string; code: string; shift?: boolean; alt?: boolean; command?: boolean }

/** The event Chrome gets, or undefined for a key it must not get. */
export function keyEvent(k: KeyEvent) {
  const printable = [...k.key].length === 1
  if (!printable && !(k.key in codes)) return
  if (k.command && !editing.has(k.key.toLowerCase())) return
  // Alt and an arrow go back in history. Alt and a letter only choose a character.
  if (k.alt && !printable) return
  const text = k.command ? undefined : printable ? k.key : k.key === 'Enter' ? '\r' : undefined
  const code = codes[k.key] ?? (/^[a-z0-9]$/i.test(k.key) ? k.key.toUpperCase().charCodeAt(0) : 0)
  return {
    type: k.event === 'up' ? 'keyUp' as const : text ? 'keyDown' as const : 'rawKeyDown' as const,
    key: k.key, code: k.code, windowsVirtualKeyCode: code, nativeVirtualKeyCode: code,
    modifiers: (k.command ? 2 : 0) | (k.shift ? 8 : 0),
    ...(k.event === 'down' && text ? { text, unmodifiedText: text } : {}),
  }
}
