import { useEffect, useMemo, useState } from 'react'
import { ActivityIndicator, Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronRight, RotateCw, X } from 'lucide-react-native'

import { api, ApiError, errorMessage, type UsageRow } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { cacheHit, money, tokenCount } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import {
  dimensions, spans, summarizeUsage, usageWindow, validUsageRows,
  type Dimension, type Filters, type Metric, type Span, type Totals, type UsageSource,
} from '@/lib/usage'

const metrics = [['cost', '预估费用'], ['tokens', 'Token'], ['calls', '调用次数']] as const

function amount(t: Totals, metric: Metric) {
  if (metric === 'tokens') return tokenCount(t.tokens)
  if (metric === 'calls') return t.calls.toLocaleString()
  if (!t.priced && t.partial) return '未定价'
  return (t.partial ? '≥ ' : '') + money(t.cost)
}

function Segments<T extends string | number>({ options, value, select }: {
  options: readonly (readonly [T, string])[]; value: T; select: (value: T) => void
}) {
  const { c } = useTheme()
  return (
    <View style={[styles.segments, { backgroundColor: c.sidebar }]}>
      {options.map(([id, label]) => (
        <Pressable key={id} accessibilityRole="button" accessibilityState={{ selected: value === id }}
          style={({ pressed }) => [styles.option, { backgroundColor: value === id ? c.surface : pressed ? c.pressed : 'transparent' }]}
          onPress={() => select(id)}>
          <Text style={{ fontSize: 13, color: value === id ? c.accent : c.muted, fontWeight: value === id ? '600' : '400' }}>{label}</Text>
        </Pressable>
      ))}
    </View>
  )
}

export function UsagePanel() {
  const { c } = useTheme()
  const { gateway, token, isCurrentConnection, signOut } = useAuth()
  const [{ span, range }, setWindow] = useState(() => ({ span: 7 as Span, range: usageWindow(7) }))
  const [rows, setRows] = useState<UsageRow[]>()
  const [error, setError] = useState('')
  function load(next: Span) {
    setRows(undefined)
    setError('')
    setWindow({ span: next, range: usageWindow(next) })
  }
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    void api.usage(gateway, token, range.from, range.to, signal).then(data => {
      if (signal.aborted || !isCurrentConnection()) return
      if (!validUsageRows(data)) throw new Error('网关返回的用量数据无效')
      setRows(data)
    }).catch(caught => {
      if (signal.aborted || !isCurrentConnection()) return
      if (caught instanceof ApiError && caught.status === 401) { void signOut(); return }
      setError(errorMessage(caught))
    })
    return () => controller.abort()
  }, [gateway, token, range, isCurrentConnection, signOut])

  return (
    <View style={styles.body}>
      <View style={styles.row}>
        <Segments options={spans} value={span} select={next => { if (next !== span) load(next) }} />
        <Pressable accessibilityRole="button" accessibilityLabel="刷新用量" onPress={() => load(span)} style={styles.refresh}>
          <RotateCw size={17} color={c.muted} />
        </Pressable>
      </View>
      {error ? <Pressable accessibilityRole="button" onPress={() => load(span)} style={styles.notice}>
        <Text style={{ color: c.danger }}>{error}</Text>
        <Text style={{ color: c.accent }}>重新加载</Text>
      </Pressable> : !rows ? <ActivityIndicator accessibilityLabel="正在读取用量" style={styles.notice} color={c.accent} />
        : !rows.length ? <Text style={[styles.notice, { color: c.muted }]}>这段时间还没有用量</Text>
          : <UsageReport rows={rows} range={range} />}
    </View>
  )
}

