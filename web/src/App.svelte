<script lang="ts">
  import { onMount } from 'svelte'
  import { api, ApiError, errorMessage, refOf, type Ref, type Session } from './lib/api'
  import { GatewayFeed } from './lib/stream'
  import { title } from './lib/format'
  import ReviewTasks from './lib/ReviewTasks.svelte'
  import SessionList from './lib/SessionList.svelte'
  import SessionView from './lib/SessionView.svelte'

  // Remove credentials persisted by older builds, even before first login.
  // Browser privacy settings can deny access to storage entirely.
  try { localStorage.removeItem('oneagent.token') } catch { /* storage unavailable */ }
  let token = $state('')
  let feed = $state.raw<GatewayFeed>()
  let listSequence = 0
  $effect(() => {
    const secret = token
    if (!secret) return
    const stream = new GatewayFeed(secret, rows => {
      if (token !== secret) return
      listSequence++
      sessions = rows
      loading = false
      error = ''
    })
    feed = stream
    stream.connect()
    loading = true
    const fallback = setTimeout(() => {
      if (!stream.ready && !document.hidden) void load()
    }, 750)
    return () => {
      clearTimeout(fallback)
      listSequence++
      stream.close()
    }
  })
  let tokenDraft = $state('')
  let sessions = $state<Session[]>([])
  let loading = $state(false)
  let error = $state('')
  let hashRef = $state<(Ref & { overview: boolean }) | null>(parseHash())
  let query = $state('')
  let machine = $state('')

  let linked = $state<Session | null>(null)
  let selected = $derived(hashRef ? (sessions.find((session) => sameRef(session, hashRef!)) ?? (linked && sameRef(linked, hashRef) ? linked : null)) : null)
  let taskAnchor = $state<Session | null>(null)
  let taskMembers = $state<string[]>([])
  let taskReceiver = $state<Ref | null>(null)
  let detail = $derived(taskAnchor || selected)

  $effect(() => {
    const ref = hashRef, secret = token
    if (!ref || !secret || sessions.some(s => sameRef(s, ref))) return
    let active = true
    api.get(secret, ref).then(s => { if (active) linked = s }).catch(e => { if (active) error = errorMessage(e) })
    return () => { active = false }
  })

  function parseHash(): (Ref & { overview: boolean }) | null {
    const match = location.hash.match(/^#\/(s|task)\/([^/]+)\/([^/]+)\/([^/]+)$/)
    if (!match) return null
    return {
      overview: match[1] === 'task',
      machine: decodeURIComponent(match[2]),
      engine: decodeURIComponent(match[3]),
      native_id: decodeURIComponent(match[4]),
    }
  }

  function sameRef(session: Session, ref: Ref): boolean {
    return session.machine === ref.machine && session.engine === ref.engine && session.native_id === ref.native_id
  }

  function open(session: Session) {
    taskAnchor = null
    taskMembers = []
    taskReceiver = null
    location.hash = `#/s/${encodeURIComponent(session.machine)}/${encodeURIComponent(session.engine)}/${encodeURIComponent(session.native_id)}`
  }

  function showTaskView(ref: Ref, overview: boolean) {
    if (!detail) return
    taskAnchor = detail
    const hash = '#/' + (overview ? 'task' : 's') + '/' + [ref.machine, ref.engine, ref.native_id].map(encodeURIComponent).join('/')
    if (location.hash !== hash) history.pushState(null, '', hash)
    hashRef = {...ref, overview}
  }

  function close() {
    if (history.length > 1) {
      history.back()
      return
    }
    history.replaceState(null, '', location.pathname + location.search)
    hashRef = null
    taskAnchor = null
  }

  async function load() {
    if (!token) return
    const sequence = ++listSequence
    loading = true
    try {
      const rows = (await api.list(token)).sessions
      if (sequence !== listSequence) return
      sessions = rows
      error = ''
    } catch (caught) {
      if (sequence !== listSequence) return
      error = errorMessage(caught)
      if (caught instanceof ApiError && caught.status === 401) {
        signOut()
        error = errorMessage(caught)
      }
    } finally {
      if (sequence === listSequence) loading = false
    }
  }

  function signIn() {
    const value = tokenDraft.trim()
    if (!value) return
    token = value
    tokenDraft = ''
  }

  function signOut() {
    linked = null
    token = ''
    sessions = []
    hashRef = null
    taskAnchor = null
    taskMembers = []
    taskReceiver = null
    error = ''
    location.hash = ''
  }

  onMount(() => {
    const onHash = () => {
      const next = parseHash()
      if (!next || !taskMembers.includes(refOf(next))) {
        taskAnchor = null
        taskReceiver = null
      }
      hashRef = next
    }
    window.addEventListener('hashchange', onHash)
    const tick = setInterval(() => {
      if (!document.hidden && token && !feed?.ready) void load()
    }, 8000)
    const wake = () => {
      if (document.hidden) feed?.pause()
      else if (token) feed?.connect()
    }
    document.addEventListener('visibilitychange', wake)
    return () => {
      window.removeEventListener('hashchange', onHash)
      clearInterval(tick)
      document.removeEventListener('visibilitychange', wake)
    }
  })
</script>

{#if !token}
  <main class="login">
    <div class="brand">
      <img src="/app/icon.svg" alt="" width="56" height="56" />
      <h1>oneAgent</h1>
    </div>
    <p class="lead">手机只读取会话和发送消息，agent 仍然跑在你的机器上。</p>
    <form
      onsubmit={(event) => {
        event.preventDefault()
        signIn()
      }}
    >
      <input
        type="password"
        autocomplete="off"
        placeholder="网关令牌"
        bind:value={tokenDraft}
      />
      <button type="submit" disabled={!tokenDraft.trim()}>连接</button>
    </form>
    {#if error}<p class="error">{error}</p>{/if}
    <p class="foot">使用网关 [gateway.tokens] 中的令牌。刷新或关闭页面后需重新连接。</p>
  </main>
{:else}
  <div class="shell">
    <header class="top">
      {#if detail && hashRef}
        <button class="icon" onclick={close} aria-label="返回">←</button>
        <div class="heading">
          <span class="h1">{hashRef.overview ? title(detail) : selected ? title(selected) : hashRef.native_id}</span>
          <span class="sub">{hashRef.overview ? '任务总览' + (taskReceiver ? ' · 发给 ' + taskReceiver.engine + ' · ' + taskReceiver.machine : '') : hashRef.engine + ' · ' + hashRef.machine}</span>
        </div>
      {:else}
        <div class="heading">
          <span class="h1">oneAgent</span>
          <span class="sub">手机遥控器</span>
        </div>
        <button class="icon" onclick={signOut} aria-label="退出">⏻</button>
      {/if}
    </header>

    <main class="content">
      {#if detail && hashRef}
        {@const key = refOf(detail)}
        {#key key}
          <SessionView session={detail} route={hashRef} {token} {feed} onview={showTaskView}
            onmembers={(refs) => taskMembers = refs.map(refOf)} onreceiver={(ref) => taskReceiver = ref} />
        {/key}
      {:else}
        <ReviewTasks {token}/>
        <SessionList {sessions} {loading} {error} bind:query bind:machine onopen={open} onrefresh={load} />
      {/if}
    </main>
  </div>
{/if}
