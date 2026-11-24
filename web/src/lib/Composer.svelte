<script lang="ts">
  let {
    sending = false,
    disabled = false,
    error = '',
    notice = '',
    canQueue = false,
    reviewTarget = '',
    quotes = $bindable<string[]>([]),
    onsend,
  }: {
    sending?: boolean
    disabled?: boolean
    error?: string
    notice?: string
    canQueue?: boolean
    reviewTarget?: string
    quotes?: string[]
    onsend: (text: string, queue: boolean) => Promise<boolean>
  } = $props()

  let text = $state('')
  let queue = $state(true)
  let textarea = $state<HTMLTextAreaElement | null>(null)

  async function submit() {
    const draft = text
    const cited = reviewTarget ? [] : quotes.slice()
    if ((!draft.trim() && !cited.length) || sending || disabled) return
    const blocks = cited.map((quote) => quote.split('\n').map((line) => `> ${line}`).join('\n'))
    blocks.push(draft.trim() || '请只处理上面引用的内容。')
    if (!(await onsend(reviewTarget ? draft : blocks.join('\n\n'), canQueue && queue))) return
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
    <ul class="composer-items draft-quotes" aria-label="草稿引用">
      {#each quotes as quote (quote)}
        <li>
          <span class="item-label">引用</span>
          <span class="item-text" title={quote}>{quote}</span>
          <button type="button" aria-label="移除此条引用" onclick={() => (quotes = quotes.filter((item) => item !== quote))}>×</button>
        </li>
      {/each}
    </ul>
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
