import { useEffect, useState } from 'react'
import { api, fmtTime, type AuditEntry } from '../api'
import { Icon, Loading } from '../ui'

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
  'prompt.add_version': '新增提示词版本',
  'prompt.publish': '发布提示词版本',
  'workflow.run': '运行工作流',
  'workflow.webhook': 'Webhook 触发工作流',
  'workflow.approve': '审批通过',
  'workflow.reject': '审批驳回',
  'tool.approve': '确认执行写操作',
  'tool.reject': '拒绝执行写操作',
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

const resultName = { ok: '成功', failed: '失败', denied: '被拒绝' }

// AuditLog 显示审计日志。path 为 /api/audit（当前空间）或 /api/admin/audit（平台级）。
export function AuditLog({ path }: { path: string }) {
  const [entries, setEntries] = useState<AuditEntry[] | null>(null)
  const [action, setAction] = useState('')
  const [err, setErr] = useState('')

  useEffect(() => {
    setEntries(null)
    const sep = path.includes('?') ? '&' : '?'
    api
      .get<AuditEntry[]>(`${path}${sep}limit=300&action=${encodeURIComponent(action)}`)
      .then(setEntries)
      .catch((e) => setErr(e.message))
  }, [path, action])

  return (
    <section className="card">
      <div className="row between">
        <h3>操作记录</h3>
        <div className="tabs">
          {FILTERS.map(([v, n]) => (
            <button key={v} className={action === v ? 'active' : ''} onClick={() => setAction(v)}>
              {n}
            </button>
          ))}
        </div>
      </div>
      {err && <div className="error">{err}</div>}
      {entries === null ? (
        <Loading />
      ) : entries.length === 0 ? (
        <p className="muted">没有记录。</p>
      ) : (
        <table>
          <thead>
            <tr><th>时间</th><th>操作人</th><th>操作</th><th>对象</th><th>说明</th><th>结果</th><th>IP</th></tr>
          </thead>
          <tbody>
            {entries.map((e) => (
              <tr key={e.id}>
                <td><small>{fmtTime(e.time)}</small></td>
                <td><small>{e.actor}</small></td>
                <td>{actionName[e.action] ?? e.action}</td>
                <td className="clip"><div>{e.target}</div></td>
                <td className="clip"><div><small>{e.detail}</small></div></td>
                <td><span className={`chip ${e.result === 'ok' ? 'ok' : 'bad'}`}>{resultName[e.result] ?? e.result}</span></td>
                <td><small className="muted">{e.ip}</small></td>
              </tr>
            ))}
          </tbody>
        </table>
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
