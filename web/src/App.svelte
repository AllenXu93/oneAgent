<script lang="ts">
  import { onMount } from 'svelte'
  import { api, ApiError, errorMessage, type Ref, type Session } from './lib/api'
  import { title } from './lib/format'
  import SessionList from './lib/SessionList.svelte'
  import SessionView from './lib/SessionView.svelte'

  const TOKEN_KEY = 'oneagent.token'

  let token = $state(localStorage.getItem(TOKEN_KEY) ?? '')
  let tokenDraft = $state('')
  let sessions = $state<Session[]>([])
  let loading = $state(false)
  let error = $state('')
  let hashRef = $state<Ref | null>(parseHash())
  let query = $state('')
  let machine = $state('')

  let selected = $derived(hashRef ? (sessions.find((session) => sameRef(session, hashRef!)) ?? null) : null)

  function parseHash(): Ref | null {
    const match = location.hash.match(/^#\/s\/([^/]+)\/([^/]+)\/([^/]+)$/)
    if (!match) return null
    return {
      machine: decodeURIComponent(match[1]),
      engine: decodeURIComponent(match[2]),
      native_id: decodeURIComponent(match[3]),
    }
  }

  function sameRef(session: Session, ref: Ref): boolean {
    return session.machine === ref.machine && session.engine === ref.engine && session.native_id === ref.native_id
  }

  function open(session: Session) {
    location.hash = `#/s/${encodeURIComponent(session.machine)}/${encodeURIComponent(session.engine)}/${encodeURIComponent(session.native_id)}`
  }

  function close() {
    if (history.length > 1) {
      history.back()
      return
    }
    history.replaceState(null, '', location.pathname + location.search)
    hashRef = null
  }

  async function load() {
    if (!token) return
    loading = true
    try {
      sessions = (await api.list(token)).sessions
      error = ''
    } catch (caught) {
      error = errorMessage(caught)
      if (caught instanceof ApiError && caught.status === 401) {
        token = ''
        localStorage.removeItem(TOKEN_KEY)
      }
    } finally {
      loading = false
    }
  }

  function signIn() {
    const value = tokenDraft.trim()
    if (!value) return
    token = value
    localStorage.setItem(TOKEN_KEY, value)
    tokenDraft = ''
    void load()
  }

  function signOut() {
    token = ''
    localStorage.removeItem(TOKEN_KEY)
    sessions = []
    hashRef = null
    error = ''
    location.hash = ''
  }

  onMount(() => {
    const onHash = () => {
      hashRef = parseHash()
    }
    window.addEventListener('hashchange', onHash)
    if (token) void load()
    const tick = setInterval(() => {
      if (!document.hidden && token) void load()
    }, 8000)
    const wake = () => {
      if (!document.hidden && token) void load()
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
        autocomplete="current-password"
        placeholder="网关令牌"
        bind:value={tokenDraft}
      />
      <button type="submit" disabled={!tokenDraft.trim()}>连接</button>
    </form>
    {#if error}<p class="error">{error}</p>{/if}
    <p class="foot">令牌在网关的 [gateway.tokens] 里配置</p>
  </main>
{:else}
  <div class="shell">
    <header class="top">
      {#if selected}
        <button class="icon" onclick={close} aria-label="返回">←</button>
        <div class="heading">
          <span class="h1">{title(selected)}</span>
          <span class="sub">{selected.engine} · {selected.machine}</span>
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
      {#if selected}
        {#key selected.machine + selected.engine + selected.native_id}
          <SessionView session={selected} {token} />
        {/key}
      {:else}
        <SessionList {sessions} {loading} {error} bind:query bind:machine onopen={open} onrefresh={load} />
      {/if}
    </main>
  </div>
{/if}
