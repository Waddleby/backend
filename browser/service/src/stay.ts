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

/** One request for a whole page, before it leaves or, with a status, before the page shows. */
export interface Load { url: string; redirected?: boolean; status?: number }

/**
 * Keeps a job on the site where the owner signed in. What Pip reads there could
 * leave with any address it goes to next.
 */
export class Stay {
  /** The site where the owner is signed in. Undefined until then. */
  home: string | undefined
  /** Sites that led to the sign-in. It may go back there by itself, until Pip does something. */
  #returns = new Set<string>()
  /** Sites that the sign-in went through. The site can check with them again by redirects, but none of their pages shows. */
  #through = new Set<string>()
  /** The owner confirmed a button just now. The sign-in may pass sites that only redirect. */
  passing = false

  signIn(url: string, trail: Iterable<string>) {
    const site = domain(url)
    if (this.home && this.home !== site) this.#through.add(this.home)
    this.home = site
    for (const from of trail) this.#returns.add(from)
  }
  /** Pip acts. From now on nothing moves to another site. */
  settle() { this.#returns.clear() }
  /** A page of this site is open. True if Pip may read and use it. */
  at(site: string, elsewhere: boolean) {
    if (!this.home || site === this.home) return true
    // The sign-in went back to where it came from.
    if (elsewhere || !this.#returns.has(site)) return false
    this.#through.add(this.home)
    this.home = site
    return true
  }
  /** Whether the owner may confirm a form of this site, also in a frame. */
  asks(site: string) { return !this.home || site === this.home || this.#returns.has(site) || this.#through.has(site) }
  /** Whether Pip may follow a link to this address. */
  leads(url: string) { return !this.home || domain(url) === this.home }
  /** Whether a page may load while Pip has the tab. */
  allows({ url, redirected, status }: Load) {
    if (!this.home || !/^https?:/.test(url)) return true
    const site = domain(url)
    if (site === this.home || this.#returns.has(site)) return true
    const onward = status === undefined ? !!redirected : status >= 300 && status < 400
    return onward && (this.passing || this.#through.has(site))
  }
}
