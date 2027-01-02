<script lang="ts">
  import { untrack, type Snippet } from 'svelte'
  import { api } from './api'
  import { conversationEvents, mergeSummary, type Message, type SummaryHistory } from '../../../../shared/conversation-summary.ts'
  import StepDetails from './StepDetails.svelte'
  import MessageImage from './MessageImage.svelte'
  import type { TranscriptEvent } from './api'
  import type { DraftQuote } from './draft-quote'
  import { clock, toolState } from './format'
  import { renderMarkdown } from './markdown'

  let { events: live, token, ordered, cursor, running, historyUpdated, drafts = [], sessionKey, quotes, annotationPanel, openAnchor, oncomment, onquote, oncomments }: {
    token: string
    ordered: boolean
    cursor: number
    running: boolean
    historyUpdated: () => void
    events: TranscriptEvent[]
    drafts?: TranscriptEvent[]
    sessionKey: string
    quotes: DraftQuote[]
    annotationPanel: Snippet<[string]>
    openAnchor?: string
    oncomment: (anchor: string, text: string) => void
    onquote: (anchor: string, text: string) => void
    oncomments: (anchor: string) => void
  } = $props()
  let history = $state.raw<SummaryHistory>()
  let olderBusy = $state(false)
  let olderError = $state(false)
  let transcript: HTMLDivElement
  let events: (TranscriptEvent & Pick<Message, 'steps' | 'turn_key'>)[] = $derived(ordered ? conversationEvents(history, live, cursor, running) : live)
  let olderRequest: AbortController | undefined

  $effect(() => {
    // Reset page state and cancel pagination on scope changes.
    void sessionKey
    void ordered
    void token
    history = undefined
    olderBusy = olderError = false
    return () => { olderRequest?.abort() }
  })

  // Refresh only when a turn settles, never for each delta.
  const settled = $derived(running ? undefined : cursor)
  $effect(() => {
    if (!ordered) return
    const current = settled
    if (current === undefined && untrack(() => history)) return
    const request = new AbortController()
    api.summary(token, sessionKey, 0, request.signal).then(page => {
      if (request.signal.aborted || !page.ordered) return
      history = mergeSummary(history, page)
      historyUpdated()
    }).catch(() => { /* The event watch stays usable on older gateways. */ })
    return () => request.abort()
  })

  async function older() {
    const before = history?.before
    if (!before || olderBusy) return
    const request = olderRequest = new AbortController()
    olderBusy = true
    olderError = false
    try {
      const page = await api.summary(token, sessionKey, before, request.signal)
      if (!request.signal.aborted && history?.before === before) history = mergeSummary(history, page, before)
    } catch {
      if (!request.signal.aborted) olderError = true
    } finally {
      if (!request.signal.aborted) olderBusy = false
    }
  }

  let selection = $state<{ index: number; text: string } | null>(null)
  let menu = $state<{ anchor: string; text: string; x: number; y: number } | null>(null)
  let menuElement = $state<HTMLDivElement>()

  function readSelection() {
    const current = document.getSelection()
    const anchor = current?.anchorNode
    const element = anchor instanceof Element ? anchor : anchor?.parentElement
    const message = element?.closest<HTMLElement>('[data-annotation-message]')
    const text = current?.toString().trim()
    selection = message && transcript?.contains(message) && current?.focusNode && message.contains(current.focusNode) && text
      ? { index: Number(message.dataset.annotationMessage), text }
      : null
  }

  function messageAnchor(event: TranscriptEvent) {
    return JSON.stringify([sessionKey, event.turn_id, event.ts, event.type])
  }

  function openMenu(event: MouseEvent) {
    readSelection()
    const target = event.target instanceof Element ? event.target.closest<HTMLElement>('[data-annotation-message]') : null
    if (!target || !transcript?.contains(target) || !selection || Number(target.dataset.annotationMessage) !== selection.index) return
    const message = events[selection.index]
    if (!message) return
    event.preventDefault()
    menu = {
      anchor: messageAnchor(message),
      text: selection.text,
      x: Math.max(8, Math.min(event.clientX, innerWidth - 168)),
      y: Math.max(8, Math.min(event.clientY, innerHeight - 86)),
    }
  }

  function outsideMenu(event: PointerEvent) {
    if (menu && event.target instanceof Node && !menuElement?.contains(event.target)) menu = null
  }

  function focusQuote(button: HTMLButtonElement) {
    button.focus({ preventScroll: true })
  }

  function addQuote() {
    if (!menu) return
    onquote(menu.anchor, menu.text)
    menu = null
    document.getSelection()?.removeAllRanges()
  }

  function copyText() {
    if (!menu) return
    if (navigator.clipboard) void navigator.clipboard.writeText(menu.text).catch(() => document.execCommand('copy'))
    else document.execCommand('copy')
    menu = null
  }

  let usage = $derived.by(() => {
    const total = { calls: 0, input: 0, output: 0, cacheRead: 0 }
    for (const event of live) {
      if (!event.usage) continue
      total.calls += 1
      total.input += event.usage.input ?? 0
      total.output += event.usage.output ?? 0
      total.cacheRead += event.usage.cache_read ?? 0
    }
    return total
  })

  function asJSON(value: unknown): string {
    try {
      return JSON.stringify(value, null, 2) ?? ''
    } catch {
      return String(value)
    }
  }
</script>

<svelte:document onselectionchange={readSelection} oncontextmenu={openMenu} onpointerdown={outsideMenu}
  onkeydown={(event) => { if (event.key === 'Escape') menu = null }} />
