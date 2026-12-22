import { useEffect, useState } from 'react'
import { api, ApiError, fmtTime, NOTIFY_EVENTS, NOTIFY_TYPES, type NotifyChannel, type NotifyEvent, type NotifyType, type WorkflowDef } from '../api'

interface FormState {
  id: string
  name: string
  type: NotifyType
  url: string
  secret: string
  clearSecret: boolean
  events: NotifyEvent[]
  workflows: string[]
  enabled: boolean
}

const blank: FormState = { id: '', name: '', type: 'wecom', url: '', secret: '', clearSecret: false, events: ['approval', 'failed'], workflows: [], enabled: true }

const errMsg = (e: unknown) => (e instanceof ApiError ? e.message : String(e))

// NotifyChannelsCard 让空间管理员配置群机器人：工作流等待审批、运行失败、运行完成时推送到群里，
// 工作流里的「发送通知」节点也发到这些渠道。
export default function NotifyChannelsCard() {
  const [list, setList] = useState<NotifyChannel[] | null>(null)
  const [flows, setFlows] = useState<WorkflowDef[]>([])
  const [form, setForm] = useState<FormState | null>(null)
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const load = () => api.get<{ channels: NotifyChannel[] }>('/api/notify/channels').then((r) => setList(r.channels ?? []), (e) => setErr(errMsg(e)))
  useEffect(() => {
    load()
    api.get<WorkflowDef[]>('/api/workflows').then((d) => setFlows(d ?? []), () => {})
  }, [])

  const run = async (key: string, fn: () => Promise<unknown>, ok: string) => {
    setBusy(key)
    setErr('')
    setMsg('')
    try {
      await fn()
      setMsg(ok)
      await load()
      return true
    } catch (e) {
      setErr(errMsg(e))
      return false
    } finally {
      setBusy('')
    }
  }

  const edit = (c: NotifyChannel) =>
    setForm({ id: c.id, name: c.name, type: c.type, url: '', secret: '', clearSecret: false, events: c.events ?? [], workflows: c.workflows ?? [], enabled: c.enabled })

  const save = async () => {
    if (!form) return
    const body = {
      name: form.name,
      type: form.type,
      url: form.url.trim(),
      secret: form.secret.trim(),
      clearSecret: form.clearSecret,
      events: form.events,
      workflows: form.workflows,
      enabled: form.enabled,
    }
    const ok = await run('save', () => (form.id ? api.put(`/api/notify/channels/${form.id}`, body) : api.post('/api/notify/channels', body)), form.id ? '已保存' : '已添加，可以点「发测试消息」确认群里能收到')
    if (ok) setForm(null)
  }

  const toggle = <T,>(arr: T[], v: T) => (arr.includes(v) ? arr.filter((x) => x !== v) : [...arr, v])
  const t = form ? NOTIFY_TYPES[form.type] : null
  const editing = form?.id ? list?.find((c) => c.id === form.id) : undefined

  if (list === null) return err ? <section className="card"><p className="error">{err}</p></section> : null

  return (
    <section className="card form">
      <div className="row between">
        <div>
          <h3>消息通知</h3>
          <p className="muted small">工作流等待审批、运行失败或运行完成时，推送到企业微信、钉钉、飞书群或你自己的系统；工作流里的「发送通知」节点也发到这里。机器人地址和密钥加密保存。</p>
        </div>
        {!form && <button className="primary" onClick={() => { setForm({ ...blank }); setMsg(''); setErr('') }}>添加渠道</button>}
      </div>
      {msg && <p className="notice">{msg}</p>}
      {err && <p className="error">{err}</p>}

      {!form && (list.length === 0 ? (
        <p className="muted">还没有通知渠道。审批只能进平台查看，容易漏掉，建议至少加一个值班群。</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr><th>名称</th><th>推送</th><th>最近一次</th><th></th></tr>
            </thead>
            <tbody>
              {list.map((c) => (
                <tr key={c.id}>
                  <td>
                    {c.name} {!c.enabled && <span className="chip">已停用</span>}
                    <div><small className="muted">{NOTIFY_TYPES[c.type]?.name ?? c.type} · {c.urlHint}{c.hasSecret ? ' · 已加签' : ''}</small></div>
                  </td>
                  <td>
                    {(c.events ?? []).map((e) => <span key={e} className="chip">{NOTIFY_EVENTS[e]?.replace(/（.*）/, '') ?? e}</span>)}
                    {!c.events?.length && <small className="muted">只用于「发送通知」节点</small>}
                    {!!c.workflows?.length && <div><small className="muted">仅：{c.workflows.map((w) => flows.find((f) => f.id === w)?.name ?? w).join('、')}</small></div>}
                  </td>
                  <td>
                    {c.lastAt ? (
                      <small className={c.lastError ? 'error' : 'muted'} title={c.lastError}>{fmtTime(c.lastAt)} {c.lastError ? `失败：${c.lastError.slice(0, 60)}` : '成功'}</small>
                    ) : (
                      <small className="muted">还没发过</small>
                    )}
                  </td>
                  <td className="actions">
                    <button className="link" disabled={!!busy} onClick={() => run('test' + c.id, () => api.post(`/api/notify/channels/${c.id}/test`), `测试消息已发到「${c.name}」，请到群里确认`)}>
                      {busy === 'test' + c.id ? '发送中…' : '发测试消息'}
                    </button>
                    <button className="link" onClick={() => edit(c)}>修改</button>
                    <button className="link danger" disabled={!!busy} onClick={() => confirm(`删除通知渠道「${c.name}」？用到它的「发送通知」节点会失败。`) && run('del', () => api.del(`/api/notify/channels/${c.id}`), '已删除')}>删除</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ))}

      {form && t && (
        <>
          <label className="field">
            名称
            <input value={form.name} placeholder="例如：运维值班群" onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </label>
          <label className="field">
            类型
            <select value={form.type} onChange={(e) => setForm({ ...form, type: e.target.value as NotifyType })}>
              {(Object.keys(NOTIFY_TYPES) as NotifyType[]).map((k) => <option key={k} value={k}>{NOTIFY_TYPES[k].name}</option>)}
            </select>
          </label>
          <p className="muted small">{t.hint}</p>
          <label className="field">
            Webhook 地址
            <input
              type="password"
              autoComplete="off"
              value={form.url}
              placeholder={editing ? `${editing.urlHint}，不改就留空` : 'https://…'}
              onChange={(e) => setForm({ ...form, url: e.target.value })}
            />
          </label>
          {t.secret && (
            <label className="field">
              {t.secret}
              <input
                type="password"
                autoComplete="off"
                value={form.secret}
                disabled={form.clearSecret}
                placeholder={editing?.hasSecret ? '已设置，不改就留空' : '没有就留空'}
                onChange={(e) => setForm({ ...form, secret: e.target.value })}
              />
            </label>
          )}
          {editing?.hasSecret && (
            <label className="check">
              <input type="checkbox" checked={form.clearSecret} onChange={(e) => setForm({ ...form, clearSecret: e.target.checked })} /> 去掉签名密钥
            </label>
          )}
          <div className="field">
            推送哪些事件
            {(Object.keys(NOTIFY_EVENTS) as NotifyEvent[]).map((e) => (
              <label key={e} className="check">
                <input type="checkbox" checked={form.events.includes(e)} onChange={() => setForm({ ...form, events: toggle(form.events, e) })} /> {NOTIFY_EVENTS[e]}
              </label>
            ))}
            <small className="muted">都不勾时只用于工作流里的「发送通知」节点。</small>
          </div>
          {flows.length > 0 && form.events.length > 0 && (
            <div className="field">
              只推送这些流程（不选表示全部）
              <div className="notify-flows">
                {flows.map((f) => (
                  <label key={f.id} className="check">
                    <input type="checkbox" checked={form.workflows.includes(f.id)} onChange={() => setForm({ ...form, workflows: toggle(form.workflows, f.id) })} /> {f.name || f.id}
                  </label>
                ))}
              </div>
            </div>
          )}
          <label className="check">
            <input type="checkbox" checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} /> 启用
          </label>
          {form.type === 'dingtalk' && <p className="muted small">钉钉机器人如果用「自定义关键词」安全设置，关键词要能在消息标题里出现（例如「审批」「失败」「完成」）。</p>}
          <div className="row gap">
            <button className="primary" onClick={save} disabled={!!busy}>{busy === 'save' ? '保存中…' : '保存'}</button>
            <button className="ghost" onClick={() => setForm(null)}>取消</button>
          </div>
        </>
      )}
    </section>
  )
}
