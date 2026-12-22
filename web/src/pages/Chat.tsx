import { useEffect, useRef, useState } from 'react'
import { api, atLeast, stream, type AgentEvent, type Conversation, type Hit, type Profile, type PromptTemplate, type ToolInfo, type TriggeredWorkflow } from '../api'
import { ConversationList } from './chat/Conversations'
import { useSession } from '../session'
import Markdown from '../Markdown'
import { Icon, useToast } from '../ui'

interface ToolStep {
  id: string
  tool: string
  args?: unknown
  result?: unknown
  error?: string
  rejected?: boolean
  risk?: string
  triggeredWorkflows?: TriggeredWorkflow[]
}
interface Pending {
  tool: string
  risk: string
  args: Record<string, unknown>
  summary: string
  similar?: { id: string; title: string; score: number; fields?: Record<string, unknown> }[]
}
interface Msg {
  role: 'user' | 'assistant'
  content: string
  reasoning?: string
  runId?: string
  tools?: ToolStep[]
  citations?: Hit[]
  pending?: Pending | null
  meta?: { tokens?: number; durationMs?: number; promptVersion?: string }
  unverified?: string[]
  error?: string
  stopped?: boolean
  feedback?: number
  createdAt?: string
}

const RISK: Record<string, string> = { read: '只读', write: '写操作', danger: '高危' }

