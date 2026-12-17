"""配置全部来自环境变量，密钥不写进代码和文件。"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path


def _env(*keys: str, default: str = "") -> str:
    for k in keys:
        v = os.environ.get(k, "").strip()
        if v:
            return v
    return default


@dataclass
class Settings:
    # Go 后端地址；agent-py 用调用者自己的凭据回调它
    backend_url: str = "http://127.0.0.1:8080"
    # 没有调用者凭据时（命令行、定时任务）使用的令牌：Go 后端的 API Key 或 AUTH_TOKEN
    backend_token: str = ""
    # 只有带上这个令牌才能调用 agent-py；留空表示只靠回调 Go 后端时的鉴权
    service_token: str = ""
    # auto：有 API Key 用真实模型，否则用演示模式；mock：始终演示模式；openai：始终真实模型
    llm_mode: str = "auto"
    llm_base_url: str = "https://api.openai.com/v1"
    llm_api_key: str = field(default="", repr=False)
    llm_model: str = "gpt-4o-mini"
    embed_base_url: str = ""
    embed_api_key: str = field(default="", repr=False)
    embed_model: str = "text-embedding-3-small"
    # 本地 LlamaIndex 索引用的文档目录和持久化目录
    knowledge_dir: Path = Path("knowledge")
    index_dir: Path = Path("data/llamaindex")
    evals_dir: Path = Path("evals")
    timeout: float = 60.0

    @property
    def real_llm(self) -> bool:
        if self.llm_mode == "mock":
            return False
        if self.llm_mode == "openai":
            return True
        return bool(self.llm_api_key)

    @property
    def real_embed(self) -> bool:
        # EMBED_MODEL=local-hash 表示和 Go 后端一样用本地哈希向量（服务商没有向量接口时）
        return self.real_llm and bool(self.embed_api_key) and self.embed_model != "local-hash"


def load() -> Settings:
    # 兼容两套变量名：和 Go 后端一致的 LLM_*，以及 OpenAI SDK 习惯的 OPENAI_*
    s = Settings(
        backend_url=_env("DAPENG_URL", default="http://127.0.0.1:8080").rstrip("/"),
        backend_token=_env("DAPENG_TOKEN"),
        service_token=_env("PY_SERVICE_TOKEN"),
        llm_mode=_env("LLM_MODE", default="auto"),
        llm_base_url=_env("LLM_BASE_URL", "OPENAI_BASE_URL", default="https://api.openai.com/v1"),
        llm_api_key=_env("LLM_API_KEY", "OPENAI_API_KEY"),
        llm_model=_env("LLM_MODEL", "OPENAI_MODEL", default="gpt-4o-mini"),
        embed_model=_env("EMBED_MODEL", default="text-embedding-3-small"),
        knowledge_dir=Path(_env("KNOWLEDGE_DIR", default="knowledge")),
        index_dir=Path(_env("INDEX_DIR", default="data/llamaindex")),
        evals_dir=Path(_env("EVALS_DIR", default="evals")),
        timeout=float(_env("BACKEND_TIMEOUT", default="60")),
    )
    s.embed_base_url = _env("EMBED_BASE_URL", default=s.llm_base_url)
    s.embed_api_key = _env("EMBED_API_KEY", default=s.llm_api_key)
    return s
