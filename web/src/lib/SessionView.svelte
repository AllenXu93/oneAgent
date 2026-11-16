<script lang="ts">
  import { onMount } from 'svelte'
  import { api, errorMessage, type Session, type Transcript } from './api'
  import { shortPath, statusLabel, statusTone } from './format'
  import Composer from './Composer.svelte'
  import TranscriptView from './Transcript.svelte'

  let { session, token }: { session: Session; token: string } = $props()

  let view = $state<'chat' | 'tools'>('chat')
  let transcript = $state<Transcript | null>(null)
  let loading = $state(false)
  let error = $state('')
  let sendError = $state('')
  let sending = $state(false)
  let atBottom = $state(true)
  let scrollEl = $state<HTMLDivElement | null>(null)

  let viewParam = $derived(view === 'chat' ? 'chat' : 'full')
  let live = $derived({
    status: transcript?.status || session.status,
    incomplete_reason: session.incomplete_reason,
  })

  async function load(silent = false) {
    if (!silent) loading = true
    try {
      transcript = await api.events(token, session, viewParam, 200)
      error = ''
      if (atBottom) requestAnimationFrame(scrollToBottom)
    } catch (caught) {
      error = errorMessage(caught)
    } finally {
      loading = false
    }
  }

  async function send(text: string, queue: boolean) {
    sending = true
    sendError = ''
    try {
      await api.send(token, session, text, queue)
      atBottom = true
      await load(true)
    } catch (caught) {
      sendError = errorMessage(caught)
    } finally {
      sending = false
    }
  }

  function scrollToBottom() {
    if (scrollEl) scrollEl.scrollTop = scrollEl.scrollHeight
  }

  function trackScroll() {
    if (!scrollEl) return
    atBottom = scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight < 96
  }

  function setView(next: 'chat' | 'tools') {
    if (next === view) return
    view = next
    atBottom = true
    void load(true)
  }

  onMount(() => {
    void load()
    const tick = setInterval(() => {
      if (!document.hidden && !sending) void load(true)
    }, 4000)
    const wake = () => {
      if (!document.hidden) void load(true)
    }
    document.addEventListener('visibilitychange', wake)
    return () => {
      clearInterval(tick)
      document.removeEventListener('visibilitychange', wake)
    }
  })
</script>

<div class="detail">
  <div class="detail-bar">
    <span class="dot {statusTone(live)}"></span>
    <span class="status-text">{statusLabel(live)}</span>
    {#if session.cwd}<span class="cwd">{shortPath(session.cwd)}</span>{/if}
    <span class="spacer"></span>
    <div class="segmented">
      <button class:on={view === 'chat'} onclick={() => setView('chat')}>对话</button>
      <button class:on={view === 'tools'} onclick={() => setView('tools')}>工具</button>
    </div>
  </div>

  <div class="scroll" bind:this={scrollEl} onscroll={trackScroll}>
    {#if error}
      <p class="error">{error}</p>
    {/if}
    {#if transcript}
      <TranscriptView events={transcript.events} pending={transcript.pending ?? []} />
    {:else if loading}
      <p class="empty">加载中…</p>
    {/if}
  </div>

  <Composer {sending} error={sendError} canQueue={!!session.managed_id} onsend={send} />
</div>
