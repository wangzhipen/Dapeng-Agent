// 运行面板：填写输入、运行（或试运行草稿）、审批、看每一步的结果。
import type { WorkflowDef, WorkflowRun } from '../../api'
import Markdown from '../../Markdown'
import { Icon, Spinner } from '../../ui'
import { show } from './fields'
import { meta } from './model'
import { useEffect, useState } from 'react'

// 当前步骤已经跑了多久（从挂载时开始计；第一步按运行创建时间算）
function Elapsed({ since }: { since?: string }) {
  const [start] = useState(() => (since ? new Date(since).getTime() : Date.now()))
  const [now, setNow] = useState(Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(t)
  }, [])
  return <>已运行 {Math.max(0, Math.round((now - start) / 1000))} 秒</>
}

export const RUN_STATUS: Record<string, string> = {
  running: '运行中',
  waiting_approval: '等待审批',
  succeeded: '成功',
  failed: '失败',
  rejected: '已驳回',
  skipped: '跳过',
}

export function triggerText(t: string): string {
  if (t.startsWith('test')) return '试运行'
  if (t.startsWith('event:')) {
    const tool = t.slice(6).split(':')[0]
    return `工具联动(${tool})`
  }
  if (t.startsWith('agent')) return '智能体触发'
  if (t.startsWith('manual')) return '手动'
  if (t === 'webhook') return 'Webhook'
  if (t === 'schedule') return '定时'
  return t
}

export function RunForm({
  def,
  inputs,
  setInputs,
  busy,
  canRun,
  dirty,
  onRun,
  onTest,
}: {
  def: WorkflowDef
  inputs: Record<string, string>
  setInputs: (v: Record<string, string>) => void
  busy: boolean
  canRun: boolean
  dirty: boolean
  onRun: () => void
  onTest: () => void
}) {
  const missing = (def.inputs ?? []).filter((i) => i.required && !(inputs[i.name] ?? '').trim()).map((i) => i.description || i.name)
  return (
    <div className="wf-runform">
      {(def.inputs ?? []).map((i) => (
        <label key={i.name} className="wf-field">
          <span className="wf-field-label">
            {i.description || i.name}
            {i.required && <span className="error"> *</span>}
          </span>
          <input value={inputs[i.name] ?? ''} onChange={(e) => setInputs({ ...inputs, [i.name]: e.target.value })} aria-label={i.description || i.name} />
        </label>
      ))}
      {(def.inputs ?? []).length === 0 && <p className="muted small">这个流程不需要输入。</p>}
      {missing.length > 0 && <small className="muted">还需要填写：{missing.join('、')}</small>}
      <div className="row">
        <button className="primary" onClick={dirty ? onTest : onRun} disabled={busy || !canRun || missing.length > 0} title={canRun ? '' : '只读成员不能运行工作流'}>
          {busy ? <Spinner /> : <Icon name="play" size={14} />} {dirty ? '试运行草稿' : '运行已保存版本'}
        </button>
        {!dirty && (
          <button onClick={onTest} disabled={busy || !canRun || missing.length > 0} title="用当前编辑器里的内容试跑，运行记录标记为试运行">
            试运行
          </button>
        )}
      </div>
      {dirty ? (
        <small className="muted">有未保存的修改，会按编辑器里的内容试运行，不影响正式版本。</small>
      ) : (
        <small className="muted">「运行已保存版本」按当前生效版本执行，和定时、Webhook 触发一样；「试运行」用编辑器里的内容，记录标为试运行，方便调试。写操作两种方式都要审批。</small>
      )}
    </div>
  )
}

export function RunView({
  run,
  def,
  busy,
  canRun,
  onApprove,
  onPick,
}: {
  run: WorkflowRun
  def?: WorkflowDef
  busy: boolean
  canRun: boolean
  onApprove: (ok: boolean) => void
  onPick?: (stepId: string) => void
}) {
  const name = (id: string) => def?.steps.find((s) => s.id === id)?.name || id
  const steps = run.steps ?? []
  const total = steps.reduce((n, s) => n + (s.durationMs || 0), 0)
  // 正在执行的步骤：已完成的步骤里还没有它
  const running = run.status === 'running' && run.current && run.current !== 'end' && !steps.some((s) => s.id === run.current && s.status !== 'waiting_approval')
    ? def?.steps.find((s) => s.id === run.current)
    : undefined
  return (
    <div className="wf-runview">
      <div className="row between">
        <div className="row">
          <span className={`status ${run.status}`}>{RUN_STATUS[run.status] ?? run.status}</span>
          <small className="muted">
            {triggerText(run.trigger)}
            {run.version ? ` · 版本 ${run.version}` : ''} · {steps.length} 步 · {total} ms
          </small>
        </div>
        {run.status === 'running' && <Spinner />}
      </div>
      {!!run.resumed && (
        <small className="muted">服务重启时这次运行被中断过，已从中断的步骤接着执行（{run.resumed} 次），之前完成的步骤没有重复执行。</small>
      )}
      {run.status === 'waiting_approval' && (
        <div className="confirm-card">
          <div className="confirm-title">待审批：{run.approval}</div>
          <div className="row end">
            <button onClick={() => onApprove(false)} disabled={busy || !canRun}>驳回</button>
            <button className="primary" onClick={() => onApprove(true)} disabled={busy || !canRun}>同意并继续</button>
          </div>
        </div>
      )}
      <ol className="wf-steps">
        {steps.map((s, i) => {
          const m = meta(s.type)
          return (
            <li key={s.id + i}>
              <details>
                <summary>
                  <span className={`wf-dot ${s.status}`} aria-hidden="true" />
                  <span className="wf-steps-name" onClick={() => onPick?.(s.id)}>{s.name || name(s.id)}</span>
                  <small className="muted">{m.label} · {s.durationMs} ms</small>
                  <span className={`status ${s.status}`}>{RUN_STATUS[s.status] ?? s.status}</span>
                </summary>
                {s.input !== undefined && (<><h5>输入</h5><pre>{show(s.input).slice(0, 4000)}</pre></>)}
                {s.output !== undefined && (<><h5>输出</h5><pre>{show(s.output).slice(0, 4000)}</pre></>)}
                {s.error && <pre className="error">{s.error}</pre>}
              </details>
            </li>
          )
        })}
        {running && (
          <li key={`running-${running.id}`} className="wf-step-running">
            <div className="wf-step-running-row">
              <span className="wf-dot running" aria-hidden="true" />
              <span className="wf-steps-name">{running.name || running.id}</span>
              <small className="muted">{meta(running.type).label} · <Elapsed since={steps.length ? undefined : run.createdAt} /></small>
              <span className="status running">运行中</span>
            </div>
            {!run.partial && (running.type === 'llm' || running.type === 'agent') && (
              <small className="muted wf-partial-wait">模型思考中，生成的文字会在这里实时显示…</small>
            )}
            {run.partial && (
              <pre className="wf-partial" aria-live="polite">{run.partial}<span className="wf-caret" aria-hidden="true" /></pre>
            )}
          </li>
        )}
      </ol>
      {run.output !== undefined && run.output !== null && (
        <>
          <h4>最终输出</h4>
          {typeof run.output === 'string' ? <Markdown className="output-md" text={run.output} /> : <pre className="output">{show(run.output)}</pre>}
        </>
      )}
      {run.error && <p className="error">{run.error}</p>}
    </div>
  )
}
