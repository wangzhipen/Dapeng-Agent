import { useEffect, useMemo, useState } from 'react'
import { api, download, fmtTime, type AuditEntry } from '../api'
import { Empty, ErrorState, Icon, Loading, useToast } from '../ui'

// 审计动作的中文名
export const actionName: Record<string, string> = {
  'auth.login': '登录',
  'auth.logout': '退出登录',
  'user.create': '创建用户',
  'user.update': '修改用户',
  'user.delete': '删除用户',
  'user.change_password': '修改密码',
  'user.reset_password': '重置密码',
  'apikey.create': '创建 API Key',
  'apikey.delete': '删除 API Key',
  'workspace.create': '创建空间',
  'workspace.update': '修改空间',
  'workspace.delete': '删除空间',
  'member.add': '添加成员',
  'member.update': '修改成员角色',
  'member.remove': '移出成员',
  'kb.add': '导入文档',
  'kb.upload': '上传文档',
  'kb.delete': '删除文档',
  'kb.import_dir': '批量导入文档',
  'kb.config': '修改检索配置',
  'kb.reindex': '重建索引',
  'prompt.add_version': '新增提示词版本',
  'prompt.publish': '发布提示词版本',
  'workflow.create': '新建工作流',
  'workflow.update': '修改工作流',
  'workflow.delete': '删除工作流',
  'workflow.restore': '恢复工作流版本',
  'workflow.test': '试运行工作流',
  'workflow.run': '运行工作流',
  'workflow.webhook': 'Webhook 触发工作流',
  'workflow.approve': '审批通过',
  'workflow.reject': '审批驳回',
  'tool.approve': '确认执行写操作',
  'tool.reject': '拒绝执行写操作',
  'tool.call': '外部调用工具',
  'connector.create': '新建连接器',
  'connector.update': '修改连接器',
  'connector.delete': '删除连接器',
  'connector.enable': '启用连接器',
  'connector.disable': '停用连接器',
  'connector.reload': '重新加载连接器',
  'settings.model': '修改模型配置',
  'settings.model_reset': '恢复默认模型',
  'settings.var': '修改连接器变量',
  'settings.var_delete': '删除连接器变量',
  'ops.backup': '在线备份',
  'ops.prune': '清理过期数据',
  'eval.delete': '删除评测记录',
}

const FILTERS = [
  ['', '全部'],
  ['auth.', '登录'],
  ['member.', '成员'],
  ['kb.', '知识库'],
  ['prompt.', '提示词'],
  ['workflow.', '工作流'],
  ['tool.', '写操作确认'],
  ['user.', '用户'],
  ['workspace.', '空间'],
] as const

const resultName: Record<string, string> = { ok: '成功', failed: '失败', denied: '被拒绝' }

const RANGES = [
  ['1', '近 1 天'],
  ['7', '近 7 天'],
  ['30', '近 30 天'],
  ['90', '近 90 天'],
  ['', '全部时间'],
] as const

const PAGE = 100

