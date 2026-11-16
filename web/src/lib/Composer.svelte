<script lang="ts">
  let {
    sending = false,
    error = '',
    canQueue = false,
    onsend,
  }: {
    sending?: boolean
    error?: string
    canQueue?: boolean
    onsend: (text: string, queue: boolean) => void
  } = $props()

  let text = $state('')
  let queue = $state(false)
  let textarea = $state<HTMLTextAreaElement | null>(null)

  function submit() {
    const value = text.trim()
    if (!value || sending) return
    onsend(value, queue)
    text = ''
    if (textarea) {
      textarea.style.height = 'auto'
    }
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
  <div class="box">
    <textarea
      bind:this={textarea}
      bind:value={text}
      oninput={resize}
      onkeydown={keydown}
      placeholder="发消息给 agent…"
      rows="1"
    ></textarea>
    <button onclick={submit} disabled={sending || !text.trim()}>
      {sending ? '…' : '发送'}
    </button>
  </div>
  <div class="composer-foot">
    {#if canQueue}
      <label class="queue">
        <input type="checkbox" bind:checked={queue} />
        排队发送
      </label>
    {:else}
      <span>续聊这条会话</span>
    {/if}
    <span class="hint">⌘/Ctrl + Enter</span>
  </div>
</div>
