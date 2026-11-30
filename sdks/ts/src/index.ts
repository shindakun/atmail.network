export * from './types.js'

export * from './errors.js'

export * from './encoding.js'

export * from './validation.js'

export {
  validateLexicon,
  parseSpaceAddress,
  type SpaceAddress,
} from './schema.js'

export { lexicons } from './lexicons.js'

export * from './discovery.js'

export * from './compose.js'

export * from './send.js'

export * from './receive.js'

export * from './store.js'

export {
  AtmailClient,
  type AtmailClientOptions,
  type ReceiveResult,
  type AtprotoSession,
} from './client.js'

export { WriteConflictError } from './internal/adapter.js'

export { MailItem } from './mail-item.js'

export type {
  MailView,
  ListMailOptions,
  MailPage,
  MailQuery,
  MailSnapshotPage,
} from './mail-list.js'

export {
  SavedDraft,
  MailLabel,
  Drafts,
  Labels,
  type DraftEdit,
  type DraftPage,
  type LabelPage,
} from './saved-records.js'

export type {
  ListRecordsOptions,
  RecordListQuery,
  RecordSnapshotPage,
} from './record-list.js'

export {
  SendError,
  type SentMessage,
  type SendCheckpoint,
  type SaveCheckpoint,
} from './send-workflow.js'

export type {
  MailboxCheckpoint,
  MailboxProgressStore,
  MailboxSyncOptions,
  MailboxWatchOptions,
  MailboxSyncResult,
  RejectedDelivery,
} from './mailbox-sync.js'

export {
  RepoHistoryUnavailableError,
  MailboxRepoNotFoundError,
  DeliveryNotFoundError,
  type MailboxWriter,
  type MailboxWritersPage,
  type MailboxRecord,
  type MailboxRepo,
  type MailboxOperation,
  type MailboxOperationsPage,
  type SyncRequest,
} from './mailbox-source.js'

export { SpacesCasUnavailableError } from './internal/spaces/adapter.js'

export { RpcError } from './internal/spaces/network.js'

export { ResponseLimitError } from './internal/spaces/body.js'

export type { SendOptions, ReplyInput } from './thread.js'
