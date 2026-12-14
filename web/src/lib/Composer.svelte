<script lang="ts">
  import { tick, type Snippet } from 'svelte'
  import type { DraftQuote } from './draft-quote'
  import type { HandoffStatus } from './composer-draft'

  let {
    text = '',
    quotes = [],
    queue = true,
    sending = false,
    disabled = false,
    error = '',
    notice = '',
    canQueue = false,
    handoff = false,
    handoffStatus = 'idle',
    reviewTarget = '',
    canCopyPlain = false,
    annotationOpen = false,
    annotationPanel,
    onannotations,
    ontext,
    onqueue,
    onsend,
    onexit,
    oncopyplain,
  }: {
    text?: string
    quotes?: DraftQuote[]
    queue?: boolean
    sending?: boolean
    disabled?: boolean
    error?: string
    notice?: string
    canQueue?: boolean
    handoff?: boolean
    handoffStatus?: HandoffStatus
    reviewTarget?: string
    canCopyPlain?: boolean
    annotationOpen?: boolean
    annotationPanel: Snippet<[string]>
    onannotations: () => void
    ontext: (value: string) => void
    onqueue: (value: boolean) => void
    onsend: (request: { text: string; quotes: DraftQuote[]; queue: boolean }) => Promise<boolean>
    onexit: () => void
    oncopyplain: () => void
  } = $props()

  let textarea = $state<HTMLTextAreaElement | null>(null)
  let blocked = $derived(sending || disabled || (handoff && handoffStatus !== 'ready'))

  async function submit() {
    const draft = text
    const cited = handoff ? [] : quotes.slice()
    if ((!draft.trim() && !cited.length) || blocked) return
    await onsend({ text: draft, quotes: cited, queue: canQueue && queue })
  }

  function resize() {
    if (!textarea) return
    textarea.style.height = 'auto'
    textarea.style.height = `${Math.min(textarea.scrollHeight, 160)}px`
  }

  $effect(() => {
    text
    void tick().then(resize)
  })

  function keydown(event: KeyboardEvent) {
    if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
      event.preventDefault()
      void submit()
    }
  }
</script>

<div class="composer">
  {#if handoff}
    <div class="handoff-bar" role="status">
      <span class="handoff-target">交接给 {reviewTarget || '…'}</span>
      {#if handoffStatus === 'scanning'}
        <span class="handoff-note">正在读取工作区…</span>
      {:else if handoffStatus === 'empty'}
        <span class="handoff-note bad">没有可用机器</span>
      {:else if handoffStatus === 'error'}
        <span class="handoff-note bad">读取工作区失败</span>
      {:else if handoffStatus === 'busy'}
        <span class="handoff-note">正在交接…</span>
      {/if}
      {#if canCopyPlain}
        <button type="button" class="handoff-action" onclick={oncopyplain}>复制普通草稿</button>
      {/if}
      <button type="button" class="handoff-action" onclick={onexit} disabled={sending}>退出交接</button>
    </div>
  {/if}
  {#if error}<p class="error">{error}</p>{/if}
  {#if notice}<p class="send-notice" role="status">{notice}</p>{/if}
  {#if !handoff && quotes.length}
    <button class="annotation-summary" type="button" aria-expanded={annotationOpen} onclick={onannotations}>
      {quotes.length} 条注释
    </button>
    {@render annotationPanel('')}
  {/if}
  <div class="box">
    <textarea
      bind:this={textarea}
      value={text}
      oninput={(event) => { ontext(event.currentTarget.value); resize() }}
      onkeydown={keydown}
      placeholder={handoff ? '交接原话…' : '发消息给 agent…'}
      rows="1"
    ></textarea>
    <button onclick={submit} disabled={blocked || (!text.trim() && (handoff || !quotes.length))}>
      {sending ? '…' : handoff ? '交接并发送' : '发送'}
    </button>
  </div>
  <div class="composer-foot">
    {#if canQueue && !handoff}
      <label class="queue">
        <input type="checkbox" checked={queue} onchange={(event) => onqueue(event.currentTarget.checked)} />
        排队发送
      </label>
    {:else}
      <span>{handoff ? '交接模式' : '续聊这条会话'}</span>
    {/if}
    <span class="hint">⌘/Ctrl + Enter</span>
  </div>
</div>

<style>
  .handoff-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 4px 2px; font-size: .82rem; }
  .handoff-target { font-weight: 600; }
  .handoff-note { color: var(--muted); }
  .handoff-note.bad { color: var(--fail); }
  .handoff-action { margin-left: auto; padding: 2px 8px; font-size: .78rem; }
  .handoff-action + .handoff-action { margin-left: 0; }
</style>
