import type {
  Account,
  Bootstrap,
  MailPage,
  Message,
  SendInput,
  SendJob,
} from './types.ts'

const $ = <T extends HTMLElement>(id: string) =>
  document.getElementById(id) as T
const accountSelect = $<HTMLSelectElement>('account')
const dialog = $<HTMLDialogElement>('composer')
const form = $<HTMLFormElement>('compose-form')
const subject = $<HTMLInputElement>('subject')
const body = $<HTMLTextAreaElement>('body')
const search = $<HTMLInputElement>('search')
const sendButton = $<HTMLButtonElement>('send')
const refreshButton = $<HTMLButtonElement>('refresh')
const composeButton = $<HTMLButtonElement>('compose')
const closeButton = $<HTMLButtonElement>('close-composer')
const reader = $('reader')
const emptyReader = reader.cloneNode(true) as HTMLElement
let accounts: Account[] = []
let instance = ''
let account = 'alice'
let view: 'inbox' | 'outbox' = 'inbox'
let messages: Message[] = []
let cursor: string | undefined
let pageCount = 1
let selected: string | undefined
let generation = 0
let lastList = ''
let lastReader = ''
let pending: SendInput | undefined
let replyTo: string | undefined
let sending = false
let toastTimer: ReturnType<typeof setTimeout>
const loading = new Set<number>()

