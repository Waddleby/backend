import { getDomain } from 'tldts'

/**
 * A site is the domain that someone registers, with all its subdomains and
 * ports: shop.example for www.shop.example and login.shop.example. Two customers
 * of a shared host, such as a.github.io and b.github.io, are two sites.
 */
export const domain = (url: string) => {
  const { hostname } = new URL(url)
  return getDomain(url, { allowPrivateDomains: true }) ?? hostname
}

/** What the owner did that ties a job to a site, in words for them and for Pip. */
const reasons = {
  allowed: (site: string) => [`You allowed only ${site}`, `The owner allowed only ${site}`],
  used: (site: string) => [`You used ${site} yourself`, `The owner used ${site} themselves`],
  filled: (site: string) => [`You filled in a form on ${site}`, `The owner filled in a form on ${site}`],
  signedIn: (site: string) => [`You’re signed in to ${site}`, `The owner is signed in to ${site}`],
}
const weight = Object.keys(reasons)
export type Reason = keyof typeof reasons

/** One request for a whole page, before it leaves or, with a status, before the page shows. */
export interface Load { url: string; tab?: string; redirected?: boolean; status?: number }

/**
 * Keeps a job on the site where the owner signed in or entered something. What
 * Pip reads there could leave with any address it goes to next.
 */
export class Stay {
  /** Undefined until the owner did something. */
  home: string | undefined
  #reason: Reason = 'used'
  /** Sites that led here. A sign-in may go back to them. */
  #origins = new Set<string>()
  /** Whether it may right now. */
  #returning = false
  /** Sites that the sign-in went through. The site can check with them again by redirects, but none of their pages shows. */
  #through = new Set<string>()
  /** The tab with a button that the owner has just confirmed. A sign-in may pass sites that only redirect. */
  #confirmed: string | undefined

  fix(site: string, reason: Reason, origins: Iterable<string> = []) {
    if (site !== this.home || weight.indexOf(reason) > weight.indexOf(this.#reason)) this.#reason = reason
    this.home = site
    this.#origins = new Set([...origins].filter((o) => o !== site))
    this.#returning = this.#origins.size > 0
    this.#through.clear()
  }
  /** Pip knows something of this site now, or acts. From here on nothing moves to another one by itself. */
  settle() { this.#returning = false }
  /** The owner confirms a button. If that finishes a sign-in, it may go back until Pip reads again. */
  press(tab: string) {
    this.#confirmed = tab
    this.#returning = this.#origins.size > 0
  }
  released() { this.#confirmed = undefined }
  /** A page of this site is open. True if Pip may read and use it. */
  at(site: string, elsewhere: boolean) {
    if (!this.home || site === this.home) return true
    if (elsewhere || !this.#returning || !this.#origins.has(site)) return false
    this.#through.add(this.home)
    this.home = site
    return true
  }
  /** Where a confirmed button of a sign-in may lead back to. */
  get back() { return [...this.#origins].filter((o) => o !== this.home) }
  /** Whether the owner may confirm a form of this site, also in a frame. */
  asks(site: string) { return !this.home || site === this.home || this.#origins.has(site) || this.#through.has(site) }
  /** Whether Pip may follow a link to this address. */
  leads(url: string) { return !this.home || domain(url) === this.home }
  /** Whether a page may load while Pip has the tab. */
  allows({ url, tab, redirected, status }: Load) {
    if (!this.home || !/^https?:/.test(url)) return true
    const site = domain(url)
    if (site === this.home || this.#returning && this.#origins.has(site)) return true
    const onward = status === undefined ? !!redirected : status >= 300 && status < 400
    return onward && (this.#confirmed !== undefined && this.#confirmed === tab || this.#through.has(site))
  }
  get forOwner() { return reasons[this.#reason](this.home!)[0]! }
  get forPip() { return `${reasons[this.#reason](this.home!)[1]}, so stay there. If the task needs another site, call request_site with the exact address. If only the owner can go on there, use hand_over.` }
}
