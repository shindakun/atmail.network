/** The session shape used by OAuthSession and @atproto/api session managers.
 * A session manager without a logged-in DID is rejected by AtmailClient. */
export interface AtprotoSession {
  readonly did?: string
  fetchHandler(pathname: string, init?: RequestInit): Promise<Response>
}
