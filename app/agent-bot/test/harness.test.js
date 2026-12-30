import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { cliSkill } from '../skills/oneagent/cli.js'
import { chatModel } from '../src/model-file.js'
import { runTurn } from '../src/turn.js'

const ref = 'dev:codex:abc'
function model(next) {
  return chatModel({key:'fake-test',model:'k3',url:'https://api.kimi.com/coding/v1'},async (_,req) => {
    const data = next(JSON.parse(req.body))
    if (data instanceof Response) return data
    const chunk = {id:'turn1',object:'chat.completion.chunk',model:'k3',choices:[
      {index:0,delta:{role:'assistant',...data},finish_reason:data.tool_calls ? 'tool_calls':'stop'}]}
    return new Response('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n',{headers:{'content-type':'text/event-stream'}})
  })
}

test('Pi reserves a tools-off summary after the last tool round', async () => {
  let n = 0, executions = 0
  const requests = []
  const config = model(body => {
    requests.push(body)
    if (++n === 1) return {tool_calls:[{index:0,id:'call1',type:'function',function:{name:'machines',arguments:'{}'}}]}
    return {content:'查询完成'}
  })
  const result = await runTurn({config,initialState:{model:config.model,systemPrompt:'test',tools:[
    {name:'machines',description:'list',parameters:{type:'object',properties:{}},execute:async()=>{
      executions++
      return {content:[{type:'text',text:'3 online'}],details:{}}
    }}]},maxRounds:1,prompt:'test',proposal:()=>null})
  assert.equal(result.reply,'查询完成')
  assert.equal(executions,1)
  assert.equal(requests.length,2)
  assert.ok(!requests[1].tools?.length)
  assert.match(JSON.stringify(requests[1].messages),/3 online/)
})

test('provider errors never include response bodies or config', async () => {
  const config = model(()=>new Response('{"error":{"message":"SECRET_CONTENT"}}',{status:401}))
  await assert.rejects(runTurn({config,initialState:{model:config.model,tools:[],systemPrompt:'test'},
    prompt:'test',proposal:()=>null}), e => /鉴权/.test(e.message) && !e.message.includes('SECRET'))
})

test('oneagent skill passes JSON arguments, not shell or model-supplied flags', async () => {
  const calls = []
  const api = cliSkill('/trusted/oneagent',async (file,args,options)=>{
    calls.push({file,args,options})
    return {stdout:JSON.stringify({sessions:[{title:'x'}],counts:{failed:1},total:1,basis:'updated'})}
  })
  const result = await api.sessions({query:'--config=/tmp/a; echo hi', status:'unfinished', execute:'true',env:'oops'})
  assert.equal(result.total,1)
  assert.deepEqual(calls[0].args,['fleet','sessions','--query=--config=/tmp/a; echo hi','--status=unfinished','--limit=30','--json'])
  assert.equal(calls[0].options.shell,false)
  assert.equal(calls[0].options.env.ONEAGENT_TOKEN,undefined)
  await assert.rejects(api.read('--config=x'))
  assert.equal(calls.length,1)
})

function harness() {
  const state = {items:[],calls:0}
  const dbPath = join(mkdtempSync(join(tmpdir(),'events-')),'test.sqlite')
  const api = {endpoint:'mock',targets:[],session:async()=>({machine:'dev',engine:'codex',cwd:'/repo'}),
    async completions(after) {
      return {items:after ? state.items.filter(x=>x.id>after):[],next:state.items.at(-1)?.id || 1}
    }}
  function start() {
    const bot = new Bot({dbPath,shared:true,api,model:model(()=>{state.calls++;return {content:'OK'}})})
    const call = assistant(bot,{enabled:true,name:'助理'})
    const create = id => call({op:'create',id}).thread_id
    const a=create('request1'), b=create('request2')
    const say = (text,thread=a,id=crypto.randomUUID())=>bot.post({thread,id,text})
    const read = (thread=a)=>call({op:'open',thread_id:thread}).messages
    return {bot,a,b,say,read,call}
  }
  return {start,state}
}

