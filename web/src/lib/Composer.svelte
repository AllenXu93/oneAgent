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
    canFast = false,
    fast = false,
    inheritsSpeed = false,
    handoff = false,
    handoffStatus = 'idle',
    reviewTarget = '',
    canCopyPlain = false,
    annotationOpen = false,
    annotationPanel,
    onannotations,
    ontext,
    onqueue,
    onfast,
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
    canFast?: boolean
    fast?: boolean
    inheritsSpeed?: boolean
    handoff?: boolean
    handoffStatus?: HandoffStatus
    reviewTarget?: string
    canCopyPlain?: boolean
    annotationOpen?: boolean
    annotationPanel: Snippet<[string]>
    onannotations: () => void
    ontext: (value: string) => void
    onqueue: (value: boolean) => void
    onfast?: (value: boolean) => void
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
    <div class="foot-left">
      {#if canQueue && !handoff}
        <label class="queue">
          <input type="checkbox" checked={queue} onchange={(event) => onqueue(event.currentTarget.checked)} />
          排队发送
        </label>
      {:else}
        <span>{handoff ? '交接模式' : '续聊这条会话'}</span>
      {/if}
      {#if canFast && !handoff && onfast}
        <button
          type="button"
          class="fast-toggle"
          class:active={fast}
          aria-pressed={inheritsSpeed ? 'mixed' : fast}
          disabled={sending}
          title={inheritsSpeed ? '跟随 Codex CLI 的速度设置。点击指定 Fast'
            : fast ? 'Fast 已开启。点击切回标准速度' : '标准速度。点击开启 Fast'}
          onclick={() => onfast(!fast)}
        >
          <svg width="12" height="12" viewBox="0 0 24 24" aria-hidden="true">
            {#if fast}
              <path fill="currentColor" d="M13.6 2.5L4.8 13.6h6.1l-.9 7.9 8.8-11.1h-6.1l.9-7.9Z"/>
            {:else}
              <path fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round" d="M13.6 2.5L4.8 13.6h6.1l-.9 7.9 8.8-11.1h-6.1l.9-7.9Z"/>
            {/if}
          </svg>
          <span>Fast</span>
        </button>
      {/if}
    </div>
    <span class="hint">⌘/Ctrl + Enter</span>
  </div>
</div>

<style>
  .handoff-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 4px 2px; font-size: .82rem; }
  .handoff-target { font-weight: 600; }
  .handoff-note { color: var(--muted); }
  .foot-left { display: inline-flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .fast-toggle {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid var(--line, #E9EAED);
    background: var(--panel, #FFFFFF);
    color: var(--muted, #6B7280);
    font: inherit;
    font-size: 0.78rem;
    font-weight: 500;
    cursor: pointer;
  }
  .fast-toggle.active {
    background: rgba(229, 138, 18, 0.13);
    border-color: rgba(229, 138, 18, 0.5);
    color: #B86506;
    font-weight: 600;
  }
  @media (prefers-color-scheme: dark) {
    .fast-toggle.active {
      background: rgba(255, 160, 44, 0.16);
      border-color: rgba(255, 160, 44, 0.52);
      color: #FFA02C;
    }
  }
  .handoff-note.bad { color: var(--fail); }
  .handoff-action { margin-left: auto; padding: 2px 8px; font-size: .78rem; }
  .handoff-action + .handoff-action { margin-left: 0; }
</style>