// AuditLog 显示审计日志。path 为 /api/audit（当前空间）或 /api/admin/audit（平台级）。
export function AuditLog({ path }: { path: string }) {
  const [entries, setEntries] = useState<AuditEntry[] | null>(null)
  const [action, setAction] = useState('')
  const [result, setResult] = useState('')
  const [days, setDays] = useState('30')
  const [kw, setKw] = useState('')
  const [q, setQ] = useState('')
  const [limit, setLimit] = useState(PAGE)
  const [err, setErr] = useState('')
  const [exporting, setExporting] = useState(false)
  const [reload, setReload] = useState(0)
  const toast = useToast()

  // 输入关键词后停顿一下再查，避免每敲一个字查一次
  useEffect(() => {
    const t = setTimeout(() => setQ(kw.trim()), 350)
    return () => clearTimeout(t)
  }, [kw])

  const query = useMemo(() => {
    const p = new URLSearchParams()
    if (action) p.set('action', action)
    if (result) p.set('result', result)
    if (q) p.set('q', q)
    if (days) p.set('since', new Date(Date.now() - Number(days) * 86400_000).toISOString().replace(/\.\d+Z$/, 'Z'))
    return p
  }, [action, result, q, days])

  useEffect(() => setLimit(PAGE), [query])

  useEffect(() => {
    let live = true
    setErr('')
    const p = new URLSearchParams(query)
    p.set('limit', String(limit + 1)) // 多要一条，用来判断还有没有更多
    const sep = path.includes('?') ? '&' : '?'
    api
      .get<AuditEntry[]>(`${path}${sep}${p}`)
      .then((r) => live && setEntries(r))
      .catch((e) => live && setErr(e.message))
    return () => {
      live = false
    }
  }, [path, query, limit, reload])

  const exportCSV = async () => {
    setExporting(true)
    try {
      const p = new URLSearchParams(query)
      p.set('limit', '5000')
      p.set('format', 'csv')
      const sep = path.includes('?') ? '&' : '?'
      await download(`${path}${sep}${p}`, 'audit.csv')
      toast('已导出（最多 5000 条）', 'ok')
    } catch (e) {
      toast(`导出失败：${(e as Error).message}`, 'error')
    } finally {
      setExporting(false)
    }
  }

  const shown = entries?.slice(0, limit) ?? null
  const more = (entries?.length ?? 0) > limit
  const filtered = !!(action || result || q)

  return (
    <section className="card">
      <div className="row between wrap">
        <h3>操作记录</h3>
        <div className="tabs">
          {FILTERS.map(([v, n]) => (
            <button key={v} className={action === v ? 'active' : ''} onClick={() => setAction(v)}>
              {n}
            </button>
          ))}
        </div>
      </div>
      <div className="row wrap audit-filters">
        <label className="search">
          <Icon name="search" size={15} />
          <input value={kw} onChange={(e) => setKw(e.target.value)} placeholder="搜操作人、对象、说明或 IP" aria-label="搜索操作记录" />
        </label>
        <select value={days} onChange={(e) => setDays(e.target.value)} aria-label="时间范围">
          {RANGES.map(([v, n]) => (
            <option key={v} value={v}>{n}</option>
          ))}
        </select>
        <select value={result} onChange={(e) => setResult(e.target.value)} aria-label="结果">
          <option value="">全部结果</option>
          <option value="ok">成功</option>
          <option value="failed">失败</option>
          <option value="denied">被拒绝</option>
        </select>
        <span className="grow" />
        <button onClick={exportCSV} disabled={exporting || !entries?.length}>
          <Icon name="download" size={15} /> {exporting ? '导出中…' : '导出 CSV'}
        </button>
      </div>
      {err ? (
        <ErrorState error={err} retry={() => setReload((n) => n + 1)} />
      ) : shown === null ? (
        <Loading />
      ) : shown.length === 0 ? (
        <Empty icon="audit" title={filtered ? '没有符合条件的记录' : '这段时间没有操作记录'} desc={filtered ? '换个关键词或放宽筛选条件试试。' : '登录、知识库修改、提示词发布、审批等操作都会记在这里。'} />
      ) : (
        <>
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>时间</th><th>操作人</th><th>操作</th><th>对象</th><th>说明</th><th>结果</th><th>IP</th></tr>
              </thead>
              <tbody>
                {shown.map((e) => (
                  <tr key={e.id}>
                    <td><small>{fmtTime(e.time)}</small></td>
                    <td><small>{e.actor}</small></td>
                    <td>{actionName[e.action] ?? e.action}</td>
                    <td className="clip"><div title={e.target}>{e.target}</div></td>
                    <td className="clip"><div title={e.detail}><small>{e.detail}</small></div></td>
                    <td><span className={`chip ${e.result === 'ok' ? 'ok' : 'bad'}`}>{resultName[e.result] ?? e.result}</span></td>
                    <td><small className="muted">{e.ip}</small></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="row between list-foot">
            <small className="muted">显示 {shown.length} 条{more ? '，还有更多' : ''}</small>
            {more && <button onClick={() => setLimit((l) => l + PAGE)}>加载更多</button>}
          </div>
        </>
      )}
    </section>
  )
}

export default function AuditPage() {
  return (
    <div className="page">
      <header className="page-head">
        <div className="page-title">
          <span className="page-icon"><Icon name="audit" size={18} /></span>
          <div>
            <h2>审计日志</h2>
            <p className="muted">本空间里谁在什么时候做了什么：知识库修改、提示词发布、工作流运行和审批、写操作确认、成员变更。</p>
          </div>
        </div>
      </header>
      <AuditLog path="/api/audit" />
    </div>
  )
}
