export class AtmailError extends Error {
  constructor(
    public readonly code: string,
    detail = code,
  ) {
    super(detail)
    this.name = 'AtmailError'
  }
}

export function requireRule(
  condition: unknown,
  code: string,
  detail?: string,
): asserts condition {
  if (!condition) {
    throw new AtmailError(code, detail)
  }
}
