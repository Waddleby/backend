// Messages between the service and the owner's apps. The Go API passes them on
// unread. contracts/client/v1/browser.schema.json describes the same shapes.

export type Person = 'you' | 'pip'
export interface Box { x: number; y: number; width: number; height: number }

export interface WindowState {
  id: string
  title: string
  url: string
  /** Who opened it. Pip never sees a window of yours unless you share it. */
  owner: Person
  /** Who controls it now. */
  driver: Person
  loading: boolean
  /** The job of Pip that opened it. */
  run?: string
  /** A job can have several tabs, and Pip works in this one. */
  current?: boolean
}

/** One thing Pip did. The service writes it from what happened, never the model. */
export interface Step {
  window: string
  n: number
  kind: 'open' | 'read' | 'look' | 'click' | 'type' | 'choose' | 'scroll' | 'back' | 'share' | 'form' | 'send' | 'block' | 'switch' | 'close'
  state: 'doing' | 'done' | 'failed'
  /** Such as "Search" for a button, or the site for a page. */
  label: string
  /** In page pixels, for the cursor and the outline. */
  box?: Box
  /** The tab of the job, such as t2. */
  tab?: string
  at: string
}

export type FromService =
  | { type: 'state'; windows: WindowState[] }
  | { type: 'step'; step: Step }
  | { type: 'steps'; window: string; steps: Step[] }
  | { type: 'opened'; window: string }
  | { type: 'dialog'; window: string; kind: 'alert' | 'confirm' | 'prompt' | 'beforeunload'; message: string; value: string }
  | { type: 'choices'; window: string; box: Box; options: { label: string; disabled: boolean; selected: boolean }[] }
  | { type: 'copied'; text: string }
  | { type: 'problem'; message: string }

export type FromApp =
  | { type: 'watch'; window: string }
  | { type: 'seen' }
  | { type: 'open'; address?: string }
  | { type: 'go'; address: string }
  | { type: 'back' | 'forward' | 'reload' | 'close' | 'take' | 'give' | 'copy' }
  | { type: 'pointer'; event: 'move' | 'down' | 'up'; x: number; y: number; clicks?: number }
  | { type: 'wheel'; x: number; y: number; dx: number; dy: number }
  | { type: 'key'; event: 'down' | 'up'; key: string; code: string; shift?: boolean; alt?: boolean; command?: boolean }
  | { type: 'text'; text: string }
  | { type: 'answer'; accept: boolean; value?: string }
  | { type: 'choose'; index: number }

const string = (v: unknown, max: number): v is string => typeof v === 'string' && v.length <= max
const number = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v) && Math.abs(v) < 1e5
const optional = (v: unknown, check: (v: unknown) => boolean) => v === undefined || check(v)
const flag = (v: unknown) => typeof v === 'boolean'

/** Undefined for anything that is not exactly one of the messages above. */
export function parse(raw: string): FromApp | undefined {
  let m: Record<string, unknown>
  try {
    m = JSON.parse(raw)
  } catch {
    return
  }
  if (!m || typeof m !== 'object') return
  const ok = () => {
    switch (m.type) {
      case 'watch': return string(m.window, 64)
      case 'open': return optional(m.address, (v) => string(v, 4096))
      case 'go': return string(m.address, 4096)
      case 'seen': case 'back': case 'forward': case 'reload': case 'close': case 'take': case 'give': case 'copy': return true
      case 'pointer': return ['move', 'down', 'up'].includes(m.event as string) && number(m.x) && number(m.y) && optional(m.clicks, number)
      case 'wheel': return number(m.x) && number(m.y) && number(m.dx) && number(m.dy)
      case 'key': return ['down', 'up'].includes(m.event as string) && string(m.key, 32) && string(m.code, 32) && [m.shift, m.alt, m.command].every((v) => optional(v, flag))
      case 'text': return string(m.text, 20000)
      case 'answer': return flag(m.accept) && optional(m.value, (v) => string(v, 4096))
      case 'choose': return Number.isInteger(m.index)
    }
    return false
  }
  return ok() ? (m as unknown as FromApp) : undefined
}
