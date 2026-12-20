"""agent-py 的 HTTP 接口（FastAPI）。

每个 /v1 请求都必须带上 Go 后端认可的凭据（Bearer 令牌或控制台的登录 Cookie），
agent-py 用这份凭据回调 Go 后端，所以调用者在 agent-py 里的权限和在控制台里完全一样。
支持：
- 同步 / SSE 流式 LangGraph 智能体对话（含写操作 Human-in-the-Loop 人工确认与断点续跑）；
- 同步 / SSE 流式 LlamaIndex 问答（Go 后端混合检索 / 本地向量与混合索引）；
- 检索器横向对比与本地索引管理。
"""

from __future__ import annotations

import hmac
from importlib import metadata
from typing import Any

from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import JSONResponse, StreamingResponse
from pydantic import BaseModel, Field

from . import __version__, evaluate, lc_agent, li_rag, models
from .backend import CLIENT_HEADER, Backend, BackendError, Credentials
from .config import Settings, load

SSE_HEADERS = {"Cache-Control": "no-cache", "X-Accel-Buffering": "no"}


class ChatBody(BaseModel):
    question: str = Field(min_length=1, max_length=4000)
    agent: str = ""
    history: list[dict[str, Any]] = Field(default_factory=list, max_length=60)
    promptVersion: str = ""
    enableWrites: bool = False
    maxContextTokens: int = Field(default=24000, ge=1000, le=200000)


class ConfirmBody(BaseModel):
    runId: str = Field(min_length=1, max_length=100)
    approve: bool


class RetrieverBody(BaseModel):
    engine: str = "backend"
    mode: str = "hybrid"
    rerank: str = "none"
    splitter: str = "sentence"
    chunkSize: int = 360
    chunkOverlap: int = 60
    rewrite: str = ""
    contextWindow: int = Field(default=0, ge=0, le=2)
    topics: list[str] = Field(default_factory=list)

    def config(self) -> evaluate.RetrieverConfig:
        return evaluate.RetrieverConfig.parse({
            "engine": self.engine,
            "mode": self.mode,
            "rerank": self.rerank,
            "splitter": self.splitter,
            "chunk_size": self.chunkSize,
            "chunk_overlap": self.chunkOverlap,
        })


class QueryBody(RetrieverBody):
    question: str = Field(min_length=1, max_length=4000)
    topK: int = Field(default=4, ge=1, le=10)


class EvalBody(BaseModel):
    set: str = "retrieval"
    k: int = Field(default=3, ge=1, le=10)
    configs: list[RetrieverBody] = Field(default_factory=list, max_length=8)


def versions() -> dict[str, str]:
    out = {}
    for pkg in ("langchain", "langchain-core", "langgraph", "llama-index-core", "fastapi"):
        try:
            out[pkg] = metadata.version(pkg)
        except metadata.PackageNotFoundError:
            out[pkg] = ""
    return out


