import type { UsageRow } from './api'

export const spans = [
  [1, '今天'], [-1, '昨天'], [3, '3 天'], [7, '7 天'], [30, '30 天'],
] as const
export type Span = typeof spans[number][0]
export const dimensions = [
  ['model', '模型'], ['engine', 'Agent'], ['project', '工作空间'], ['machine', '机器'],
] as const
export type Dimension = typeof dimensions[number][0]
export type Filters = Partial<Record<Dimension, string>>
export type Metric = 'cost' | 'tokens' | 'calls'

export function usageWindow(span: Span, now = new Date()) {
  const midnight = new Date(now)
  midnight.setHours(0, 0, 0, 0)
  const from = new Date(midnight)
  from.setDate(from.getDate() - (span === -1 ? 1 : span - 1))
  return { from, to: span === -1 ? midnight : now, days: Math.abs(span) }
}

// Fail the whole report on malformed rows: silently skipping a row would
// understate both usage and cost. Older gateways may omit price information.
export function validUsageRows(rows: UsageRow[]) {
  return Array.isArray(rows) && rows.every(row =>
    row && typeof row.time === 'string' && Number.isFinite(Date.parse(row.time)) &&
    dimensions.every(([key]) => row[key] == null || typeof row[key] === 'string') &&
    [row.calls, row.input, row.output, row.cache_read, row.cache_write].every(n => n == null || (Number.isFinite(n) && n >= 0)) &&
    (row.priced == null || typeof row.priced === 'boolean') &&
    (row.cost_usd == null || (Number.isFinite(row.cost_usd) && row.cost_usd >= 0)))
}

function empty() {
  return {
    input: 0, output: 0, read: 0, write: 0, tokens: 0, calls: 0,
    cost: 0, priced: false, partial: false, longCalls: 0,
  }
}

export type Totals = ReturnType<typeof empty>

// A session returns model totals without timestamps, so it has no time chart.
export type UsageSource = Omit<UsageRow, 'time'> & { time?: string }

function add(sum: Totals, row: UsageSource) {
  sum.input += row.input || 0
  sum.output += row.output || 0
  sum.read += row.cache_read || 0
  sum.write += row.cache_write || 0
  sum.tokens = sum.input + sum.output + sum.read + sum.write
  sum.calls += row.calls || 0
  if (row.long_context) sum.longCalls += row.calls || 0
  // A session model can span priced and unpriced periods. The gateway
  // keeps its known subtotal even when the entire model is not priced.
  const cost = row.cost_usd
  if (cost == null || !Number.isFinite(cost) || (!row.priced && (row.time || !cost))) {
    sum.partial = true
    return
  }
  sum.partial ||= !row.priced
  sum.cost += cost
  sum.priced = true
}

// Use calendar dates rather than elapsed 24h days across a DST boundary.
function day(date: Date) {
  return Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / 86_400_000
}

export function summarizeUsage(rows: UsageSource[], range: ReturnType<typeof usageWindow> | undefined, filters: Filters, group: Dimension) {
  const total = empty()
  const groups = new Map<string, Totals>()
  const start = range ? day(range.from) : 0
  const trend = range ? Array.from({ length: range.days === 1 ? 24 : range.days }, (_, index) => {
    const date = new Date(range.from)
    date.setDate(date.getDate() + index)
    const label = range.days === 1 ? String(index).padStart(2, '0') + ':00' : (date.getMonth() + 1) + '/' + date.getDate()
    return { label, ...empty() }
  }) : []
  for (const row of rows) {
    if (dimensions.some(([key]) => filters[key] !== undefined && filters[key] !== (row[key] || ''))) continue
    add(total, row)
    const key = row[group] || ''
    let entry = groups.get(key)
    if (!entry) {
      entry = empty()
      groups.set(key, entry)
    }
    add(entry, row)
    if (!range || !row.time) continue
    const date = new Date(row.time)
    // The gateway filters events before rounding their timestamps down to a
    // UTC hour. The first hour can start before midnight in half-hour zones.
    const index = range.days === 1 ? (date < range.from ? 0 : date.getHours()) : Math.max(0, day(date) - start)
    if (trend[index]) add(trend[index], row)
  }
  const prompt = total.input + total.read + total.write
  return { total, hit: prompt ? total.read / prompt : undefined, trend, groups: [...groups.entries()] }
}
