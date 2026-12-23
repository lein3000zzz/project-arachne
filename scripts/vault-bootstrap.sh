#!/usr/bin/env bash
# Initialises, unseals and seeds Vault, then records the root token and unseal
# key in the env file. Idempotent: safe to re-run, and re-running with a
# different profile just re-points the seeded addresses.
#
# usage: scripts/vault-bootstrap.sh <docker|host>
set -euo pipefail

PROFILE="${1:-docker}"
ENV_FILE="${ENV_FILE:-main.env}"
COMPOSE="${COMPOSE:-docker compose}"

REDIS_PASSWORD="${REDIS_PASSWORD:-arachne-redis}"
POSTGRES_PASSWORD="${POSTGRES_PASSWORD:-arachne-postgres}"
NATS_TOKEN="${NATS_TOKEN:-}"
NATS_SUBJECT_TASKS="${NATS_SUBJECT_TASKS:-arachne.tasks}"
NATS_SUBJECT_RUNS="${NATS_SUBJECT_RUNS:-arachne.runs}"
NATS_CONSUMER_TASKS="${NATS_CONSUMER_TASKS:-arachne-tasks}"
NATS_CONSUMER_RUNS="${NATS_CONSUMER_RUNS:-arachne-runs}"
CONFIG_PATH="${CONFIG_PATH:-configs/config.yml}"
EMBEDDER="${EMBEDDER:-ollama}"
CHAT="${CHAT:-local}"
RERANKER="${RERANKER:-local}"
CHAT_BASE_URL="${CHAT_BASE_URL:-}"
CHAT_API_KEY="${CHAT_API_KEY:-}"
RERANK_BASE_URL="${RERANK_BASE_URL:-}"
RERANK_API_KEY="${RERANK_API_KEY:-}"
OPENALEX_API_KEY="${OPENALEX_API_KEY:-}"
WEBSEARCH_BASE_URL="${WEBSEARCH_BASE_URL:-}"
EMBEDDING_BASE_URL_OVERRIDE="${EMBEDDING_BASE_URL:-}"
EMBEDDING_API_KEY="${EMBEDDING_API_KEY:-}"
MILVUS_TOKEN="${MILVUS_TOKEN:-}"

case "$PROFILE" in
  docker)
    APP_ENV=prod
    VAULT_ADDRESS=http://vault:8200
    REDIS_URI=redis:6379
    POSTGRES_HOST=postgres:5432
    NATS_URL=nats://nats:4222
    JAEGER_ENDPOINT=jaeger:4318
    MILVUS_ADDR=milvus:19530
    OLLAMA_URL=http://ollama:11434/v1
    VLLM_URL=http://vllm:8000/v1
    RERANKER_URL=http://reranker:8080/v1
    SEARXNG_URL=http://searxng:8080
    TIKA_URL=http://tika:9998
    ;;
  host)
    APP_ENV=dev
    VAULT_ADDRESS=http://127.0.0.1:8200
    REDIS_URI=localhost:6379
    POSTGRES_HOST=localhost:5432
    NATS_URL=nats://localhost:4222
    JAEGER_ENDPOINT=localhost:4318
    MILVUS_ADDR=localhost:19530
    OLLAMA_URL=http://localhost:11434/v1
    VLLM_URL=http://localhost:8001/v1
    RERANKER_URL=http://localhost:8002/v1
    SEARXNG_URL=http://localhost:8888
    TIKA_URL=http://localhost:9998
    ;;
  *)
    echo "unknown profile '$PROFILE' (want: docker | host)" >&2
    exit 1
    ;;
esac

case "$EMBEDDER" in
  ollama)   EMBEDDING_BASE_URL="$OLLAMA_URL" ;;
  vllm)     EMBEDDING_BASE_URL="$VLLM_URL" ;;
  external) EMBEDDING_BASE_URL="" ;;
  *)
    echo "unknown embedder '$EMBEDDER' (want: ollama | vllm | external)" >&2
    exit 1
    ;;
