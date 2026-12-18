import { useEffect, useState } from 'react'
import { api, type Doc, type DocAccess, type MemberInfo } from '../../api'
import { errText } from './shared'

// 设置文档的可见范围（空间管理员）。看不到的人在检索、智能体回答、文档列表里都碰不到这篇文档。
export default function AccessEditor({ doc, onClose, onSaved }: { doc: Doc; onClose: () => void; onSaved: () => void }) {
  const [minRole, setMinRole] = useState<'' | 'member' | 'admin'>(doc.access?.minRole || (doc.access?.users?.length ? 'admin' : ''))
  const [users, setUsers] = useState<string[]>(doc.access?.users ?? [])
  const [members, setMembers] = useState<MemberInfo[]>([])
  const [extra, setExtra] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    api.get<{ members: MemberInfo[] }>('/api/members').then((r) => setMembers(r.members ?? []), () => {})
  }, [])

  const restricted = minRole !== ''
  // 管理员总能看到；按角色已经能看到的人不用再勾选
  const pickable = members.filter((m) => m.role !== 'admin' && !(minRole === 'member' && m.role === 'member'))
  const toggle = (email: string) => {
    const e = email.toLowerCase()
    setUsers((u) => (u.includes(e) ? u.filter((x) => x !== e) : [...u, e]))
  }

  const save = async () => {
    setBusy(true)
    setErr('')
    const more = extra.split(/[\s,，;；]+/).map((s) => s.trim().toLowerCase()).filter(Boolean)
    const body: DocAccess = restricted ? { minRole, users: [...new Set([...users, ...more])] } : {}
    try {
      await api.put(`/api/kb/docs/${doc.id}/access`, body)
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
        <h3 style={{ marginTop: 0 }}>可见范围 · {doc.title}</h3>
        <p className="muted small">
          看不到的人在检索、智能体的回答和引用、文档列表里都不会碰到这篇文档。空间管理员总能看到；定时任务和 Webhook 触发的工作流只能用「所有人」可见的文档。
        </p>
        <div className="access-options">
          {(
            [
              ['', '所有人', '空间里的所有成员都能检索到'],
              ['member', '成员及以上', '只读成员看不到'],
              ['admin', '仅管理员和指定人员', '例如薪酬、合同等敏感资料'],
            ] as const
          ).map(([v, name, hint]) => (
            <label key={v} className={`access-option ${minRole === v ? 'on' : ''}`}>
              <input type="radio" name="minRole" checked={minRole === v} onChange={() => setMinRole(v)} />
              <span>
                <b>{name}</b>
                <small className="muted">{hint}</small>
              </span>
            </label>
          ))}
        </div>
        {restricted && (
          <>
            <h4>另外允许这些人查看</h4>
            {pickable.length === 0 ? (
              <p className="muted small">空间里没有其他需要单独授权的成员。</p>
            ) : (
              <div className="access-users">
                {pickable.map((m) => (
                  <label key={m.id} className="check">
                    <input type="checkbox" checked={users.includes(m.email.toLowerCase())} onChange={() => toggle(m.email)} />
                    {m.name || m.email} <small className="muted">{m.email} · {m.role === 'viewer' ? '只读' : '成员'}</small>
                  </label>
                ))}
              </div>
            )}
            {users.filter((u) => !members.some((m) => m.email.toLowerCase() === u)).map((u) => (
              <label key={u} className="check">
                <input type="checkbox" checked onChange={() => toggle(u)} /> {u} <small className="muted">（不是本空间成员）</small>
              </label>
            ))}
            <input placeholder="其他人的登录邮箱，多个用逗号分隔（加入空间后生效）" value={extra} onChange={(e) => setExtra(e.target.value)} />
          </>
        )}
        {err && <p className="error">{err}</p>}
        <div className="row end">
          {doc.access?.updatedBy && <small className="muted" style={{ marginRight: 'auto' }}>上次由 {doc.access.updatedBy} 修改</small>}
          <button onClick={onClose}>取消</button>
          <button className="primary" disabled={busy} onClick={save}>{busy ? '保存中…' : '保存'}</button>
        </div>
      </div>
    </div>
  )
}
