package app

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/backup"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Version 是程序版本，发布构建时用 -ldflags "-X github.com/wangzhipen/Dapeng-Agent/internal/app.Version=v1.2.3" 写入。
var Version = "dev"

// OpsConfig 是运维相关配置。
type OpsConfig struct {
	// BackupDir 不为空时按 BackupInterval 定时把数据库备份到这个目录，只保留最新的 BackupKeep 个。
	BackupDir      string        `json:"backupDir"`
	BackupInterval time.Duration `json:"backupInterval"`
	BackupKeep     int           `json:"backupKeep"`
	// RetentionDays 大于 0 时，自动删除超过这么多天的对话运行记录和工作流运行记录。
	RetentionDays int `json:"retentionDays"`
	// AuditRetentionDays 大于 0 时，自动删除超过这么多天的审计日志。审计通常要求保留更久，单独设置。
	AuditRetentionDays int `json:"auditRetentionDays"`
	// 限流：每个账号（或 API Key）每分钟最多的请求数，0 表示不限。
	RateChat  int `json:"rateLimitChat"`  // 对话、框架智能体、工作流、评测等会调用大模型的接口
	RateAPI   int `json:"rateLimitApi"`   // 其他接口
	RateLogin int `json:"rateLimitLogin"` // 每个 IP 每分钟最多的登录尝试
	// MetricsToken 是 /metrics（Prometheus）的访问令牌；留空时用 AUTH_TOKEN，两个都没设置时不开放 /metrics。
	MetricsToken string `json:"-"`
	// Offsite 配置完整时，每次备份完成后再传一份到对象存储（异地备份）。
	Offsite     *backup.S3 `json:"-"`
	OffsiteKeep int        `json:"offsiteKeep"`
	OffsiteAt   string     `json:"offsiteAt,omitempty"` // 给页面看的位置，例如 s3://bucket/dapeng-agent/
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(env(key, "")); err == nil {
		return v
	}
	return def
}

func opsFromEnv() OpsConfig {
	o := OpsConfig{
		BackupDir:          env("BACKUP_DIR", ""),
		BackupKeep:         envInt("BACKUP_KEEP", 7),
		RetentionDays:      envInt("RETENTION_DAYS", 0),
		AuditRetentionDays: envInt("AUDIT_RETENTION_DAYS", 0),
		RateChat:           envInt("RATE_LIMIT_CHAT", 30),
		RateAPI:            envInt("RATE_LIMIT_API", 600),
		RateLogin:          envInt("RATE_LIMIT_LOGIN", 20),
		MetricsToken:       env("METRICS_TOKEN", ""),
	}
	o.Offsite = &backup.S3{
		Endpoint:    env("BACKUP_S3_ENDPOINT", ""),
		Region:      env("BACKUP_S3_REGION", ""),
		Bucket:      env("BACKUP_S3_BUCKET", ""),
		Prefix:      env("BACKUP_S3_PREFIX", "dapeng-agent/"),
		AccessKey:   env("BACKUP_S3_ACCESS_KEY", ""),
		SecretKey:   env("BACKUP_S3_SECRET_KEY", ""),
		VirtualHost: env("BACKUP_S3_VIRTUAL_HOST", "") == "true",
	}
	if o.Offsite.Enabled() {
		o.OffsiteAt = o.Offsite.Where()
	} else {
		o.Offsite = nil
	}
	o.OffsiteKeep = envInt("BACKUP_S3_KEEP", 30)
	o.BackupInterval = 24 * time.Hour
	if d, err := time.ParseDuration(env("BACKUP_INTERVAL", "")); err == nil && d >= time.Minute {
		o.BackupInterval = d
	}
	return o
}

// DB 返回 PostgreSQL 连接；本地文件模式下返回 nil。
func (a *App) DB() *sql.DB {
	if pg, ok := a.Store.(*store.PGStore); ok {
		return pg.DB()
	}
	return nil
}

// ErrNoDatabase 表示当前是本地文件模式，没有 PostgreSQL。
var ErrNoDatabase = errors.New("当前没有配置 DATABASE_URL（本地文件模式），备份请直接复制数据目录 DATA_DIR")

