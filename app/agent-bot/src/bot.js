import { FleetSkill } from '../skills/oneagent/mount.js'
import { managementAdapter, focus } from './management.js'
import { Events } from './events.js'
import { Profiles } from './assistant-profiles.js'
import { Memory } from './memory.js'
import { bash } from './bash.js'
import { check, UserError } from './gateway.js'
import { Harness } from './harness/index.js'
import { oneAgentAdapter } from './oneagent-adapter.js'
import { taskCommand, guide } from './harness/commands.js'
import { Engine } from './engine.js'
import { Observer } from './observer.js'

const help = [
  '/targets 目标和文档', '/machines 机器在线状态', '/list [机器或别名] [today 或 YYYY-MM-DD] [started 或 updated] [archived] [offset=N]',
  '/bash 命令', '/remember 内容', '/memory', '/forget M1', '/read 会话ref或任务号',
  '/doc 文档别名', '/search 公开关键词', '/run 目标 任务', '/send 会话ref或任务号 追加指令',
  '/confirm 确认码', '/tasks 本对话最近任务', '/task T1', '/sync', '/accept T1', '/retry T1', '/revoke T1',
  '/watch 会话ref [轮次] [--include-subagents]', '/watches', '/unwatch W1'
]
const valid = s => typeof s === 'string' && /^[a-zA-Z0-9_.:@-]{1,160}$/.test(s)
const isTicket = s => /^T[1-9]\d*$/.test(s)

