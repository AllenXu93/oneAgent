<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { api, ApiError, errorMessage, refOf, reviews, type QueuedMessage, type Ref, type ReviewTask, type Session, type Transcript, type TranscriptEvent } from './api'
  import type { GatewayFeed } from './stream'
  import { shortPath, statusLabel, statusTone } from './format'
  import ReviewTasks from './ReviewTasks.svelte'
  import Composer from './Composer.svelte'
  import { loadSessionSpeed, saveSessionSpeed, type SessionSpeed } from './session-speed'
  import AnnotationPanel from './AnnotationPanel.svelte'
  import { composeQuotedMessage, type DraftQuote } from './draft-quote'
  import { draftKey, type HandoffStatus, type HandoffView } from './composer-draft'
  import TranscriptView from './Transcript.svelte'

  interface ComposerDraft {
    text: string
    quotes: DraftQuote[]
    queue: boolean
    // Bumped on every text edit so a late send response can tell "unchanged"
    // from "edited away and typed back to the same string".
    textRev: number
  }
  const BLANK_DRAFT: ComposerDraft = { text: '', quotes: [], queue: true, textRev: 0 }

  let { session: anchor, route, token, feed, onview, onmembers, onreceiver }: {
    feed?: GatewayFeed
    session: Session; route: Ref & { overview: boolean }; token: string
    onview: (ref: Ref, overview: boolean) => void
    onmembers: (refs: Ref[]) => void
    onreceiver: (ref: Ref) => void
  } = $props()

  let reviewPanel: ReturnType<typeof ReviewTasks>
  let handoffActive = $state(false)
  let handoffMachine = $state('')
  let handoffEngine = $state('')
  let handoffStatus = $state<HandoffStatus>('idle')
  let tasks = $state<ReviewTask[]>([])
  let taskRecipient = $state<Ref | null>(null)
  let taskView = $derived(route.overview)
  let target = $derived(taskView && taskRecipient ? taskRecipient : route)
  let resolved = $state<Session | null>(null)
  let session = $derived(refOf(target) === refOf(anchor) ? anchor : resolved && refOf(resolved) === refOf(target) ? resolved : null)
  type History = { transcript?: Transcript; drafts?: TranscriptEvent[]; error?: string }
  let histories = $state.raw<Record<string, History>>({})
  let streaming = false
  let members = $derived(tasks.length ? [tasks[0].source, ...tasks.flatMap(t =>
    t.child?.native_id ? [{ machine: t.machine, engine: t.engine, native_id: t.child.native_id }] : [])] : [anchor])
  let targetKey = $derived(refOf(target))
  let memberKeys = $derived(members.map(refOf).join('\n'))
  let normalKey = $derived(draftKey(targetKey))
  let handoffTarget = $derived(handoffActive ? { machine: handoffMachine, engine: handoffEngine } : null)
  let draftScope = $derived(draftKey(targetKey, handoffTarget))
  let drafts = $state<Record<string, ComposerDraft>>({})
  let speeds = $state<Record<string, SessionSpeed>>({})
  let codexFastCatalog = $state<Record<string, { models: { id: string; fast?: boolean }[]; default?: string }>>({})
  let currentDraft = $derived(drafts[draftScope] ?? BLANK_DRAFT)
  let normalDraft = $derived(drafts[normalKey] ?? BLANK_DRAFT)
  let quotes = $derived(normalDraft.quotes)
  let codexCanFast = $derived.by(() => {
    if (!session || session.engine !== 'codex') return false
    const cat = codexFastCatalog[session.machine]
    if (!cat?.models?.length) return false
    const activeModel = session.model || cat.default || ''
    return !!activeModel && cat.models.some((model) => model.id === activeModel && model.fast === true)
  })
  let preferredSpeed = $derived(speeds[targetKey] ?? loadSessionSpeed(targetKey))
  let serviceTier = $derived<SessionSpeed | ''>(
    session?.engine === 'codex' && (codexCanFast || !codexFastCatalog[session.machine]) ? preferredSpeed : '',
  )

  function toggleFast(on: boolean) {
    const speed = on ? 'priority' : 'default'
    speeds = { ...speeds, [targetKey]: speed }
    saveSessionSpeed(targetKey, speed)
  }
  let handoffLabel = $derived(handoffActive && handoffMachine ? `${handoffEngine} · ${handoffMachine}` : '')
  let canCopyPlain = $derived(handoffActive && !currentDraft.text.trim() && !!normalDraft.text.trim())
  let view = $state<'chat' | 'tools'>('chat')
  let transcript = $derived(histories[targetKey]?.transcript ?? null)
  let loading = $state(false)
  let error = $state('')
  let sendError = $state('')
  let notice = $state('')
  let sending = $state(false)
  let steering = $state('')
  let queued = $state<QueuedMessage[]>([])
  let queueError = $state('')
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

  function draftFor(key: string): ComposerDraft {
    return drafts[key] ?? BLANK_DRAFT
  }

  function writeDraft(key: string, patch: Partial<ComposerDraft>) {
    drafts = { ...drafts, [key]: { ...draftFor(key), ...patch } }
  }

  function editText(key: string, text: string) {
    writeDraft(key, { text, textRev: draftFor(key).textRev + 1 })
  }

  function applyHandoff(view: HandoffView) {
    handoffActive = view.active
    handoffMachine = view.target?.machine ?? ''
    handoffEngine = view.target?.engine ?? ''
    handoffStatus = view.status
  }

  function selectTarget(ref: Ref, showTask: boolean) {
    if (sending || steering || handoffActive) return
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
    untrack(() => {
      if (key !== priorTarget) {
        priorTarget = key
        annotation = null
        queueSequence++
        queued = []
        error = sendError = queueError = notice = ''
        void syncQueue()
      }
    })
  })

  $effect(() => {
    const stream = feed
    const keys = [...new Set(taskView ? memberKeys.split('\n') : [targetKey])]
    const projection = viewParam
    const overview = taskView
    // The gateway allows eight watches per connection. Larger overviews
    // continue to use the same bounded HTTP polling path as older gateways.
    streaming = !!stream && keys.length <= 8
    loadSequence++
    histories = {}
    error = ''
    loading = true
    const stops = streaming ? keys.map(key => stream!.watch(key, projection, history => {
      loadSequence++
      histories = { ...histories, [key]: history }
      if (!overview) error = history.error ?? ''
      loading = false
      if (atBottom) requestAnimationFrame(scrollToBottom)
    })) : []
    const timer = setTimeout(() => void load(), streaming ? 750 : 0)
    return () => {
      clearTimeout(timer)
      for (const stop of stops) stop()
      loadSequence++
    }
  })

  async function load(silent = false) {
    if (!mounted || (streaming && feed?.ready)) return
    const sequence = ++loadSequence
    if (!silent) loading = true
    const overview = taskView
    const entries = await Promise.all((overview ? members : [target]).map(async ref => {
      try {
        const page = await api.events(token, ref, viewParam, 200)
        return [refOf(ref), { transcript: { ...page, events: page.events ?? [] } }] as const
      } catch (caught) {
        return [refOf(ref), { error: errorMessage(caught) }] as const
      }
    }))
    if (sequence !== loadSequence) return
    histories = Object.fromEntries(entries)
    error = overview ? '' : histories[targetKey]?.error ?? ''
    loading = false
    if (atBottom) requestAnimationFrame(scrollToBottom)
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

  async function deliver(text: string, queue: boolean, isHandoff: boolean) {
    if (sending || steering) return false
    if (!isHandoff && !session) return false
    const receiver = session
    queueSequence++
    sending = true
    sendError = ''
    notice = ''
    try {
      if (isHandoff) return reviewPanel ? await reviewPanel.sendReview(text) : false
      if (!receiver) return false
      const { result } = await api.send(token, receiver, text, queue, serviceTier ? { service_tier: serviceTier } : undefined)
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

  // Capture the draft version before awaiting so a late response only clears
  // the draft it was sent from, never the one the user switched to meanwhile.
  async function submitDraft(request: { text: string; quotes: DraftQuote[]; queue: boolean }) {
    const inHandoff = handoffActive
    if (inHandoff && handoffStatus !== 'ready') return false
    const key = draftScope
    const snapshot = draftFor(key)
    const text = inHandoff ? request.text : composeQuotedMessage(request.quotes, request.text)
    const queue = !inHandoff && !!session?.managed_id && request.queue
    if (!(await deliver(text, queue, inHandoff))) return false
    clearSubmitted(key, snapshot, request.quotes)
    return true
  }

  function clearSubmitted(key: string, snapshot: ComposerDraft, sent: DraftQuote[]) {
    const current = draftFor(key)
    const next: ComposerDraft = { ...current }
    // Only clear text that was not edited while the request was in flight.
    if (current.textRev === snapshot.textRev) next.text = ''
    if (sent.length) next.quotes = current.quotes.filter((quote) => !sent.includes(quote))
    writeDraft(key, next)
  }

  function removeQuote(key: string, quote: DraftQuote) {
    const remaining = draftFor(key).quotes.filter((item) => item.source !== quote.source)
    writeDraft(key, { quotes: remaining })
    const open = annotation
    if (key === normalKey && open && !open.draft && !remaining.some((item) => !open.anchor || item.anchor === open.anchor)) annotation = null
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
    if (add && !existing) writeDraft(normalKey, { quotes: [...quotes, draft] })
    atBottom = false
    annotation = { anchor, draft }
  }

  function toggleAnnotations(anchor: string) {
    if (anchor) atBottom = false
    annotation = annotation?.anchor === anchor && !annotation.draft ? null : { anchor }
  }

  function saveAnnotation(quote: DraftQuote) {
    writeDraft(normalKey, {
      quotes: quotes.some((item) => item.source === quote.source)
        ? quotes.map((item) => item.source === quote.source ? quote : item)
        : [...quotes, quote],
    })
    annotation = null
  }

  function removeAnnotation(quote: DraftQuote) {
    removeQuote(normalKey, quote)
  }

  async function sendAnnotation(quote: DraftQuote) {
    if (handoffActive) return
    const key = normalKey
    if (await deliver(composeQuotedMessage([quote], ''), !!session?.managed_id && draftFor(key).queue, false)) removeQuote(key, quote)
  }

  function copyPlainToHandoff() {
    if (!handoffActive) return
    const plain = draftFor(normalKey).text
    if (!plain.trim()) return
    editText(draftScope, plain)
  }

  function scrollToBottom() {
    if (scrollEl) scrollEl.scrollTop = scrollEl.scrollHeight
  }

  function historyUpdated() {
    if (atBottom) requestAnimationFrame(() => { if (atBottom) scrollToBottom() })
  }

  function trackScroll() {
    if (!scrollEl) return
    atBottom = scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight < 96
  }

  function setView(next: 'chat' | 'tools') {
    if (next === view) return
    view = next
    atBottom = true
  }

  onMount(() => {
    mounted = true
    void syncQueue()
    const tick = setInterval(() => {
      if (!document.hidden && !sending && !steering) {
        void load(true)
        if (live.status === 'in_progress' || live.status === 'held' || queued.length || queueError) void syncQueue()
      }
    }, 4000)
    const wake = () => {
      if (!document.hidden) {
        if (!streaming) void load(true)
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

  $effect(() => {
    const machine = session?.engine === 'codex' ? session.machine : ''
    if (!machine || codexFastCatalog[machine]) return
    const controller = new AbortController()
    void reviews.catalog(token, machine, controller.signal).then((info) => {
      if (controller.signal.aborted) return
      const codex = info?.models?.codex
      codexFastCatalog = {
        ...codexFastCatalog,
        [machine]: { models: codex?.models ?? [], default: codex?.default },
      }
    }).catch(() => {})
    return () => controller.abort()
  })
</script>

{#snippet annotationPanel(spot: string)}
  {#if annotation?.anchor === spot}
    <AnnotationPanel
      items={spot ? quotes.filter((quote) => quote.anchor === spot) : quotes}
      draft={annotation.draft} sending={sending || !!steering} disabled={handoffActive || !session}
      error={sendError}
      onclose={() => { annotation = null }}
      onedit={(draft) => { annotation = { anchor: spot, draft } }}
      onsave={saveAnnotation} onremove={removeAnnotation} onsend={sendAnnotation}
    />
  {/if}
{/snippet}

<div class="detail">
  <ReviewTasks {token} session={anchor} source={session} bind:this={reviewPanel} ontarget={applyHandoff}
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
            <TranscriptView {token} {historyUpdated} ordered={view === 'chat'} cursor={history.transcript.next_cursor}
              running={statusTone(history.transcript) === 'run'} events={history.transcript.events ?? []} drafts={history.drafts} sessionKey={refOf(ref)} {quotes}
              {annotationPanel} openAnchor={annotation?.anchor} oncomment={commentOn} onquote={(spot, text) => commentOn(spot, text, true)} oncomments={toggleAnnotations} />
          {:else if history?.error}
            <p class="error">{history.error}</p>
          {:else}<p class="empty">加载中…</p>{/if}
        </section>
      {/each}
    {:else if transcript}
      <TranscriptView {token} {historyUpdated} ordered={view === 'chat'} cursor={transcript.next_cursor}
        running={statusTone(transcript) === 'run'} events={transcript.events} drafts={histories[targetKey]?.drafts} sessionKey={targetKey} {quotes}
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

  {#if taskView && !handoffActive}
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
  <Composer
    text={currentDraft.text}
    quotes={quotes}
    queue={normalDraft.queue}
    sending={sending || !!steering}
    disabled={handoffActive ? handoffStatus !== 'ready' : !session}
    error={sendError || queueError} {notice}
    canQueue={!!session?.managed_id && !handoffActive}
    canFast={codexCanFast && !handoffActive}
    fast={serviceTier === 'priority'} inheritsSpeed={serviceTier === ''}
    handoff={handoffActive} handoffStatus={handoffStatus} reviewTarget={handoffLabel}
    canCopyPlain={canCopyPlain}
    annotationOpen={annotation?.anchor === ''} {annotationPanel}
    onannotations={() => toggleAnnotations('')}
    ontext={(value) => editText(draftScope, value)}
    onqueue={(value) => writeDraft(normalKey, { queue: value })}
    onfast={toggleFast}
    onsend={submitDraft}
    onexit={() => reviewPanel?.cancel()}
    oncopyplain={copyPlainToHandoff} />
</div>

<style>
  .task-history { margin: 1rem auto; max-width: 48rem; padding: 0 12px; }
  .task-history h2 { font-size: .95rem; }
  .task-history details p { white-space: pre-wrap; overflow-wrap: anywhere; }
  .task-recipient { padding: 4px 12px; font-size: .85rem; }
</style>
