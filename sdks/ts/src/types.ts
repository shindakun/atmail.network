// Generated from lexicons/network/atmail. Run npm run generate; do not edit.

export interface CidLink {
  $link: string
}
export interface BlobRef {
  $type: 'blob'
  ref: CidLink
  mimeType: string
  size: number
  [key: string]: unknown
}
export interface UnknownTyped {
  $type: string
  [key: string]: unknown
}

export interface PublicationRecord {
  $type: 'network.atmail.adapter.publication'
  version: number
  uri: string
  cid: string
  confirmedAt: string
  [key: string]: unknown
}

export interface PublicationAttemptRecord {
  $type: 'network.atmail.adapter.publicationAttempt'
  version: number
  uri: string
  cid: string
  [key: string]: unknown
}

export interface RetentionMarker {
  $type: 'network.atmail.adapter.retention'
  version: number
  sender: string
  messageId: Uuid
  recipient: string
  status: 'retained' | 'deleted'
  [key: string]: unknown
}

export interface Declaration {
  $type: 'network.atmail.declaration'
  versions: Array<number>
  mailbox: string
  limits?: AdvertisedLimits
  [key: string]: unknown
}

export type Uuid = string

export interface MessageRef {
  $type?: 'network.atmail.defs#messageRef'
  sender: string
  messageId: Uuid
  envelopeCid: CidLink
  [key: string]: unknown
}

export interface FileDescription {
  $type?: 'network.atmail.defs#file'
  attachment: number
  name: string
  [key: string]: unknown
}

export interface AdvertisedLimits {
  $type?: 'network.atmail.defs#advertisedLimits'
  maxDeliveryBytes?: number
  maxAttachments?: number
  maxAttachmentBytes?: number
  maxTotalAttachmentBytes?: number
  [key: string]: unknown
}

export interface Received {
  $type?: 'network.atmail.defs#received'
  sender: string
  deliveryUri: string
  deliveryCid: CidLink
  receivedAt: string
  [key: string]: unknown
}

export interface SentRecipient {
  $type?: 'network.atmail.defs#sentRecipient'
  did: string
  role: 'to' | 'cc' | 'bcc'
  [key: string]: unknown
}

export interface Delivery {
  $type: 'network.atmail.delivery'
  version: number
  envelope: Envelope | UnknownTyped
  envelopeCid: CidLink
  createdAt: string
  context?: Array<Envelope>
  [key: string]: unknown
}

export interface Draft {
  $type: 'network.atmail.draft'
  contents: DraftContents
  attachments: Array<BlobRef>
  bcc: Array<string>
  createdAt: string
  updatedAt: string
  [key: string]: unknown
}

export interface DraftContents {
  $type?: 'network.atmail.draft#contents'
  to: Array<string>
  cc: Array<string>
  subject: string
  files: Array<FileDescription>
  body: Markdown | UnknownTyped
  ancestors?: Array<MessageRef>
  [key: string]: unknown
}

export interface Envelope {
  $type: 'network.atmail.envelope'
  contents: EnvelopeContents
  attachments: Array<BlobRef>
  [key: string]: unknown
}

export interface EnvelopeContents {
  $type?: 'network.atmail.envelope#contents'
  messageId: Uuid
  sender: string
  to: Array<string>
  cc: Array<string>
  subject: string
  files: Array<FileDescription>
  createdAt: string
  body: Markdown | UnknownTyped
  ancestors?: Array<MessageRef>
  [key: string]: unknown
}

export interface Label {
  $type: 'network.atmail.label'
  name: string
  color?: string
  [key: string]: unknown
}

export interface Mail {
  $type: 'network.atmail.mail'
  envelope: Envelope | UnknownTyped
  envelopeCid: CidLink
  storedAt: string
  received?: Received
  recipients?: Array<SentRecipient>
  context?: Array<Envelope>
  [key: string]: unknown
}

export interface Markdown {
  $type: 'network.atmail.markdown'
  text: string
  [key: string]: unknown
}

export interface State {
  $type: 'network.atmail.state'
  read: boolean
  placement: 'inbox' | 'outbox'
  labels: Array<string>
  notes?: string
  sentAt?: string
  [key: string]: unknown
}

export interface RecordTypes {
  'network.atmail.adapter.publication': PublicationRecord
  'network.atmail.adapter.publicationAttempt': PublicationAttemptRecord
  'network.atmail.adapter.retention': RetentionMarker
  'network.atmail.declaration': Declaration
  'network.atmail.delivery': Delivery
  'network.atmail.draft': Draft
  'network.atmail.label': Label
  'network.atmail.mail': Mail
  'network.atmail.state': State
}
export interface ValueTypes {
  'network.atmail.adapter.publication': PublicationRecord
  'network.atmail.adapter.publicationAttempt': PublicationAttemptRecord
  'network.atmail.adapter.retention': RetentionMarker
  'network.atmail.declaration': Declaration
  'network.atmail.defs#messageRef': MessageRef
  'network.atmail.defs#file': FileDescription
  'network.atmail.defs#advertisedLimits': AdvertisedLimits
  'network.atmail.defs#received': Received
  'network.atmail.defs#sentRecipient': SentRecipient
  'network.atmail.delivery': Delivery
  'network.atmail.draft': Draft
  'network.atmail.draft#contents': DraftContents
  'network.atmail.envelope': Envelope
  'network.atmail.envelope#contents': EnvelopeContents
  'network.atmail.label': Label
  'network.atmail.mail': Mail
  'network.atmail.markdown': Markdown
  'network.atmail.state': State
}
export type AtmailRecord = RecordTypes[keyof RecordTypes]
export type AtmailValue = ValueTypes[keyof ValueTypes]
