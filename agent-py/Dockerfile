# LangChain / LlamaIndex 服务。构建上下文是仓库根目录，因为要带上 knowledge/ 和 evals/：
#   docker build -f agent-py/Dockerfile -t dapeng-agent-py .
FROM python:3.13-slim
RUN useradd -u 10001 -m app
WORKDIR /app
COPY agent-py/requirements.txt ./requirements.txt
RUN pip install --no-cache-dir -r requirements.txt
COPY agent-py/dapeng_py ./dapeng_py
COPY knowledge ./knowledge
COPY evals ./evals
RUN mkdir -p /app/data && chown app /app/data
USER app
ENV PY_HOST=0.0.0.0 PY_PORT=8090 \
    KNOWLEDGE_DIR=/app/knowledge EVALS_DIR=/app/evals INDEX_DIR=/app/data/llamaindex \
    PYTHONUNBUFFERED=1
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=3s CMD python -c "import urllib.request;urllib.request.urlopen('http://127.0.0.1:8090/healthz',timeout=2)" || exit 1
CMD ["python", "-m", "dapeng_py", "serve"]
