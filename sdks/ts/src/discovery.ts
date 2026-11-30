import type { ComposeInput } from './compose.js'
import { isValidDid } from '@atproto/syntax'
import {
  parseAtmail,
  effectiveLimits,
  selectVersion,
  type Limits,
} from './validation.js'
import { requireRule } from './errors.js'

/** Implement using authenticated identity resolution and public repository reads.
 * Return null only for an absent declaration; propagate unavailable/malformed errors. */
export interface Directory {
  resolveHandle(handle: string): Promise<string>
  getDeclaration(did: string): Promise<unknown | null>
}

export interface Recipient {
  did: string
  mailbox: string
  version: 1
  limits: Limits
}

export async function negotiate(
  did: string,
  input: unknown,
): Promise<Recipient> {
  requireRule(isValidDid(did), 'InvalidDid')
  const declaration = await parseAtmail('network.atmail.declaration', input, {
    recordKey: 'self',
    ownerDid: did,
  })
  requireRule(selectVersion(declaration.versions) === 1, 'UnsupportedVersion')

  return {
    did,
    mailbox: declaration.mailbox,
    version: 1,
    limits: effectiveLimits(declaration.limits),
  }
}

/** Resolve once and pin the returned DID/mailbox in prepared local work. No cache
 * or fallback on failed lookups is provided by the SDK. */
export async function discoverRecipient(
  directory: Directory,
  address: string,
): Promise<Recipient> {
  const did = isValidDid(address)
    ? address
    : await directory.resolveHandle(address)
  requireRule(isValidDid(did), 'InvalidDid')
  const input = await directory.getDeclaration(did)
  requireRule(input !== null, 'AtmailUnavailable')

  return negotiate(did, input)
}

export async function resolveRecipients(
  adapter: Directory,
  input: ComposeInput,
): Promise<ComposeInput> {
  const copy = structuredClone(input)
  const resolved = new Map<string, string>()

  for (const address of [
    ...(copy.to ?? []),
    ...(copy.cc ?? []),
    ...(copy.bcc ?? []),
  ]) {
    if (!resolved.has(address)) {
      const did = isValidDid(address)
        ? address
        : await adapter.resolveHandle(address)
      requireRule(isValidDid(did), 'InvalidDid')
      resolved.set(address, did)
    }
  }

  for (const field of ['to', 'cc', 'bcc'] as const) {
    if (copy[field]) {
      copy[field] = copy[field].map((address) => resolved.get(address)!)
    }
  }

  return copy
}
