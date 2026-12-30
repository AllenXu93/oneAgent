// Only user-facing fields enter the snapshot. Keep targets, execution
// instructions, model inputs, summaries and credentials out of the preview.
const sensitive =
  /authorization|bearer\s|api[_ -]?key|token\b|secret|password|passwd|密钥|口令|密码|令牌|凭证|私钥|-----BEGIN|(?:sk-|gh[pousr]_|github_pat_|xox[baprs]-|AKIA)[\w-]+|[a-z\d_+/-]{32,}|:\/\/[^/\s]*@/i

export function label(value, fallback, limit = 48) {
  const text = String(value || '')
    .replace(/[\p{Cc}\p{Cf}\s]+/gu, ' ')
    .trim()
  if (!text || sensitive.test(text)) return fallback
  const chars = Array.from(text)
  return chars.length > limit ? chars.slice(0, limit - 1).join('') + '…' : text
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const shortId = (id) => (uuid.test(id) ? id.slice(0, 8) + '…' + id.slice(-4) : id)

function watchLabel({ ref, turn }) {
  // Only abbreviate a complete UUID in an ID slot, never arbitrary user text.
  const match = /^([^\s/#]+):([\w-]+):([^\s/:#]+)$/.exec(ref)
  if (!match || (turn && !/^[\w.@-]{1,256}$/.test(turn))) return '会话监听'
  const [, machine, engine, native] = match
  const preview = machine + ':' + engine + ':' + shortId(native) + (turn ? '#' + shortId(turn) : '')
  return label(preview, '会话监听', 64)
}

// Run these only for an authenticated, selected thread. Counting before LIMIT
// avoids inheriting the inbox cursor or the visible five-item limit.
export function prepareOverview(engine) {
  const tasks = engine.sql(`SELECT count(*) OVER () AS total, id, goal, state
    FROM goals WHERE thread=? AND state NOT IN ('done','cancelled')
    ORDER BY state IN ('blocked','uncertain','failed','review') DESC,updated DESC,id DESC LIMIT 5`)
  const todos = engine.sql(`SELECT count(*) OVER () AS total, id, goal, body,parent
    FROM session_todos WHERE thread=? AND done=0 AND NOT EXISTS(SELECT 1 FROM goals g WHERE g.id=session_todos.goal AND g.state IN ('done','cancelled')) ORDER BY id DESC LIMIT 5`)
  const watches = engine.sql(`SELECT count(*) OVER () AS total,id,ref,turn,
    CASE WHEN json_extract(target,'$.completedOnly') THEN '仅成功完成'
         WHEN json_extract(target,'$.progress') IS NOT NULL THEN '新进展、卡点和结果'
         WHEN json_extract(target,'$.alerts') THEN '卡点和结果'
         WHEN json_extract(target,'$.followup') IS NOT NULL THEN '结束时回查一次' END AS mode
    FROM watches WHERE thread=? AND active=1 ORDER BY id DESC LIMIT 5`)
  const runs = engine.sql(`SELECT count(*) OVER () AS total,id,goal,state FROM agent_runs
    WHERE thread=? AND ended IS NULL ORDER BY state='waiting' DESC,id DESC LIMIT 5`)
  const alarms =
    engine.sql(`SELECT count(*) OVER () AS total,j.id,j.due,j.period,j.prompt,l.goal,l.paused,o.mode,o.calendar,m.checked,m.failed,m.filter,json_extract(m.state,'$.includeSubagents') AS children,json_extract(m.state,'$.health.checks') checks,json_extract(m.state,'$.health.notices') notices,json_array_length(m.state,'$.retry') retries
    FROM assistant_jobs j LEFT JOIN alarm_links l ON j.id=l.job LEFT JOIN assistant_job_options o ON o.job=j.id LEFT JOIN alarm_monitors m ON m.job=j.id WHERE thread=? ORDER BY l.paused IS NOT NULL,j.due,j.id LIMIT 5`)
  return (thread) => {
    const page = (query, convert) => {
      const rows = query.all(thread)
      return { count: rows[0]?.total ?? 0, items: rows.map(convert) }
    }
    const active = page(runs, (r) => ({ id: 'R' + r.id, label: label(r.goal, '后台分身'), state: r.state }))
    return {
      ...(active.count && { runs: active }),
      tasks: page(tasks, (r) => ({ id: 'G' + r.id, label: label(r.goal, '跟进任务'), state: r.state })),
      todos: page(todos, (r) => ({
        id: 'D' + r.id,
        ...(r.parent && { detail: '子待办 · 上级 D' + r.parent }),
        label: label((r.goal ? 'G' + r.goal + ' · ' : '') + r.body, '待办事项'),
        state: 'open',
      })),
      watches: page(watches, (r) => ({
        id: 'W' + r.id,
        label: watchLabel(r),
        ...(r.mode && { detail: r.mode }),
        ...engine.watchHealth?.get(r.id),
        state: engine.watchHealth?.get(r.id)?.failed ? 'failed' : 'active',
      })),
      alarms: page(alarms, (r) => {
        // /onfinish generates an internal prompt with a reference and instructions.
        const linked = /^监听 (W\d+) 已触发/.exec(r.prompt)
        return {
          id: 'E' + r.id,
          due: r.due,
          ...(r.mode && { detail: alarmDetail(r) }),
          ...(r.checked && { checked: r.checked, failed: !!r.failed }),
          state: r.paused != null ? 'paused' : r.period ? 'recurring' : 'once',
          label: linked
            ? '监听 ' + linked[1] + ' 回查'
            : label((r.goal ? 'G' + r.goal + ' · ' : '') + r.prompt, r.period ? '周期查询' : '单次查询'),
        }
      }),
    }
  }
}

function alarmDetail(r) {
  const mode =
    { completions: '会话完成', issues: 'Issue 关闭', reminder: '提醒', query: '查询' }[r.mode] || '定时'
  const minutes = r.period / 60000
  const period = r.calendar
    ? '按日历'
    : !minutes
      ? '单次'
      : minutes % 1440 === 0
        ? '每 ' + minutes / 1440 + ' 天'
        : minutes % 60 === 0
          ? '每 ' + minutes / 60 + ' 小时'
          : '每 ' + minutes + ' 分钟'
  const scope = r.filter
    ? label(r.filter, '指定范围', 32)
    : r.mode === 'issues'
      ? '本人创建'
      : r.mode === 'completions'
        ? '全部机器'
        : ''
  return [
    period,
    mode,
    scope,
    r.mode === 'completions' && (r.children ? '含分身' : '仅主会话'),
    r.checks && '已查 ' + r.checks + ' 次，通知 ' + r.notices + ' 次',
    r.retries && r.retries + ' 项待重查',
  ]
    .filter(Boolean)
    .join(' · ')
}
