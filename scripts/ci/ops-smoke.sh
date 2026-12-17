#!/usr/bin/env bash
# 运维冒烟测试：老版本建库 → 新版本迁移升级 → 限流 / 监控 / 就绪检查 → 备份 → 恢复到空库 → 用恢复的库启动。
# 用法：OLD_BIN=旧版本二进制 NEW_BIN=新版本二进制 PG=postgres://user:pass@host:5432 scripts/ci/ops-smoke.sh
# OLD_BIN 留空时跳过升级测试，直接用新版本建库。
set -euo pipefail

: "${NEW_BIN:?需要 NEW_BIN}" "${PG:?需要 PG（不带库名的连接串）}"
WORK=$(mktemp -d)
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
export LLM_MODE=mock CONFIG_DIR="$ROOT" ADMIN_EMAIL=admin@ci.test ADMIN_PASSWORD=ci-admin-pass1
export SECRET_KEY=$("$NEW_BIN" gen-key)
export AUTH_TOKEN=ci-only-ops-token METRICS_TOKEN=ci-only-metrics-token
PIDS=()
cleanup() { for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

psql_() { psql "$PG/postgres?sslmode=disable" -v ON_ERROR_STOP=1 -qc "$1"; }
for db in ops_upgrade ops_restored; do psql_ "DROP DATABASE IF EXISTS $db WITH (FORCE)"; psql_ "CREATE DATABASE $db"; done
SRC="$PG/ops_upgrade?sslmode=disable"
DST="$PG/ops_restored?sslmode=disable"

start() { # start <二进制> <库> <端口> <日志> [额外环境变量...]
  local bin=$1 db=$2 port=$3 log=$4; shift 4
  env DATABASE_URL="$db" ADDR="127.0.0.1:$port" DATA_DIR="$WORK/data-$port" "$@" "$bin" serve >"$log" 2>&1 &
  PIDS+=($!)
  for _ in $(seq 60); do curl -sf "http://127.0.0.1:$port/healthz" >/dev/null && return 0; sleep 0.5; done
  cat "$log"; return 1
}
stop() { kill "${PIDS[-1]}"; wait "${PIDS[-1]}" 2>/dev/null || true; unset 'PIDS[-1]'; }
fail() { echo "失败：$*" >&2; exit 1; }

BIN=${OLD_BIN:-$NEW_BIN}
echo "== 1. 建库并写入数据（$([ -n "${OLD_BIN:-}" ] && echo 用旧版本 || echo 用新版本)）"
start "$BIN" "$SRC" 18081 "$WORK/old.log"
J="$WORK/jar"
curl -sf -c "$J" -H 'Content-Type: application/json' -d '{"email":"admin@ci.test","password":"ci-admin-pass1"}' http://127.0.0.1:18081/api/auth/login >/dev/null
C=(-b "$J" -H 'Content-Type: application/json' -H 'X-Dapeng-Client: ci')
curl -sf "${C[@]}" -d '{"title":"值班手册","source":"ops/oncall.md","text":"夜间告警先看监控大盘，十分钟内没恢复就电话通知值班负责人。"}' http://127.0.0.1:18081/api/kb/docs >/dev/null
curl -sf "${C[@]}" -d '{"question":"出差住酒店一晚最多能报多少？"}' http://127.0.0.1:18081/api/chat >/dev/null
stop

echo "== 2. 新版本执行迁移（老库升级时第 1 版只记录、不改结构）"
DATABASE_URL="$SRC" DATA_DIR="$WORK/data-migrate" "$NEW_BIN" migrate | tee "$WORK/migrate.txt"
grep -q '^app  *2 ' "$WORK/migrate.txt" || fail "缺少 app 第 2 版迁移"
grep -q '^rag_' "$WORK/migrate.txt" || fail "缺少知识库表迁移"

echo "== 3. 新版本启动：就绪检查、监控指标、限流、立即备份"
start "$NEW_BIN" "$SRC" 18082 "$WORK/new.log" BACKUP_DIR="$WORK/backups" RATE_LIMIT_CHAT=3 RETENTION_DAYS=90 AUDIT_RETENTION_DAYS=365
curl -sf http://127.0.0.1:18082/readyz | grep -q '"ready"' || fail "/readyz"
curl -sf -c "$J" -H 'Content-Type: application/json' -d '{"email":"admin@ci.test","password":"ci-admin-pass1"}' http://127.0.0.1:18082/api/auth/login >/dev/null
curl -sf "${C[@]}" -d '{"query":"夜间告警"}' http://127.0.0.1:18082/api/kb/search | grep -q '值班负责人' || fail "升级后检索不到升级前导入的文档"
codes=""
for _ in 1 2 3 4; do codes+=$(curl -s -o /dev/null -w '%{http_code} ' "${C[@]}" -d '{"question":"VPN 连不上怎么办"}' http://127.0.0.1:18082/api/chat); done
echo "连续 4 次对话：$codes"
[[ "$codes" == "200 200 200 429 " ]] || fail "限流不符合预期：$codes"
test "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18082/metrics)" = 401 || fail "/metrics 没有令牌应返回 401"
curl -sf -H "Authorization: Bearer $METRICS_TOKEN" http://127.0.0.1:18082/metrics >"$WORK/metrics.txt"
for m in 'dapeng_db_up 1' 'dapeng_rate_limited_total{bucket="llm"} 1' 'dapeng_runs_total{kind="chat",status="done"} 3' 'route="/api/chat",code="429"'; do
  grep -qF "$m" "$WORK/metrics.txt" || fail "/metrics 里没有 $m"
done
curl -sf -H "Authorization: Bearer $AUTH_TOKEN" -X POST http://127.0.0.1:18082/api/admin/ops/backup | tee "$WORK/backup.json"; echo
curl -sf -H "Authorization: Bearer $AUTH_TOKEN" http://127.0.0.1:18082/api/admin/ops | grep -q '"backups":\[{' || fail "运维状态里没有备份文件"
curl -sf -H "Authorization: Bearer $AUTH_TOKEN" -X POST http://127.0.0.1:18082/api/admin/ops/prune | grep -q '"deleted"' || fail "清理接口"
stop

echo "== 4. 命令行备份并恢复到空库"
DATABASE_URL="$SRC" "$NEW_BIN" backup -out "$WORK/manual.jsonl.gz"
if DATABASE_URL="$DST" "$NEW_BIN" restore -in "$WORK/manual.jsonl.gz" 2>/dev/null; then fail "没有 -yes 不应恢复"; fi
DATABASE_URL="$DST" "$NEW_BIN" restore -in "$WORK/manual.jsonl.gz" -yes
# 截断的备份文件必须被拒绝，并且不改动数据库
head -c 2000 "$WORK/manual.jsonl.gz" >"$WORK/broken.jsonl.gz"
if DATABASE_URL="$DST" "$NEW_BIN" restore -in "$WORK/broken.jsonl.gz" -yes 2>"$WORK/broken.txt"; then fail "截断的备份不应恢复成功"; fi
cat "$WORK/broken.txt"

echo "== 5. 用恢复后的库启动，数据都在"
start "$NEW_BIN" "$DST" 18083 "$WORK/restored.log"
curl -sf -c "$J" -H 'Content-Type: application/json' -d '{"email":"admin@ci.test","password":"ci-admin-pass1"}' http://127.0.0.1:18083/api/auth/login >/dev/null || fail "恢复后无法登录"
curl -sf "${C[@]}" -d '{"query":"夜间告警"}' http://127.0.0.1:18083/api/kb/search | grep -q '值班负责人' || fail "恢复后检索不到文档"
n=$(curl -sf "${C[@]}" 'http://127.0.0.1:18083/api/traces?limit=50' | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')
[ "$n" -ge 4 ] || fail "恢复后运行记录只有 $n 条"
stop
echo "运维冒烟测试全部通过"
