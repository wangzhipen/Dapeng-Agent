package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
)

func (s *Server) opsStatus(w http.ResponseWriter, r *http.Request, c *call) {
	writeJSON(w, 200, s.App.Ops(r.Context()))
}

// opsBackup 立即备份到 BACKUP_DIR。备份可能要一会儿，不受请求取消影响。
func (s *Server) opsBackup(w http.ResponseWriter, r *http.Request, c *call) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Minute)
	defer cancel()
	st, err := s.App.Backup(ctx)
	detail := ""
	if err == nil {
		detail = fmt.Sprintf("%d 字节", st.Bytes)
	}
	c.audit(s, r, "ops.backup", st.File, detail, err)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, app.ErrNoDatabase) || s.App.Cfg.Ops.BackupDir == "" {
			code = http.StatusBadRequest
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, 200, st)
}

// opsPrune 立即按保留策略清理一次。
func (s *Server) opsPrune(w http.ResponseWriter, r *http.Request, c *call) {
	o := s.App.Cfg.Ops
	if o.RetentionDays <= 0 && o.AuditRetentionDays <= 0 {
		writeErr(w, http.StatusBadRequest, errors.New("没有设置 RETENTION_DAYS / AUDIT_RETENTION_DAYS，数据会一直保留"))
		return
	}
	res := s.App.Prune(r.Context())
	var err error
	if res.Error != "" {
		err = errors.New(res.Error)
	}
	c.audit(s, r, "ops.prune", "", fmt.Sprint(res.Deleted), err)
	writeJSON(w, 200, res)
}
