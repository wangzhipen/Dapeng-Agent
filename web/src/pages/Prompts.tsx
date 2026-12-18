import { useEffect, useState } from 'react'
import { api, fmtTime, hasTime, type DiffLine, type PromptTemplate, type VersionDiff } from '../api'
import { useSession } from '../session'
import { Icon } from '../ui'

export default function PromptsPage() {
  const canEdit = useSession().role === 'admin'
  const [list, setList] = useState<PromptTemplate[]>([])
  const [sel, setSel] = useState('')
  const [ver, setVer] = useState('')
  const [draft, setDraft] = useState({ version: '', note: '', system: '', user: '' })
  const [editing, setEditing] = useState(false)
  const [msg, setMsg] = useState('')
  const [diffFrom, setDiffFrom] = useState('')
  const [diff, setDiff] = useState<VersionDiff | null>(null)

  const load = () =>
    api.get<PromptTemplate[]>('/api/prompts').then((l) => {
      setList(l)
      if (!sel && l.length) {
        setSel(l[0].id)
        setVer(l[0].active)
      }
    })
  useEffect(() => {
    load()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const tpl = list.find((t) => t.id === sel)
  const v = tpl?.versions.find((x) => x.version === ver) ?? tpl?.versions.find((x) => x.version === tpl.active)

  useEffect(() => {
    setDiff(null)
    if (!sel || !v || !diffFrom || diffFrom === v.version) return
    api.get<VersionDiff>(`/api/prompts/${sel}/diff?from=${encodeURIComponent(diffFrom)}&to=${encodeURIComponent(v.version)}`).then(setDiff, (e) => setMsg((e as Error).message))
  }, [sel, v?.version, diffFrom])

  const startNew = () => {
    if (!tpl || !v) return
    const n = tpl.versions.length + 1
    setDraft({ version: `v${n}`, note: '', system: v.system, user: v.user ?? '' })
    setEditing(true)
    setMsg('')
  }

  const save = async () => {
    try {
      await api.post(`/api/prompts/${sel}/versions`, draft)
      setEditing(false)
      setVer(draft.version)
      setMsg(`已保存 ${draft.version}，可在「评测调优」页和其他版本对比后再设为生效`)
      load()
    } catch (e) {
      setMsg((e as Error).message)
    }
  }

  const activate = async (version: string) => {
    await api.post(`/api/prompts/${sel}/active`, { version })
    setMsg(`已将 ${version} 设为生效版本`)
    load()
  }

  const vars = (s: string) => Array.from(new Set(Array.from(s.matchAll(/\{\{\s*([\w.]+)\s*\}\}/g)).map((m) => m[1])))

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="prompt" size={18} /></span>
          <div>
            <h2>提示词工程</h2>
            <p className="muted">提示词以模板 + 版本管理，支持 {'{{变量}}'}；新版本先评测，通过后再切换生效。</p>
          </div>
        </div>
      </header>
      <div className="split">
        <div className="list">
          {list.map((t) => (
            <button key={t.id} className={`list-item ${t.id === sel ? 'active' : ''}`} onClick={() => { setSel(t.id); setVer(t.active); setEditing(false); setDiffFrom('') }}>
              <b>{t.name}</b>
              <small className="muted">{t.id} · 生效 {t.active} · 共 {t.versions.length} 版</small>
            </button>
          ))}
        </div>
        {tpl && (
          <section className="card grow">
            <div className="row between">
              <div>
                <h3>{tpl.name}</h3>
                <p className="muted">{tpl.description}</p>
              </div>
              {canEdit && <button onClick={startNew}>基于当前版本新建</button>}
            </div>
            {msg && <p className="notice">{msg}</p>}
            {(() => {
              // 升级后仓库带来了更新的内置版本，而这里还在用旧的内置版本：提示先评测再切换
              const idx = (ver: string) => tpl.versions.findIndex((x) => x.version === ver)
              const cur = tpl.versions[idx(tpl.active)]
              const rec = tpl.recommended
              if (!rec || rec === tpl.active || !cur?.builtin || idx(rec) <= idx(tpl.active)) return null
              return (
                <div className="notice row between">
                  <span>有更新的内置版本 <b>{rec}</b>，当前生效的是旧的内置版本 {tpl.active}。建议先到「评测与调优」对比两个版本，分数不降再切换。</span>
                  <span className="row gap">
                    <button className="link" onClick={() => { setVer(rec); setDiffFrom(tpl.active) }}>查看差异</button>
                    {canEdit && <button onClick={() => activate(rec)}>切换到 {rec}</button>}
                  </span>
                </div>
              )
            })()}
            {!editing && (
              <>
                <div className="tabs">
                  {tpl.versions.map((x) => (
                    <button key={x.version} className={x.version === v?.version ? 'active' : ''} onClick={() => setVer(x.version)}>
                      {x.version}{x.version === tpl.active ? ' ✓' : ''}
                    </button>
                  ))}
                </div>
                {v && (
                  <>
                    <p>
                      <b>{v.version}</b> · {v.note} <small className="muted">（{hasTime(v.createdAt) ? fmtTime(v.createdAt) : '内置版本'}）</small>
                    </p>
                    <div className="row between">
                      <p className="muted small">变量：{vars(v.system + (v.user ?? '')).join('、') || '无'}</p>
                      <label className="check small">
                        和
                        <select value={diffFrom} onChange={(e) => setDiffFrom(e.target.value)}>
                          <option value="">（不对比）</option>
                          {tpl.versions.filter((x) => x.version !== v.version).map((x) => <option key={x.version} value={x.version}>{x.version}</option>)}
                        </select>
                        对比
                      </label>
                    </div>
                    {diff ? (
                      <>
                        <p className="small">
                          {diff.from} → {diff.to}：<span className="delta up">新增 {diff.added} 行</span>，<span className="delta down">删除 {diff.removed} 行</span>
                          <span className="muted">（评测结果见「评测调优 → 提示词调优」）</span>
                        </p>
                        <h4>System</h4>
                        <DiffView lines={diff.system} />
                        {diff.user.length > 0 && (
                          <>
                            <h4>User 模板</h4>
                            <DiffView lines={diff.user} />
                          </>
                        )}
                      </>
                    ) : (
                      <>
                        <h4>System</h4>
                        <pre className="prompt">{v.system}</pre>
                        {v.user && (
                          <>
                            <h4>User 模板</h4>
                            <pre className="prompt">{v.user}</pre>
                          </>
                        )}
                      </>
                    )}
                    {v.version !== tpl.active && (
                      <div className="row end">
                        <button className="primary" onClick={() => activate(v.version)} disabled={!canEdit} title={canEdit ? '' : '需要空间管理员权限'}>设为生效版本</button>
                      </div>
                    )}
                  </>
                )}
              </>
            )}
            {editing && (
              <div className="form">
                <div className="row">
                  <input value={draft.version} onChange={(e) => setDraft({ ...draft, version: e.target.value })} placeholder="版本号" />
                  <input className="grow" value={draft.note} onChange={(e) => setDraft({ ...draft, note: e.target.value })} placeholder="这一版改了什么" />
                </div>
                <h4>System</h4>
                <textarea rows={12} value={draft.system} onChange={(e) => setDraft({ ...draft, system: e.target.value })} />
                <h4>User 模板（可空）</h4>
                <textarea rows={6} value={draft.user} onChange={(e) => setDraft({ ...draft, user: e.target.value })} />
                <div className="row end">
                  <button onClick={() => setEditing(false)}>取消</button>
                  <button className="primary" onClick={save}>保存新版本</button>
                </div>
              </div>
            )}
          </section>
        )}
      </div>
    </div>
  )
}

function DiffView({ lines }: { lines: DiffLine[] }) {
  return (
    <div className="diff">
      {lines.map((l, i) => (
        <div key={i} className={l.op === '+' ? 'add' : l.op === '-' ? 'del' : ''}>
          <span className="sign">{l.op === ' ' ? '' : l.op}</span>
          {l.text || ' '}
        </div>
      ))}
    </div>
  )
}
