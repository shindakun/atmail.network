import { AtmailError, recordCid } from '../protocol.js'

export function compareStrings(a: string, b: string) {
  return a < b ? -1 : a > b ? 1 : 0
}

export function compareInstants(a: string, b: string) {
  const seconds =
    Math.floor(Date.parse(a) / 1000) - Math.floor(Date.parse(b) / 1000)
  const af = a.match(/\.(\d+)/)?.[1] ?? ''
  const bf = b.match(/\.(\d+)/)?.[1] ?? ''
  const width = Math.max(af.length, bf.length)

  return seconds || compareStrings(af.padEnd(width, '0'), bf.padEnd(width, '0'))
}

/** The cursor carries its boundary values, so deletion of that row cannot move it. */
export async function paginate<T>(
  items: T[],
  options: { limit: number; cursor?: string },
  binding: unknown,
  key: (item: T) => [string, string],
  compare: (a: [string, string], b: [string, string]) => number,
  errorCode: string,
  timestamp = false,
) {
  const query = await recordCid(binding)
  let boundary: [string, string] | undefined

  if (options.cursor !== undefined) {
    try {
      const cursor = JSON.parse(options.cursor)

      if (
        cursor.version !== 1 ||
        cursor.query !== query ||
        !Array.isArray(cursor.key) ||
        cursor.key.length !== 2 ||
        !cursor.key.every((v: unknown) => typeof v === 'string') ||
        (timestamp && !Number.isFinite(Date.parse(cursor.key[0])))
      ) {
        throw new Error('invalid')
      }

      boundary = cursor.key
    } catch {
      throw new AtmailError(errorCode)
    }
  }

  const sorted = items
    .sort((a, b) => compare(key(a), key(b)))
    .filter((item) => !boundary || compare(key(item), boundary) > 0)
  const page = sorted.slice(0, options.limit)

  return sorted.length > page.length
    ? {
        items: page,
        cursor: JSON.stringify({
          version: 1,
          query,
          key: key(page[page.length - 1]),
        }),
      }
    : { items: page }
}
