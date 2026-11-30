import { encode, decode } from '@atproto/lex-cbor'
import { cidForCbor, cidForRawBytes } from '@atproto/lex-data'
import { jsonToLex, lexToJson, type JsonValue } from '@atproto/lex-json'
import type { BlobRef } from './types.js'
import { requireRule } from './errors.js'

/** Encode a JSON-form AT value. Links use {$link}; bytes use {$bytes}. */
export function encodeValue(value: unknown): Uint8Array {
  return encode(jsonToLex(value as JsonValue))
}

export function decodeValue(bytes: Uint8Array): JsonValue {
  return lexToJson(decode(bytes))
}

export async function recordCid(value: unknown): Promise<string> {
  return (await cidForCbor(encodeValue(value))).toString()
}

export const envelopeCid = recordCid

export async function mailRecordKey(
  sender: string,
  messageId: string,
): Promise<string> {
  const cid = await cidForCbor(encodeValue([sender, messageId]))

  return Array.from(cid.multihash.digest, (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
}

export async function createBlob(
  bytes: Uint8Array,
  mimeType: string,
): Promise<BlobRef> {
  return {
    $type: 'blob',
    ref: { $link: (await cidForRawBytes(bytes)).toString() },
    mimeType,
    size: bytes.byteLength,
  }
}

export async function validateBlob(
  blob: BlobRef,
  bytes: Uint8Array,
): Promise<void> {
  requireRule(bytes.byteLength === blob.size, 'BlobSizeMismatch')
  requireRule(
    (await cidForRawBytes(bytes)).toString() === blob.ref.$link,
    'BlobCidMismatch',
  )
}