esac
EMBEDDING_BASE_URL="${EMBEDDING_BASE_URL_OVERRIDE:-$EMBEDDING_BASE_URL}"

# Jaeger runs only when asked for (OBSERVABILITY=1 make up). An empty endpoint
# turns tracing off; one nobody listens on fails every export instead.
OTLP_ENDPOINT="${OTLP_ENDPOINT:-}"
if [ -z "$OTLP_ENDPOINT" ]; then
  case "${ENABLE_OBSERVABILITY:-${OBSERVABILITY:-}}" in
    1 | true | yes) OTLP_ENDPOINT="$JAEGER_ENDPOINT" ;;
  esac
fi

set_env() {
  python3 - "$ENV_FILE" "$1" "$2" <<'PY'
import io, sys
path, key, value = sys.argv[1], sys.argv[2], sys.argv[3]
try:
    lines = io.open(path, encoding="utf-8").read().splitlines()
except FileNotFoundError:
    lines = []
prefix, replaced, out = key + "=", False, []
for line in lines:
    if line.startswith(prefix):
        out.append(prefix + value)
        replaced = True
    else:
        out.append(line)
if not replaced:
    out.append(prefix + value)
io.open(path, "w", encoding="utf-8").write("\n".join(out) + "\n")
PY
}

get_env() {
  [ -f "$ENV_FILE" ] || return 0
  sed -n "s/^$1=//p" "$ENV_FILE" | tail -1
}

random_token() {
  openssl rand -hex 32 2>/dev/null || python3 -c 'import secrets; print(secrets.token_hex(32))'
}

vault_anon() {
  $COMPOSE exec -T -e VAULT_ADDR=http://127.0.0.1:8200 vault vault "$@"
}

vault_auth() {
  $COMPOSE exec -T -e VAULT_ADDR=http://127.0.0.1:8200 -e VAULT_TOKEN="$ROOT_TOKEN" vault vault "$@"
}

# The broker reads its token from the env file, its clients from Vault. A token
# given wins, one already in the env file stays, otherwise one is made up here.
nats_token_before="$(get_env NATS_TOKEN)"
NATS_TOKEN="${NATS_TOKEN:-$nats_token_before}"
NATS_TOKEN="${NATS_TOKEN:-$(random_token)}"
# Compose reads the env file with rules of its own for quotes, $ and #: with any
# of them the broker and Vault would hold different tokens.
case "$NATS_TOKEN" in
  *[!A-Za-z0-9._~+/=-]*)
    echo "NATS_TOKEN may hold only letters, digits and . _ ~ + / = - (no quotes or spaces); check $ENV_FILE" >&2
    exit 1
    ;;
esac

echo "==> waiting for vault"
status=""
for _ in $(seq 1 60); do
  rc=0
  status=$(vault_anon status -format=json 2>/dev/null) || rc=$?
  # 0 = unsealed, 2 = sealed; both mean the API is answering.
  if [ "$rc" -eq 0 ] || { [ "$rc" -eq 2 ] && [ -n "$status" ]; }; then
    break
  fi
  status=""
  sleep 1
done

if [ -z "$status" ]; then
  echo "vault did not become reachable" >&2
  exit 1
fi

initialized=$(jq -r '.initialized' <<<"$status")
sealed=$(jq -r '.sealed' <<<"$status")

ROOT_TOKEN=$(get_env VAULT_TOKEN)
UNSEAL_KEY=$(get_env VAULT_KEYS)

if [ "$initialized" != "true" ]; then
  echo "==> initialising vault"
  init_json=$(vault_anon operator init -key-shares=1 -key-threshold=1 -format=json)
  ROOT_TOKEN=$(jq -r '.root_token' <<<"$init_json")
  UNSEAL_KEY=$(jq -r '.unseal_keys_b64[0]' <<<"$init_json")
  set_env VAULT_TOKEN "$ROOT_TOKEN"
  set_env VAULT_KEYS "$UNSEAL_KEY"
  echo "    root token and unseal key written to $ENV_FILE"
  sealed=true
fi

