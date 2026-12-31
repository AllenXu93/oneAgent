import { assistantSettings } from '../src/assistant-settings.js'
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'

test('two devices share threads, never context, and retry safely after recovery', async () => {
  const options = { shared:true, dbPath:join(mkdtempSync(join(tmpdir(),'bot-')), 'db'), api:{ endpoint:'mock' } }
  let bot = new Bot(options)
  const settings = assistantSettings(bot,'贾维斯',null)
  const call = assistant(bot,settings)
  assert.equal(call({op:'list'}).enabled,false)
  const config = { ...settings.read(),enabled:true }
  call({op:'save',config})
  const a = call({op:'create',id:'request1'}).thread_id
  const b = call({op:'create',id:'request2'}).thread_id
  assert.notEqual(a,b)
  assert.equal(call({op:'create',id:'request1'}).thread_id,a)
  const send = {op:'send',thread_id:a,id:'message1',text:'/remember 私人记录'}
  assert.equal(call(send).messages[0].pending,true)
  assert.equal(call(send).messages.length,1)
  assert.throws(() => call({...send,thread_id:b}))
  assert.throws(() => call({...send,text:'不同'}))
  call({...send,thread_id:b,id:'message2',text:'/memory'})
  await Promise.all(bot.queue.values())
  assert.doesNotMatch(call({op:'open',thread_id:b}).messages[0].reply,/私人记录/)
  call({op:'rename',thread_id:b,text:'项目乙'})
  call({op:'archive',thread_id:b})
  assert.throws(() => call({...send,thread_id:b,id:'message3'}))
  bot.db.prepare("INSERT INTO inbox(id,thread,text) VALUES(?,?,'/memory')").run('message4',a)
  bot.db.close()
  bot = new Bot(options)
  const after = assistant(bot,assistantSettings(bot,null,null))
  await bot.recover({poll:false})
  const snapshot = after({op:'open',thread_id:a})
  assert.equal(snapshot.messages.length,2)
  assert.match(snapshot.messages[1].reply,/私人记录/)
  assert.equal(snapshot.threads[1].title,'项目乙')
  assert.equal(snapshot.threads[1].archived,true)
  after({op:'restore',thread_id:b})
  for (let i=0;i<21;i++) after({...send,thread_id:b,id:'blocked_'+i,text:'/bash pwd'})
  await bot.queue.get(b)
  const page=after({op:'open',thread_id:b})
  assert.equal(page.more,true)
  assert.match(page.messages[0].reply,/不支持/)
  assert.equal(after({op:'open',thread_id:b,before:page.messages[0].seq}).messages.length,2)
  bot.db.close()
})

test('settings never echo keys and require a fresh key on destination change', () => {
  const bot = new Bot({shared:true,api:{endpoint:'mock'}})
  const call = assistant(bot, assistantSettings(bot,'贾维斯',null))
  const config = { ...call({op:'settings'}).settings, enabled:true, api_key:'private-key' }
  const result = call({op:'save',config})
  assert.equal(result.settings.key_set,true)
  assert.equal(JSON.stringify(result).includes(config.api_key),false)
  assert.equal(bot.model.model.id,'k3')
  delete config.api_key
  assert.throws(() => call({op:'save',config:{...config,url:'https://example.org/v1'}}))
  assert.throws(() => call({op:'save',config:{...config,url:'http://example.org',api_key:'other'}}))
  call({op:'save',config:{...config,model:'kimi-for-coding'}})
  assert.equal(bot.model.model.id,'kimi-for-coding')
  call({op:'save',config:{...config,enabled:false}})
  assert.equal(bot.model,null)
  assert.equal(call({op:'create',id:'request1'}).threads.length,0)
  bot.db.close()
})

test('local model discovery uses the draft endpoint without changing settings or leaking keys', async t => {
  const bot = new Bot({ shared:true, api:{ endpoint:'mock' } })
  t.after(() => bot.db.close())
  const requests = []
  let response = () => Response.json({ data:[{id:'k3'}, {id:'a/b'}, {id:'k3'}, {}, {id:'bad id'}] })
  const settings = assistantSettings(bot, '助理', null, async (url, init) => {
    requests.push([url, init.headers.Authorization, init.redirect])
    return response()
  })
  const call = assistant(bot, settings)
  const saved = { ...settings.read(), enabled:false, api_key:'stored-key' }
  settings.save(saved)
  const before = settings.read()
  const list = config => call({ op:'models', host_id:'local', config })
  const result = await list({url:saved.url+'/'})
  assert.deepEqual(result.models, ['k3','a/b'])
  assert.ok(!JSON.stringify(result).includes(saved.api_key))
  await assert.rejects(async () => list({url:saved.url+'/other'}), /重新输入/)
  await assert.rejects(async () => list({url:'http://example.org',api_key:'new-key'}), /HTTPS/)
  await assert.rejects(async () => call({op:'models',config:saved}), /本机/)
  const draft = {url:'https://example.org/v1/', api_key:'new-key'}
  await list(draft)
  assert.deepEqual(requests, [
    [saved.url+'/models','Bearer stored-key','error'],
    ['https://example.org/v1/models','Bearer new-key','error']
  ])
  response = () => new Response('echo stored-key', {status:401})
  await assert.rejects(async () => list(draft), e => /401/.test(e.message) && !e.message.includes('stored-key'))
  response = () => Response.json({data:[]})
  await assert.rejects(async () => list(draft), /手动/)
  response = () => new Response('invalid')
  await assert.rejects(async () => list(draft), /手动/)
  assert.deepEqual(settings.read(),before)
  assert.equal(bot.model,null)
})
