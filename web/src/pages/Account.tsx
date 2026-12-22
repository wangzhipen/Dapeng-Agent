import { useEffect, useState } from 'react'
import { api, ApiError, fmtTime, roleName, type APIKey } from '../api'
import { useSession } from '../session'
import { ChangePasswordForm } from './Login'
import { Empty, Icon } from '../ui'

export default function AccountPage() {
  const { me } = useSession()
  const [keys, setKeys] = useState<APIKey[]>([])
  const [name, setName] = useState('')
  const [created, setCreated] = useState('')
  const [err, setErr] = useState('')

  const load = () => api.get<APIKey[]>('/api/me/keys').then(setKeys).catch((e) => setErr(e.message))
  useEffect(() => {
    load()
  }, [])

  const create = async () => {
    if (!name.trim()) return
    setErr('')
    try {
      const r = await api.post<{ token: string }>('/api/me/keys', { name: name.trim() })
      setCreated(r.token)
      setName('')
      load()
    } catch (e) {
      setErr((e as ApiError).message)
    }
  }

  const remove = async (k: APIKey) => {
    if (!confirm(`删除「${k.name}」？用它的脚本会立即无法调用。`)) return
    try {
      await api.del(`/api/me/keys/${k.id}`)
      load()
    } catch (e) {
      setErr((e as ApiError).message)
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="user" size={18} /></span>
          <div>
            <h2>账号设置</h2>
            <p className="muted">
              {me.user.name}（{me.user.email}）{me.user.superAdmin && ' · 平台管理员'}
            </p>
          </div>
        </div>
      </header>
      <div className="grid2">
        <section className="card">
          <h3>修改密码</h3>
          <ChangePasswordForm onDone={() => {}} />
        </section>
        <section className="card">
          <h3>我的工作空间</h3>
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>空间</th><th>角色</th></tr>
              </thead>
              <tbody>
                {me.workspaces.map((w) => (
                  <tr key={w.id}>
                    <td>{w.name}</td>
                    <td className="nowrap">{roleName[w.role]}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      </div>
      <section className="card">
        <h3>API Key</h3>
        <p className="muted small">
          给脚本或其他系统调用接口用，权限和你的账号相同。请求头写 <code>Authorization: Bearer &lt;Key&gt;</code>，用 <code>X-Workspace</code> 头指定空间。
        </p>
        <div className="row">
          <input className="grow" placeholder="用途，例如：工单系统同步" value={name} onChange={(e) => setName(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && create()} />
          <button className="primary" onClick={create}>创建</button>
        </div>
        {created && (
          <div className="notice">
            <div>新 Key 只显示这一次，请马上复制保存：</div>
            <code className="secret">{created}</code>
            <div className="row end">
              <button onClick={() => navigator.clipboard?.writeText(created)}>复制</button>
              <button onClick={() => setCreated('')}>我已保存</button>
            </div>
          </div>
        )}
        {err && <div className="error">{err}</div>}
        {keys.length === 0 ? (
          <Empty icon="key" title="还没有 API Key" desc="API Key 用于从其它系统调用智能体接口。" />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>用途</th><th>前缀</th><th>创建时间</th><th>最近使用</th><th></th></tr>
              </thead>
              <tbody>
                {keys.map((k) => (
                  <tr key={k.id}>
                    <td>{k.name}</td>
                    <td className="nowrap"><code>{k.prefix}…</code></td>
                    <td className="nowrap"><small>{fmtTime(k.createdAt)}</small></td>
                    <td className="nowrap"><small>{fmtTime(k.lastUsedAt)}</small></td>
                    <td className="actions"><button className="link danger" onClick={() => remove(k)}>删除</button></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
