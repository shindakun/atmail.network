import assert from 'node:assert/strict'
import { test } from 'node:test'
import { Faults } from '../src/faults.ts'

test('fault rules match one directional route and claim one-shot faults before asynchronous work', () => {
  const faults = new Faults()
  faults.set([
    {
      id: 'one',
      source: 'client-a',
      target: 'pds-a.test',
      path: '/read',
      action: 'drop-response',
      remaining: 1,
    },
  ])
  assert.equal(
    faults.claim({ source: 'client-b', target: 'pds-a.test', path: '/read' }),
    undefined,
  )
  assert.equal(
    faults.claim({ source: 'client-a', target: 'pds-b.test', path: '/read' }),
    undefined,
  )
  assert.equal(
    faults.claim({ source: 'client-a', target: 'pds-a.test', path: '/write' }),
    undefined,
  )
  assert.equal(
    faults.claim({ source: 'client-a', target: 'pds-a.test', path: '/read' })
      ?.action,
    'drop-response',
  )
  assert.equal(
    faults.claim({ source: 'client-a', target: 'pds-a.test', path: '/read' }),
    undefined,
  )
  faults.set([])
  assert.equal(faults.rules.length, 0)
})

test('unbounded delay and invalid rule counters are rejected without replacing active rules', () => {
  const faults = new Faults()
  const rule = {
    id: 'partition',
    target: 'pds-a.test',
    action: 'status' as const,
  }
  faults.set([rule])
  assert.throws(() => faults.set([{ ...rule, remaining: -1 }]))
  assert.throws(() => faults.set([{ ...rule, delayMs: Infinity }]))
  assert.equal(faults.rules[0].id, 'partition')
})
