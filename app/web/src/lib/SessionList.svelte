<script lang="ts">
  import type { Session } from './api'
  import { relative, shortPath, statusLabel, statusTone, title } from './format'
  import { buildSessionTree, visibleSessionRows } from './session-tree'

  let {
    sessions,
    loading = false,
    error = '',
    query = $bindable(''),
    machine = $bindable(''),
    onopen,
    onrefresh,
  }: {
    sessions: Session[]
    loading?: boolean
    error?: string
    query?: string
    machine?: string
    onopen: (session: Session) => void
    onrefresh: () => void
  } = $props()

  let machines = $derived([...new Set(sessions.map((session) => session.machine))].sort())
  let expanded = $state<Record<string, boolean>>({})
  let tree = $derived(buildSessionTree(sessions, query, machine))
  let rows = $derived(visibleSessionRows(tree.roots, expanded))

  function toggle(key: string, open: boolean) {
    expanded = { ...expanded, [key]: !open }
  }
</script>

<div class="list-page">
  <div class="filters">
    <input class="search" placeholder="搜索标题、项目或目录" aria-label="搜索会话" bind:value={query} />
    <button class="refresh" onclick={onrefresh} disabled={loading} aria-label="刷新">
      {loading ? '…' : '刷新'}
    </button>
  </div>

  {#if machines.length > 1}
    <div class="chips">
      <button class:on={machine === ''} aria-pressed={machine === ''} onclick={() => (machine = '')}>全部</button>
      {#each machines as name (name)}
        <button class:on={machine === name} aria-pressed={machine === name} onclick={() => (machine = name)}>{name}</button>
      {/each}
    </div>
  {/if}

  <p class="summary" aria-live="polite">
    {tree.matchedCount} {query.trim() ? '个匹配会话' : '个会话'}{tree.activeCount > 0 ? ` · ${tree.activeCount} 个进行中` : ''}
  </p>

  {#if error}
    <p class="error" role="alert">{error}</p>
  {/if}

  <!-- Native project ownership is separate from execution cwd. Keep session-open
       and disclosure as sibling buttons so parents remain independently usable. -->
  <ul class="rows session-tree" aria-label="项目和会话" aria-busy={loading}>
    {#each rows as row (row.node.key)}
      {@const node = row.node}
      <li class="tree-entry" style={`--depth: ${Math.min(row.depth, 4)}`}>
        {#if node.session}
          {@const session = node.session}
          {#if node.children.length > 0}
            <button
              class="disclosure"
              aria-label={`${row.expanded ? '折叠' : '展开'} ${node.label} 的子 Agent（${node.count - 1} 个）`}
              aria-expanded={row.expanded}
              disabled={node.forceOpen}
              title={node.forceOpen ? '搜索时展开匹配会话' : '展开或折叠子 Agent'}
              onclick={() => toggle(node.key, row.expanded)}
            ><span aria-hidden="true">{row.expanded ? '▾' : '▸'}</span></button>
          {:else}
            <span class="disclosure-space" aria-hidden="true"></span>
          {/if}
          <button class="row session-open" onclick={() => onopen(session)} aria-label={`打开会话 ${title(session)}，${node.label}`} title={title(session)}>
            <span class="dot {statusTone(session)}"></span>
            <span class="body">
              <span class="title">{node.label}</span>
              <span class="meta">
                <span class="identity">{session.engine} · {session.machine}</span>
                {#if session.cwd}<span class="path">{shortPath(session.cwd)}</span>{/if}
              </span>
            </span>
            <span class="side">
              <span class="time">{relative(session.updated_at)}</span>
              <span class="status {statusTone(session)}">{statusLabel(session)}</span>
            </span>
          </button>
        {:else}
          <button
            class="group-row"
            aria-expanded={row.expanded}
            aria-label={`${row.expanded ? '折叠' : '展开'} ${node.label}（${node.count} 个会话）`}
            disabled={node.forceOpen}
            title={node.path}
            onclick={() => toggle(node.key, row.expanded)}
          >
            <span class="group-arrow" aria-hidden="true">{row.expanded ? '▾' : '▸'}</span>
            <span class="group-body">
              <span class="group-name">{node.kind === 'directory' ? shortPath(node.label) : node.label}</span>
              <span class="group-meta">{node.kind === 'project' ? '项目 · ' : ''}{node.machine}{node.engine ? ` · ${node.engine}` : ''}</span>
            </span>
            <span class="group-count">{node.count}</span>
          </button>
        {/if}
      </li>
    {:else}
      <li class="empty">{loading ? '加载中…' : error ? '无法读取会话' : query.trim() ? '没有匹配的会话' : '没有会话'}</li>
    {/each}
  </ul>
</div>

<style>
  .chips button { min-height: 44px; }
  .session-tree { list-style: none; margin: 0; }
  .tree-entry {
    display: flex;
    align-items: center;
    min-width: 0;
    padding-left: calc(var(--depth) * 10px);
    border-bottom: 1px solid color-mix(in srgb, var(--line) 55%, transparent);
  }
  .disclosure, .group-row {
    min-height: 44px;
    border: 0;
    background: transparent;
    color: var(--muted);
  }
  .disclosure {
    flex: 0 0 44px;
    width: 44px;
    align-self: stretch;
    padding: 0;
    border-radius: 10px;
    font-size: 19px;
  }
  .disclosure-space { flex: 0 0 44px; }
  .session-open { flex: 1; min-width: 0; gap: 8px; padding-left: 4px; padding-right: 4px; }
  .session-open .meta { flex-wrap: wrap; gap: 0 6px; }
  .identity { max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .session-open .path { max-width: 100%; }
  .session-open .side { max-width: 66px; font-size: 11px; }
  .group-row {
    display: flex;
    align-items: center;
    width: 100%;
    min-width: 0;
    gap: 8px;
    padding: 9px 10px;
    text-align: left;
    border-radius: 10px;
  }
  .group-arrow { flex: 0 0 18px; }
  .group-body { display: flex; flex-direction: column; min-width: 0; flex: 1; }
  .group-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text); font-weight: 550; }
  .group-meta { font-size: 11px; overflow-wrap: anywhere; }
  .group-count { flex: 0 0 auto; color: var(--muted); font-size: 12px; }
  .group-row:disabled, .disclosure:disabled { opacity: 1; }
  .group-row:active, .disclosure:active { background: var(--panel); }
  .group-row:focus-visible, .disclosure:focus-visible, .session-open:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }
</style>
