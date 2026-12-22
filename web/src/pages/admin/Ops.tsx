import { useEffect, useState } from 'react'
import { api, ApiError, fmtBytes, fmtTime, type OpsStatus } from '../../api'
import { Loading, ErrorState } from '../../ui'

const KIND_NAME: Record<string, string> = { trace: '对话运行记录', workflow_run: '工作流运行记录', audit: '审计日志' }

function hours(ns: number) {
  const h = ns / 3.6e12
  return h >= 24 && h % 24 === 0 ? `${h / 24} 天` : `${+h.toFixed(2)} 小时`
}

function limitText(n: number, unit: string) {
  return n > 0 ? `每${unit}每分钟 ${n} 次` : '不限'
}

// OpsPanel 展示版本、数据库迁移、备份、数据保留和限流配置，平台管理员可以立即备份或清理。
export function OpsPanel() {
  const [st, setSt] = useState<OpsStatus | null>(null)
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const [busy, setBusy] = useState('')

  const load = () =>
    api.get<OpsStatus>('/api/admin/ops').then(setSt, (e: ApiError) => setErr(e.message))
  useEffect(() => {
    load()
  }, [])

  const act = async (what: 'backup' | 'prune') => {
    setErr('')
    setMsg('')
    setBusy(what)
    try {
      if (what === 'backup') {
        const r = await api.post<{ file: string; bytes: number }>('/api/admin/ops/backup')
        setMsg(`备份完成：${r.file.split('/').pop()}（${fmtBytes(r.bytes)}）`)
      } else {
        const r = await api.post<{ deleted: Record<string, number> }>('/api/admin/ops/prune')
        const parts = Object.entries(r.deleted).map(([k, n]) => `${KIND_NAME[k] ?? k} ${n} 条`)
        setMsg(`清理完成：${parts.join('，') || '没有过期数据'}`)
      }
    } catch (e) {
      setErr((e as ApiError).message)
    } finally {
      setBusy('')
      load()
    }
  }

  if (!st) return err ? <ErrorState error={err} /> : <Loading />
  const c = st.config
  const pg = st.storage === 'postgres'
  return (
    <>
      {err && <div className="error">{err}</div>}
      {msg && <div className="notice">{msg}</div>}
      <section className="card">
        <h3>运行状态</h3>
        <div className="kv">
          <div><span className="muted">版本</span> {st.version}</div>
          <div><span className="muted">数据存储</span> {pg ? 'PostgreSQL' : '本地文件（演示和试用，生产请配置 DATABASE_URL）'}</div>
          <div><span className="muted">Prometheus 指标</span> {st.metricsEnabled ? '已开放 /metrics（需要 METRICS_TOKEN）' : '未开放（设置 METRICS_TOKEN 后可用）'}</div>
          <div><span className="muted">健康检查</span> /healthz（存活）· /readyz（数据库可用）</div>
        </div>
      </section>

      <section className="card">
        <div className="row between">
          <h3>备份</h3>
          <button className="primary" disabled={!pg || !c.backupDir || !!busy || st.backingUp} onClick={() => act('backup')}>
            {busy === 'backup' || st.backingUp ? '正在备份…' : '立即备份'}
          </button>
        </div>
        {!pg ? (
          <p className="muted">本地文件模式没有数据库可备份，请直接备份数据目录（DATA_DIR）。</p>
        ) : !c.backupDir ? (
          <p className="muted">没有设置 BACKUP_DIR，不做定时备份。也可以在服务器上执行 <code>dapeng-agent backup -out 文件</code> 手动备份。</p>
        ) : (
          <p className="muted">
            每 {hours(c.backupInterval)} 自动备份到 <code>{c.backupDir}</code>，保留最新 {c.backupKeep} 个。备份包含账号、工作空间、知识库和全部记录，
            恢复时需要同一个 SECRET_KEY。
          </p>
        )}
        {pg && c.backupDir && (
          c.offsiteAt ? (
            <p className="muted">
              异地备份：每次备份后再传一份到 <code>{c.offsiteAt}</code>，保留最新 {c.offsiteKeep} 个。
            </p>
          ) : (
            <p className="notice warn">
              还没有配置异地备份，备份和数据在同一台服务器上，服务器损坏时会一起丢失。
              在 .env 里填 BACKUP_S3_ENDPOINT、BACKUP_S3_BUCKET 和访问密钥后重启即可（支持 OBS、OSS、COS、MinIO、S3）。
            </p>
          )
        )}
        {st.lastBackup && (
          <p className={st.lastBackup.ok ? '' : 'error'}>
            最近一次：{fmtTime(st.lastBackup.at)} {st.lastBackup.ok ? '成功' : `失败：${st.lastBackup.error}`}
            {st.lastBackup.offsite && (
              <span className={st.lastBackup.offsite.ok ? 'muted' : 'error'}>
                {' · '}
                {st.lastBackup.offsite.ok ? '已传到对象存储' : `上传对象存储失败：${st.lastBackup.offsite.error}`}
              </span>
            )}
          </p>
        )}
        {st.offsiteError && <p className="error">读取对象存储里的备份失败：{st.offsiteError}</p>}
        {st.backups && st.backups.length > 0 && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>文件</th><th>大小</th><th>时间</th></tr>
              </thead>
              <tbody>
                {st.backups.map((b) => (
                  <tr key={b.name}>
                    <td><code>{b.name}</code></td>
                    <td className="nowrap">{fmtBytes(b.bytes)}</td>
                    <td className="nowrap"><small>{fmtTime(b.createdAt)}</small></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {st.offsite && st.offsite.length > 0 && (
          <>
            <h4>对象存储里的备份（{st.offsite.length}）</h4>
            <div className="table-wrap">
              <table>
                <thead>
                  <tr><th>文件</th><th>大小</th><th>时间</th></tr>
                </thead>
                <tbody>
                  {st.offsite.map((b) => (
                    <tr key={b.name}>
                      <td><code>{b.name}</code></td>
                      <td className="nowrap">{fmtBytes(b.bytes)}</td>
                      <td className="nowrap"><small>{fmtTime(b.createdAt)}</small></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
      </section>

      <section className="card">
        <div className="row between">
          <h3>数据保留</h3>
          <button disabled={(c.retentionDays <= 0 && c.auditRetentionDays <= 0) || !!busy} onClick={() => act('prune')}>
            {busy === 'prune' ? '正在清理…' : '立即清理'}
          </button>
        </div>
        <ul>
          <li>对话和工作流运行记录：{c.retentionDays > 0 ? `保留 ${c.retentionDays} 天` : '一直保留（设置 RETENTION_DAYS 可自动清理）'}</li>
          <li>审计日志：{c.auditRetentionDays > 0 ? `保留 ${c.auditRetentionDays} 天` : '一直保留（设置 AUDIT_RETENTION_DAYS 可自动清理）'}</li>
          <li className="muted">知识库、提示词版本、评测实验和账号数据不会被自动清理。</li>
        </ul>
        {st.lastPrune && (
          <p className={st.lastPrune.error ? 'error' : 'muted'}>
            最近一次清理：{fmtTime(st.lastPrune.at)}，
            {Object.entries(st.lastPrune.deleted).map(([k, n]) => `${KIND_NAME[k] ?? k} ${n} 条`).join('，') || '没有过期数据'}
            {st.lastPrune.error && `；出错：${st.lastPrune.error}`}
          </p>
        )}
      </section>

      <section className="card">
        <h3>限流</h3>
        <ul>
          <li>调用大模型的接口（对话、框架智能体、工作流、评测、检索调试）：{limitText(c.rateLimitChat, '个账号')}（RATE_LIMIT_CHAT）</li>
          <li>其他接口：{limitText(c.rateLimitApi, '个账号')}（RATE_LIMIT_API）</li>
          <li>登录：{limitText(c.rateLimitLogin, '个 IP ')}（RATE_LIMIT_LOGIN），另外同一账号连续输错密码会被临时锁定</li>
          <li className="muted">系统令牌（AUTH_TOKEN）不受限流。超过限额时返回 429 和 Retry-After。</li>
        </ul>
      </section>

      {pg && (
        <section className="card">
          <h3>数据库迁移</h3>
          <p className="muted">启动时自动执行，多个实例同时启动时只有一个在执行。也可以在发布前单独执行 <code>dapeng-agent migrate</code>。</p>
          <div className="table-wrap">
            <table>
              <thead>
                <tr><th>组件</th><th>版本</th><th>说明</th><th>执行时间</th></tr>
              </thead>
              <tbody>
                {(st.migrations ?? []).map((m) => (
                  <tr key={`${m.component}-${m.version}`}>
                    <td className="nowrap">{m.component}</td>
                    <td className="nowrap">{m.version}</td>
                    <td>{m.name}</td>
                    <td className="nowrap"><small>{fmtTime(m.appliedAt)}</small></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </>
  )
}