// 参数名的显示文字：优先用工具参数说明里第一个标点前的部分，例如「标题」；没有说明时用常见字段的中文名。
const ARG_NAMES: Record<string, string> = {
  title: '标题', description: '描述', category: '类别', priority: '优先级', assignee: '负责人', status: '状态',
  id: '编号', ticket_id: '工单号', order_id: '订单号', host: '主机', name: '名称', reason: '原因', comment: '备注',
}
function argLabel(tools: ToolInfo[], tool: string, key: string): string {
  const desc = tools.find((t) => t.name === tool)?.parameters?.properties?.[key]?.description?.trim()
  if (desc) {
    const short = desc.split(/[（(，,。；;：:\s]/)[0]
    if (short && short.length <= 8) return short
  }
  return ARG_NAMES[key] ?? key
}

// toolData 把一轮回答里工具查到的数据整理成一段文字随历史发回去，追问时模型还能看到上一轮的查询结果。
function toolData(m: Msg): string | undefined {
  if (m.role !== 'assistant' || !m.tools?.length) return undefined
  const parts = m.tools
    .filter((t) => t.result !== undefined && !t.error && !t.rejected)
    .map((t) => `${t.tool}(${JSON.stringify(t.args ?? {})}) → ${JSON.stringify(t.result)}`.slice(0, 1200))
  const text = parts.join('\n').slice(0, 2000)
  return text || undefined
}

export default function ChatPage() {
  const canConfirm = atLeast(useSession().role, 'member')
  const toast = useToast()
  const [agents, setAgents] = useState<Profile[]>([])
  const [agent, setAgent] = useState('')
  const [tools, setTools] = useState<ToolInfo[]>([])
  const [prompts, setPrompts] = useState<PromptTemplate[]>([])
  const [version, setVersion] = useState('')
  const [msgs, setMsgs] = useState<Msg[]>([])
  // 正在修改的历史问题（下标）和修改后的文字
  const [editing, setEditing] = useState<{ i: number; text: string } | null>(null)
  const [input, setInput] = useState('')
  const [busy, setBusy] = useState(false)
  const endRef = useRef<HTMLDivElement>(null)
  // 当前对话：第一次提问时创建，每轮结束后整体保存
  const [convId, setConvId] = useState('')
  const [saveTick, setSaveTick] = useState(0)
  const [listTick, setListTick] = useState(0)
  const [saveErr, setSaveErr] = useState('')
  const [showHistory, setShowHistory] = useState(true)
  const [showTools, setShowTools] = useState(false)

  useEffect(() => {
    if (!saveTick || !convId) return
    api
      .put(`/api/conversations/${convId}`, { messages: msgs })
      .then(() => {
        setSaveErr('')
        setListTick((t) => t + 1)
      })
      .catch((e) => setSaveErr(`对话没有保存：${e.message}`))
    // 只在一轮结束（saveTick 变化）时保存
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [saveTick])

  const newChat = () => {
    if (busy) return
    setMsgs([])
    setConvId('')
    setSaveErr('')
  }

  const openConv = async (c: Conversation) => {
    if (busy) return
    try {
      const full = await api.get<Conversation>(`/api/conversations/${c.id}`)
      if (agents.some((a) => a.id === full.agent)) setAgent(full.agent)
      setVersion('')
      setMsgs(((full.messages ?? []) as Msg[]).map((m) => ({ ...m, pending: m.pending ?? null })))
      setConvId(full.id)
      setSaveErr('')
    } catch (e) {
      setSaveErr((e as Error).message)
    }
  }

  const ensureConv = async (): Promise<string> => {
    if (convId) return convId
    try {
      const c = await api.post<Conversation>('/api/conversations', { agent })
      setConvId(c.id)
      return c.id
    } catch (e) {
      setSaveErr(`对话没有保存：${(e as Error).message}`)
      return ''
    }
  }

  useEffect(() => {
    api.get<Profile[]>('/api/agents').then((a) => {
      setAgents(a)
      if (a.length) setAgent(a[0].id)
    })
    api.get<ToolInfo[]>('/api/tools').then(setTools)
    api.get<PromptTemplate[]>('/api/prompts').then(setPrompts)
  }, [])
  // 新版浏览器的 scrollIntoView 会返回 Promise，不能直接作为 effect 的返回值（React 会把它当清理函数调用）
  useEffect(() => {
    endRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [msgs])

  const profile = agents.find((a) => a.id === agent)
  const tpl = prompts.find((p) => p.id === profile?.prompt)

  // 把事件应用到最后一条助手消息上
  const apply = (e: AgentEvent) => {
    setMsgs((prev) => {
      const list = [...prev]
      const m = { ...list[list.length - 1] }
      m.runId = e.runId
      switch (e.type) {
        case 'start':
          m.meta = { ...m.meta, promptVersion: e.data?.promptVersion }
          break
        case 'thinking':
          m.reasoning = (m.reasoning ?? '') + String(e.data ?? '')
          break
        case 'delta':
          m.content += e.data as string
          break
        case 'tool_call':
          m.tools = [...(m.tools ?? []), { id: e.data.id, tool: e.data.tool, args: e.data.args, risk: e.data.risk }]
          break
        case 'tool_result':
          m.tools = (m.tools ?? []).map((t) =>
            t.id === e.data.id
              ? { ...t, result: e.data.result, error: e.data.error, rejected: e.data.rejected, triggeredWorkflows: e.data.triggeredWorkflows ?? t.triggeredWorkflows }
              : t,
          )
          if (!m.tools.some((t) => t.id === e.data.id)) {
            m.tools.push({ id: e.data.id, tool: e.data.tool, rejected: e.data.rejected, triggeredWorkflows: e.data.triggeredWorkflows })
          }
          break
        case 'confirm':
          m.pending = e.data as Pending
          break
        case 'citations':
          m.citations = e.data as Hit[]
          break
        case 'done':
          m.content = e.data.answer
          m.reasoning = e.data.reasoning ?? m.reasoning
          m.citations = e.data.citations ?? m.citations
          m.meta = { ...m.meta, tokens: e.data.tokens, durationMs: e.data.durationMs }
          m.unverified = e.data.unverified ?? undefined
          m.pending = null
          break
        case 'error':
          m.error = String(e.data)
          break
      }
      list[list.length - 1] = m
      return list
    })
  }

  // 正在生成的请求；点「停止」时中断，后端随之取消模型调用
  const abortRef = useRef<AbortController | null>(null)
  const markStopped = () =>
    setMsgs((prev) => {
      const list = [...prev]
      const last = list[list.length - 1]
      if (last?.role === 'assistant') list[list.length - 1] = { ...last, stopped: true, pending: null }
      return list
    })
  const run = async (fn: (signal: AbortSignal) => Promise<void>, runId: string) => {
    const ctl = new AbortController()
    abortRef.current = ctl
    setBusy(true)
    try {
      await fn(ctl.signal)
    } catch (err) {
      if (ctl.signal.aborted) markStopped()
      else apply({ type: 'error', runId, data: (err as Error).message })
    } finally {
      abortRef.current = null
      setBusy(false)
      setSaveTick((t) => t + 1)
    }
  }
  const stop = () => abortRef.current?.abort()

  const send = async (q?: string, base?: Msg[]) => {
    const question = (q ?? input).trim()
    if (!question || busy) return
    const prior = base ?? msgs
    const history = prior.filter((m) => m.content && !m.pending).map((m) => ({ role: m.role, content: m.content, toolData: toolData(m) }))
    const now = new Date().toISOString()
    setMsgs([...prior, { role: 'user', content: question, createdAt: now }, { role: 'assistant', content: '', createdAt: now }])
    if (!q) setInput('')
    await run(async (signal) => {
      await ensureConv()
      await stream('/api/chat', { agent, question, history, promptVersion: version }, apply, signal)
    }, '')
  }

  // 重新回答最后一个问题：去掉上一轮的问答，用同样的上下文再问一次
  const regenerate = () => {
    const i = msgs.map((m) => m.role).lastIndexOf('user')
    if (i < 0 || busy) return
    send(msgs[i].content, msgs.slice(0, i))
  }

  // 修改之前的问题并从那里重新回答：这个问题之后的对话会被新的回答替换
  const resend = () => {
    if (!editing || busy) return
    const text = editing.text.trim()
    if (!text) return
    const base = msgs.slice(0, editing.i)
    setEditing(null)
    send(text, base)
  }

  const copy = async (m: Msg) => {
    try {
      await navigator.clipboard.writeText(m.content)
      toast('已复制回答', 'ok')
    } catch {
      toast('浏览器不允许复制，请手动选择文字复制', 'error')
    }
  }

  const confirm = async (m: Msg, approve: boolean) => {
    if (!m.runId) return
    const runId = m.runId
    setMsgs((p) => p.map((x) => (x === m ? { ...x, pending: null, content: '' } : x)))
    await run((signal) => stream(`/api/runs/${runId}/confirm`, { approve }, apply, signal), runId)
  }

  const feedback = async (m: Msg, score: number) => {
    if (!m.runId) return
    await api.post(`/api/runs/${m.runId}/feedback`, { score })
    setMsgs((p) => p.map((x) => (x === m ? { ...x, feedback: score } : x)))
    setSaveTick((t) => t + 1)
  }

  const availTools = tools.filter((t) => profile?.tools.includes(t.name))

  return (
    <div className={`chat-page ${showHistory ? '' : 'history-hidden'}`}>
      {showHistory && (
        <ConversationList current={convId} refresh={listTick} onOpen={openConv} onNew={newChat} onDeleted={(id) => id === convId && newChat()} />
      )}
      <div className="chat-main">
        <header className="page-head chat-head">
          <div className="page-title">
            <button
              className="ghost icon-btn chat-hist-btn"
              onClick={() => setShowHistory((v) => !v)}
              title={showHistory ? '收起历史对话' : '展开历史对话'}
              aria-label={showHistory ? '收起历史对话' : '展开历史对话'}
            >
              <Icon name="history" size={16} />
            </button>
            <div className="chat-title-text">
              <h2>智能体对话</h2>
              {profile?.description && <p className="muted small chat-desc" title={profile.description}>{profile.description}</p>}
            </div>
          </div>
          <div className="row chat-controls">
            <select value={agent} disabled={busy} onChange={(e) => { setAgent(e.target.value); newChat(); setVersion('') }} aria-label="选择智能体">
              {agents.map((a) => (
                <option key={a.id} value={a.id}>{a.name}</option>
              ))}
            </select>
            <select value={version} onChange={(e) => setVersion(e.target.value)} title="提示词版本" aria-label="提示词版本">
              <option value="">提示词：生效版本（{tpl?.active}）</option>
              {tpl?.versions.map((v) => (
                <option key={v.version} value={v.version}>{v.version} · {v.note}</option>
              ))}
            </select>
            <button
              className={showTools ? 'primary' : ''}
              onClick={() => setShowTools((v) => !v)}
              aria-expanded={showTools}
              title="查看当前智能体可用工具"
            >
              <Icon name="tool" size={14} /> 工具 ({availTools.length})
            </button>
          </div>
        </header>

        <div className="messages">
          <div className="chat-stream">
          {msgs.length === 0 && profile && (
            <div className="empty">
              <span className="hero-icon"><Icon name="sparkle" size={26} /></span>
              <div className="hero-title">{profile.name}</div>
              <p>{profile.description || '有什么可以帮你？'}</p>
              {profile.knowledge?.length ? <p className="muted small">知识范围：只检索 {profile.knowledge.join('、')} 类文档</p> : null}
              <p className="small">试试这些问题：</p>
              <div className="examples">
                {profile.examples.map((ex) => (
                  <button key={ex} onClick={() => send(ex)}>{ex}</button>
                ))}
              </div>
            </div>
          )}
          {msgs.map((m, i) => (
            <div key={i} className={`msg ${m.role}`}>
              {m.reasoning && (
                <details className="tool-step" open={busy && i === msgs.length - 1 && !m.content}>
                  <summary>
                    <span className="risk read">推理</span>
                    思考过程（{m.reasoning.length} 字）
                  </summary>
                  <pre style={{ whiteSpace: 'pre-wrap' }}>{m.reasoning}</pre>
                </details>
              )}
              {m.tools && m.tools.length > 0 && (
                <div className="tool-steps">
                  {m.tools.map((t) => (
                    <details key={t.id} className={`tool-step ${t.error ? 'err' : ''}`}>
                      <summary>
                        <span className={`risk ${t.risk ?? 'read'}`}>{RISK[t.risk ?? 'read'] ?? t.risk}</span>
                        调用工具 <code>{t.tool}</code>
                        {t.rejected ? ' · 已拒绝' : t.error ? ' · 失败' : t.result !== undefined ? ' · 完成' : ' · 执行中…'}
                      </summary>
                      {t.args !== undefined && <pre>{JSON.stringify(t.args, null, 2)}</pre>}
                      {t.result !== undefined && <pre>{JSON.stringify(t.result, null, 2).slice(0, 3000)}</pre>}
                      {t.error && <pre className="error">{t.error}</pre>}
                    </details>
                  ))}
                  {m.tools.flatMap((t) => t.triggeredWorkflows ?? []).length > 0 && (
                    <div className="notice small" style={{ marginTop: 6 }}>
                      已自动联动工作流：
                      {m.tools.flatMap((t) => t.triggeredWorkflows ?? []).map((w) => (
                        <span key={w.runId} style={{ marginRight: 8 }}>
                          <b>{w.workflowName || w.workflow}</b>（<code>{w.runId}</code>）
                        </span>
                      ))}
                      <a href="#/workflows">前往工作流查看进度与审批 →</a>
                    </div>
                  )}
                </div>
              )}
              {m.role === 'user' && editing?.i === i ? (
                <div className="bubble edit-bubble">
                  <textarea
                    autoFocus
                    value={editing.text}
                    rows={Math.min(6, Math.max(2, editing.text.split('\n').length))}
                    aria-label="修改问题"
                    onChange={(e) => setEditing({ i, text: e.target.value })}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                        e.preventDefault()
                        resend()
                      } else if (e.key === 'Escape') setEditing(null)
                    }}
                  />
                  <div className="row gap">
                    <button className="primary" onClick={resend} disabled={busy || !editing.text.trim()}>发送</button>
                    <button className="ghost" onClick={() => setEditing(null)}>取消</button>
                    {i < msgs.length - 2 && <small className="muted">这个问题之后的 {msgs.length - i - 1} 条消息会被新的回答替换</small>}
                  </div>
                </div>
              ) : (m.content || m.role === 'user') && (m.role === 'user' ? (
                <div className="user-wrap">
                  {!busy && !editing && (
                    <button className="link msg-edit" onClick={() => setEditing({ i, text: m.content })} title="修改这个问题，从这里重新回答">
                      <Icon name="edit" size={13} /> 编辑
                    </button>
                  )}
                  <div className="bubble">{m.content}</div>
                </div>
              ) : <Markdown className="bubble" text={m.content} />)}
              {m.role === 'assistant' && !m.content && !m.error && !m.pending && busy && i === msgs.length - 1 && (
                <div className="bubble muted">思考中…</div>
              )}
              {m.pending && (
                <div className="confirm-card">
                  <div className="confirm-title">
                    <span className={`risk ${m.pending.risk}`}>{RISK[m.pending.risk] ?? m.pending.risk}</span>
                    需要你确认：{m.pending.summary}
                  </div>
                  <table className="confirm-args">
                    <tbody>
                      {Object.entries(m.pending.args ?? {}).map(([k, v]) => (
                        <tr key={k}>
                          <th>{argLabel(tools, m.pending!.tool, k)}</th>
                          <td>{typeof v === 'string' ? v : JSON.stringify(v)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                  {(m.pending.similar?.length ?? 0) > 0 && (
                    <div className="confirm-similar" role="alert">
                      <b>可能重复：已有 {m.pending.similar!.length} 条相似的未关闭记录</b>
                      <ul>
                        {m.pending.similar!.map((x) => (
                          <li key={x.id}>
                            <code>{x.id}</code> {x.title}
                            <small className="muted">
                              {x.fields?.status ? ` · ${String(x.fields.status)}` : ''}
                              {x.fields?.assignee ? ` · 负责人 ${String(x.fields.assignee)}` : ''} · 相似度 {Math.round(x.score * 100)}%
                            </small>
                          </li>
                        ))}
                      </ul>
                      <small className="muted">如果是同一个问题，可以点「拒绝」，再让助手查询或催办已有的记录。</small>
                    </div>
                  )}
                  <details className="confirm-raw">
                    <summary>查看原始参数（{m.pending.tool}）</summary>
                    <pre>{JSON.stringify(m.pending.args, null, 2)}</pre>
                  </details>
                  <div className="row end">
                    <button onClick={() => confirm(m, false)} disabled={busy || !canConfirm}>拒绝</button>
                    <button className="primary" onClick={() => confirm(m, true)} disabled={busy || !canConfirm}>确认执行</button>
                    {!canConfirm && <span className="muted small">只读成员不能确认写操作，请让成员或管理员处理</span>}
                  </div>
                </div>
              )}
              {m.citations && m.citations.length > 0 && <Citations hits={m.citations} answer={m.content} />}
              {m.unverified && m.unverified.length > 0 && (
                <div className="notice warn small" title="回答里的这些数字在引用资料和查询结果里都没有出现，可能是模型推算出来的，也可能是编的">
                  请核对：回答中的 {m.unverified.join('、')} 在引用资料和查询结果里没有找到原文
                </div>
              )}
              {m.error && <div className="bubble error">出错了：{m.error}</div>}
              {m.stopped && <div className="muted small">已停止生成</div>}
              {m.role === 'assistant' && !busy && (m.meta?.durationMs !== undefined || m.stopped || m.error) && (
                <div className="meta">
                  {m.meta?.durationMs !== undefined && (
                    <>
                      <span>提示词 {m.meta.promptVersion}</span>
                      <span>{m.meta.tokens} tokens</span>
                      <span>{m.meta.durationMs} ms</span>
                    </>
                  )}
                  {m.content && (
                    <button className="link" onClick={() => copy(m)} title="复制回答"><Icon name="copy" size={13} /> 复制</button>
                  )}
                  {i === msgs.length - 1 && (
                    <button className="link" onClick={regenerate} title="用同样的问题再回答一次"><Icon name="refresh" size={13} /> 重新回答</button>
                  )}
                  {m.runId && m.meta?.durationMs !== undefined && (
                    <>
                      <button className={`link ${m.feedback === 1 ? 'on' : ''}`} onClick={() => feedback(m, 1)}>👍 有用</button>
                      <button className={`link ${m.feedback === -1 ? 'on' : ''}`} onClick={() => feedback(m, -1)}>👎 不准</button>
                    </>
                  )}
                </div>
              )}
            </div>
          ))}
            <div ref={endRef} />
          </div>
        </div>

        <div className="composer-wrap">
          {saveErr && <p className="error small">{saveErr}</p>}
          <div className="composer">
            <textarea
              value={input}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                  e.preventDefault()
                  send()
                }
              }}
              placeholder={window.matchMedia?.('(pointer: coarse)').matches ? '输入问题' : '输入问题，Enter 发送，Shift+Enter 换行'}
              rows={2}
            />
            {busy ? (
              <button className="stop" onClick={stop} title="停止生成">
                <Icon name="close" />
                停止
              </button>
            ) : (
              <button className="primary" onClick={() => send()} disabled={!input.trim()}>
                <Icon name="send" />
                发送
              </button>
            )}
          </div>
        </div>
      </div>

      {showTools && (
        <aside className="chat-side">
          <div className="row between" style={{ marginBottom: 8 }}>
            <h4 style={{ margin: 0 }}>可用工具（{availTools.length}）</h4>
            <button className="ghost icon-btn" onClick={() => setShowTools(false)} aria-label="关闭工具栏">
              <Icon name="close" size={15} />
            </button>
          </div>
          {availTools.map((t) => (
            <div key={t.name} className="tool-item">
              <div>
                <code>{t.name}</code> <span className={`risk ${t.risk}`}>{RISK[t.risk]}</span>
              </div>
              <small className="muted">{t.description}</small>
            </div>
          ))}
          <p className="muted small" style={{ marginTop: 10 }}>写操作和高危操作执行前会弹出确认卡片，确认后才会真正执行。</p>
        </aside>
      )}
    </div>
  )
}

// 引用来源：回答里用 [n] 引用到的排在前面；检索到但没被引用的折叠起来，避免一堆不相干的资料。
function Citations({ hits, answer }: { hits: Hit[]; answer: string }) {
  const used = new Set(Array.from(answer.matchAll(/\[(\d+)\]/g), (x) => Number(x[1])))
  const cited = used.size ? hits.filter((h) => used.has(h.n)) : hits
  const rest = used.size ? hits.filter((h) => !used.has(h.n)) : []
  const item = (c: Hit) => (
    <details key={c.n}>
      <summary>
        [{c.n}] {c.title}{c.heading ? ` › ${c.heading.split(' > ').pop()}` : ''} <span className="muted">相关度 {c.score.toFixed(2)}</span>
      </summary>
      <p>{c.text}</p>
      <small className="muted">{c.source}</small>
    </details>
  )
  return (
    <div className="citations">
      {cited.length > 0 && <div className="citations-head">引用来源</div>}
      {cited.map(item)}
      {rest.length > 0 && (
        <details className="citations-more">
          <summary>另外检索到 {rest.length} 条资料，回答中没有引用</summary>
          <div className="citations">{rest.map(item)}</div>
        </details>
      )}
    </div>
  )
}
