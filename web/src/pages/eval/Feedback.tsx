import { useEffect, useState } from 'react'
import { api, fmtTime } from '../../api'
import { errText } from '../knowledge/shared'
import { Empty } from '../../ui'

interface Expect {
  tool?: string
  keywords?: string[]
  sources?: string[]
  evidence?: string[]
  citation?: boolean
  refuse?: boolean
}
export interface FeedbackCase {
  id: string
  agent: string
  question: string
  answer: string
  note?: string
  feedback: number
  status: 'pending' | 'ready'
  expect: Expect
  createdAt: string
  updatedBy?: string
  updatedAt?: string
}

const split = (s: string) => s.split(/[,，、\n]/).map((x) => x.trim()).filter(Boolean)

// FeedbackPanel 是「待补评测」：用户点 👎 的回答自动进来，补上期望结果后成为评测集 feedback 的用例。
export default function FeedbackPanel({ canEdit, onChange }: { canEdit: boolean; onChange: () => void }) {
  const [list, setList] = useState<FeedbackCase[] | null>(null)
  const [show, setShow] = useState<'pending' | 'ready' | ''>('pending')
  const [edit, setEdit] = useState<string>('')
  const [err, setErr] = useState('')
  const load = () => api.get<FeedbackCase[]>('/api/eval/feedback').then(setList, (e) => setErr(errText(e)))
  useEffect(() => {
    load()
  }, [])

  const remove = async (c: FeedbackCase) => {
    if (!confirm('从清单里删除这条？')) return
    try {
      await api.del(`/api/eval/feedback/${c.id}`)
      load()
      onChange()
    } catch (e) {
      setErr(errText(e))
    }
  }

  const rows = (list ?? []).filter((c) => !show || c.status === show)
  const pending = (list ?? []).filter((c) => c.status === 'pending').length
  const ready = (list ?? []).length - pending

  return (
    <section className="card">
      <div className="row between">
        <div>
          <h3>线上差评 → 评测用例</h3>
          <p className="muted small">
            用户点 👎 的回答会自动进入这里（也可以在「观测」的对话详情里手动加入）。补上期望结果后进入评测集 <code>feedback</code>，
            以后改提示词、换检索策略时一起跑，防止同样的问题再犯。
          </p>
        </div>
        <div className="tabs">
          <button className={show === 'pending' ? 'active' : ''} onClick={() => setShow('pending')}>待补期望 {pending}</button>
          <button className={show === 'ready' ? 'active' : ''} onClick={() => setShow('ready')}>已进评测集 {ready}</button>
          <button className={show === '' ? 'active' : ''} onClick={() => setShow('')}>全部</button>
        </div>
      </div>
      {err && <p className="error">{err}</p>}
      {list && rows.length === 0 && <Empty title={show === 'pending' ? '没有待补的差评' : '还没有用例'} desc="用户在对话里点 👎 后会出现在这里" />}
      <div className="fb-list">
        {rows.map((c) => (
          <div key={c.id} className="fb-item">
            <div className="row between">
              <b>{c.question}</b>
              <span className={c.status === 'ready' ? 'chip ok' : 'chip mid'}>{c.status === 'ready' ? '已进评测集' : '待补期望'}</span>
            </div>
            <small className="muted">
              {c.feedback < 0 ? '👎 ' : ''}{fmtTime(c.createdAt)} · 智能体 {c.agent}{c.note ? ` · 用户说：${c.note}` : ''}
            </small>
            <details>
              <summary className="small">当时的回答</summary>
              <pre className="fb-answer">{c.answer || '（没有回答）'}</pre>
            </details>
            {c.status === 'ready' && edit !== c.id && <ExpectView e={c.expect} />}
            {edit === c.id ? (
              <ExpectForm c={c} onDone={(saved) => { setEdit(''); if (saved) { load(); onChange() } }} />
            ) : (
              canEdit && (
                <div className="row gap">
                  <button className="primary" onClick={() => setEdit(c.id)}>{c.status === 'ready' ? '修改期望' : '补期望结果'}</button>
                  <button className="ghost" onClick={() => remove(c)}>删除</button>
                </div>
              )
            )}
          </div>
        ))}
      </div>
    </section>
  )
}

function ExpectView({ e }: { e: Expect }) {
  const parts: string[] = []
  if (e.keywords?.length) parts.push(`关键词：${e.keywords.join('、')}`)
  if (e.sources?.length) parts.push(`命中文档：${e.sources.join('、')}`)
  if (e.evidence?.length) parts.push(`原文：${e.evidence.join('、')}`)
  if (e.tool) parts.push(`调用工具：${e.tool}`)
  if (e.citation) parts.push('要带引用')
  if (e.refuse) parts.push('应该拒答')
  return <p className="small">期望：{parts.join('；')}</p>
}

function ExpectForm({ c, onDone }: { c: FeedbackCase; onDone: (saved: boolean) => void }) {
  const [question, setQuestion] = useState(c.question)
  const [keywords, setKeywords] = useState((c.expect.keywords ?? []).join('，'))
  const [sources, setSources] = useState((c.expect.sources ?? []).join('，'))
  const [tool, setTool] = useState(c.expect.tool ?? '')
  const [citation, setCitation] = useState(c.expect.citation ?? false)
  const [refuse, setRefuse] = useState(c.expect.refuse ?? false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const save = async () => {
    setBusy(true)
    setErr('')
    try {
      await api.put(`/api/eval/feedback/${c.id}`, {
        question,
        expect: { keywords: split(keywords), sources: split(sources), tool: tool.trim(), citation, refuse, evidence: c.expect.evidence },
      })
      onDone(true)
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="form fb-form">
      <label className="field">问题（可以改写得更典型）<input value={question} onChange={(e) => setQuestion(e.target.value)} /></label>
      <label className="field">回答里应出现的关键词（逗号分隔）<input value={keywords} placeholder="例如 500，一线城市" onChange={(e) => setKeywords(e.target.value)} /></label>
      <label className="field">应命中的文档来源（逗号分隔）<input value={sources} placeholder="例如 finance/expense-policy.md" onChange={(e) => setSources(e.target.value)} /></label>
      <label className="field">应调用的工具<input value={tool} placeholder="例如 biz_ticket_get，不需要就留空" onChange={(e) => setTool(e.target.value)} /></label>
      <div className="row gap">
        <label className="inline-form"><input type="checkbox" checked={citation} onChange={(e) => setCitation(e.target.checked)} /> 回答要带引用</label>
        <label className="inline-form"><input type="checkbox" checked={refuse} onChange={(e) => setRefuse(e.target.checked)} /> 应该拒答（资料里没有）</label>
      </div>
      {err && <p className="error">{err}</p>}
      <div className="row gap">
        <button className="primary" onClick={save} disabled={busy}>{busy ? '保存中…' : '保存并加入评测集'}</button>
        <button className="ghost" onClick={() => onDone(false)}>取消</button>
      </div>
    </div>
  )
}