export function UsageReport({ rows, range }: { rows: UsageSource[]; range?: ReturnType<typeof usageWindow> }) {
  const { c } = useTheme()
  const [dimension, setDimension] = useState<Dimension>('model')
  const [filters, setFilters] = useState<Filters>({})
  const [selectedMetric, setMetric] = useState<Metric>()
  const [limit, setLimit] = useState(6)
  const [point, setPoint] = useState<number>()
  const [width, setWidth] = useState(0)
  const { total, trend, groups, hit } = useMemo(() => summarizeUsage(rows, range, filters, dimension),
    [rows, range, filters, dimension])
  const metric = selectedMetric ?? (total.priced ? 'cost' : 'tokens')
  const rank = useMemo(() => [...groups].sort(([, a], [, b]) =>
    b[metric] - a[metric] || b.tokens - a.tokens), [groups, metric])
  const peak = trend.reduce((best, item, i) => item[metric] > trend[best][metric] ? i : best, 0)
  const current = point !== undefined && point < trend.length ? point : peak
  const max = trend[peak]?.[metric] ?? 0
  const active = dimensions.filter(([id]) => filters[id] !== undefined)
  function choose(id: Dimension, name?: string) {
    setFilters({ ...filters, [id]: name })
    setPoint(undefined)
    setLimit(6)
  }

  return (
    <>
      {active.length > 0 && <View style={styles.wrap}>
        {active.map(([id, label]) => (
          <Pressable key={id} accessibilityRole="button" accessibilityLabel={'清除' + label + '筛选，' + (filters[id] || '未归属')}
            onPress={() => choose(id)} style={[styles.tag, { backgroundColor: c.tint }]}>
            <Text numberOfLines={1} style={{ color: c.accent, flexShrink: 1 }}>{label} · {filters[id] || '未归属'}</Text>
            <X size={15} color={c.accent} />
          </Pressable>
        ))}
      </View>}
      <View style={styles.row}>
        {metrics.map(([key, label]) => (
          <Pressable key={key} accessibilityRole="button" accessibilityState={{ selected: key === metric }}
            onPress={() => { setMetric(key); setPoint(undefined) }}
            style={[styles.number, { backgroundColor: key === metric ? c.tint : c.sidebar }]}>
            <Text style={{ color: key === metric ? c.accent : c.muted, fontSize: 12 }}>{label}</Text>
            <Text numberOfLines={1} adjustsFontSizeToFit style={[styles.value, { color: key === metric ? c.accent : c.text }]}>
              {amount(total, key)}
            </Text>
          </Pressable>
        ))}
      </View>
      {range && <View style={[styles.chart, { borderColor: c.border }]}>
        <View style={styles.row}>
          <Text style={[styles.heading, { color: c.text }]}>{range.days === 1 ? '每小时' : '每日'}趋势</Text>
          <Text style={{ color: c.muted, fontSize: 13 }}>
            {point === undefined && max > 0 ? '峰值  ' : ''}{trend[current].label}  {amount(trend[current], metric)}
          </Text>
        </View>
        <Pressable accessibilityRole="adjustable" accessibilityLabel="查看用量趋势"
          accessibilityValue={{ min: 0, max: trend.length - 1, now: current, text: trend[current].label + ' ' + amount(trend[current], metric) }}
          accessibilityActions={[{ name: 'increment' }, { name: 'decrement' }]}
          onAccessibilityAction={event => setPoint(Math.min(trend.length - 1, Math.max(0,
            current + (event.nativeEvent.actionName === 'increment' ? 1 : -1))))}
          onLayout={event => setWidth(event.nativeEvent.layout.width)}
          onPress={event => {
            if (!width) return
            const i = Math.max(0, Math.min(trend.length - 1, Math.floor(event.nativeEvent.locationX / width * trend.length)))
            setPoint(i === point ? undefined : i)
          }} style={styles.plot}>
          {trend.map((item, i) => (
            <View pointerEvents="none" key={item.label} style={styles.slot}>
              <View style={[styles.bar, { backgroundColor: item[metric] ? c.accent : c.border,
                height: item[metric] ? Math.max(4, 88 * item[metric] / max) : 2, opacity: i === current ? 1 : 0.45 }]} />
            </View>
          ))}
        </Pressable>
        <View style={styles.axis}>
          {[0, Math.floor(trend.length / 2), trend.length - 1].map(i => (
            <Text key={i} style={{ color: c.muted, fontSize: 11 }}>{trend[i].label}</Text>
          ))}
        </View>
      </View>}
      {total.partial && <Text style={{ color: c.warning, fontSize: 13 }}>
        {total.priced ? '部分模型未定价，费用仅包含已计价部分。' : '网关未提供价格，仍可查看 Token 和调用次数。'}
      </Text>}
      <View style={styles.row}>
        <Text style={[styles.heading, { color: c.text }]}>Token 构成</Text>
        <Text style={{ color: c.muted, fontSize: 13 }}>缓存命中 {cacheHit(hit)}</Text>
      </View>
      <View style={styles.composition}>
        {([['输入', total.input], ['输出', total.output], ['缓存读', total.read], ['缓存写', total.write]] as const)
          .map(([label, count]) => <View key={label} style={{ flex: 1, gap: 4 }}>
            <Text style={{ color: c.muted, fontSize: 12 }}>{label}</Text>
            <Text style={{ color: c.text, fontWeight: '600' }}>{tokenCount(count)}</Text>
          </View>)}
      </View>
      {total.longCalls > 0 && <Text style={{ color: c.muted, fontSize: 12 }}>其中 {total.longCalls} 次为长上下文调用</Text>}
      <View style={[styles.row, { marginTop: 8 }]}>
        {range ? <Segments options={dimensions} value={dimension} select={key => { setDimension(key); setLimit(6) }} />
          : <Text style={[styles.heading, { color: c.text }]}>按模型</Text>}
      </View>
      <View>
        {rank.slice(0, limit).map(([name, item]) => {
          const selected = filters[dimension] === name
          const label = name || (dimension === 'project' ? '未归属' : '未知')
          const share = total[metric] ? item[metric] / total[metric] : 0
          return (
            <Pressable key={name} accessibilityRole="button" accessibilityState={{ selected }}
              accessibilityHint={selected ? '清除此筛选' : '仅看此项的趋势和明细'}
              onPress={() => choose(dimension, selected ? undefined : name)}
              style={({ pressed }) => [styles.entry, { backgroundColor: pressed ? c.hover : 'transparent' }]}>
              <View style={styles.row}>
                <Text style={{ flex: 1, color: c.text, fontWeight: '600' }} numberOfLines={1}>{label}</Text>
                <Text style={{ color: c.text, fontWeight: '600' }}>{amount(item, metric)}</Text>
                {selected ? <X size={15} color={c.accent} /> : <ChevronRight size={15} color={c.muted} />}
              </View>
              <View style={[styles.track, { backgroundColor: c.hover }]}>
                <View style={{ height: 4, borderRadius: 2, width: `${share * 100}%`, backgroundColor: c.accent }} />
              </View>
              <Text style={{ color: c.muted, fontSize: 12 }}>
                {metric !== 'calls' && item.calls + ' 次 · '}
                {metric !== 'tokens' && tokenCount(item.tokens) + ' Token · '}
                {metric !== 'cost' && amount(item, 'cost') + ' · '}
                {total[metric] && (metric !== 'cost' || item.priced) ? '占 ' + (share * 100).toFixed(1) + '%' : '—'}
              </Text>
            </Pressable>
          )
        })}
        {rank.length > limit && <Pressable accessibilityRole="button" onPress={() => setLimit(limit + 12)} style={styles.more}>
          <Text style={{ color: c.accent }}>查看更多（还剩 {rank.length - limit} 项）</Text>
        </Pressable>}
      </View>
    </>
  )
}

