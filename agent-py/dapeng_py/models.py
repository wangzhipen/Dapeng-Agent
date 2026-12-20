"""按配置创建模型：有 API Key 用 OpenAI 兼容接口的真实模型，否则用演示模式。

当配置了 PY_SERVICE_TOKEN 时，支持动态同步 Go 控制台（平台或工作空间）热更新的模型配置，
解决“在界面里配了模型、Go 立刻生效但 agent-py 仍停留在 .env 旧配置”的问题。
"""

from __future__ import annotations

import dataclasses
import threading
import time
from typing import TYPE_CHECKING, Any

from langchain_core.language_models import BaseChatModel
from llama_index.core.base.embeddings.base import BaseEmbedding
from llama_index.core.llms import LLM

from .config import Settings
from .mock import HashEmbedding, RuleChatModel, RuleLLM

if TYPE_CHECKING:
    from .backend import Backend

_SYNC_TTL = 15.0
_sync_lock = threading.Lock()
_sync_cache: dict[tuple[str, str], tuple[float, dict[str, Any]]] = {}


def sync_settings(s: Settings, backend: "Backend | None" = None) -> Settings:
    """若配置了 PY_SERVICE_TOKEN 且非显式 mock 模式，优先同步 Go 控制台当前的模型配置。"""
    if backend is None or not s.service_token or s.llm_mode == "mock":
        return s
    key = (backend.base_url, backend.creds.workspace or "default")
    now = time.monotonic()
    cfg: dict[str, Any] | None = None
    with _sync_lock:
        cached = _sync_cache.get(key)
        if cached and now - cached[0] < _SYNC_TTL:
            cfg = cached[1]
    if cfg is None:
        fetched = backend.llm_config()
        if not fetched:
            return s
        cfg = fetched
        with _sync_lock:
            _sync_cache[key] = (now, cfg)
    if cfg.get("mock") or not cfg.get("model") or not cfg.get("baseUrl"):
        return s
    return dataclasses.replace(
        s,
        llm_mode="openai",
        llm_base_url=str(cfg["baseUrl"]).rstrip("/"),
        llm_api_key=str(cfg.get("apiKey") or ""),
        llm_model=str(cfg["model"]),
        embed_base_url=str(cfg.get("embedBaseUrl") or cfg["baseUrl"]).rstrip("/"),
        embed_api_key=str(cfg.get("embedApiKey") or cfg.get("apiKey") or ""),
        embed_model=str(cfg.get("embedModel") or s.embed_model),
    )


def chat_model(s: Settings, backend: "Backend | None" = None) -> BaseChatModel:
    """LangChain 用的聊天模型。"""
    eff = sync_settings(s, backend)
    if not eff.real_llm:
        return RuleChatModel()
    from langchain_openai import ChatOpenAI

    return ChatOpenAI(
        model=eff.llm_model,
        base_url=eff.llm_base_url,
        api_key=eff.llm_api_key or "local",
        temperature=0.2,
        timeout=eff.timeout,
        max_retries=2,
        streaming=True,
        stream_usage=True,
    )


def llama_llm(s: Settings, backend: "Backend | None" = None) -> LLM:
    """LlamaIndex 用的 LLM。OpenAILike 不校验模型名，可以接通义、DeepSeek、vLLM 等兼容接口。"""
    eff = sync_settings(s, backend)
    if not eff.real_llm:
        return RuleLLM()
    from llama_index.llms.openai_like import OpenAILike

    return OpenAILike(
        model=eff.llm_model,
        api_base=eff.llm_base_url,
        api_key=eff.llm_api_key or "local",
        is_chat_model=True,
        context_window=32000,
        temperature=0.2,
        timeout=eff.timeout,
        max_retries=2,
    )


def embedding(s: Settings) -> BaseEmbedding:
    """本地 LlamaIndex 索引用的向量模型。"""
    if not s.real_embed:
        return HashEmbedding()
    from llama_index.embeddings.openai_like import OpenAILikeEmbedding

    return OpenAILikeEmbedding(
        model_name=s.embed_model,
        api_base=s.embed_base_url,
        api_key=s.embed_api_key,
        timeout=s.timeout,
        max_retries=2,
    )


def describe(s: Settings) -> dict:
    """给健康检查和界面展示用，不含密钥和地址。"""
    return {
        "llm": s.llm_model if s.real_llm else "演示模式（规则模型）",
        "embedding": s.embed_model if s.real_embed else "local-hash（演示模式）",
        "mode": "real" if s.real_llm else "mock",
    }
