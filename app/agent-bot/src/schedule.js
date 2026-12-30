import { check } from './errors.js'

const minute = 60000
const day = 1440 * minute
const digits = '零一二三四五六七八九'
const invalid = '请向用户确认具体的本地日期、时间或间隔。'

function number(value) {
  const s = value.replaceAll('两', '二').replaceAll('〇', '零')
  if (s === '半') return 0.5
  if (/^\d+$/.test(s)) return Number(s)
  if (/^.[十].?$|^十.?$/.test(s)) {
    const [t, u] = s.split('十')
    return (t ? digits.indexOf(t) : 1) * 10 + (u ? digits.indexOf(u) : 0)
  }
  return Number([...s].map((c) => digits.indexOf(c)).join(''))
}

// Calendar schedules stick to wall time across offset changes. Skip missing
// local times in spring and fire only once on a repeated autumn clock hour.
export function nextCalendar({ hour, minutes, days }, now) {
  for (let shift = 0; shift <= 14; shift++) {
    const date = new Date(now)
    date.setDate(date.getDate() + shift)
    date.setHours(hour, minutes, 0, 0)
    if (
      date > now &&
      date.getHours() === hour &&
      date.getMinutes() === minutes &&
      (!days || days.includes(date.getDay()))
    )
      return +date
  }
  check(false, invalid)
}

export function schedule(phrase, now = Date.now()) {
  const text = phrase
    .replace(/\s/g, '')
    .replaceAll('：', ':')
    .replace(/每小时/g, '每1小时')
    .replace(/每半个小时/g, '每半小时')
    .replace(/[零〇一二两三四五六七八九十半]+/g, (s, i, str) => {
      if (str[i - 1] === '周' && s.length > 1 && !s.startsWith('十'))
        return String(number(s[0])) + String(number(s.slice(1)))
      return s === '半' && str[i - 1] === '点' ? '30' : String(number(s))
    })
  const interval =
    /^(每隔|每|再过|过)?(\d+(?:\.5)?)(?:个)?(分钟|分|小时|钟头|天|m|h|d)(后|以后|之后)?$/i.exec(text)
  if (interval) {
    const [, prefix, n, unit, after] = interval
    const recurring = prefix?.startsWith('每')
    check(recurring ? !after : !!after || !!prefix, invalid)
    const delta = Number(n) * minute * (/小时|钟头|h/i.test(unit) ? 60 : /天|d/i.test(unit) ? 1440 : 1)
    check(
      delta > 0 && delta <= 365 * day && (!recurring || delta >= 5 * minute),
      '周期至少 5 分钟，最长 365 天。',
    )
    return { due: now + delta, period: recurring ? delta : 0 }
  }
  const match =
    /^(今天|明天|后天|每天|每日|每个?工作日|(?:每|下|本)?周[1-7日天]|\d{4}-\d{1,2}-\d{1,2}|\d{1,2}月\d{1,2}日)?(凌晨|早上|早晨|上午|中午|下午|傍晚|晚上)?(\d{1,2})(?::(\d{1,2})|[点时](?:(\d{1,2})分?)?)$/.exec(
      text,
    )
  check(match, invalid)
  const [, date = '', part = '', h, m1, m2] = match
  let hour = Number(h)
  const minutes = Number(m1 || m2 || 0)
  check(minutes < 60 && hour < 24 && (!part || hour <= 12), invalid)
  if ((/下午|傍晚|晚上/.test(part) && hour < 12) || (part === '中午' && hour < 6)) hour += 12
  if (/凌晨|上午/.test(part) && hour === 12) hour = 0
  const weekday = date.includes('周') ? Number(date.at(-1)) % 7 || 0 : null
  const calendar = {
    hour,
    minutes,
    days: weekday !== null ? [weekday] : date.endsWith('工作日') ? [1, 2, 3, 4, 5] : null,
  }
  if (date.startsWith('每'))
    return { due: nextCalendar(calendar, now), period: weekday === null ? day : 7 * day, calendar }
  if (!date) return { due: nextCalendar(calendar, now), period: 0 }
  const at = new Date(now)
  at.setHours(12, 0, 0, 0)
  if (weekday !== null) {
    const diff = ((weekday + 6) % 7) - ((at.getDay() + 6) % 7)
    at.setDate(
      at.getDate() + diff + (date.startsWith('下') ? 7 : date.startsWith('本') ? 0 : diff < 0 ? 7 : 0),
    )
  } else if (date.includes('-') || date.includes('月')) {
    const [d, m, y] = date.match(/\d+/g).map(Number).reverse()
    at.setFullYear(y ?? at.getFullYear(), m - 1, d)
    check(at.getMonth() === m - 1 && at.getDate() === d, invalid)
  } else at.setDate(at.getDate() + ['今天', '明天', '后天'].indexOf(date))
  at.setHours(hour, minutes, 0, 0)
  check(at.getHours() === hour && at.getMinutes() === minutes, invalid)
  check(+at > now && +at - now <= 365 * day, '时间已过或超过一年，请重新确认。')
  return { due: +at, period: 0 }
}
