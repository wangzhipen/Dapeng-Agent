import { useEffect, useState } from 'react'
import { api, type Doc, type Profile } from '../../api'
import { errText } from './shared'

// 设置文档的分类（空间管理员）。智能体配置了知识范围时，只检索分类在范围内的文档。
export default function TopicsEditor({ doc, onClose, onSaved }: { doc: Doc; onClose: () => void; onSaved: () => void }) {
  const [agents, setAgents] = useState<Profile[]>([])
  const [extra, setExtra] = useState<string[]>(doc.extraTopics ?? [])
  const [input, setInput] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    api.get<Profile[]>('/api/agents').then(setAgents, () => {})
  }, [])

  // 目录和导入标签带来的分类不能在这里删
  const fixed = (doc.topics ?? []).filter((t) => !(doc.extraTopics ?? []).includes(t))
  const all = [...new Set([...fixed, ...extra])]
  const suggest = [...new Set(agents.flatMap((a) => a.knowledge ?? []))].filter((t) => !all.includes(t))
  const users = (t: string[]) => agents.filter((a) => !a.knowledge?.length || a.knowledge.some((k) => t.includes(k)))

  const add = (t: string) => {
    const v = t.trim().toLowerCase()
    if (v && !all.includes(v)) setExtra([...extra, v])
    setInput('')
  }
  const save = async () => {
    setBusy(true)
    setErr('')
    const more = input.split(/[\s,，;；]+/).map((s) => s.trim().toLowerCase()).filter(Boolean)
    try {
      await api.put(`/api/kb/docs/${doc.id}/topics`, { topics: [...new Set([...extra, ...more])] })
      onSaved()
      onClose()
    } catch (e) {
      setErr(errText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="modal-mask" onClick={onClose}>
      <div className="modal" onClick={(e) => e.stopPropagation()}>
        <h3 style={{ marginTop: 0 }}>分类 · {doc.title}</h3>
        <p className="muted small">
          智能体配置了知识范围时，只检索分类在范围内的文档，例如运维助手只查 ops 类文档。文档所在目录自动算作一个分类；通过页面上传的文档没有目录，需要在这里补充。
        </p>
        <div className="row wrap">
          {fixed.map((t) => <span key={t} className="chip" title="来自文档目录或导入标签">{t}</span>)}
          {extra.map((t) => (
            <span key={t} className="chip ok">
              {t}
              <button className="link" aria-label={`去掉 ${t}`} onClick={() => setExtra(extra.filter((x) => x !== t))}>×</button>
            </span>
          ))}
          {all.length === 0 && <span className="muted small">还没有分类</span>}
        </div>
        <div className="inline-form" style={{ marginTop: 12 }}>
          <label className="field grow">
            添加分类
            <input value={input} maxLength={20} placeholder="例如 ops、hr" onChange={(e) => setInput(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && add(input)} />
          </label>
          <button onClick={() => add(input)} disabled={!input.trim()}>添加</button>
        </div>
        {suggest.length > 0 && (
          <p className="small">
            智能体在用的分类：
            {suggest.map((t) => <button key={t} className="link" onClick={() => add(t)}>+{t}</button>)}
          </p>
        )}
        <p className="muted small">
          能检索到这篇文档的智能体：{users(all).map((a) => a.name).join('、') || '没有（所有智能体都限定了知识范围，且不包含这些分类）'}
        </p>
        {err && <p className="error">{err}</p>}
        <div className="row end">
          <button onClick={onClose}>取消</button>
          <button className="primary" onClick={save} disabled={busy}>{busy ? '保存中…' : '保存'}</button>
        </div>
      </div>
    </div>
  )
}