const styles = StyleSheet.create({
  body: { paddingHorizontal: 8, paddingVertical: 10, gap: 12 },
  row: { flexDirection: 'row', gap: 6, alignItems: 'center' },
  segments: { flex: 1, flexDirection: 'row', borderRadius: 14, padding: 3 },
  option: { flex: 1, minHeight: 44, justifyContent: 'center', alignItems: 'center', borderRadius: 11 },
  refresh: { width: 44, height: 44, alignItems: 'center', justifyContent: 'center' },
  notice: { paddingVertical: 60, gap: 12, alignItems: 'center', textAlign: 'center' },
  wrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 6 },
  tag: { flexDirection: 'row', alignItems: 'center', gap: 5, maxWidth: '100%', minHeight: 44, paddingHorizontal: 10, borderRadius: 13 },
  number: { flex: 1, minWidth: 0, gap: 6, paddingHorizontal: 9, paddingVertical: 12, borderRadius: 14 },
  value: { fontSize: 19, fontWeight: '700', fontVariant: ['tabular-nums'] },
  heading: { flex: 1, fontSize: 15, fontWeight: '600' },
  chart: { padding: 14, borderRadius: 17, gap: 8, borderWidth: StyleSheet.hairlineWidth },
  plot: { flexDirection: 'row', height: 98, alignItems: 'flex-end' },
  slot: { flex: 1, paddingHorizontal: 1, alignItems: 'center' },
  bar: { maxWidth: 22, width: '100%', borderRadius: 5 },
  axis: { flexDirection: 'row', justifyContent: 'space-between' },
  composition: { flexDirection: 'row', gap: 5 },
  entry: { paddingVertical: 11, gap: 6, borderRadius: 8 },
  track: { height: 4, borderRadius: 2 },
  more: { minHeight: 44, alignItems: 'center', justifyContent: 'center' },
})