export class Bot {
  constructor(options) {
    this.shared = !!options.shared
    check(!this.shared || !options.control, '共享助理只允许查询')
    this.engine = new Engine(options)
    this.observer = new Observer(this.engine)
    if(!options.adapters) this.fleet=new FleetSkill(options.api,this.observer,this.engine,thread=>({
      config:this.model,interest:{memory:this.memory.list(thread),focus:focus(this,thread),profile:this.profiles?.context(thread)}
    }))
    this.model = options.model
    this.control = this.engine.control
    this.db = this.engine.db
    this.memory = new Memory(this.engine)
    if(this.shared && options.dbPath && options.dbPath!==':memory:')this.profiles=new Profiles(this,options.dbPath)
    this.queue = new Map()
    this.progress = new Map()
    this.events = new Events(this)
    this.harness = new Harness({
      db:this.db, config:options.harness, worker:options.worker,
      adapters:options.adapters || [oneAgentAdapter(options.api,this.shared,this.fleet),managementAdapter(this)],
      inThread:options.api?.inThread,model:()=>this.model,profile:thread=>this.profiles?.context(thread),
      wake:thread=>this.wake(thread),
      enabled:thread=>!this.disabled && (!this.shared || this.engine.sql('SELECT archived FROM assistant_threads WHERE id=?').get(thread)?.archived===0),
      publish:report=>{
        const key='watch:goal:'+report.id+':'+report.round+(report.cause ? ':'+report.cause : '')
        const {id:goalId,...body}=report
        this.engine.emit(report.thread,key,{...body,goalId})
        if (this.shared) {
          const reply=report.summary + (report.state==='review' ? '\n\n可直接告诉我是否验收，或补充修改意见。' : '')
          this.engine.sql('INSERT INTO inbox(id,thread,text,answer) VALUES(?,?,?,?)')
            .run(key,report.thread,report.id+' · '+report.label+' · '+report.goal.slice(0,70),JSON.stringify({reply,goalId:report.id,attention:['blocked','review','failed','uncertain'].includes(report.state)}))
        }
      }
    })
    this.board=this.harness.board
    this.db.exec(`CREATE TRIGGER IF NOT EXISTS stop_goal_alarms AFTER UPDATE OF state ON goals
      WHEN NEW.state IN ('done','cancelled') BEGIN
      DELETE FROM assistant_jobs WHERE thread=NEW.thread AND id IN (SELECT job FROM alarm_links WHERE goal=NEW.id);
    END;`)
    this.boardWorker=options.worker
    this.agents=this.harness.agents
  }
  wake(thread) {
    if(this.recovering || this.queue.has(thread) || !this.model || !this.board.enabled(thread)) return
    const pending=this.agents.pending(thread)
    if(!pending) return
    const msg={thread,id:'agent/'+pending.seq,text:'分身通知 · 请核对本次收到的问题或结果，简要汇报，引用运行编号。'}
    this.engine.tx(()=>{
      this.engine.sql('INSERT INTO inbox(id,thread,text) VALUES(?,?,?)').run(msg.id,thread,msg.text)
      this.agents.collect(thread,msg.id)
    })
    this.enqueue(msg).catch(()=>console.error('分身通知待重启恢复'))
  }
  pump() {
    this.board.pump()
    for(const {thread} of this.engine.sql("SELECT DISTINCT thread FROM agent_mail WHERE recipient='main' AND kind<>'progress' AND consumed IS NULL AND claim IS NULL").all()) this.wake(thread)
  }
  complete(msg,body) {
    const e=this.engine
    return e.tx(()=>{
      if(body.error) {
        const missed=e.sql('SELECT DISTINCT run FROM agent_mail WHERE thread=? AND claim=? AND consumed IS NULL').all(msg.thread,msg.id)
        if(missed.length) body.error+='。分身消息仍可查阅 '+missed.map(m=>'/runinfo R'+m.run).join('、')
      }
      if(msg.id.startsWith('agent/') && e.sql("SELECT 1 FROM agent_mail WHERE thread=? AND claim=? AND kind='question'").get(msg.thread,msg.id)) body.attention=true
      this.agents.ack(msg.thread,msg.id)
      if(msg.id.startsWith('agent/') || (!this.shared && msg.id.startsWith('timer:'))) e.emit(msg.thread,msg.id,body)
      return e.answer(msg,body)
    })
  }
  poll() {
    if (!this.polling) this.polling = this.observer.poll().finally(() => { this.polling = null })
    return this.polling
  }
  async recover({ poll = true, waitForAnswers = true } = {}) {
    this.recovering=true
    this.board.recover()
    this.board.pump()
    const e = this.engine
    if (poll) {
      try { await this.poll() }
      catch (err) {
        if (err.code?.startsWith('ERR_SQLITE')) throw err
        console.warn('完成通知暂不可用，已保留原游标。')
      }
    }
    for (const row of e.rows('ready')) await e.execute(row)
    // Only messages with no committed effects remain here. Never reinterpret
    // an interrupted approval as a new command.
    const resumed = []
    for (const msg of e.sql('SELECT * FROM inbox WHERE answer IS NULL ORDER BY rowid').all()) {
      if (msg.text.trim().startsWith('/confirm')) {
        e.answer(msg, { error: '确认中断，未领取命令。请核对 /tasks 后重新确认' })
      } else resumed.push(this.enqueue(msg))
    }
    this.recovering=false
    this.pump()
    const answers=Promise.all(resumed)
    if(waitForAnswers) await answers
    else answers.catch(()=>console.error('历史消息恢复失败，请检查存储。'))
  }
  messageStatus(thread, id) {
    check(valid(thread) && valid(id), '无效的会话或消息编号')
    const row = this.engine.sql('SELECT rowid AS seq,answer FROM inbox WHERE thread=? AND id=?').get(thread,id)
    if (!row) return null
    const base = { thread, id, seq:row.seq }
    if (row.answer !== null) {
      const result = JSON.parse(row.answer)
      return { ...base, pending:false, status:result.error ? 'failed' : 'completed', result }
    }
    const { ahead } = this.engine.sql(
      'SELECT count(*) AS ahead FROM inbox WHERE thread=? AND rowid<? AND answer IS NULL'
    ).get(thread,row.seq)
    return { ...base, ...this.pendingState(id, ahead) }
  }
  // Trusted inbox rows may have internal IDs such as agent/42.
  pendingState(id, ahead) {
    const stage = this.progress.get(id)
    return { pending:true, status:stage ? 'running' : 'queued', ahead,
      stage:stage || (ahead ? '排队中' : '已接收') }
  }
  chatStatus(thread, last = null) {
    check(valid(thread),'无效会话')
    check(last===null || last==='' || /^[1-9]\d*$/.test(last),'请输入消息编号')
    const row = this.engine.sql(`SELECT rowid AS seq,answer FROM inbox WHERE thread=? AND answer IS NOT NULL
      AND substr(trim(text),1,1)!='/' AND id NOT LIKE 'watch:%' AND id NOT LIKE 'agent/%' AND id NOT LIKE 'timer:%'
      AND (json_type(answer,'$.reply')='text' OR json_type(answer,'$.error')='text')
      AND (?='' OR rowid=?) ORDER BY rowid DESC LIMIT 1`).get(thread,last||'',last||'')
    if (last!==null) {
      if (!row) return {reply:'没有找到已完成的聊天回复。'}
      const {reply,error}=JSON.parse(row.answer)
      return {seq:row.seq,reply:reply||error}
    }
    const rows=this.engine.sql('SELECT rowid AS seq,id FROM inbox WHERE thread=? AND answer IS NULL ORDER BY rowid').all(thread)
    return {latest:row?.seq,pending:rows.map(({seq,id},i)=>({seq,stage:this.progress.get(id)|| (i?'排队中':'已接收')}))}
  }
  post({ id, thread, text, replyTo = null }) {
    check(valid(id) && valid(thread) && (replyTo === null || valid(replyTo)) &&
      typeof text === 'string' && text.trim() && text.length <= 8000, '请提供合法 id、thread 和 1–8000 字符 text')
    const e = this.engine
    const old = e.sql('SELECT * FROM inbox WHERE id=?').get(id)
    if (old) {
      check(old.thread === thread && old.text === text && old.reply_to === replyTo, '同一 id 的载荷不一致')
      return old.answer ? JSON.parse(old.answer) : { pending: true }
    }
    e.tx(()=>{
      e.sql('INSERT INTO inbox(id,thread,text,reply_to) VALUES(?,?,?,?)').run(id, thread, text, replyTo)
      this.harness.sessions.recordInput(thread,id,!text.trim().startsWith('/') || /^\/(remember|forget|todo|skill)\s/.test(text.trim()))
    })
    this.agents.interrupt(thread)
    return this.enqueue({ id, thread, text, reply_to: replyTo })
  }
  enqueue(msg) {
    const { thread } = msg
    const work = (this.queue.get(thread) || Promise.resolve()).then(async () => {
      try {
        this.progress.set(msg.id,'正在处理消息')
        const body = await (this.engine.api.inThread ? this.engine.api.inThread(thread, () => this.handle(msg)) : this.handle(msg))
        return this.complete(msg, body)
      } catch (err) {
        if (err.code?.startsWith('ERR_SQLITE')) throw err
        return this.complete(msg, { error: err instanceof UserError ? err.message : '执行异常，请检查服务配置或网络' })
      } finally {
        this.progress.delete(msg.id)
        if (this.queue.get(thread) === work) {
          this.queue.delete(thread)
          this.wake(thread)
        }
      }
    })
    this.queue.set(thread, work)
    return work
  }
  async handle(msg) {
    check(!this.disabled, '助理已关闭')
    const e = this.engine
    const api = e.api
    const thread = msg.thread
    const text = msg.text.trim()
    const [cmd, ...args] = text.split(/\s+/)
    const rest = text.slice(cmd.length).trim()
    e.tx(() => e.expire())
    // Follow an explicit task mention or an unambiguous reply. Never infer
    // ownership from a title, the newest task, or a prior model response.
    if (!cmd.startsWith('/') && !msg.id.startsWith('timer:')) {
      const mention=/^@(G[1-9]\d*)\s+([\s\S]+)$/.exec(text)
      const ref=msg.reply_to && e.sql('SELECT ticket,answer FROM inbox WHERE thread=? AND id=?').get(thread,msg.reply_to)
      const answer=ref && JSON.parse(ref.answer)
      const target=answer?.goalId || (answer?.ids?.length===1 && answer.ids[0])
      if (mention || target) {
        check(!msg.reply_to || (target && (!mention || mention[1]===target)),'引用与任务不一致，请单独指定任务号')
        const goalId=mention?.[1] || target
        const response=e.tx(()=>{
          this.board.input(thread,goalId,mention?.[2] || text)
          return e.answer(msg,{goalId,reply:'已把补充交给 '+goalId+'。'})
        })
        this.board.pump()
        return response
      }
    }
    if(this.fleet && ['/check','/track','/workspace','/activity'].includes(cmd))
      return this.fleet.command(thread,cmd,rest,value=>this.progress.set(msg.id,value))
    let selectedSkill
    if (cmd==='/skills') {
      const skills=this.harness.skills.list(true).map(s=>'- **'+s.name+'** '+s.description)
      const builtin=!this.fleet ? '' : api.skill ? '**oneagent** · CLI 已挂载' : '**oneagent** · Gateway'
      return {reply:[builtin,...skills].join('\n')}
    }
    if (cmd==='/mcp') {
      const session=await this.harness.mcp.open(false)
      try {
        return {reply:[...session.tools.map(t=>'- `'+t.name+'`'),...session.failures.map(s=>s+' 连接异常或缺少工具')].join('\n') || '未配置 MCP 工具。'}
      } finally { await session.close() }
    }
    if (cmd==='/skill') {
      selectedSkill=args[0]
      if (args.length===1) return {reply:selectedSkill==='oneagent' && this.fleet?this.fleet.guide():this.harness.skills.read(selectedSkill,true)}
      check(selectedSkill,'请提供技能名称')
    }
    if (cmd==='/help') return {reply:guide+(this.fleet?'\n- `/check REF#TURN REF` 查看多会话，`/track` 监听选中组，`/workspace 绝对路径`、`/activity today` 查看当日证据。':'')+'\n\n'+(this.shared ? this.events.command(msg,cmd,rest).reply : help.join('\n')), ...(!this.shared && {help})}
    if (['/runs','/tell','/runinfo','/merge'].includes(cmd) || cmd==='/cancel' && /^R/.test(rest)) {
      const result=e.tx(()=>{
        const id=args[0]
        let data
        if(cmd==='/runs') data=this.agents.list(thread)
        if(cmd==='/runinfo') data=this.agents.view(this.agents.get(thread,id),true)
        if(cmd==='/merge') data=this.agents.merge(thread,id)
        if(cmd==='/cancel') {
          data=this.agents.cancel(thread,id)
          this.agents.collect(thread,msg.id,[data.runId])
          this.agents.ack(thread,msg.id)
        }
        if(cmd==='/tell') data=this.agents.send(thread,id,'supplement',rest.slice(id.length).trim(),null,'user/'+msg.id)
        return e.answer(msg,data)
      })
      this.board.pump()
      return result
    }
    if (['/subtask','/todo','/tasks','/attention','/task','/work','/aftertask','/follow','/bind','/unbind','/signal','/retry','/cancel','/done'].includes(cmd)) {
      const response=e.tx(()=>{
        const result=taskCommand(this.board,msg,cmd,rest,this.model || this.boardWorker)
        if (!result) return
        if (result.goals) {
          result.tasks=e.tasks(thread)
          if (result.tasks.length) result.reply += '\n\n**派单记录**\n'+result.tasks.map(t=>'- '+t.ticket+' · '+t.stage+' · '+t.state).join('\n')
        }
        return e.answer(msg,result)
      })
      if (response) { this.board.pump(); return response }
    }
    if (this.shared && cmd.startsWith('/') && !selectedSkill) {
      const result = this.events.command(msg,cmd,rest)
      if (result) return result
      check(['/watch','/watches','/unwatch','/machines','/list','/read','/tasks','/task','/remember','/memory','/forget'].includes(cmd), '共享助理不支持此操作，请查看 /help')
    }
    let linked
    if (msg.reply_to) {
      const ref = e.sql('SELECT ticket FROM inbox WHERE thread=? AND id=?').get(thread, msg.reply_to)
      check(ref?.ticket, '引用没有绑定到本对话的任务')
      linked = e.get(thread, 'T' + ref.ticket)
    }
    const resolve = id => {
      const row = id ? e.get(thread, id) : linked
      check(row && (!linked || linked.ticket === row.ticket), '请指定一致的任务号')
      return row
    }
    switch (cmd) {
      case '/help': return { help }
      case '/targets': return { scope: 'gateway', targets: api.targets, docs: api.documents, control: this.control }
      case '/machines': return { machines: await (api.skill || api).machines() }
      case '/bash': return bash(rest, process.env.BOT_SHELL_CWD)
      case '/memory': return { memory: this.memory.list(thread) }
      case '/remember':
      case '/forget': return this.memory.change(msg, cmd, rest, this.harness.sessions)
      case '/list': {
        const opts = this.shared ? {limit:15} : {}
        for (const arg of args) {
          if (['today','今天'].includes(arg) || /^\d{4}-/.test(arg)) opts.day = arg
          else if (['started','updated'].includes(arg)) opts.basis = arg
          else if (arg === 'archived') opts.archived = true
          else if (arg.startsWith('offset=')) opts.offset = arg.slice(7)
          else if (api.skill && arg.startsWith('status=')) opts.status = arg.slice(7)
          else if (arg.startsWith('engine=')) opts.engine = arg.slice(7)
          else if (arg.startsWith('query=')) opts.query = arg.slice(6)
          else {
            check(!opts.target, '请检查 /list 参数')
            opts.target = arg
          }
        }
        return this.fleet ? this.fleet.sessions(opts) : (api.skill || api).sessions(opts)
      }
      case '/read': {
        if (rest && !isTicket(rest)) return (api.skill || api).read(rest)
        const row = resolve(rest)
        const turn = JSON.parse(row.receipt)?.turn
        check(turn, '任务未绑定轮次')
        const data = await api.read(e.ref(row), turn)
        if (!data.messages.length) data.notice = '未匹配本轮消息，请到 oneAgent 核实。'
        return e.answer(msg, data, row.ticket)
      }
      case '/sync': {
        try { await this.poll() }
        catch (err) {
          if (err.code?.startsWith('ERR_SQLITE')) throw err
          return { tasks: e.tasks(thread), notice: '无法完成全部同步，请检查 Gateway 和通知存储。' }
        }
        return { tasks: e.tasks(thread) }
      }
      case '/doc': return { content: await api.doc(rest) }
      case '/search': return { results: await api.search(rest) }
      case '/tasks': return { tasks: e.tasks(thread) }
      case '/task': {
        const row = resolve(rest)
        return e.answer(msg, e.detail(row), row.ticket)
      }
      case '/accept':
      case '/revoke': return e.decide(msg, resolve(rest), cmd)
      case '/retry': {
        const retry = resolve(rest)
        const p = JSON.parse(retry.plan)
        return e.preview(msg, await api.draft(p.kind, p.ref || p.target, p.text), { retry })
      }
      case '/watches': return { watches: this.observer.watches(thread) }
      case '/unwatch': return this.observer.unwatch(msg, rest)
      case '/watch': {
        const targets=args.filter(v=>v!=='--include-subagents')
        check(targets.length>=1&&targets.length<=2,'用法 /watch 会话ref [轮次] [--include-subagents]')
        return this.observer.watch(msg,targets[0],targets[1],undefined,targets.length!==args.length)
      }
      case '/confirm': return e.confirm(msg, rest, linked)
      case '/run':
      case '/send': {
        const key = args[0]
        const parent = cmd === '/send' && isTicket(key) ? resolve(key) : linked
        const ref = cmd === '/send' && isTicket(key) ? e.ref(parent) : key
        if (cmd === '/send' && linked) check(ref === e.ref(linked), '引用与目标会话不一致')
        const plan = await api.draft(cmd.slice(1), ref, rest.slice(key?.length).trim())
        return e.preview(msg, plan, { parent })
      }
    }
    check(selectedSkill || !cmd.startsWith('/'), '未知命令，请查看 /help')
    const remember = text.match(/^记住[：:]\s*(.+)$/s)
    if (remember) return this.memory.change(msg, '/remember', remember[1])
    if (linked && /^(进度呢|进度|状态|怎么样了)[?？]?$/.test(text))
      return e.answer(msg, e.detail(linked), linked.ticket)
    const history = this.harness.sessions.last(thread) ? undefined : e.sql(`SELECT text,answer FROM inbox WHERE thread=? AND answer IS NOT NULL
      AND id NOT LIKE 'watch:%' AND id NOT LIKE 'agent/%' AND id NOT LIKE 'timer:%' AND json_extract(answer,'$.reply') IS NOT NULL AND substr(trim(text),1,1)!='/' AND trim(text) NOT LIKE '记住：%' AND trim(text) NOT LIKE '记住:%' ORDER BY rowid DESC LIMIT 4`).all(thread).reverse()
      .map(row => ({ question: row.text.slice(0, 800), reply: JSON.parse(row.answer).reply?.slice(0, 800) }))
    const scoped=msg.id.startsWith('timer:') && this.events.scope(thread,msg.id)
    if(scoped?.closed) return {reply:'关联任务已结束，跳过定时查询。'}
    const result = await this.harness.turn({thread,isolated:msg.id.startsWith('timer:'),skill:selectedSkill==='oneagent' && this.fleet?undefined:selectedSkill,input:msg.id,
      hasInput:()=>!!e.sql('SELECT 1 FROM inbox WHERE thread=? AND answer IS NULL AND rowid>(SELECT rowid FROM inbox WHERE id=?)').get(thread,msg.id),
      text:selectedSkill ? rest.slice(selectedSkill.length).trim() : text, background:msg.id.startsWith('timer:') || msg.id.startsWith('agent/'),
      history:msg.id.startsWith('timer:') ? {focus:scoped||undefined} : { history,todos:this.board.todos(thread), memory: this.memory.list(thread), tasks: e.tasks(thread).slice(0, 5),
      linked: linked && { ticket: 'T' + linked.ticket, receipt: JSON.parse(linked.receipt) } }, progress:value => this.progress.set(msg.id,value) })
    if (!result.proposal) return result
    if (linked && result.proposal.kind === 'send') check(result.proposal.ref === e.ref(linked), '引用与目标不一致')
    return e.tx(()=>{
      this.agents.ack(thread,msg.id)
      return e.preview(msg, result.proposal, { parent: linked })
    })
  }
  notifications(after = 0) {
    check(Number.isSafeInteger(after) && after >= 0, '无效游标')
    return this.engine.sql('SELECT * FROM feed WHERE id>? ORDER BY id LIMIT 100').all(after)
      .map(row => ({ id: row.id, thread: row.thread, ...JSON.parse(row.body) }))
  }
}
