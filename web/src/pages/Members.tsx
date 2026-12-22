import { useEffect, useState } from 'react'
import { api, ApiError, fmtTime, roleName, type MemberInfo, type Role } from '../api'
import { useSession } from '../session'
import { Empty, Icon, Loading } from '../ui'
import NotifyChannelsCard from './NotifyChannels'
import WorkspaceModelCard from './WorkspaceModel'

export default function MembersPage() {
  const { workspace, role, me } = useSession()
  const isAdmin = role === 'admin'
  const [members, setMembers] = useState<MemberInfo[] | null>(null)
  const [email, setEmail] = useState('')
  const [newRole, setNewRole] = useState<Role>('member')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const load = () =>
    api
      .get<{ members: MemberInfo[] }>('/api/members')
      .then((r) => setMembers(r.members))
      .catch((e) => setErr(e.message))
  useEffect(() => {
    load()
  }, [])

  const run = async (fn: () => Promise<unknown>, ok: string) => {
    setErr('')
    setMsg('')
    try {
      await fn()
      setMsg(ok)
      load()
    } catch (e) {
      setErr((e as ApiError).message)
    }
  }

  const add = () => {
    if (!email.trim()) return
    run(() => api.post('/api/members', { email: email.trim(), role: newRole }), `已添加 ${email.trim()}`).then(() => setEmail(''))
  }

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="users" size={18} /></span>
          <div>
            <h2>成员</h2>
            <p className="muted">
              「{workspace.name}」的成员。只读成员可以对话和查看；成员还可以维护知识库、运行工作流、确认写操作；管理员还可以管理成员、发布提示词和查看审计日志。
            </p>
          </div>
        </div>
      </header>

      {isAdmin && (
        <section className="card">
          <h3>添加成员</h3>
          <div className="row">
            <input className="grow" type="email" placeholder="同事的登录邮箱" value={email} onChange={(e) => setEmail(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && add()} />
            <select value={newRole} onChange={(e) => setNewRole(e.target.value as Role)}>
              <option value="viewer">只读</option>
              <option value="member">成员</option>
              <option value="admin">管理员</option>
            </select>
            <button className="primary" onClick={add}>添加</button>
          </div>
          <p className="muted small">对方需要先有账号。还没有账号的同事，请平台管理员在「平台管理」里创建。</p>
        </section>
      )}
      {err && <div className="error">{err}</div>}
      {msg && <div className="notice">{msg}</div>}

      <section className="card">
        <h3>成员列表{members ? `（${members.length}）` : ''}</h3>
        {members === null ? (
          <Loading />
        ) : members.length === 0 ? (
          <Empty icon="users" title="还没有成员" desc="添加同事的登录邮箱，把他们加入这个空间。" />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>姓名</th><th>邮箱</th><th>角色</th><th>加入时间</th>{isAdmin && <th>最近登录</th>}{isAdmin && <th></th>}</tr>
              </thead>
              <tbody>
                {members.map((m) => (
                  <tr key={m.id}>
                    <td className="nowrap">
                      {m.name}
                      {m.id === me.user.id && <span className="chip">我</span>}
                      {m.disabled && <span className="chip bad">已停用</span>}
                    </td>
                    <td><small>{m.email}</small></td>
                    <td className="nowrap">
                      {isAdmin ? (
                        <select value={m.role} onChange={(e) => run(() => api.patch(`/api/members/${m.id}`, { role: e.target.value }), `已把 ${m.email} 改为${roleName[e.target.value as Role]}`)}>
                          <option value="viewer">只读</option>
                          <option value="member">成员</option>
                          <option value="admin">管理员</option>
                        </select>
                      ) : (
                        roleName[m.role]
                      )}
                    </td>
                    <td className="nowrap"><small>{fmtTime(m.addedAt)}</small></td>
                    {isAdmin && <td className="nowrap"><small>{fmtTime(m.lastLoginAt)}</small></td>}
                    {isAdmin && (
                      <td className="actions">
                        <button
                          className="link danger"
                          onClick={() => confirm(`把 ${m.email} 移出「${workspace.name}」？`) && run(() => api.del(`/api/members/${m.id}`), `已移出 ${m.email}`)}
                        >
                          移出
                        </button>
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {isAdmin && <NotifyChannelsCard />}
      {isAdmin && <WorkspaceModelCard />}
    </div>
  )
}