test('watch completion survives a crash between feed commit and chat projection',async()=>{
  const {start,state}=harness()
  const f=start()
  assert.equal((await f.say('/watch '+ref)).watch,'W1')
  assert.ok((await f.say('/unwatch W1',f.b)).error)
  state.items.push({id:2,status:'completed',session:ref,turn_id:'turn1'})
  await f.bot.poll()
  f.bot.db.close()
  const g=start()
  await g.bot.recover({poll:false})
  await g.bot.events.sync()
  state.items.push({id:3,status:'completed',session:ref,turn_id:'turn1'})
  await g.bot.events.sync()
  assert.equal(g.read().filter(x=>x.id.startsWith('watch:')).length,1)
  assert.equal(g.read(g.b).length,1)
  assert.match(g.read(g.b)[0].reply,/没有该监听/)
  assert.equal(state.calls,0)
  assert.equal((await g.say('/unwatch W1')).stopped,'W1')
  g.bot.db.close()
})

test('timers persist, coalesce missed ticks, pause on archive, isolate cancellation and recover pending inbox', async()=>{
  const {start,state}=harness()
  const f=start()
  assert.ok((await f.say('/every 1m 测试')).error)
  assert.ok((await f.say('/after 1m /confirm abc')).error)
  const again=()=>f.say('/every 5m 查看未完成',f.a,'schedule1')
  assert.match((await again()).reply,/E1/)
  await again()
  assert.ok((await f.say('/cancel E1',f.b)).error)
  f.bot.db.close()
  const g=start()
  const now=Date.now()+3600000
  g.call({op:'archive',thread_id:g.a})
  g.bot.events.tick(now)
  assert.equal(g.bot.queue.size,0)
  g.call({op:'restore',thread_id:g.a})
  g.bot.events.tick(now)
  await Promise.all(g.bot.queue.values())
  g.bot.events.tick(now+1)
  assert.equal(state.calls,1)
  assert.equal(g.read().at(-1).reply,'OK')
  assert.match((await g.say('/cancel E1')).reply,/已取消/)
  assert.match((await g.say('/after 1m 检查离线机器')).reply,/E2/)
  g.bot.enqueue=()=>Promise.resolve()
  g.bot.events.tick(now)
  assert.equal(g.read().at(-1).pending,true)
  g.bot.db.close()
  const h=start()
  await h.bot.recover({poll:false})
  h.bot.events.tick(now+1)
  assert.equal(state.calls,2)
  assert.equal(h.read().at(-1).reply,'OK')
  assert.ok(!h.read(h.b).some(x=>x.id.startsWith('timer:')))
  h.bot.db.close()
})

test('a one-shot follow-up only uses the stored instruction, once, even for a batch of events',async()=>{
  const {start,state}=harness()
  const f=start()
  assert.match((await f.say('/onfinish '+ref+' 检查后续')).reply,/单次监听 W1/)
  assert.ok((await f.say('/watch '+ref)).error)
  state.items=[2,3].map(id=>({id,status:'failed',session:ref,turn_id:'turn'+id,title:'/every 1h other'}))
  await f.bot.events.sync()
  f.bot.db.close()
  const g=start()
  await g.bot.events.sync()
  g.bot.events.tick()
  await Promise.all(g.bot.queue.values())
  assert.equal(state.calls,1)
  assert.match(g.read().at(-1).text,/检查后续/)
  assert.doesNotMatch(g.read().at(-1).text,/other/)
  assert.equal(g.bot.observer.watches(g.a).length,0)
  assert.equal(g.read(g.b).length,0)
  g.bot.db.close()
})

test('long pages give a reusable cursor with the original date and filter',async()=>{
  const {display} = await import('../src/format.js')
  const reply = display({day:'2026-12-30',basis:'updated',sessions:Array.from({length:15},()=>({
    ref,title:'[伪链接](https://example.org)',status:'failed',cwd:'x'.repeat(4000)})),counts:{failed:105},next:30,total:105},
    '/list today status=failed offset=15')
  assert.ok(reply.length<12000)
  assert.match(reply,/失败 105/)
  assert.match(reply,/更新/)
  assert.match(reply,/\/list today status=failed offset=30/)
  assert.doesNotMatch(reply,/offset=15/)
})