class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}
async function api<T>(path: string, data?: unknown): Promise<T> {
  const response = await fetch('/api/' + path, {
    method: data === undefined ? 'GET' : 'POST',
    headers:
      data === undefined ? undefined : { 'content-type': 'application/json' },
    body: data === undefined ? undefined : JSON.stringify(data),
    signal: AbortSignal.timeout(20_000),
  })
  const result = await response.json()
  if (!response.ok) {
    throw new ApiError(
      response.status,
      result.error ?? 'The mailbox could not be reached',
    )
  }
  return result as T
}
const path = (suffix: string) => `accounts/${account}/${suffix}`
const storageKey = () => `atmail-demo:${instance}:${account}:send`
function savePending() {
  try {
    if (pending) {
      sessionStorage.setItem(storageKey(), JSON.stringify(pending))
    } else {
      sessionStorage.removeItem(storageKey())
    }
  } catch {
    /* In-memory recovery still works when browser storage is unavailable. */
  }
}
function restorePending() {
  try {
    pending =
      JSON.parse(sessionStorage.getItem(storageKey()) ?? 'null') ?? undefined
  } catch {
    pending = undefined
  }
}
function toast(message: string) {
  clearTimeout(toastTimer)
  $('toast').textContent = message
  $('toast').hidden = false
  toastTimer = setTimeout(() => {
    $('toast').hidden = true
  }, 4500)
}
function node<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  className: string,
  text?: string,
) {
  const element = document.createElement(tag)
  element.className = className
  if (text !== undefined) {
    element.textContent = text
  }
  return element
}
function avatar(person: Account) {
  return node('span', 'avatar account-' + person.id, person.name.slice(0, 1))
}
function shortDate(value: string) {
  const date = new Date(value)
  return date.toDateString() === new Date().toDateString()
    ? date.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
    : date.toLocaleDateString([], { month: 'short', day: 'numeric' })
}
function visibleMessages() {
  const query = search.value.toLocaleLowerCase().trim()
  return messages.filter(
    (message) =>
      !query ||
      [
        message.subject,
        message.text,
        message.sender.name,
        ...message.to.map((p) => p.name),
      ]
        .join(' ')
        .toLocaleLowerCase()
        .includes(query),
  )
}
function render() {
  const visible = visibleMessages()
  if (!visible.some((item) => item.key === selected)) {
    selected = matchMedia('(min-width: 851px)').matches
      ? visible[0]?.key
      : undefined
  }
  const signature = JSON.stringify([visible, selected, view])
  if (signature !== lastList) {
    lastList = signature
    const list = $('messages')
    list.replaceChildren()
    if (!visible.length) {
      list.append(
        node(
          'div',
          'empty-list',
          search.value
            ? 'No matching messages.'
            : view === 'inbox'
              ? 'You’re all caught up. New mail will appear here.'
              : 'Your sent messages will appear here.',
        ),
      )
    }
    for (const item of visible) {
      const row = node(
        'button',
        'message-row' + (item.key === selected ? ' selected' : ''),
      )
      row.type = 'button'
      row.setAttribute('aria-pressed', String(item.key === selected))
      const top = node('span', 'row-top')
      top.append(
        node(
          'span',
          'row-name',
          view === 'outbox'
            ? item.to.map((p) => p.name).join(', ')
            : item.sender.name,
        ),
        node('span', 'row-time', shortDate(item.createdAt)),
      )
      row.append(
        top,
        node('span', 'row-subject', item.subject || '(No subject)'),
        node('span', 'row-preview', item.text.replace(/\s+/g, ' ')),
      )
      row.onclick = () => {
        selected = item.key
        render()
      }
      list.append(row)
    }
  }
  $('mail-count').textContent =
    `${visible.length} message${visible.length === 1 ? '' : 's'}${cursor ? ' loaded' : ''}`
  $('load-more').hidden = !cursor || !!search.value
  document
    .querySelector('.mail-layout')!
    .classList.toggle('has-selection', !!selected)
  const item = visible.find((item) => item.key === selected)
  const readerKey = item ? JSON.stringify(item) : ''
  if (readerKey === lastReader && reader.children.length) {
    return
  }
  lastReader = readerKey
  if (!item) {
    reader.replaceChildren(
      ...[...emptyReader.childNodes].map((n) => n.cloneNode(true)),
    )
    return
  }
  reader.replaceChildren()
  const back = node('button', 'mobile-back secondary', 'Back to messages')
  back.onclick = () => {
    selected = undefined
    render()
  }
  const heading = node('div', 'message-heading')
  heading.append(node('h2', '', item.subject || '(No subject)'))
  if (item.sender.id && item.sender.id !== account) {
    const reply = node('button', 'secondary', 'Reply')
    reply.onclick = () => openComposer(item)
    heading.append(reply)
  }
  const meta = node('div', 'message-meta')
  const people = node('div', '')
  people.append(
    node('div', 'sender-name', item.sender.name),
    node(
      'div',
      'message-to',
      'To ' +
        item.to.map((p) => (p.id === account ? 'you' : p.name)).join(', '),
    ),
  )
  meta.append(
    avatar(item.sender),
    people,
    node(
      'time',
      'message-date',
      new Date(item.createdAt).toLocaleString([], {
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
      }),
    ),
  )
  // Mail content is text, never HTML. The example stores the Markdown body but
  // intentionally keeps rendering simple and safe for arbitrary message text.
  reader.append(back, heading, meta, node('div', 'message-body', item.text))
  if (item.history.length) {
    const history = node('section', 'thread-context')
    history.setAttribute('aria-label', 'Conversation history')
    history.append(node('h3', '', 'Earlier in this conversation'))
    for (const ancestor of item.history) {
      const entry = node('article', 'context-message')
      if (ancestor.source === 'missing') {
        entry.append(
          node(
            'p',
            'context-note',
            'Referenced message from ' +
              ancestor.sender.name +
              ' is unavailable.',
          ),
        )
      } else {
        const content = ancestor.content
        entry.append(
          node('h4', '', content.subject || '(No subject)'),
          node(
            'p',
            'context-meta',
            content.sender.name + ' · ' + shortDate(content.createdAt),
          ),
          node('div', 'message-body', content.text),
        )
        if (ancestor.source === 'context') {
          entry.append(
            node(
              'p',
              'context-note',
              'Shared by ' +
                ancestor.sharedBy.name +
                '. Original author is not independently verified.',
            ),
          )
        }
      }
      history.append(entry)
    }
    reader.append(history)
  }
}

