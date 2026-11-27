<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { api, ApiError, errorMessage, refOf, type QueuedMessage, type Ref, type ReviewTask, type Session, type Transcript } from './api'
  import { shortPath, statusLabel, statusTone } from './format'
  import ReviewTasks from './ReviewTasks.svelte'
  import Composer from './Composer.svelte'
  import AnnotationPanel from './AnnotationPanel.svelte'
  import { composeQuotedMessage, type DraftQuote } from './draft-quote'
  import TranscriptView from './Transcript.svelte'

  let { session: anchor, route, token, onview, onmembers, onreceiver }: {
    session: Session; route: Ref & { overview: boolean }; token: string
    onview: (ref: Ref, overview: boolean) => void
    onmembers: (refs: Ref[]) => void
    onreceiver: (ref: Ref) => void
  } = $props()

  let reviewPanel: ReturnType<typeof ReviewTasks>
  let reviewTarget = $state('')
  let reviewReady = $state(false)
  let tasks = $state<ReviewTask[]>([])
  let taskRecipient = $state<Ref | null>(null)
  let taskView = $derived(route.overview)
  let target = $derived(taskView && taskRecipient ? taskRecipient : route)
  let resolved = $state<Session | null>(null)
  let session = $derived(refOf(target) === refOf(anchor) ? anchor : resolved && refOf(resolved) === refOf(target) ? resolved : null)
  let histories = $state<Record<string, { transcript?: Transcript; error?: string }>>({})
  let members = $derived(tasks.length ? [tasks[0].source, ...tasks.flatMap(t =>
    t.child?.native_id ? [{ machine: t.machine, engine: t.engine, native_id: t.child.native_id }] : [])] : [anchor])
  let targetKey = $derived(refOf(target))
  let memberKeys = $derived(members.map(refOf).join('\n'))
  let view = $state<'chat' | 'tools'>('chat')
  let transcript = $state<Transcript | null>(null)
  let loading = $state(false)
  let error = $state('')
  let sendError = $state('')
  let notice = $state('')
  let sending = $state(false)
  let steering = $state('')
  let queued = $state<QueuedMessage[]>([])
  let queueError = $state('')
  let quotes = $state<DraftQuote[]>([])
  let queue = $state(true)
  let annotation = $state<{ anchor: string; draft?: DraftQuote } | null>(null)
  let atBottom = $state(true)
  let scrollEl = $state<HTMLDivElement | null>(null)
  let loadSequence = 0
  let queueSequence = 0
  let queueReading = false
  let mounted = false

  let viewParam = $derived(view === 'chat' ? 'chat' : 'full')
  let live = $derived({
    status: transcript?.status || session?.status || '',
    incomplete_reason: session?.incomplete_reason,
  })

  function selectTarget(ref: Ref, showTask: boolean) {
    if (sending || steering || reviewTarget) return
    if (showTask) taskRecipient = ref
    onview(ref, showTask)
  }

  $effect(() => onmembers(members))
  $effect(() => onreceiver(target))

  $effect(() => {
    const ref = target
    if (refOf(ref) === refOf(anchor)) return
    let active = true
    api.get(token, ref).then(value => {
      if (active) resolved = value
    }).catch(caught => {
      if (active) sendError = errorMessage(caught)
    })
    return () => { active = false }
  })

  let priorTarget = ''
  $effect(() => {
    const key = targetKey
    const loadKey = taskView ? memberKeys : key
    untrack(() => {
      if (key !== priorTarget) {
        priorTarget = key
        annotation = null
        transcript = null
        queueSequence++
        queued = []
        error = sendError = queueError = notice = ''
        void syncQueue()
      }
      if (loadKey) void load()
    })
  })

  async function load(silent = false) {
    if (!mounted) return
    const sequence = ++loadSequence
    if (!silent) loading = true
    try {
      if (taskView) {
        const entries = await Promise.all(members.map(async ref => {
          try {
            return [refOf(ref), { transcript: await api.events(token, ref, viewParam, 200) }] as const
          } catch (caught) {
            return [refOf(ref), { error: errorMessage(caught) }] as const
          }
        }))
        if (sequence !== loadSequence) return
        histories = Object.fromEntries(entries)
        transcript = histories[refOf(target)]?.transcript ?? null
      } else {
        const page = await api.events(token, target, viewParam, 200)
        if (sequence !== loadSequence) return
        transcript = { ...page, events: page.events ?? [] }
      }
      if (sequence !== loadSequence) return
      error = ''
      if (atBottom) requestAnimationFrame(scrollToBottom)
    } catch (caught) {
      if (sequence === loadSequence) error = errorMessage(caught)
    } finally {
      if (sequence === loadSequence) loading = false
    }
  }

  async function syncQueue() {
    const receiver = session
    if (!mounted || !receiver?.managed_id || queueReading || sending || steering) return
    const sequence = queueSequence
    queueReading = true
    try {
      const { result } = await api.queue(token, receiver)
      if (mounted && sequence === queueSequence) {
        queued = result
        queueError = ''
      }
    } catch (caught) {
      if (mounted && sequence === queueSequence && !(caught instanceof ApiError && caught.status === 403)) {
        queueError = `读取队列失败：${errorMessage(caught)}`
      }
    } finally {
      queueReading = false
      if (sequence !== queueSequence) void syncQueue()
    }
  }

  async function send(text: string, queue: boolean) {
    if (sending || steering || (!session && !reviewTarget)) return false
    const receiver = session
    queueSequence++
    sending = true
    sendError = ''
    notice = ''
    try {
      if (reviewTarget) return await reviewPanel.sendReview(text)
      if (!receiver) return false
      const { result } = await api.send(token, receiver, text, queue)
      if (result?.mode === 'queued') {
        notice = '已排队'
      } else if (result?.mode === 'steered') {
        notice = '已加入当前回合'
      }
      atBottom = true
      await load(true)
      return true
    } catch (caught) {
      sendError = errorMessage(caught)
      return false
    } finally {
      sending = false
      void syncQueue()
    }
  }

  async function steer(item: QueuedMessage) {
    if (steering || sending || !session) return
    queueSequence++
    steering = item.turn_id
    sendError = ''
    notice = ''
    try {
      const { result } = await api.steer(token, session, item.turn_id)
      if (result?.mode === 'steered' || result?.mode === 'done') {
        queued = queued.filter(({ turn_id }) => turn_id !== item.turn_id)
        notice = result.mode === 'steered' ? '已加入当前回合' : '这条消息已经运行过了'
        await load(true)
      } else {
        notice = '未能加入当前回合，消息仍按原顺序排队'
      }
    } catch (caught) {
      sendError = `引导失败：${errorMessage(caught)}`
    } finally {
      steering = ''
      void syncQueue()
    }
  }

  function commentOn(anchor: string, text: string, add = false) {
    const source = JSON.stringify([anchor, text])
    const existing = quotes.find((quote) => quote.source === source)
    const draft = existing ?? { source, anchor, text, comment: '' }
    if (add && !existing) quotes = [...quotes, draft]
    atBottom = false
    annotation = { anchor, draft }
  }

  function toggleAnnotations(anchor: string) {
    if (anchor) atBottom = false
    annotation = annotation?.anchor === anchor && !annotation.draft ? null : { anchor }
  }

  function saveAnnotation(quote: DraftQuote) {
    quotes = quotes.some((item) => item.source === quote.source)
      ? quotes.map((item) => item.source === quote.source ? quote : item)
      : [...quotes, quote]
    annotation = null
  }

  function removeAnnotation(quote: DraftQuote) {
    quotes = quotes.filter((item) => item.source !== quote.source)
    const open = annotation
    if (open && !open.draft && !quotes.some((item) => !open.anchor || item.anchor === open.anchor)) annotation = null
  }

  async function sendAnnotation(quote: DraftQuote) {
    if (reviewTarget) return
    if (await send(composeQuotedMessage([quote], ''), !!session?.managed_id && queue)) removeAnnotation(quote)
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
    mounted = true
    void load()
    void syncQueue()
    const tick = setInterval(() => {
      if (!document.hidden && !sending && !steering) {
        void load(true)
        if (live.status === 'in_progress' || live.status === 'held' || queued.length || queueError) void syncQueue()
      }
    }, 4000)
    const wake = () => {
      if (!document.hidden) {
        void load(true)
        void syncQueue()
      }
    }
    document.addEventListener('visibilitychange', wake)
    return () => {
      mounted = false
      loadSequence++
      clearInterval(tick)
      document.removeEventListener('visibilitychange', wake)
    }
  })

  $effect(() => {
    if (session?.managed_id) untrack(() => void syncQueue())
  })