if [ -z "$ROOT_TOKEN" ] || [ -z "$UNSEAL_KEY" ]; then
  echo "vault is initialised but $ENV_FILE has no VAULT_TOKEN/VAULT_KEYS." >&2
  echo "the root token cannot be recovered - run 'make reset' to start clean." >&2
  exit 1
fi

if [ "$sealed" = "true" ]; then
  echo "==> unsealing vault"
  vault_anon operator unseal "$UNSEAL_KEY" >/dev/null
fi

if ! vault_auth secrets list -format=json | jq -e '."kv/"' >/dev/null 2>&1; then
  echo "==> enabling kv-v2 at kv/"
  vault_auth secrets enable -path=kv kv-v2 >/dev/null
fi

# vault-config-manager LISTs kv/metadata/main/ and reads each child, so every
# secret has to live in a subfolder of main/ - keys written at kv/main itself
# are never picked up.
echo "==> seeding kv/main (profile: $PROFILE)"
vault_auth kv put kv/main/redis \
  REDIS_URI="$REDIS_URI" \
  REDIS_PASSWORD="$REDIS_PASSWORD" >/dev/null
vault_auth kv put kv/main/postgres \
  POSTGRES_DSN="postgres://arachne:${POSTGRES_PASSWORD}@${POSTGRES_HOST}/arachne?sslmode=disable" >/dev/null
# Left behind by the Neo4j/Kafka eras; vault-config-manager would keep loading them.
vault_auth kv metadata delete kv/main/neo4j >/dev/null 2>&1 || true
vault_auth kv metadata delete kv/main/kafka >/dev/null 2>&1 || true
vault_auth kv put kv/main/nats \
  NATS_URL="$NATS_URL" \
  NATS_TOKEN="$NATS_TOKEN" \
  NATS_SUBJECT_TASKS="$NATS_SUBJECT_TASKS" \
  NATS_SUBJECT_RUNS="$NATS_SUBJECT_RUNS" \
  NATS_CONSUMER_TASKS="$NATS_CONSUMER_TASKS" \
  NATS_CONSUMER_RUNS="$NATS_CONSUMER_RUNS" >/dev/null
vault_auth kv put kv/main/otel \
  OTLP_ENDPOINT="$OTLP_ENDPOINT" >/dev/null
vault_auth kv put kv/main/milvus \
  MILVUS_ADDR="$MILVUS_ADDR" >/dev/null
# An external endpoint given once stays in Vault, so later runs need not repeat it.
if [ -n "$EMBEDDING_BASE_URL" ]; then
  vault_auth kv put kv/main/embedding EMBEDDING_BASE_URL="$EMBEDDING_BASE_URL" >/dev/null
elif ! vault_auth kv get kv/main/embedding >/dev/null 2>&1; then
  echo "EMBEDDER=external needs EMBEDDING_BASE_URL on the first run" >&2
  exit 1
fi

# Credentials live at their own paths and are written only when passed in, so
# re-running the bootstrap never erases a key someone set by hand.
if [ -n "$EMBEDDING_API_KEY" ]; then
  vault_auth kv put kv/main/embedding_key EMBEDDING_API_KEY="$EMBEDDING_API_KEY" >/dev/null
fi
# The server's chat model (CHAT): the bundled Ollama, an external endpoint -
# given once, it stays - or none, when only users' own endpoints answer.
case "$CHAT" in
  local)
    vault_auth kv put kv/main/chat CHAT_BASE_URL="$OLLAMA_URL" >/dev/null ;;
  external)
    current="$(vault_auth kv get -field=CHAT_BASE_URL kv/main/chat 2>/dev/null || true)"
    if [ -n "$CHAT_BASE_URL" ]; then
      vault_auth kv put kv/main/chat CHAT_BASE_URL="$CHAT_BASE_URL" >/dev/null
    elif [ -z "$current" ] || [ "$current" = "$OLLAMA_URL" ]; then
      echo "CHAT=external needs CHAT_BASE_URL on the first run" >&2
      exit 1
    fi ;;
  off)
    vault_auth kv metadata delete kv/main/chat >/dev/null 2>&1 || true ;;
  *)
    echo "unknown chat '$CHAT' (want: local | external | off)" >&2
    exit 1 ;;