async function refresh(manual = false, more = false) {
  const version = generation
  if (!instance || loading.has(version)) {
    return
  }
  const prefix = `accounts/${account}/`
  const folder = view
  loading.add(version)
  if (manual) {
    refreshButton.disabled = true
    $('sync-status').textContent = 'Syncing…'
  }
  try {
    if (!more) {
      await api(prefix + 'sync', {})
    }
    let nextCursor = more ? cursor : undefined
    const items: Message[] = more ? [...messages] : []
    const count = more ? 1 : pageCount
    for (let pageIndex = 0; pageIndex < count; pageIndex++) {
      const query = new URLSearchParams({ view: folder })
      if (nextCursor) {
        query.set('cursor', nextCursor)
      }
      const page = await api<MailPage>(prefix + 'mail?' + query)
      if (version !== generation) {
        return
      }
      items.push(...page.items)
      nextCursor = page.cursor
      if (!nextCursor) {
        break
      }
    }
    if (more) {
      pageCount++
    }
    messages = [...new Map(items.map((item) => [item.key, item])).values()]
    cursor = nextCursor
    $('list-error').hidden = true
    $('sync-status').textContent = 'Synced just now'
    render()
  } catch (error) {
    if (version !== generation) {
      return
    }
    $('sync-status').textContent = 'Not connected'
    $('list-error').textContent =
      error instanceof Error ? error.message : 'Could not refresh your mailbox.'
    $('list-error').hidden = false
  } finally {
    loading.delete(version)
    if (version === generation) {
      refreshButton.disabled = false
    }
  }
}
function changeView(next: 'inbox' | 'outbox') {
  view = next
  generation++
  messages = []
  pageCount = 1
  cursor = undefined
  selected = undefined
  search.value = ''
  $('folder-title').textContent = next === 'inbox' ? 'Inbox' : 'Outbox'
  $('view-crumb').textContent = $('folder-title').textContent
  for (const id of ['inbox', 'outbox']) {
    $(id).classList.toggle('active', id === view)
    if (id === view) {
      $(id).setAttribute('aria-current', 'page')
    } else {
      $(id).removeAttribute('aria-current')
    }
  }
  render()
  void refresh(true)
}
function changeAccount() {
  account = accountSelect.value
  const person = accounts.find((p) => p.id === account)!
  $('account-avatar').className = 'avatar account-' + account
  $('account-avatar').textContent = person.name.slice(0, 1)
  try {
    localStorage.setItem('atmail-demo-account', account)
  } catch {
    /* Optional preference. */
  }
  restorePending()
  changeView('inbox')
  if (pending) {
    openComposer()
    void attemptSend(false)
  }
}

