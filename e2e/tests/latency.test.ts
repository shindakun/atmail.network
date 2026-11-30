import assert from 'node:assert/strict'
import { test } from 'node:test'
import { aggregate, summarize, type Sample } from '../benchmarks/stats.ts'

test('latency percentiles use nearest rank without mutating samples or hiding outliers', () => {
  const values = [...Array.from({ length: 19 }, (_, i) => 19 - i), 1000]
  const original = [...values]
  assert.deepEqual(summarize(values), {
    count: 20,
    min: 1,
    p50: 10,
    p95: 19,
    max: 1000,
  })
  assert.deepEqual(values, original)
  assert.throws(() => summarize([]))
  assert.throws(() => summarize([NaN]))
  assert.throws(() => summarize([-1]))
})

test('latency aggregation keeps topology, cache mode and delay separate', () => {
  const base: Sample = {
    topology: 'split',
    mode: 'cold',
    delayMs: 25,
    iteration: 0,
    milestones: { publication: 10, discovery: 12, retention: 20, send: 15 },
    deliveries: [
      {
        sender: 0,
        recipient: 0,
        deliveryKey: 'a',
        publication: 10,
        discovery: 12,
        retention: 20,
      },
    ],
    requests: [],
  }
  const result = aggregate([
    base,
    { ...base, iteration: 1 },
    { ...base, mode: 'warm' },
    { ...base, topology: 'colocated' },
    { ...base, delayMs: 100 },
  ])
  assert.equal(result.length, 4)
  assert.equal(result[0].samples, 2)
  assert.equal(result[0].deliveries, 2)
  assert.equal(result[0].milestones.retention.p95, 20)
  assert.equal(result[1].samples, 1)
})
