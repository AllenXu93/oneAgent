<script lang="ts">
  import type { TranscriptEvent } from './api'
  import { clock, toolState } from './format'
  import { renderMarkdown } from './markdown'

  let { events }: { events: TranscriptEvent[]; pending?: TranscriptEvent[] } = $props()

  let usage = $derived.by(() => {
    const total = { calls: 0, input: 0, output: 0, cacheRead: 0 }
    for (const event of events) {
      if (!event.usage) continue
      total.calls += 1
      total.input += event.usage.input ?? 0
      total.output += event.usage.output ?? 0
      total.cacheRead += event.usage.cache_read ?? 0
    }
    return total
  })

  function asJSON(value: unknown): string {
    try {
      return JSON.stringify(value, null, 2) ?? ''
    } catch {
      return String(value)
    }
  }
</script>

<div class="transcript">
  {#each events as event, index (index)}
    {@const html = event.type === 'assistant' ? renderMarkdown(event.text ?? '') : ''}
    {#if event.type === 'user'}
      <div class="msg user">
        <div class="bubble">{event.text}</div>
        <div class="stamp">{clock(event.ts)}</div>
      </div>
    {:else if event.type === 'assistant'}
      <div class="msg assistant">
        <div class="md">{@html html}</div>
        <div class="stamp">{clock(event.ts)}</div>
      </div>
    {:else if event.type === 'thinking'}
      <details class="thinking">
        <summary>思考</summary>
        <div class="plain">{event.text}</div>
      </details>
    {:else if event.type === 'tool'}
      <details class="tool" class:failed={event.is_error}>
        <summary>
          <span class="tool-name">{event.tool || 'tool'}</span>
          <span class="tool-summary">{event.summary || ''}</span>
          <span class="tool-state">{toolState(event.text)}</span>
        </summary>
        {#if event.output}<pre>{event.output}</pre>{/if}
      </details>
    {:else if event.type === 'tool_use'}
      <details class="tool">
        <summary>
          <span class="tool-name">{event.tool || 'tool'}</span>
          <span class="tool-summary">{event.summary || event.command || event.path || ''}</span>
        </summary>
        {#if event.command}<pre>{event.command}</pre>{/if}
        {#if event.input}<pre>{asJSON(event.input)}</pre>{/if}
      </details>
    {:else if event.type === 'tool_result'}
      <details class="tool" class:failed={event.is_error}>
        <summary><span class="tool-name">{event.tool || 'result'}</span></summary>
        <pre>{event.output}</pre>
      </details>
    {:else if event.type === 'error'}
      <div class="msg error">{event.text}</div>
    {:else if event.type === 'notice' || event.type === 'input_request'}
      <div class="notice">{event.text}</div>
    {:else if event.type === 'usage'}
      <!-- Token accounting is summed into the footer. -->
    {:else if event.text}
      <div class="notice">{event.text}</div>
    {/if}
  {/each}

  {#if usage.calls > 0}
    <div class="usage">
      ↑ {usage.input.toLocaleString()} · ↓ {usage.output.toLocaleString()}
      {#if usage.cacheRead}· cache {usage.cacheRead.toLocaleString()}{/if}
    </div>
  {/if}
</div>