function updateSendButton() {
  const to = [
    ...document.querySelectorAll<HTMLInputElement>('#recipients input:checked'),
  ]
  sendButton.disabled =
    sending || (!pending && (!to.length || !body.value.trim()))
  sendButton.textContent = sending
    ? 'Sending…'
    : pending
      ? 'Retry send'
      : 'Send message'
}
function lockComposer(locked: boolean) {
  subject.readOnly = locked
  body.readOnly = locked
  for (const input of document.querySelectorAll<HTMLInputElement>(
    '#recipients input',
  )) {
    input.disabled = locked
  }
  closeButton.disabled = sending
  accountSelect.disabled = sending
  updateSendButton()
}
function openComposer(reply?: Message) {
  $('send-error').hidden = true
  const person = accounts.find((p) => p.id === account)!
  $('compose-from').textContent = 'FROM ' + person.name.toUpperCase()
  $('composer-title').textContent = pending
    ? 'Continue sending'
    : reply
      ? 'Reply to ' + reply.sender.name
      : 'New message'
  replyTo = pending?.replyTo ?? reply?.key
  subject.value =
    pending?.subject ??
    (reply
      ? /^re:/i.test(reply.subject)
        ? reply.subject
        : 'Re: ' + reply.subject
      : '')
  subject.value = subject.value.slice(0, 200)
  body.value = pending?.text ?? ''
  const recipients = $('recipients')
  recipients.replaceChildren()
  for (const p of accounts.filter((p) => p.id !== account)) {
    const label = node('label', '')
    const checkbox = document.createElement('input')
    checkbox.type = 'checkbox'
    checkbox.value = p.id
    checkbox.checked = pending
      ? pending.to.includes(p.id)
      : reply?.sender.id === p.id
    checkbox.onchange = updateSendButton
    label.append(checkbox, document.createTextNode(p.name))
    recipients.append(label)
  }
  lockComposer(!!pending)
  if (!dialog.open) {
    dialog.showModal()
  }
  if (!pending) {
    if (reply) {
      body.focus()
    } else {
      subject.focus()
    }
  }
}
async function attemptSend(resume: boolean) {
  if (!pending || sending) {
    return
  }
  sending = true
  lockComposer(true)
  $('send-error').hidden = true
  $('send-note').textContent = 'Publishing your message…'
  try {
    let job = await api<SendJob>(path('send'), pending)
    if (resume && job.state === 'failed') {
      job = await api<SendJob>(path(`sends/${job.id}/resume`), {})
    }
    while (job.state === 'sending') {
      await new Promise((resolve) => setTimeout(resolve, 500))
      job = await api<SendJob>(path(`sends/${job.id}`))
    }
    if (job.state !== 'sent') {
      throw new Error(job.error ?? 'Sending paused. Try again to resume.')
    }
    pending = undefined
    savePending()
    dialog.close()
    toast('Message sent')
    await refresh()
  } catch (error) {
    $('send-error').textContent =
      error instanceof Error
        ? error.message
        : 'Sending paused. Retry to continue this message.'
    $('send-error').hidden = false
  } finally {
    sending = false
    lockComposer(!!pending)
    $('send-note').textContent = pending
      ? 'Retry resumes this exact message.'
      : 'Sent from your temporary mailbox.'
  }
}

form.onsubmit = (event) => {
  event.preventDefault()
  if (!pending) {
    pending = {
      id: crypto.randomUUID(),
      to: [
        ...document.querySelectorAll<HTMLInputElement>(
          '#recipients input:checked',
        ),
      ].map((input) => input.value),
      subject: subject.value,
      text: body.value,
      ...(replyTo ? { replyTo } : {}),
    }
    savePending()
  }
  void attemptSend(true)
}
dialog.oncancel = (event) => {
  if (sending) {
    event.preventDefault()
  }
}
closeButton.onclick = () => {
  if (!sending) {
    dialog.close()
  }
}
composeButton.onclick = () => openComposer()
body.oninput = updateSendButton
search.oninput = render
accountSelect.onchange = changeAccount
refreshButton.onclick = () => void refresh(true)
$('load-more').onclick = () => void refresh(false, true)
$('inbox').onclick = () => changeView('inbox')
$('outbox').onclick = () => changeView('outbox')

async function boot() {
  try {
    const config = await api<Bootstrap>('bootstrap')
    if (config.error) {
      throw new Error(config.error)
    }
    if (!config.ready) {
      setTimeout(() => void boot(), 1000)
      return
    }
    instance = config.instance
    accounts = config.accounts
    accountSelect.replaceChildren(
      ...accounts.map((person) => {
        const option = document.createElement('option')
        option.value = person.id
        option.textContent =
          person.name + ' · ' + person.pds.toUpperCase().replace('-', ' ')
        return option
      }),
    )
    let saved = 'alice'
    try {
      saved = localStorage.getItem('atmail-demo-account') ?? saved
    } catch {
      /* Optional preference. */
    }
    accountSelect.value = accounts.some((p) => p.id === saved) ? saved : 'alice'
    accountSelect.disabled = false
    composeButton.disabled = false
    refreshButton.disabled = false
    changeAccount()
    const poll = async () => {
      if (!document.hidden) {
        await refresh()
      }
      setTimeout(() => void poll(), 2000)
    }
    setTimeout(() => void poll(), 2000)
  } catch (error) {
    $('sync-status').textContent = 'Not connected'
    $('messages').replaceChildren(
      node(
        'div',
        'empty-list',
        error instanceof Error
          ? error.message
          : 'Could not start the workspace.',
      ),
    )
    setTimeout(() => void boot(), 3000)
  }
}
void boot()
