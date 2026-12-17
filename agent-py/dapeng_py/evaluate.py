"""检索评测：用 Go 后端同一份评测集（evals/retrieval.yaml），对比 Go 检索器和 LlamaIndex 本地索引。

指标和 Go 后端的 retrieval 命令一致：
- Recall@K：前 K 条里命中期望文档的用例比例；
- Hit@1：第 1 条就命中的比例；
- MRR：第一个命中位置的倒数的平均；
- 证据召回：期望原文出现在前 K 条片段里的比例（只统计填了 evidence 的用例）。
"""

from __future__ import annotations

import time
from dataclasses import dataclass
from pathlib import Path

import yaml
from llama_index.core.retrievers import BaseRetriever

from .backend import Backend
from .li_rag import BackendRetriever, LocalConfig, LocalIndex, retrieve

BACKEND_MODES = ("hybrid", "vector", "keyword")
RERANKS = ("none", "local", "llm", "api")


@dataclass(frozen=True)
class RetrieverConfig:
    """engine=backend 时用 mode/rerank；engine=local 时用 splitter/chunk_size/chunk_overlap。"""

    engine: str = "backend"
    mode: str = "hybrid"
    rerank: str = "none"
    splitter: str = "sentence"
    chunk_size: int = 360
    chunk_overlap: int = 60

    @classmethod
    def parse(cls, d: dict) -> "RetrieverConfig":
        c = cls(**{k: v for k, v in d.items() if k in cls.__dataclass_fields__})
        if c.engine == "backend":
            if c.mode not in BACKEND_MODES:
                raise ValueError(f"不支持的检索方式 {c.mode}，可选：{'、'.join(BACKEND_MODES)}")
            if c.rerank not in RERANKS:
                raise ValueError(f"不支持的重排方式 {c.rerank}，可选：{'、'.join(RERANKS)}")
        elif c.engine == "local":
            c.local.validate()
        else:
            raise ValueError("engine 只能是 backend 或 local")
        return c

    @property
    def local(self) -> LocalConfig:
        return LocalConfig(self.splitter, self.chunk_size, self.chunk_overlap)

    @property
    def label(self) -> str:
        if self.engine == "backend":
            return f"Go 后端 {self.mode}" + ("" if self.rerank == "none" else f" + {self.rerank} 重排")
        return f"LlamaIndex 本地 {self.local.label}"


DEFAULT_CONFIGS = [
    RetrieverConfig("backend", "hybrid"),
    RetrieverConfig("backend", "vector"),
    RetrieverConfig("local", splitter="sentence"),
    RetrieverConfig("local", splitter="markdown"),
]


def load_cases(evals_dir: Path, name: str = "retrieval") -> list[dict]:
    if not name.replace("-", "").replace("_", "").isalnum():
        raise ValueError("评测集名称只能包含字母、数字、- 和 _")
    path = evals_dir / f"{name}.yaml"
    if not path.exists():
        raise ValueError(f"评测集 {name} 不存在")
    data = yaml.safe_load(path.read_text(encoding="utf-8")) or []
    cases = [c for c in data if (c.get("expect") or {}).get("sources")]
    if not cases:
        raise ValueError(f"评测集 {name} 里没有填写 expect.sources 的用例")
    return cases


def _squash(s: str) -> str:
    return "".join(s.split())


def score_case(case: dict, hits: list[dict]) -> dict:
    want = case["expect"].get("sources") or []
    evidence = case["expect"].get("evidence") or []
    got = [h.get("source", "") for h in hits]
    rank = next((i + 1 for i, s in enumerate(got) if s in want), 0)
    out = {"id": case.get("id"), "question": case.get("question"), "expected": want, "got": got, "rank": rank}
    if evidence:
        text = "".join(_squash(h.get("heading", "") + h.get("text", "")) for h in hits)
        out["evidence"] = round(sum(1 for e in evidence if _squash(e) in text) / len(evidence), 4)
    return out


def run_config(retriever: BaseRetriever, cfg: RetrieverConfig, cases: list[dict], k: int) -> dict:
    per_case = []
    took = 0.0
    for c in cases:
        start = time.monotonic()
        hits = retrieve(retriever, c["question"])[:k]
        took += time.monotonic() - start
        per_case.append(score_case(c, hits))
    n = len(cases)
    ranks = [p["rank"] for p in per_case]
    ev = [p["evidence"] for p in per_case if "evidence" in p]
    return {
        "label": cfg.label, "config": cfg.__dict__, "k": k, "cases": n,
        "recallAtK": round(sum(1 for r in ranks if r) / n, 4),
        "hitAt1": round(sum(1 for r in ranks if r == 1) / n, 4),
        "mrr": round(sum(1 / r for r in ranks if r) / n, 4),
        "evidenceRecall": round(sum(ev) / len(ev), 4) if ev else None,
        "evidenceCases": len(ev),
        "avgLatencyMs": round(took / n * 1000, 2),
        "perCase": per_case,
    }


def compare(backend: Backend | None, local: LocalIndex, cases: list[dict], configs: list[RetrieverConfig],
            k: int = 3) -> dict:
    if not 1 <= k <= 10:
        raise ValueError("k 需要在 1 到 10 之间")
    results = []
    for cfg in configs:
        if cfg.engine == "backend":
            if backend is None:
                raise ValueError("没有 Go 后端凭据，不能评测 backend 检索器")
            # min_score=-1：评测召回能力本身，不受拒答阈值影响（与 Go 后端评测一致）
            r: BaseRetriever = BackendRetriever(backend, top_k=k, mode=cfg.mode, rerank=cfg.rerank, min_score=-1)
        else:
            r = local.retriever(cfg.local, top_k=k)
        results.append(run_config(r, cfg, cases, k))
    best = max(results, key=lambda x: (x["mrr"], x["recallAtK"])) if results else None
    return {"k": k, "results": results, "best": best["label"] if best else ""}


def markdown(report: dict) -> str:
    lines = [f"| 检索器 | Recall@{report['k']} | Hit@1 | MRR | 证据召回 | 平均耗时 |", "|---|---|---|---|---|---|"]
    for r in report["results"]:
        ev = "-" if r["evidenceRecall"] is None else f"{r['evidenceRecall']:.0%}"
        lines.append(f"| {r['label']} | {r['recallAtK']:.0%} | {r['hitAt1']:.0%} | {r['mrr']:.3f} | {ev} | {r['avgLatencyMs']} ms |")
    return "\n".join(lines)