// Ready 检查服务是否可以接请求：数据库连得上。
func (a *App) Ready(ctx context.Context) error {
	if db := a.DB(); db != nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return db.PingContext(ctx)
	}
	return nil
}

// BackupState 是最近一次备份的情况。
type BackupState struct {
	At    time.Time    `json:"at"`
	OK    bool         `json:"ok"`
	Error string       `json:"error,omitempty"`
	Stats backup.Stats `json:"stats"`
	// Offsite 是这次异地上传的结果；没有配置对象存储时为空。
	Offsite *OffsiteState `json:"offsite,omitempty"`
}

// OffsiteState 是一次异地上传的结果。本地备份成功、上传失败时，本地备份照样可用。
type OffsiteState struct {
	OK     bool   `json:"ok"`
	Key    string `json:"key,omitempty"`
	Error  string `json:"error,omitempty"`
	Pruned int    `json:"pruned,omitempty"`
}

// opsState 记录后台维护任务的情况，展示在运维页面上。
type opsState struct {
	mu         sync.Mutex
	backingUp  bool
	lastBackup *BackupState
	lastPrune  *PruneResult
}

var errBackupRunning = errors.New("已经有一个备份正在进行")

// Backup 立即备份到 BACKUP_DIR。
func (a *App) Backup(ctx context.Context) (backup.Stats, error) {
	db := a.DB()
	if db == nil {
		return backup.Stats{}, ErrNoDatabase
	}
	if a.Cfg.Ops.BackupDir == "" {
		return backup.Stats{}, errors.New("没有设置 BACKUP_DIR，不知道备份写到哪里")
	}
	a.ops.mu.Lock()
	if a.ops.backingUp {
		a.ops.mu.Unlock()
		return backup.Stats{}, errBackupRunning
	}
	a.ops.backingUp = true
	a.ops.mu.Unlock()
	st, err := backup.ToDir(ctx, db, a.Cfg.Ops.BackupDir, a.Cfg.Ops.BackupKeep, Version)
	state := &BackupState{At: time.Now().UTC(), OK: err == nil, Stats: st}
	if err != nil {
		state.Error = err.Error()
		slog.Error("备份失败", "err", err)
	} else {
		slog.Info("备份完成", "file", st.File, "bytes", st.Bytes, "records", st.Counts["app_records"], "took", st.Took)
		if s3 := a.Cfg.Ops.Offsite; s3 != nil {
			state.Offsite = a.uploadOffsite(ctx, s3, st.File)
		}
	}
	a.ops.mu.Lock()
	a.ops.backingUp, a.ops.lastBackup = false, state
	a.ops.mu.Unlock()
	return st, err
}

// uploadOffsite 把刚写好的备份传到对象存储，并只保留最新的 OffsiteKeep 个。
func (a *App) uploadOffsite(ctx context.Context, s3 *backup.S3, file string) *OffsiteState {
	key, err := s3.Upload(ctx, file)
	if err != nil {
		slog.Error("异地备份上传失败", "err", err)
		return &OffsiteState{Error: err.Error()}
	}
	res := &OffsiteState{OK: true, Key: key}
	if n, err := s3.Prune(ctx, a.Cfg.Ops.OffsiteKeep); err != nil {
		slog.Warn("清理旧的异地备份失败", "err", err)
	} else {
		res.Pruned = n
	}
	slog.Info("异地备份完成", "key", key, "pruned", res.Pruned)
	return res
}

// PruneResult 是一次数据清理的结果。
type PruneResult struct {
	At      time.Time        `json:"at"`
	Deleted map[string]int64 `json:"deleted"`
	Error   string           `json:"error,omitempty"`
}

// retentionKinds 是受 RETENTION_DAYS 控制的记录类型。
var retentionKinds = []string{"trace", "workflow_run"}