esac
if [ -n "$CHAT_API_KEY" ]; then
  vault_auth kv put kv/main/chat_key CHAT_API_KEY="$CHAT_API_KEY" >/dev/null
fi
# The reranker (RERANKER): the bundled one, an external endpoint - given once,
# it stays - or none, and search runs without reranking.
case "$RERANKER" in
  local)
    vault_auth kv put kv/main/rerank RERANK_BASE_URL="$RERANKER_URL" >/dev/null ;;
  external)
    current="$(vault_auth kv get -field=RERANK_BASE_URL kv/main/rerank 2>/dev/null || true)"
    if [ -n "$RERANK_BASE_URL" ]; then
      vault_auth kv put kv/main/rerank RERANK_BASE_URL="$RERANK_BASE_URL" >/dev/null
    elif [ -z "$current" ] || [ "$current" = "$RERANKER_URL" ]; then
      echo "RERANKER=external needs RERANK_BASE_URL on the first run" >&2
      exit 1
    fi ;;
  off)
    vault_auth kv metadata delete kv/main/rerank >/dev/null 2>&1 || true ;;
  *)
    echo "unknown reranker '$RERANKER' (want: local | external | off)" >&2
    exit 1 ;;
esac
if [ -n "$RERANK_API_KEY" ]; then
  vault_auth kv put kv/main/rerank_key RERANK_API_KEY="$RERANK_API_KEY" >/dev/null
fi
# Kept once given: a later bootstrap without it leaves it in place.
if [ -n "$OPENALEX_API_KEY" ]; then
  vault_auth kv put kv/main/openalex_key OPENALEX_API_KEY="$OPENALEX_API_KEY" >/dev/null
fi
# Seals the API keys users save for their own chat models. Made once and never
# replaced: a new one would leave every saved key unreadable.
if ! vault_auth kv get kv/main/endpoints >/dev/null 2>&1; then
  vault_auth kv put kv/main/endpoints \
    ENDPOINT_KEY="$(python3 -c 'import base64, os; print(base64.b64encode(os.urandom(32)).decode())')" >/dev/null
fi
# The bundled Tika; it runs only when documents.enabled is set in the config.
vault_auth kv put kv/main/documents DOCUMENTS_BASE_URL="$TIKA_URL" >/dev/null
# The bundled SearXNG unless WEBSEARCH_BASE_URL points at another instance.
vault_auth kv put kv/main/websearch WEBSEARCH_BASE_URL="${WEBSEARCH_BASE_URL:-$SEARXNG_URL}" >/dev/null
if [ -n "$MILVUS_TOKEN" ]; then
  vault_auth kv put kv/main/milvus_token MILVUS_TOKEN="$MILVUS_TOKEN" >/dev/null
fi

set_env APP_ENV "$APP_ENV"
set_env VAULT_ADDRESS "$VAULT_ADDRESS"
set_env REDIS_PASSWORD "$REDIS_PASSWORD"
set_env CONFIG_PATH "$CONFIG_PATH"
set_env EMBEDDER "$EMBEDDER"
set_env CHAT "$CHAT"
set_env RERANKER "$RERANKER"
set_env NATS_TOKEN "$NATS_TOKEN"
# Read from Vault, and only at start: kept here for a change to recreate the
# services on the next `make up`.
set_env OTLP_ENDPOINT "$OTLP_ENDPOINT"

# NATS was started before it had a token. Last, once the env file is complete:
# any change to it recreates the container, and no change leaves it running.
$COMPOSE up -d --wait --no-deps nats

if [ "$NATS_TOKEN" != "$nats_token_before" ] && [ -n "$($COMPOSE ps -q crawler search 2>/dev/null || true)" ]; then
  echo "==> the NATS token changed: crawler and search are locked out until recreated (make up does it)"
fi

echo "==> vault ready"
