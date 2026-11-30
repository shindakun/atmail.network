export interface Account {
  id: string
  name: string
  did: string
  pds: string
}

export interface Bootstrap {
  instance: string
  ready: boolean
  error?: string
  accounts: Account[]
}

export interface MessageContent {
  sender: Account
  to: Account[]
  subject: string
  text: string
  createdAt: string
}

export type HistoryEntry =
  | { source: 'stored'; content: MessageContent }
  | { source: 'context'; content: MessageContent; sharedBy: Account }
  | { source: 'missing'; sender: Account }

export interface Message extends MessageContent {
  key: string
  placement: 'inbox' | 'outbox'
  history: HistoryEntry[]
}

export interface MailPage {
  items: Message[]
  cursor?: string
}

export interface SendInput {
  id: string
  to: string[]
  subject: string
  text: string
  replyTo?: string
}

export interface SendJob {
  id: string
  state: 'sending' | 'sent' | 'failed'
  recordKey?: string
  error?: string
}
