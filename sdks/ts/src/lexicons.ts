// Generated from the authoritative Lexicons. Do not edit.
export const lexicons = [
  {
    lexicon: 1,
    id: 'network.atmail.adapter.publication',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          "Private confirmation that a delivery was published. Keyed by the CID string of {uri: deliveryUri}. Written after the sender's host confirms the delivery. Immutable.",
        record: {
          type: 'object',
          required: ['version', 'uri', 'cid', 'confirmedAt'],
          properties: {
            version: {
              type: 'integer',
              const: 1,
            },
            uri: {
              type: 'string',
              format: 'at-uri',
              description: 'Spaces record URI of the delivery.',
            },
            cid: {
              type: 'string',
              format: 'cid',
              description: 'CID of the exact delivery record value.',
            },
            confirmedAt: {
              type: 'string',
              format: 'datetime',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.adapter.publicationAttempt',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Private record that a delivery publication was attempted. Keyed by the CID string of {uri: deliveryUri}. Written before the delivery is published. Immutable.',
        record: {
          type: 'object',
          required: ['version', 'uri', 'cid'],
          properties: {
            version: {
              type: 'integer',
              const: 1,
            },
            uri: {
              type: 'string',
              format: 'at-uri',
              description: 'Spaces record URI of the delivery.',
            },
            cid: {
              type: 'string',
              format: 'cid',
              description: 'CID of the exact delivery record value.',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.adapter.retention',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Private import and deletion-suppression bookkeeping for one retained message. Keyed by the mail key. Written by the store owner in the same batch as the mail and state pair. Never leaves the store.',
        record: {
          type: 'object',
          required: ['version', 'sender', 'messageId', 'recipient', 'status'],
          properties: {
            version: {
              type: 'integer',
              const: 1,
            },
            sender: {
              type: 'string',
              format: 'did',
            },
            messageId: {
              type: 'ref',
              ref: 'network.atmail.defs#uuid',
            },
            recipient: {
              type: 'string',
              format: 'did',
            },
            status: {
              type: 'string',
              enum: ['retained', 'deleted'],
              description:
                'retained: the mail and state pair exists. deleted: the pair was permanently deleted and import of this key is suppressed.',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.declaration',
    defs: {
      main: {
        type: 'record',
        key: 'literal:self',
        description:
          'Public Atmail discovery declaration. Versions must be distinct; the mailbox authority must match the declaring account.',
        record: {
          type: 'object',
          required: ['versions', 'mailbox'],
          properties: {
            versions: {
              type: 'array',
              items: {
                type: 'integer',
                minimum: 1,
              },
              minLength: 1,
            },
            mailbox: {
              type: 'string',
              format: 'space-ref',
            },
            limits: {
              type: 'ref',
              ref: 'network.atmail.defs#advertisedLimits',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.defs',
    description:
      'Shared field contracts. Cross-field, identity, and whole-record limits are specified in specs/README.md and exercised by conformance fixtures.',
    defs: {
      uuid: {
        type: 'string',
        minLength: 36,
        maxLength: 36,
        description:
          'Lowercase UUIDv4. Version and variant bits are enforced by Atmail validation.',
      },
      messageRef: {
        type: 'object',
        required: ['sender', 'messageId', 'envelopeCid'],
        properties: {
          sender: {
            type: 'string',
            format: 'did',
          },
          messageId: {
            type: 'ref',
            ref: 'network.atmail.defs#uuid',
          },
          envelopeCid: {
            type: 'cid-link',
          },
        },
      },
      file: {
        type: 'object',
        required: ['attachment', 'name'],
        properties: {
          attachment: {
            type: 'integer',
            minimum: 0,
          },
          name: {
            type: 'string',
            maxLength: 255,
          },
        },
      },
      advertisedLimits: {
        type: 'object',
        required: [],
        properties: {
          maxDeliveryBytes: {
            type: 'integer',
            minimum: 1,
          },
          maxAttachments: {
            type: 'integer',
            minimum: 0,
          },
          maxAttachmentBytes: {
            type: 'integer',
            minimum: 1,
          },
          maxTotalAttachmentBytes: {
            type: 'integer',
            minimum: 1,
          },
        },
      },
      received: {
        type: 'object',
        required: ['sender', 'deliveryUri', 'deliveryCid', 'receivedAt'],
        properties: {
          sender: {
            type: 'string',
            format: 'did',
          },
          deliveryUri: {
            type: 'string',
            format: 'at-uri',
            description:
              'Full Spaces record URI, at:space/{authority}/{spaceType}/{spaceKey}/{writer}/{collection}/{rkey}.',
          },
          deliveryCid: {
            type: 'cid-link',
          },
          receivedAt: {
            type: 'string',
            format: 'datetime',
          },
        },
      },
      sentRecipient: {
        type: 'object',
        description:
          'One intended recipient on a sender-private retained mail record. No publication progress is recorded.',
        required: ['did', 'role'],
        properties: {
          did: {
            type: 'string',
            format: 'did',
          },
          role: {
            type: 'string',
            enum: ['to', 'cc', 'bcc'],
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.delivery',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'One immutable message offered to one recipient. Version 1 requires version=1. Whole-record DRISL-CBOR ceiling: 524288 bytes, excluding blob bytes. CID and authorship require Atmail validation.',
        record: {
          type: 'object',
          required: ['version', 'envelope', 'envelopeCid', 'createdAt'],
          properties: {
            version: {
              type: 'integer',
              minimum: 1,
            },
            envelope: {
              type: 'union',
              refs: ['network.atmail.envelope'],
              closed: false,
            },
            envelopeCid: {
              type: 'cid-link',
            },
            createdAt: {
              type: 'string',
              format: 'datetime',
            },
            context: {
              type: 'array',
              description:
                'Exact ancestor envelopes supplied as forwarded context, in ancestry order. These do not independently authenticate their claimed authors.',
              maxLength: 32,
              items: {
                type: 'ref',
                ref: 'network.atmail.envelope',
              },
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.draft',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Optional saved editable draft keyed by lowercase UUIDv4. All content fields are required; recipient and attachment arrays may be empty. Updates and deletion use record-CID CAS. Send coordination and draft cleanup are client-managed. Whole-record ceiling: 1048576 bytes.',
        record: {
          type: 'object',
          required: [
            'contents',
            'attachments',
            'bcc',
            'createdAt',
            'updatedAt',
          ],
          properties: {
            contents: {
              type: 'ref',
              ref: 'network.atmail.draft#contents',
            },
            attachments: {
              type: 'array',
              items: {
                type: 'blob',
                accept: ['*/*'],
                maxSize: 26214400,
              },
              maxLength: 10,
            },
            bcc: {
              type: 'array',
              items: {
                type: 'string',
                format: 'did',
              },
              maxLength: 100,
            },
            createdAt: {
              type: 'string',
              format: 'datetime',
            },
            updatedAt: {
              type: 'string',
              format: 'datetime',
            },
          },
        },
      },
      contents: {
        type: 'object',
        required: ['to', 'cc', 'subject', 'body', 'files'],
        properties: {
          to: {
            type: 'array',
            items: {
              type: 'string',
              format: 'did',
            },
            maxLength: 100,
          },
          cc: {
            type: 'array',
            items: {
              type: 'string',
              format: 'did',
            },
            maxLength: 100,
          },
          subject: {
            type: 'string',
            maxLength: 1024,
            maxGraphemes: 256,
          },
          files: {
            type: 'array',
            items: {
              type: 'ref',
              ref: 'network.atmail.defs#file',
            },
            maxLength: 10,
          },
          body: {
            type: 'union',
            refs: ['network.atmail.markdown'],
            closed: false,
          },
          ancestors: {
            type: 'array',
            items: {
              type: 'ref',
              ref: 'network.atmail.defs#messageRef',
            },
            maxLength: 32,
            description:
              'Ordered ancestor references, oldest first; the final entry identifies the immediate parent. Omitted or empty for a new conversation.',
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.envelope',
    description:
      'Cleartext envelope with fixed mail contents and an open body union. Required blobs appear only in the outer attachment array; future encrypted envelopes use a distinct Lexicon.',
    defs: {
      main: {
        type: 'object',
        required: ['contents', 'attachments'],
        properties: {
          contents: {
            type: 'ref',
            ref: 'network.atmail.envelope#contents',
          },
          attachments: {
            type: 'array',
            items: {
              type: 'blob',
              accept: ['*/*'],
              maxSize: 26214400,
            },
            maxLength: 10,
          },
        },
      },
      contents: {
        type: 'object',
        required: [
          'messageId',
          'sender',
          'to',
          'cc',
          'subject',
          'files',
          'createdAt',
          'body',
        ],
        properties: {
          messageId: {
            type: 'ref',
            ref: 'network.atmail.defs#uuid',
          },
          sender: {
            type: 'string',
            format: 'did',
          },
          to: {
            type: 'array',
            items: {
              type: 'string',
              format: 'did',
            },
            maxLength: 100,
          },
          cc: {
            type: 'array',
            items: {
              type: 'string',
              format: 'did',
            },
            maxLength: 100,
          },
          subject: {
            type: 'string',
            maxLength: 1024,
            maxGraphemes: 256,
          },
          files: {
            type: 'array',
            items: {
              type: 'ref',
              ref: 'network.atmail.defs#file',
            },
            maxLength: 10,
          },
          createdAt: {
            type: 'string',
            format: 'datetime',
          },
          body: {
            type: 'union',
            refs: ['network.atmail.markdown'],
            closed: false,
          },
          ancestors: {
            type: 'array',
            items: {
              type: 'ref',
              ref: 'network.atmail.defs#messageRef',
            },
            maxLength: 32,
            description:
              'Ordered ancestor references, oldest first; the final entry identifies the immediate parent. Omitted or empty for a new conversation.',
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.label',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Custom private label keyed by lowercase UUIDv4. Name must contain non-whitespace. Duplicate names are allowed. Whole-record ceiling: 4096 bytes. Fixed labels use literal names in state.labels and have no records.',
        record: {
          type: 'object',
          required: ['name'],
          properties: {
            name: {
              type: 'string',
              minLength: 1,
              maxLength: 256,
              maxGraphemes: 64,
            },
            color: {
              type: 'string',
              minLength: 7,
              maxLength: 7,
              description:
                'Lowercase #rrggbb; Atmail validation checks the hexadecimal pattern.',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.mail',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Retained original envelope, sender-private intended recipients, and first-import provenance. Key derives from sender and message ID. Whole-record ceiling: 1048576 bytes. Sent copies are saved only after all intended delivery publications are confirmed.',
        record: {
          type: 'object',
          required: ['envelope', 'envelopeCid', 'storedAt'],
          properties: {
            envelope: {
              type: 'union',
              refs: ['network.atmail.envelope'],
              closed: false,
            },
            envelopeCid: {
              type: 'cid-link',
            },
            storedAt: {
              type: 'string',
              format: 'datetime',
            },
            received: {
              type: 'ref',
              ref: 'network.atmail.defs#received',
            },
            recipients: {
              type: 'array',
              description:
                'Set once when saving the sent copy after all intended publications are confirmed; may be added to a matching self-imported copy. Incoming imports do not set it. Sender-private intended recipients, including Bcc, remain immutable once set. DIDs are distinct; visible To/Cc roles take precedence.',
              minLength: 1,
              maxLength: 100,
              items: {
                type: 'ref',
                ref: 'network.atmail.defs#sentRecipient',
              },
            },
            context: {
              type: 'array',
              description:
                'Exact ancestor envelopes supplied as forwarded context, in ancestry order. These do not independently authenticate their claimed authors.',
              maxLength: 32,
              items: {
                type: 'ref',
                ref: 'network.atmail.envelope',
              },
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.mailbox',
    defs: {
      main: {
        type: 'space',
        key: 'any',
        title: 'Atmail mailbox',
        collections: ['network.atmail.delivery'],
        description:
          "Incoming deliveries in their senders' repositories. Personal profile uses memberspace publicWrite=true and publicRead=false; policy is configured through Spaces.",
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.markdown',
    description:
      'CommonMark 0.31.2 message body. Headers, threading, and attachment descriptions belong to the containing contents object.',
    defs: {
      main: {
        type: 'object',
        required: ['text'],
        properties: {
          text: {
            type: 'string',
            maxLength: 262144,
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.state',
    defs: {
      main: {
        type: 'record',
        key: 'any',
        description:
          'Mutable private mail state. Incoming copies use inbox; outgoing copies use outbox after all intended delivery publications are confirmed. Outbox requires sentAt. Labels must be distinct. Key matches mail. Updates use whole-record CID CAS. Whole-record ceiling: 131072 bytes.',
        record: {
          type: 'object',
          required: ['read', 'placement', 'labels'],
          properties: {
            read: {
              type: 'boolean',
            },
            placement: {
              type: 'string',
              enum: ['inbox', 'outbox'],
              description:
                'Incoming or published outgoing mail. Archiving, trashing, and screening use fixed labels without changing placement.',
            },
            labels: {
              type: 'array',
              items: {
                type: 'string',
                maxLength: 36,
              },
              maxLength: 100,
              description:
                'Fixed names archive, trash, screen, or lowercase UUIDv4 custom label keys. Fixed labels need no label records. screen is valid only in inbox. The 100-entry limit includes both kinds.',
            },
            notes: {
              type: 'string',
              maxLength: 65536,
            },
            sentAt: {
              type: 'string',
              format: 'datetime',
              description:
                'First confirmed publication time, recorded when all intended delivery publications are confirmed. Preserved across label changes.',
            },
          },
        },
      },
    },
  },
  {
    lexicon: 1,
    id: 'network.atmail.store',
    defs: {
      main: {
        type: 'space',
        key: 'any',
        title: 'Atmail private store',
        collections: [
          'network.atmail.mail',
          'network.atmail.state',
          'network.atmail.draft',
          'network.atmail.label',
          'network.atmail.adapter.retention',
          'network.atmail.adapter.publicationAttempt',
          'network.atmail.adapter.publication',
        ],
        description:
          'Private retained mail, saved drafts, custom labels, mail state, and import and publication bookkeeping. Personal profile uses personalspace policy.',
      },
    },
  },
] as const
