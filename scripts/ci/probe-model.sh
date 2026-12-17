#!/usr/bin/env bash
# 确认模型接口地址和密钥可用，并把能用的地址写进 $GITHUB_ENV（LLM_BASE_URL、LLM_MODEL）。
# 兼容填写时带不带 /v1：先试原地址，不是正常的 JSON 回复（404、405，或者返回了网页）再试加 /v1。
# 输入环境变量：KEY、BASE、MODEL。不打印密钥、地址和响应原文，只报告状态码、内容类型和响应的大致形态。
set -eo pipefail
ok=""
: "${GITHUB_ENV:=/dev/null}"
: "${GITHUB_STEP_SUMMARY:=/dev/null}"
BASE="${BASE:-}"
MODEL="${MODEL:-}"
BASE="${BASE:-https://api.openai.com/v1}"
BASE="${BASE%/}"
BASE="${BASE%/chat/completions}"
MODEL="${MODEL:-gpt-4o-mini}"
probe() {
  curl -sS -o /tmp/probe.json -D /tmp/probe.h -w '%{http_code}' --max-time 60 \
    -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
    -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"请只回复 OK\"}],\"max_tokens\":16,\"stream\":false}" \
    "$1/chat/completions" 2>/dev/null || echo 000
}
# 响应是不是 OpenAI 格式的 JSON（有 choices）
is_chat() { python3 -c "import json,sys;d=json.load(open('/tmp/probe.json'));sys.exit(0 if d.get('choices') else 1)" 2>/dev/null; }
shape() {
  ctype=$(grep -i '^content-type:' /tmp/probe.h | tail -1 | cut -d' ' -f2- | tr -d '\r')
  head=$(head -c 20 /tmp/probe.json | tr -d '\r\n' | cut -c1-6)
  case "$head" in
    "<"*) kind="网页（HTML）" ;;
    data:*) kind="流式输出（SSE）" ;;
    "{"*) kind="JSON" ;;
    "") kind="空响应" ;;
    *) kind="其他文本" ;;
  esac
  echo "HTTP $code，内容类型 ${ctype:-未知}，响应形态：$kind"
}
tried=""
for cand in "$BASE" "$BASE/v1"; do
  case "$tried" in *"|$cand|"*) continue ;; esac
  tried="$tried|$cand|"
  code=$(probe "$cand")
  if [ "$cand" = "$BASE" ]; then label="原地址"; else label="原地址 + /v1"; fi
  echo "$label：$(shape)"
  if [ "$code" = "200" ] && is_chat; then
    BASE="$cand"; ok=1; break
  fi
done
if [ -z "$ok" ]; then
  {
    echo "### 模型接口不可用"
    echo "原地址和加 /v1 都没有返回 OpenAI 格式的回复（$(shape)）。"
    echo "返回网页一般是 OPENAI_BASE_URL 填成了网站首页，应填 API 地址（通常以 /v1 结尾）；401/403 是密钥不对；404 是模型名或地址不对。"
  } | tee -a "$GITHUB_STEP_SUMMARY"
  # JSON 错误只输出 message 字段，避免把整个响应打出来
  python3 -c "import json;d=json.load(open('/tmp/probe.json'));e=d.get('error',d);print('接口错误：',str(e.get('message',e) if isinstance(e,dict) else e)[:300])" 2>/dev/null || true
  exit 1
fi
if [ "$BASE" != "${BASE%/v1}" ] && [ "$label" = "原地址 + /v1" ]; then
  echo "说明：OPENAI_BASE_URL 少了 /v1，已自动补上" | tee -a "$GITHUB_STEP_SUMMARY"
fi
python3 -c "import json;d=json.load(open('/tmp/probe.json'));print('模型回复：',(d['choices'][0]['message'].get('content') or '')[:80])"
echo "LLM_BASE_URL=$BASE" >> "$GITHUB_ENV"
echo "LLM_MODEL=$MODEL" >> "$GITHUB_ENV"