def create_app(settings: Settings | None = None, transport: Any = None) -> FastAPI:
    """transport 只在测试里用：把对 Go 后端的请求交给模拟的传输层。"""
    s = settings or load()
    app = FastAPI(
        title="Dapeng agent-py",
        version=__version__,
        description="LangChain/LangGraph 智能体与 LlamaIndex 检索问答服务，通过 HTTP 调用 Go 后端",
    )
    local = li_rag.LocalIndex(s.knowledge_dir, s.index_dir, models.embedding(s))
    pending_store = lc_agent.PendingStore(s.index_dir / "pending_runs.json")
    app.state.settings, app.state.local, app.state.pending = s, local, pending_store

    def backend(request: Request) -> Backend:
        if s.service_token:
            got = request.headers.get("X-Service-Token", "")
            if not hmac.compare_digest(got, s.service_token):
                raise HTTPException(401, "缺少或错误的 X-Service-Token")
        creds = Credentials(
            authorization=request.headers.get("Authorization", ""),
            cookie=request.headers.get("Cookie", ""),
            workspace=request.headers.get("X-Workspace", ""),
            client=request.headers.get(CLIENT_HEADER, ""),
            service_token=s.service_token,
        )
        if not creds.authorization and not creds.cookie:
            raise HTTPException(401, "需要 Go 后端的凭据：Authorization: Bearer <API Key> 或控制台登录 Cookie")
        return Backend(s.backend_url, creds, timeout=s.timeout, transport=transport)

    def authed(request: Request) -> Any:
        """校验凭据并返回 (Backend, 调用者信息)；只用本地索引的接口也要先确认调用者是谁。"""
        b = backend(request)
        try:
            info = b.info()
        except BackendError as e:
            b.close()
            raise HTTPException(e.status if e.status in (401, 403) else 502, e.message) from e
        try:
            yield b, info
        finally:
            b.close()

    def authed_stream(request: Request) -> tuple[Backend, dict]:
        """流式接口需要把 Backend 生命周期交给生成器内部关闭。"""
        b = backend(request)
        try:
            info = b.info()
        except BackendError as e:
            b.close()
            raise HTTPException(e.status if e.status in (401, 403) else 502, e.message) from e
        return b, info

    @app.exception_handler(BackendError)
    async def backend_error(_: Request, e: BackendError) -> JSONResponse:
        return JSONResponse({"error": e.message}, status_code=e.status if 400 <= e.status < 600 else 502)

    @app.exception_handler(ValueError)
    async def value_error(_: Request, e: ValueError) -> JSONResponse:
        return JSONResponse({"error": str(e)}, status_code=400)

    @app.exception_handler(HTTPException)
    async def http_error(_: Request, e: HTTPException) -> JSONResponse:
        return JSONResponse({"error": e.detail}, status_code=e.status_code)

    @app.get("/healthz")
    def healthz() -> dict:
        return {"status": "ok", "version": __version__, "frameworks": versions(), "models": models.describe(s)}

    @app.post("/v1/agent/chat")
    def agent_chat(body: ChatBody, ctx: Any = Depends(authed)) -> dict:
        b, info = ctx
        allow_writes = body.enableWrites and info.get("role") in ("member", "admin")
        run = lc_agent.chat(
            b,
            models.chat_model(s, b),
            body.question,
            agent_id=body.agent,
            history=body.history,
            prompt_version=body.promptVersion,
            tz=info.get("timezone") or "Asia/Shanghai",
            enable_writes=allow_writes,
            pending_store=pending_store,
            max_context_tokens=body.maxContextTokens,
        )
        return run.to_dict()

    @app.post("/v1/agent/stream")
    def agent_stream(body: ChatBody, request: Request) -> StreamingResponse:
        b, info = authed_stream(request)
        allow_writes = body.enableWrites and info.get("role") in ("member", "admin")

        def gen():
            try:
                yield from lc_agent.sse_lines(
                    lambda emit: lc_agent.chat(
                        b,
                        models.chat_model(s, b),
                        body.question,
                        agent_id=body.agent,
                        history=body.history,
                        prompt_version=body.promptVersion,
                        tz=info.get("timezone") or "Asia/Shanghai",
                        enable_writes=allow_writes,
                        pending_store=pending_store,
                        max_context_tokens=body.maxContextTokens,
                        emit=emit,
                    )
                )
            finally:
                b.close()

        return StreamingResponse(gen(), media_type="text/event-stream", headers=SSE_HEADERS)

    @app.post("/v1/agent/confirm")
    def agent_confirm(body: ConfirmBody, request: Request) -> StreamingResponse:
        b, info = authed_stream(request)
        if info.get("role") not in ("member", "admin"):
            b.close()
            raise HTTPException(403, "只读成员不能确认写操作，请联系空间管理员")

        def gen():
            try:
                yield from lc_agent.sse_lines(
                    lambda emit: lc_agent.confirm(
                        b,
                        models.chat_model(s, b),
                        pending_store,
                        body.runId,
                        body.approve,
                        emit=emit,
                    )
                )
            finally:
                b.close()

        return StreamingResponse(gen(), media_type="text/event-stream", headers=SSE_HEADERS)

    def retriever(b: Backend, body: RetrieverBody, cfg: evaluate.RetrieverConfig, top_k: int):
        if cfg.engine == "backend":
            return li_rag.BackendRetriever(
                b,
                top_k=top_k,
                mode=cfg.mode,
                rerank=cfg.rerank,
                topics=body.topics or None,
                rewrite=body.rewrite,
                context_window=body.contextWindow,
            )
        local_mode = body.mode if body.mode in ("vector", "hybrid", "keyword") else "vector"
        return local.retriever(cfg.local, top_k=top_k, mode=local_mode)

    @app.post("/v1/rag/retrieve")
    def rag_retrieve(body: QueryBody, ctx: Any = Depends(authed)) -> dict:
        b, _ = ctx
        cfg = body.config()
        return {"label": cfg.label, "hits": li_rag.retrieve(retriever(b, body, cfg, body.topK), body.question)}

    @app.post("/v1/rag/query")
    def rag_query(body: QueryBody, ctx: Any = Depends(authed)) -> dict:
        b, _ = ctx
        cfg = body.config()
        out = li_rag.query(retriever(b, body, cfg, body.topK), models.llama_llm(s, b), body.question)
        out["retriever"] = cfg.label
        return out

    @app.post("/v1/rag/query/stream")
    def rag_query_stream(body: QueryBody, request: Request) -> StreamingResponse:
        b, _ = authed_stream(request)
        try:
            cfg = body.config()
            ret = retriever(b, body, cfg, body.topK)
            llm_inst = models.llama_llm(s, b)
        except Exception:
            b.close()
            raise

        def gen():
            try:
                yield from li_rag.stream_query(ret, llm_inst, body.question, label=cfg.label)
            finally:
                b.close()

        return StreamingResponse(gen(), media_type="text/event-stream", headers=SSE_HEADERS)

    @app.post("/v1/rag/eval")
    def rag_eval(body: EvalBody, ctx: Any = Depends(authed)) -> dict:
        b, _ = ctx
        cases = evaluate.load_cases(s.evals_dir, body.set)
        configs = [c.config() for c in body.configs] or evaluate.DEFAULT_CONFIGS
        report = evaluate.compare(b, local, cases, configs, k=body.k)
        report["set"] = body.set
        report["embedding"] = models.describe(s)["embedding"]
        report["markdown"] = evaluate.markdown(report)
        return report

    @app.post("/v1/rag/local/reindex")
    def local_reindex(body: RetrieverBody, ctx: Any = Depends(authed)) -> dict:
        _, info = ctx
        if info.get("role") != "admin":
            raise HTTPException(403, "需要空间管理员权限")
        cfg = body.config()
        if cfg.engine != "local":
            raise HTTPException(400, "只能重建 LlamaIndex 本地索引")
        _, meta = local.get(cfg.local, force=True)
        return meta

    @app.get("/v1/rag/local/documents")
    def local_documents(splitter: str = "sentence", chunkSize: int = 360, chunkOverlap: int = 60,
                        ctx: Any = Depends(authed)) -> dict:
        return local.documents(li_rag.LocalConfig(splitter, chunkSize, chunkOverlap))

    return app


def main() -> None:
    import os

    import uvicorn

    host = os.environ.get("PY_HOST", "127.0.0.1")
    port = int(os.environ.get("PY_PORT", "8090"))
    uvicorn.run(create_app(), host=host, port=port)
