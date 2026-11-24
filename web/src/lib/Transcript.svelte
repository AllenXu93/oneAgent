<script lang="ts">
  import type { TranscriptEvent } from './api'
  import { clock, toolState } from './format'
  import { renderMarkdown } from './markdown'

  let { events, quotes, onquote }: { events: TranscriptEvent[]; quotes: string[]; onquote: (text: string) => void } = $props()
  let selection = $state<{ index: number; text: string } | null>(null)

  function readSelection() {
    const current = document.getSelection()
    const anchor = current?.anchorNode
    const element = anchor instanceof Element ? anchor : anchor?.parentElement
    const message = element?.closest<HTMLElement>('[data-quote-message]')
    const text = current?.toString().trim()
    selection = message && current?.focusNode && message.contains(current.focusNode) && text
      ? { index: Number(message.dataset.quoteMessage), text }
      : null
  }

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

<svelte:document onselectionchange={readSelection} />

{#snippet messageMeta(event: TranscriptEvent, index: number)}
  {@const selected = selection?.index === index ? selection.text : ''}
  {@const quote = selected || event.text?.trim() || ''}
  <div class="stamp message-meta">
    <span>{clock(event.ts)}</span>
    {#if quote}
      <button
        class="quote-action"
        type="button"
        aria-pressed={quotes.includes(quote)}
        onpointerdown={(e) => { if (selected) e.preventDefault() }}
        onclick={() => onquote(quote)}
      >{quotes.includes(quote) ? '已引用' : selected ? '引用选中文本' : '引用'}</button>
    {/if}
  </div>
{/snippet}

<div class="transcript">
  {#each events as event, index (index)}
    {@const html = event.type === 'assistant' ? renderMarkdown(event.text ?? '') : ''}
    {#if event.type === 'user'}
      <div class="msg user">
        <div class="bubble" data-quote-message={index}>{event.text}</div>
        {@render messageMeta(event, index)}
      </div>
    {:else if event.type === 'assistant'}
      <div class="msg assistant">
        <div class="md" data-quote-message={index}>{@html html}</div>
        {@render messageMeta(event, index)}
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
