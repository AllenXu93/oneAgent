<script lang="ts">
  import type { Snippet } from 'svelte'
  import { composeQuotedMessage, type DraftQuote } from './draft-quote'

  let {
    sending = false,
    disabled = false,
    error = '',
    notice = '',
    canQueue = false,
    reviewTarget = '',
    quotes = $bindable<DraftQuote[]>([]),
    queue = $bindable(true),
    annotationOpen = false,
    annotationPanel,
    onannotations,
    onsend,
  }: {
    sending?: boolean
    disabled?: boolean
    error?: string
    notice?: string
    canQueue?: boolean
    reviewTarget?: string
    quotes?: DraftQuote[]
    queue?: boolean
    annotationOpen?: boolean
    annotationPanel: Snippet<[string]>
    onannotations: () => void
    onsend: (text: string, queue: boolean) => Promise<boolean>
  } = $props()

  let text = $state('')
  let textarea = $state<HTMLTextAreaElement | null>(null)

  async function submit() {
    const draft = text
    const cited = reviewTarget ? [] : quotes.slice()
    if ((!draft.trim() && !cited.length) || sending || disabled) return
    if (!(await onsend(reviewTarget ? draft : composeQuotedMessage(cited, draft), canQueue && queue))) return
    if (text === draft) text = ''
    quotes = quotes.filter((quote) => !cited.includes(quote))
    resize()
  }

  function resize() {
    if (!textarea) return
    textarea.style.height = 'auto'
    textarea.style.height = `${Math.min(textarea.scrollHeight, 160)}px`
  }

  function keydown(event: KeyboardEvent) {
    if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
      event.preventDefault()
      submit()
    }
  }
</script>

<div class="composer">
  {#if error}<p class="error">{error}</p>{/if}
  {#if notice}<p class="send-notice" role="status">{notice}</p>{/if}
  {#if !reviewTarget && quotes.length}
    <button class="annotation-summary" type="button" aria-expanded={annotationOpen} onclick={onannotations}>
      {quotes.length} 条注释
    </button>
    {@render annotationPanel('')}
  {/if}
  <div class="box">
    <textarea
      bind:this={textarea}
      bind:value={text}
      oninput={resize}
      onkeydown={keydown}
      placeholder={reviewTarget ? `给 ${reviewTarget} 的交接原话…` : '发消息给 agent…'}
      rows="1"
    ></textarea>
    <button onclick={submit} disabled={sending || disabled || (!text.trim() && (!!reviewTarget || !quotes.length))}>
      {sending ? '…' : reviewTarget ? '交接并发送' : '发送'}
    </button>
  </div>
  <div class="composer-foot">
    {#if canQueue}
      <label class="queue">
        <input type="checkbox" bind:checked={queue} />
        排队发送
      </label>
    {:else}
      <span>{reviewTarget || '续聊这条会话'}</span>
    {/if}
    <span class="hint">⌘/Ctrl + Enter</span>
  </div>
</div>
