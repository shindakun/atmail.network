/** Compare validated datetimes as instants without losing fractional precision. */
export function compareInstants(a: string, b: string): number {
  const seconds =
    Math.floor(Date.parse(a) / 1000) - Math.floor(Date.parse(b) / 1000)

  if (seconds) {
    return seconds
  }

  const af = a.match(/\.(\d+)/)?.[1] ?? ''
  const bf = b.match(/\.(\d+)/)?.[1] ?? ''
  const width = Math.max(af.length, bf.length)
  const x = af.padEnd(width, '0')
  const y = bf.padEnd(width, '0')

  return x < y ? -1 : x > y ? 1 : 0
}
