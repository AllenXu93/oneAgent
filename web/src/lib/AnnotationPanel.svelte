<script lang="ts">
  import type { DraftQuote } from './draft-quote'

  let { items, draft, sending, disabled, error, onclose, onedit, onsave, onremove, onsend }: {
    items: DraftQuote[]
    draft?: DraftQuote
    sending: boolean
    disabled: boolean
    error: string
    onclose: () => void
    onedit: (quote: DraftQuote) => void
    onsave: (quote: DraftQuote) => void
    onremove: (quote: DraftQuote) => void
    onsend: (quote: DraftQuote) => void
  } = $props()

  let text = $state('')
  let comment = $state('')
  $effect(() => {
    text = draft?.text ?? ''
    comment = draft?.comment ?? ''
  })

  function focusComment(node: HTMLTextAreaElement) {
    node.focus()
  }

  function save(event: SubmitEvent) {
    event.preventDefault()
    if (!draft || !text.trim() || sending) return
    onsave({ ...draft, text: text.trim(), comment: comment.trim() })
  }
</script>

<section class="annotation-panel" aria-label={draft ? '编辑注释' : '待发送的注释'}>
  {#if draft}
    <form class="annotation-form" onsubmit={save}>
      <label>原文片段
        <textarea rows="2" bind:value={text} disabled={sending}></textarea>
      </label>
      <label>评论（可选）
        <textarea rows="2" bind:value={comment} disabled={sending} use:focusComment placeholder="添加可选评论…"></textarea>
      </label>
      <div class="annotation-actions">
        <button type="button" onclick={onclose}>{items.some((item) => item.source === draft?.source) ? '关闭' : '取消'}</button>
        <button type="submit" disabled={sending || !text.trim()}>保存注释</button>
      </div>
    </form>
  {:else}
    <ul class="annotation-list">
      {#each items as quote (quote.source)}
        <li>
          <blockquote>{quote.text}</blockquote>
          {#if quote.comment}<p>{quote.comment}</p>{/if}
          <div class="annotation-actions">
            <button type="button" disabled={sending} onclick={() => onedit(quote)}>编辑</button>
            <button type="button" disabled={sending || disabled} onclick={() => onsend(quote)}>单独发送</button>
            <button type="button" disabled={sending} onclick={() => onremove(quote)}>移除</button>
          </div>
        </li>
      {/each}
    </ul>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  {/if}
</section>
