// 运行面板：填写输入、运行（或试运行草稿）、审批、看每一步的结果。
import type { WorkflowDef, WorkflowRun } from '../../api'
import Markdown from '../../Markdown'
import { Icon, Spinner } from '../../ui'
import { show } from './fields'
import { meta } from './model'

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
          {busy ? <Spinner /> : <Icon name="play" size={14} />} {dirty ? '试运行草稿' : '开始运行'}
        </button>
        {!dirty && (
          <button onClick={onTest} disabled={busy || !canRun || missing.length > 0} title="不保存运行记录到正式版本，用当前编辑器里的内容试跑">
            试运行
          </button>
        )}
      </div>
      {dirty && <small className="muted">有未保存的修改，会按编辑器里的内容试运行，不影响正式版本。</small>}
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
  const total = run.steps.reduce((n, s) => n + (s.durationMs || 0), 0)
  return (
    <div className="wf-runview">
      <div className="row between">
        <div className="row">
          <span className={`status ${run.status}`}>{RUN_STATUS[run.status] ?? run.status}</span>
          <small className="muted">
            {triggerText(run.trigger)}
            {run.version ? ` · 版本 ${run.version}` : ''} · {run.steps.length} 步 · {total} ms
          </small>
        </div>
        {run.status === 'running' && <Spinner />}
      </div>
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
        {run.steps.map((s, i) => {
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
