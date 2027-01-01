import test from 'node:test'
import assert from 'node:assert/strict'
import { localScheduleTime, scheduleStart, scheduleStatus } from '../src/lib/workflows.ts'

test('local scheduling presets cross a year boundary and reject impossible dates', () => {
  const evening = new Date(2026, 11, 31, 23, 15)
  assert.equal(scheduleStart(true, evening), '2027-01-01 09:00')
  assert.equal(scheduleStart(false, evening), '2027-01-01 00:15')
  assert.equal(localScheduleTime('2027-02-29 12:00'), undefined)
  assert.equal(localScheduleTime('2028-02-29 12:00').getDate(), 29)
})

test('a paused schedule remains resumable even without a next date', () => {
  assert.equal(scheduleStatus({ paused: true }), '已暂停')
  assert.equal(scheduleStatus({ next_at: '2027-01-01T12:00:00Z' }), '待运行')
  assert.equal(scheduleStatus({}), '已结束')
})
