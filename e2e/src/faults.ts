export type Action =
  | 'status'
  | 'drop-request'
  | 'drop-response'
  | 'delay'
  | 'discard'
  | 'duplicate'
  | 'corrupt'
  | 'hold-request'
  | 'hold-response'
  | 'truncate'
  | 'stall-body'
  | 'oversize'

export interface Fault {
  id: string
  target: string
  path?: string
  source?: string
  action: Action
  remaining?: number
  delayMs?: number
  status?: number
  retryAfter?: number
  withoutLength?: boolean
}

export interface Route {
  target: string
  path: string
  source: string
}

/** Ordered, deterministic rules. Claim before awaiting so one-shot faults cannot race. */
export class Faults {
  rules: Fault[] = []

  set(rules: Fault[]) {
    for (const rule of rules) {
      if (
        !rule.id ||
        !rule.target ||
        ![
          'status',
          'drop-request',
          'drop-response',
          'delay',
          'discard',
          'duplicate',
          'corrupt',
          'hold-request',
          'hold-response',
          'truncate',
          'stall-body',
          'oversize',
        ].includes(rule.action) ||
        (rule.remaining !== undefined &&
          (!Number.isSafeInteger(rule.remaining) || rule.remaining < 0)) ||
        (rule.delayMs !== undefined &&
          (!Number.isFinite(rule.delayMs) ||
            rule.delayMs < 0 ||
            rule.delayMs > 120_000))
      ) {
        throw new Error('Invalid fault rule')
      }
    }
    this.rules = structuredClone(rules)
  }

  claim(route: Route): Fault | undefined {
    const rule = this.rules.find(
      (rule) =>
        rule.remaining !== 0 &&
        rule.target === route.target &&
        (!rule.path || rule.path === route.path) &&
        (!rule.source || rule.source === route.source),
    )
    if (!rule) {
      return
    }
    if (rule.remaining !== undefined) {
      rule.remaining--
    }
    return { ...rule }
  }
}