// Prune 按数据保留策略删除过期的记录，没有设置保留天数时什么都不做。
func (a *App) Prune(ctx context.Context) PruneResult {
	res := PruneResult{At: time.Now().UTC(), Deleted: map[string]int64{}}
	p, ok := a.Store.(store.Pruner)
	if !ok {
		return res
	}
	var errs []error
	if d := a.Cfg.Ops.RetentionDays; d > 0 {
		before := time.Now().Add(-time.Duration(d) * 24 * time.Hour)
		for _, k := range retentionKinds {
			n, err := p.DeleteBefore(ctx, k, before)
			errs = append(errs, err)
			res.Deleted[k] = n
		}
		a.mu.Lock()
		for _, rt := range a.runtimes {
			rt.Traces.Prune(before)
			rt.Workflows.Prune(before)
		}
		a.mu.Unlock()
	}
	if d := a.Cfg.Ops.AuditRetentionDays; d > 0 {
		n, err := p.DeleteBefore(ctx, "audit", time.Now().Add(-time.Duration(d)*24*time.Hour))
		errs = append(errs, err)
		res.Deleted["audit"] = n
	}
	if err := errors.Join(errs...); err != nil {
		res.Error = err.Error()
		slog.Error("按保留策略清理数据失败", "err", err)
	} else if len(res.Deleted) > 0 {
		slog.Info("已按保留策略清理数据", "deleted", res.Deleted)
	}
	a.ops.mu.Lock()
	a.ops.lastPrune = &res
	a.ops.mu.Unlock()
	return res
}

// StartMaintenance 启动后台维护：定时备份和按保留策略清理数据。ctx 结束时停止。
func (a *App) StartMaintenance(ctx context.Context) {
	o := a.Cfg.Ops
	if o.RetentionDays > 0 || o.AuditRetentionDays > 0 {
		go func() {
			a.Prune(ctx)
			t := time.NewTicker(6 * time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					a.Prune(ctx)
				}
			}
		}()
	}
	if o.BackupDir != "" {
		if a.DB() == nil {
			slog.Warn("设置了 BACKUP_DIR，但当前是本地文件模式，不做定时备份；请直接备份 DATA_DIR")
			return
		}
		go func() {
			t := time.NewTicker(o.BackupInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					_, _ = a.Backup(ctx)
				}
			}
		}()
		slog.Info("已开启定时备份", "dir", o.BackupDir, "interval", o.BackupInterval, "keep", o.BackupKeep)
	}
}

// OpsStatus 是运维页面展示的状态。
type OpsStatus struct {
	Version    string          `json:"version"`
	Storage    string          `json:"storage"`
	Migrations []store.Applied `json:"migrations"`
	Config     OpsConfig       `json:"config"`
	Backups    []backup.File   `json:"backups"`
	Offsite    []backup.File   `json:"offsite,omitempty"`
	OffsiteErr string          `json:"offsiteError,omitempty"`
	LastBackup *BackupState    `json:"lastBackup,omitempty"`
	BackingUp  bool            `json:"backingUp"`
	LastPrune  *PruneResult    `json:"lastPrune,omitempty"`
	Metrics    bool            `json:"metricsEnabled"`
}

// Ops 返回运维状态。
func (a *App) Ops(ctx context.Context) OpsStatus {
	st := OpsStatus{Version: Version, Storage: a.Store.Name(), Config: a.Cfg.Ops, Metrics: a.MetricsToken() != ""}
	if db := a.DB(); db != nil {
		st.Migrations, _ = store.MigrationStatus(ctx, db)
	}
	if a.Cfg.Ops.BackupDir != "" {
		st.Backups, _ = backup.List(a.Cfg.Ops.BackupDir)
	}
	if s3 := a.Cfg.Ops.Offsite; s3 != nil {
		lctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		files, err := s3.List(lctx)
		cancel()
		if err != nil {
			st.OffsiteErr = err.Error()
		} else {
			st.Offsite = files
		}
	}
	a.ops.mu.Lock()
	st.LastBackup, st.LastPrune, st.BackingUp = a.ops.lastBackup, a.ops.lastPrune, a.ops.backingUp
	a.ops.mu.Unlock()
	return st
}

// MetricsToken 返回 /metrics 的访问令牌（METRICS_TOKEN，没设置时用 AUTH_TOKEN）。
func (a *App) MetricsToken() string {
	if a.Cfg.Ops.MetricsToken != "" {
		return a.Cfg.Ops.MetricsToken
	}
	return a.Cfg.AuthToken
}
