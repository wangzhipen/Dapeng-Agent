"""按配置创建模型：有 API Key 用 OpenAI 兼容接口的真实模型，否则用演示模式。"""

from __future__ import annotations

from langchain_core.language_models import BaseChatModel
from llama_index.core.base.embeddings.base import BaseEmbedding
from llama_index.core.llms import LLM

from .config import Settings
from .mock import HashEmbedding, RuleChatModel, RuleLLM


def chat_model(s: Settings) -> BaseChatModel:
    """LangChain 用的聊天模型。"""
    if not s.real_llm:
        return RuleChatModel()
    from langchain_openai import ChatOpenAI

    return ChatOpenAI(model=s.llm_model, base_url=s.llm_base_url, api_key=s.llm_api_key,
                      temperature=0, timeout=s.timeout, max_retries=2)


def llama_llm(s: Settings) -> LLM:
    """LlamaIndex 用的 LLM。OpenAILike 不校验模型名，可以接通义、DeepSeek、vLLM 等兼容接口。"""
    if not s.real_llm:
        return RuleLLM()
    from llama_index.llms.openai_like import OpenAILike

    return OpenAILike(model=s.llm_model, api_base=s.llm_base_url, api_key=s.llm_api_key,
                      is_chat_model=True, context_window=32000, temperature=0,
                      timeout=s.timeout, max_retries=2)


def embedding(s: Settings) -> BaseEmbedding:
    """本地 LlamaIndex 索引用的向量模型。"""
    if not s.real_embed:
        return HashEmbedding()
    from llama_index.embeddings.openai_like import OpenAILikeEmbedding

    return OpenAILikeEmbedding(model_name=s.embed_model, api_base=s.embed_base_url,
                               api_key=s.embed_api_key, timeout=s.timeout, max_retries=2)


def describe(s: Settings) -> dict:
    """给健康检查和界面展示用，不含密钥和地址。"""
    return {
        "llm": s.llm_model if s.real_llm else "演示模式（规则模型）",
        "embedding": s.embed_model if s.real_embed else "local-hash（演示模式）",
        "mode": "real" if s.real_llm else "mock",
    }
