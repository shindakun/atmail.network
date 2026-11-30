export class ResponseLimitError extends Error {
  readonly bytesRead: number
  readonly maxBytes: number
  constructor(bytesRead: number, maxBytes: number) {
    super('Response exceeds byte limit')
    this.bytesRead = bytesRead
    this.maxBytes = maxBytes
  }
}

/** Bound accumulated bytes even when the peer omits or lies about its length. */
export async function readBounded(
  response: Response,
  maxBytes: number,
): Promise<Uint8Array> {
  if (Number(response.headers.get('content-length')) > maxBytes) {
    await response.body?.cancel()
    throw new ResponseLimitError(0, maxBytes)
  }

  if (!response.body) {
    return new Uint8Array()
  }

  const reader = response.body.getReader()
  const chunks: Uint8Array[] = []
  let size = 0

  try {
    while (true) {
      const { value, done } = await reader.read()

      if (done) {
        break
      }

      if (size + value.length > maxBytes) {
        await reader.cancel()
        throw new ResponseLimitError(size, maxBytes)
      }

      size += value.length
      chunks.push(value)
    }
  } finally {
    reader.releaseLock()
  }

  const result = new Uint8Array(size)
  let offset = 0

  for (const chunk of chunks) {
    result.set(chunk, offset)
    offset += chunk.length
  }

  return result
}

export async function readJson(
  response: Response,
  maxBytes = 8 * 1024 * 1024,
): Promise<unknown> {
  return JSON.parse(
    new TextDecoder().decode(await readBounded(response, maxBytes)),
  )
}