<svelte:window onblur={() => { menu = null }} />

{#snippet messageMeta(event: TranscriptEvent, index: number)}
  {@const selected = selection?.index === index ? selection.text : ''}
  {@const text = selected || event.text?.trim() || ''}
  {@const anchor = messageAnchor(event)}
  {@const count = quotes.filter((quote) => quote.anchor === anchor).length}
  <div class="stamp message-meta">
    <span>{clock(event.ts)}</span>
    {#if text}
      <button
        class="comment-action"
        type="button"
        onpointerdown={(event) => { if (selected) event.preventDefault() }}
        onclick={() => { oncomment(anchor, text); document.getSelection()?.removeAllRanges() }}
      >{selected ? '评论选中文本' : '评论'}</button>
    {/if}
    {#if count}
      <button class="annotation-badge" type="button" aria-expanded={openAnchor === anchor} onclick={() => oncomments(anchor)}>
        {count} 条评论
      </button>
    {/if}
  </div>
  {@render annotationPanel(anchor)}
{/snippet}

<div class="transcript" bind:this={transcript}>
  {#if menu}
    <div class="quote-context-menu" role="group" aria-label="所选文字操作"
      bind:this={menuElement} style:left={menu.x + 'px'} style:top={menu.y + 'px'}>
      <button type="button" onclick={addQuote} use:focusQuote>引用到会话</button>
      <button type="button" onclick={copyText}>复制</button>
    </div>
  {/if}
  {#if history?.before}
    <button type="button" disabled={olderBusy} onclick={older}>{olderBusy ? '加载中…' : olderError ? '重试加载更早消息' : '加载更早消息'}</button>
  {/if}
  {#each events as event, index (event.message_id || (event.steps ? JSON.stringify([event.turn_key, event.steps.from]) : index))}
    {#if event.steps && event.turn_key}
      <StepDetails {token} {sessionKey} turn={event.turn_key} group={event.steps} />
    {:else if event.type === 'user' || event.type === 'assistant'}
      {@const user = event.type === 'user'}
      {@const display = event.user_display}
      {@const parts = display?.parts ?? event.parts}
      {@const body = display?.text ?? event.text ?? ''}
      <div class="msg" class:user class:assistant={!user}>
        <div class:bubble={user} class:md={!user} data-annotation-message={index}>
          {#if display?.watch}
            {display.watch.session} · {display.watch.status} {display.watch.error ?? ''}
          {:else}
            {#if !parts?.some(part => part.type === 'text' && part.text)}
              {#if user}{body}{:else}{@html renderMarkdown(body)}{/if}
            {/if}
            {#each parts ?? [] as part}
              {#if part.type === 'image'}
                {#if part.attachment_id}<MessageImage {token} {sessionKey} id={part.attachment_id} />{:else}图片暂不可用{/if}
              {:else if user}{part.text ?? ''}{:else}{@html renderMarkdown(part.text ?? '')}{/if}
            {/each}
            {#each display?.files ?? [] as file}<div>{file}</div>{/each}
          {/if}
        </div>
        {@render messageMeta(event, index)}
      </div>
    {:else if event.kind === 'agent_action' || event.kind === 'agent_action_resolved'}
      <!-- Active requests are handled by the originating agent. -->
    {:else if event.type === 'thinking'}
      <details class="thinking">
        <summary>思考</summary>
        <div class="plain">{event.text}</div>
      </details>
    {:else if event.type === 'tool'}
      <details class="tool" class:failed={event.is_error}>
        <summary>
          <span class="tool-name">{event.tool || 'tool'}</span>
          <span class="tool-summary">{event.summary || ''}</span>
          <span class="tool-state">{toolState(event.text)}</span>
        </summary>
        {#if event.output}<pre>{event.output}</pre>{/if}
      </details>
    {:else if event.type === 'tool_use'}
      <details class="tool">
        <summary>
          <span class="tool-name">{event.tool || 'tool'}</span>
          <span class="tool-summary">{event.summary || event.command || event.path || ''}</span>
        </summary>
        {#if event.command}<pre>{event.command}</pre>{/if}
        {#if event.input}<pre>{asJSON(event.input)}</pre>{/if}
      </details>
    {:else if event.type === 'tool_result'}
      <details class="tool" class:failed={event.is_error}>
        <summary><span class="tool-name">{event.tool || 'result'}</span></summary>
        <pre>{event.output}</pre>
      </details>
    {:else if event.type === 'error'}
      <div class="msg error">{event.text}</div>
    {:else if event.type === 'notice' || event.type === 'input_request'}
      <div class="notice">{event.text}</div>
    {:else if event.type === 'usage'}
      <!-- Token accounting is summed into the footer. -->
    {:else if event.text}
      <div class="notice">{event.text}</div>
    {/if}
  {/each}
  {#each drafts as draft (draft.stream_id)}
    {#if draft.type === 'thinking_delta'}
      <details class="thinking"><summary>思考中</summary><div class="plain">{draft.text}</div></details>
    {:else}
      <div class="msg assistant" aria-busy="true"><div class="md">{@html renderMarkdown(draft.text ?? '')}</div></div>
    {/if}
  {/each}

  {#if usage.calls > 0}
    <div class="usage">
      ↑ {usage.input.toLocaleString()} · ↓ {usage.output.toLocaleString()}
      {#if usage.cacheRead}· cache {usage.cacheRead.toLocaleString()}{/if}
    </div>
  {/if}
</div>