</script>

{#snippet annotationPanel(spot: string)}
  {#if annotation?.anchor === spot}
    <AnnotationPanel
      items={spot ? quotes.filter((quote) => quote.anchor === spot) : quotes}
      draft={annotation.draft} sending={sending || !!steering} disabled={!!reviewTarget || !session}
      error={sendError}
      onclose={() => { annotation = null }}
      onedit={(draft) => { annotation = { anchor: spot, draft } }}
      onsave={saveAnnotation} onremove={removeAnnotation} onsend={sendAnnotation}
    />
  {/if}
{/snippet}

<div class="detail">
  <ReviewTasks {token} session={anchor} source={session} bind:this={reviewPanel} ontarget={(name, ready) => { reviewTarget = name; reviewReady = ready }}
    onitems={(items) => tasks = items} onselect={selectTarget} />
  <div class="detail-bar">
    {#if taskView}<span>任务总览</span>{:else}<span>{target.engine} · {target.machine}</span>{/if}
    <span class="dot {statusTone(live)}"></span>
    <span class="status-text">{statusLabel(live)}</span>
    {#if session?.cwd}<span class="cwd">{shortPath(session.cwd)}</span>{/if}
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
    {#if taskView}
      {#each members as ref (refOf(ref))}
        {@const history = histories[refOf(ref)]}
        {@const task = tasks.find(t => t.machine === ref.machine && t.engine === ref.engine && t.child?.native_id === ref.native_id)}
        <section class="task-history">
          <h2>{ref.engine} · {task ? '代码审查' : '实现'} · {ref.machine}</h2>
          {#if task}
            <details>
              <summary>交接记录</summary>
              <p>{task.instruction}</p>
              {#if task.requirement && task.requirement !== task.instruction}<p>{task.requirement}</p>{/if}
              {#if task.paths?.length}<p>{task.paths.join('、')}</p>
              {:else if task.base}<p>{task.base.slice(0, 12)}</p>{/if}
            </details>
          {/if}
          {#if history?.transcript}
            <TranscriptView events={history.transcript.events ?? []} sessionKey={refOf(ref)} {quotes}
              {annotationPanel} openAnchor={annotation?.anchor} oncomment={commentOn} onquote={(spot, text) => commentOn(spot, text, true)} oncomments={toggleAnnotations} />
          {:else if history?.error}
            <p class="error">{history.error}</p>
          {:else}<p class="empty">加载中…</p>{/if}
        </section>
      {/each}
    {:else if transcript}
      <TranscriptView events={transcript.events} sessionKey={targetKey} {quotes}
        {annotationPanel} openAnchor={annotation?.anchor} oncomment={commentOn} onquote={(spot, text) => commentOn(spot, text, true)} oncomments={toggleAnnotations} />
    {:else if loading}
      <p class="empty">加载中…</p>
    {/if}
  </div>

  {#if queued.length}
    <ul class="composer-items queued-messages" aria-label="排队消息">
      {#each queued as item, index (item.turn_id || index)}
        <li>
          <span class="item-label">已排队</span>
          <span class="item-text" title={item.text}>{item.text}</span>
          {#if item.steerable}
            <button type="button" onclick={() => steer(item)} disabled={sending || !!steering}>
              {steering === item.turn_id ? '引导中…' : '转入当前'}
            </button>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}

  {#if taskView && !reviewTarget}
    <label class="task-recipient">发给
      <select value={refOf(target)} disabled={sending || !!steering} onchange={(event) => {
        const ref = members.find(r => refOf(r) === event.currentTarget.value)
        if (ref) taskRecipient = ref
      }}>
        {#each members as ref (refOf(ref))}
          <option value={refOf(ref)}>{ref.engine} · {ref.machine}</option>
        {/each}
      </select>
    </label>
  {/if}
  <Composer sending={sending || !!steering} disabled={reviewTarget ? !reviewReady : !session} error={sendError || queueError} {notice}
    canQueue={!!session?.managed_id && !reviewTarget} {reviewTarget} bind:quotes bind:queue
    annotationOpen={annotation?.anchor === ''} {annotationPanel}
    onannotations={() => toggleAnnotations('')} onsend={send} />
</div>

<style>
  .task-history { margin: 1rem auto; max-width: 48rem; padding: 0 12px; }
  .task-history h2 { font-size: .95rem; }
  .task-history details p { white-space: pre-wrap; overflow-wrap: anywhere; }
  .task-recipient { padding: 4px 12px; font-size: .85rem; }
</style>
