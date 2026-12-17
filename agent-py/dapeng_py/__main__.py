"""命令行：
  python -m dapeng_py serve                 启动 HTTP 服务
  python -m dapeng_py eval [-k 3] [--set retrieval] [--local-only] [--out report.md]
  python -m dapeng_py ask "问题" [--engine backend|local]
  python -m dapeng_py chat "问题" [--agent helpdesk]

eval/ask(backend)/chat 需要 DAPENG_URL 和 DAPENG_TOKEN（Go 后端的 API Key 或 AUTH_TOKEN）。
"""

from __future__ import annotations

import argparse
import json
import sys

from . import evaluate, lc_agent, li_rag, models
from .backend import Backend, Credentials
from .config import load


def _backend(s) -> Backend:
    if not s.backend_token:
        sys.exit("需要设置 DAPENG_TOKEN（Go 后端的 API Key 或 AUTH_TOKEN）")
    return Backend(s.backend_url, Credentials(authorization=f"Bearer {s.backend_token}"), timeout=s.timeout)


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="dapeng_py")
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("serve")
    e = sub.add_parser("eval")
    e.add_argument("-k", type=int, default=3)
    e.add_argument("--set", default="retrieval")
    e.add_argument("--local-only", action="store_true", help="只评测 LlamaIndex 本地索引，不连 Go 后端")
    e.add_argument("--out", default="")
    e.add_argument("--json", default="")
    a = sub.add_parser("ask")
    a.add_argument("question")
    a.add_argument("--engine", default="backend", choices=["backend", "local"])
    c = sub.add_parser("chat")
    c.add_argument("question")
    c.add_argument("--agent", default="")
    args = p.parse_args(argv)
    s = load()

    if args.cmd == "serve":
        from .app import main as serve

        serve()
        return 0

    local = li_rag.LocalIndex(s.knowledge_dir, s.index_dir, models.embedding(s))
    if args.cmd == "eval":
        cases = evaluate.load_cases(s.evals_dir, args.set)
        configs = [c for c in evaluate.DEFAULT_CONFIGS if not (args.local_only and c.engine == "backend")]
        b = None if args.local_only else _backend(s)
        report = evaluate.compare(b, local, cases, configs, k=args.k)
        md = f"## LlamaIndex / Go 检索对比（{args.set}，向量模型：{models.describe(s)['embedding']}）\n\n" + evaluate.markdown(report)
        print(md)
        if args.out:
            open(args.out, "w", encoding="utf-8").write(md + "\n")
        if args.json:
            json.dump(report, open(args.json, "w", encoding="utf-8"), ensure_ascii=False, indent=2)
        return 0
    if args.cmd == "ask":
        if args.engine == "local":
            r = local.retriever(li_rag.LocalConfig(), top_k=4)
        else:
            r = li_rag.BackendRetriever(_backend(s), top_k=4)
        out = li_rag.query(r, models.llama_llm(s), args.question)
        print(json.dumps(out, ensure_ascii=False, indent=2))
        return 0
    if args.cmd == "chat":
        run = lc_agent.chat(_backend(s), models.chat_model(s), args.question, agent_id=args.agent)
        print(json.dumps(run.to_dict(), ensure_ascii=False, indent=2))
        return 0
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
