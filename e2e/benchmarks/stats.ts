import assert from 'node:assert/strict'

export const milestones = [
  'publication',
  'discovery',
  'retention',
  'send',
] as const
export type Milestone = (typeof milestones)[number]
export type Mode = 'cold' | 'warm'

export interface DeliveryTiming {
  sender: number
  recipient: number
  deliveryKey: string
  publication?: number
  discovery?: number
  retention?: number
}

export interface Sample {
  topology: string
  mode: Mode
  delayMs: number
  iteration: number
  milestones: Record<Milestone, number>
  deliveries: Required<DeliveryTiming>[]
  requests: { source: string; target: string; path: string; count: number }[]
}

/** Nearest-rank percentiles. With 20 samples, p95 is the second-largest value. */
export function summarize(values: number[]) {
  assert(values.length > 0)
  assert(values.every((value) => Number.isFinite(value) && value >= 0))
  const sorted = [...values].sort((a, b) => a - b)
  const percentile = (fraction: number) =>
    sorted[Math.max(0, Math.ceil(fraction * sorted.length) - 1)]

  return {
    count: values.length,
    min: sorted[0],
    p50: percentile(0.5),
    p95: percentile(0.95),
    max: sorted.at(-1)!,
  }
}

export function aggregate(samples: Sample[]) {
  const groups = new Map<string, Sample[]>()
  for (const sample of samples) {
    const key = JSON.stringify([sample.topology, sample.mode, sample.delayMs])
    const group = groups.get(key) ?? []
    group.push(sample)
    groups.set(key, group)
  }

  return [...groups.values()].map((group) => ({
    topology: group[0].topology,
    mode: group[0].mode,
    delayMs: group[0].delayMs,
    samples: group.length,
    deliveries: group.reduce(
      (total, sample) => total + sample.deliveries.length,
      0,
    ),
    milestones: Object.fromEntries(
      milestones.map((milestone) => [
        milestone,
        summarize(group.map((sample) => sample.milestones[milestone])),
      ]),
    ) as Record<Milestone, ReturnType<typeof summarize>>,
  }))
}
