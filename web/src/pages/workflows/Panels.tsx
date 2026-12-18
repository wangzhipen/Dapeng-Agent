// 「运行记录」「版本」「触发方式」三个标签页。
import { useEffect, useState } from 'react'
import { api, fmtTime, type Job, type WorkflowDef, type WorkflowRun, type WorkflowVersion } from '../../api'
import { Empty, ErrorState, Icon, Loading, Spinner, useToast } from '../../ui'
import { Field, KVEditor } from './fields'
import { describeSchedule, formatSchedule, parseSchedule, type SchedKind } from './model'
import { RUN_STATUS, triggerText } from './RunPanel'

export function RunsTab({ id, refresh, onOpen }: { id: string; refresh: number; onOpen: (r: WorkflowRun) => void }) {
  const [runs, setRuns] = useState<WorkflowRun[] | null>(null)
  const [err, setErr] = useState<unknown>(null)
  const [filter, setFilter] = useState('')
  const load = () => {
    setErr(null)
    api.get<WorkflowRun[]>(`/api/workflow-runs?workflow=${encodeURIComponent(id)}&limit=100`).then(setRuns, setErr)
  }
  useEffect(load, [id, refresh])
  if (err) return <ErrorState error={err} retry={load} />
  if (!runs) return <Loading />
  const shown = filter ? runs.filter((r) => r.status === filter) : runs
  const ok = runs.filter((r) => r.status === 'succeeded').length
  const done = runs.filter((r) => r.status !== 'running' && r.status !== 'waiting_approval').length
  return (
    <section className="card">
      <div className="card-head">
        <h3>运行记录</h3>
        <div className="row">
          <small className="muted">最近 {runs.length} 次{done ? `，成功率 ${Math.round((ok / done) * 100)}%` : ''}</small>
          <select value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="按状态筛选">
            <option value="">全部状态</option>
            {Object.entries(RUN_STATUS).filter(([k]) => k !== 'skipped').map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </select>
          <button className="icon-btn" aria-label="刷新" title="刷新" onClick={load}><Icon name="refresh" size={14} /></button>
        </div>
      </div>
      {shown.length === 0 ? (
        <Empty icon="history" title="还没有运行记录" desc="在「编排」里运行或试运行一次，这里就会出现记录。" />
      ) : (
        <div className="table-wrap">
          <table>
            <thead><tr><th>时间</th><th>触发</th><th>版本</th><th>状态</th><th>步骤</th><th></th></tr></thead>
            <tbody>
              {shown.map((r) => (
                <tr key={r.id}>
                  <td><small>{fmtTime(r.createdAt)}</small></td>
                  <td>{triggerText(r.trigger)}</td>
                  <td>{r.test ? <small className="muted">草稿</small> : r.version ? `v${r.version}` : '-'}</td>
                  <td><span className={`status ${r.status}`}>{RUN_STATUS[r.status] ?? r.status}</span></td>
                  <td><small className="muted">{r.steps?.length ?? 0}</small>{r.error && <small className="error"> · {r.error.slice(0, 40)}</small>}</td>
                  <td><button className="link" onClick={() => onOpen(r)}>在画布上查看</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

export function VersionsTab({ def, canEdit, refresh, onLoad, onRestored }: { def: WorkflowDef; canEdit: boolean; refresh: number; onLoad: (d: WorkflowDef) => void; onRestored: (d: WorkflowDef) => void }) {
  const [list, setList] = useState<WorkflowVersion[] | null>(null)
  const [err, setErr] = useState<unknown>(null)
  const [busy, setBusy] = useState(0)
  const toast = useToast()
  const load = () => {
    setErr(null)
    api.get<WorkflowVersion[]>(`/api/workflows/${def.id}/versions`).then(setList, setErr)
  }
  useEffect(load, [def.id, refresh])
  if (err) return <ErrorState error={err} retry={load} />
  if (!list) return <Loading />
  const restore = async (v: number) => {
    if (!confirm(`把流程恢复到版本 ${v}？会生成一个新版本，当前版本仍可在这里找回。`)) return
    setBusy(v)
    try {
      const d = await api.post<WorkflowDef>(`/api/workflows/${def.id}/versions/${v}/restore`)
      toast(`已恢复到版本 ${v}，现在是版本 ${d.version}`)
      onRestored(d)
      load()
    } catch (e) {
      toast((e as Error).message, 'error')
    } finally {
      setBusy(0)
    }
  }
  const view = async (v: number) => {
    try {
      onLoad(await api.get<WorkflowDef>(`/api/workflows/${def.id}/versions/${v}`))
    } catch (e) {
      toast((e as Error).message, 'error')
    }
  }
  return (
    <section className="card">
      <div className="card-head">
        <h3>版本</h3>
        <small className="muted">每次保存生成一个版本，保留最近 50 个</small>
      </div>
      {list.length === 0 ? (
        <Empty icon="history" title={def.builtin ? '这是内置流程，还没有改过' : '还没有保存过'} desc="在「编排」里修改并保存后，这里会出现版本记录。" />
      ) : (
        <ul className="wf-versions">
          {list.map((v) => (
            <li key={v.version} className={v.version === def.version ? 'current' : ''}>
              <div>
                <b>版本 {v.version}</b>
                {v.version === def.version && <span className="chip ok">当前</span>}
                <div className="muted small">
                  {v.note || '没有填写说明'} · {v.updatedBy || '未知'} · {v.updatedAt ? fmtTime(v.updatedAt) : ''} · {v.steps} 个节点
                </div>
              </div>
              <div className="row">
                <button onClick={() => view(v.version)}>在编辑器里打开</button>
                {canEdit && v.version !== def.version && (
                  <button onClick={() => restore(v.version)} disabled={!!busy}>
                    {busy === v.version ? <Spinner /> : null} 恢复
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

export function TriggersTab({
  def,
  draft,
  canEdit,
  isAdmin,
  jobs,
  onChange,
  onWebhookChanged,
}: {
  def: WorkflowDef
  draft: WorkflowDef
  canEdit: boolean
  isAdmin: boolean
  jobs: Job[]
  onChange: (d: WorkflowDef) => void
  onWebhookChanged: (on: boolean) => void
}) {
  const sched = parseSchedule(draft.schedule)
  const [kind, setKind] = useState<SchedKind>(sched.kind)
  const [value, setValue] = useState(sched.value)
  const [token, setToken] = useState<{ token: string; path: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const toast = useToast()
  useEffect(() => {
    const s = parseSchedule(draft.schedule)
    setKind(s.kind)
    setValue(s.value)
  }, [draft.id, draft.schedule])

  const apply = (k: SchedKind, v: string) => {
    setKind(k)
    setValue(v)
    onChange({ ...draft, schedule: formatSchedule(k, v) || undefined })
  }
  const job = jobs.find((j) => j.workflow === def.id)
  const savedSched = def.schedule ?? ''

  const webhook = async (on: boolean) => {
    if (!on && !confirm('关闭后，用这个令牌调用会被拒绝。确定关闭？')) return
    if (on && def.webhook && !confirm('重新生成后旧令牌立即失效，调用方需要换成新令牌。确定？')) return
    setBusy(true)
    try {
      if (on) {
        setToken(await api.post<{ token: string; path: string }>(`/api/workflows/${def.id}/webhook`))
      } else {
        await api.del(`/api/workflows/${def.id}/webhook`)
        setToken(null)
      }
      onWebhookChanged(on)
      toast(on ? 'Webhook 已开启' : 'Webhook 已关闭')
    } catch (e) {
      toast((e as Error).message, 'error')
    } finally {
      setBusy(false)
    }
  }
  const url = token ? `${location.origin}${token.path}` : `${location.origin}/api/hooks/${def.id}?workspace=…`
  const sample = Object.fromEntries((def.inputs ?? []).map((i) => [i.name, i.default ?? '']))
  const curl = `curl -X POST "${url}" \\\n  -H "X-Hook-Token: ${token?.token ?? '<令牌>'}" \\\n  -H "Content-Type: application/json" \\\n  -d '${JSON.stringify(sample)}'`

  return (
    <div className="col">
      <section className="card">
        <div className="card-head">
          <h3><Icon name="clock" size={16} /> 定时运行</h3>
          {savedSched && <span className="chip ok">{describeSchedule(savedSched)}</span>}
        </div>
        <div className="seg" role="group" aria-label="定时方式">
          {([
            ['none', '不定时'],
            ['every', '每隔'],
            ['daily', '每天'],
            ['weekdays', '工作日'],
            ['custom', '自定义'],
          ] as [SchedKind, string][]).map(([k, l]) => (
            <button key={k} className={kind === k ? 'active' : ''} disabled={!canEdit} onClick={() => apply(k, k === 'every' ? '30m' : k === 'daily' || k === 'weekdays' ? '09:00' : k === 'custom' ? draft.schedule ?? '' : '')}>
              {l}
            </button>
          ))}
        </div>
        {kind === 'every' && (
          <Field label="间隔" hint="例如 30m（30 分钟）、2h（2 小时）">
            <input value={value} readOnly={!canEdit} onChange={(e) => apply('every', e.target.value.trim())} />
          </Field>
        )}
        {(kind === 'daily' || kind === 'weekdays') && (
          <Field label="时间">
            <input type="time" value={value} readOnly={!canEdit} onChange={(e) => apply(kind, e.target.value)} />
          </Field>
        )}
        {kind === 'custom' && (
          <Field label="规则" hint="支持 @every 30m、@daily 09:00、@weekdays 18:00，或 5 段 cron 表达式：分 时 日 月 周，例如 0 9 * * 1-5（工作日 9 点）、*/15 8-18 * * *">
            <input className="mono" value={value} readOnly={!canEdit} onChange={(e) => apply('custom', e.target.value)} />
          </Field>
        )}
        {kind !== 'none' && (draft.inputs ?? []).length > 0 && (
          <Field label="定时运行时的输入">
            <KVEditor value={draft.scheduleInputs ?? {}} onChange={(v) => onChange({ ...draft, scheduleInputs: v })} keyHint="输入名" valueHint="值" readOnly={!canEdit} />
          </Field>
        )}
        {job && (
          <p className="small muted">
            下次运行：{fmtTime(job.nextRun)}
            {job.lastAt ? ` · 上次：${fmtTime(job.lastAt)}` : ''}
            {job.lastError ? <span className="error"> · 上次失败：{job.lastError}</span> : ''}
          </p>
        )}
        {(draft.schedule ?? '') !== savedSched && <p className="notice small">定时规则改了，保存后生效。</p>}
      </section>

      <section className="card">
        <div className="card-head">
          <h3><Icon name="webhook" size={16} /> Webhook</h3>
          <span className={`chip ${def.webhook ? 'ok' : ''}`}>{def.webhook ? '已开启' : '未开启'}</span>
        </div>
        <p className="muted small">外部系统调用这个地址就能触发流程，请求体就是流程输入。令牌只在生成时显示一次，服务端只保存它的摘要。</p>
        {token && (
          <div className="notice">
            <b>请现在复制令牌，离开页面后就看不到了：</b>
            <div className="row">
              <code className="wf-token">{token.token}</code>
              <button className="icon-btn" aria-label="复制令牌" onClick={() => navigator.clipboard?.writeText(token.token).then(() => toast('已复制'))}>
                <Icon name="copy" size={14} />
              </button>
            </div>
          </div>
        )}
        <pre className="wf-curl">{curl}</pre>
        {isAdmin ? (
          <div className="row">
            <button className="primary" onClick={() => webhook(true)} disabled={busy || !def.version && !def.builtin}>
              {busy ? <Spinner /> : <Icon name="key" size={14} />} {def.webhook ? '重新生成令牌' : '开启 Webhook'}
            </button>
            {def.webhook && <button onClick={() => webhook(false)} disabled={busy}>关闭</button>}
          </div>
        ) : (
          <small className="muted">只有空间管理员可以开启或关闭 Webhook。</small>
        )}
      </section>
    </div>
  )
}
