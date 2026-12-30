#!/usr/bin/env bash
# Tollarch 生产自托管环境初始化脚本：
# 以 0600 权限幂等生成 deploy/selfhost/.env，自动填充高强度会话密钥与 Vault 主密封密钥。
# 遵循 INV-07 安全红线：绝不在终端输出、日志或命令回显中打印任何密钥明文。

set -euo pipefail
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

SELFHOST_DIR="${REPO_ROOT}/deploy/selfhost"
ENV_FILE=""
PUBLIC_URL=""
OIDC_ISSUER=""
OIDC_CLIENT_ID=""
ADMIN_SUB=""

usage() {
  cat <<'EOF'
Usage: ./scripts/init-selfhost.sh [options]

Optional for OIDC sign-in or operator-managed keys. Skip it for default local setup.
Bootstrap a Tollarch self-host environment file (.env) with 0600 permissions,
generating random 32-byte TOLLARCH_SESSION_SECRET and TOLLARCH_CREDENTIAL_SEAL_KEY values
if they are not already set. Existing non-empty secrets are preserved.

Options:
  --dir <path>          Self-host directory containing .env.example (default: deploy/selfhost)
  --env-file <path>     Target .env path (default: <dir>/.env)
  --public-url <url>    External HTTPS origin, e.g. https://ai.example.com
  --issuer <url>        OIDC issuer URL, e.g. https://idp.example.com
  --client-id <id>      OIDC client ID
  --admin-sub <sub>     Optional initial administrator OIDC sub claim
  -h, --help            Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dir)
      [[ $# -ge 2 ]] || { echo "error: --dir requires a path" >&2; exit 1; }
      SELFHOST_DIR="$2"
      shift 2
      ;;
    --env-file)
      [[ $# -ge 2 ]] || { echo "error: --env-file requires a path" >&2; exit 1; }
      ENV_FILE="$2"
      shift 2
      ;;
    --public-url)
      [[ $# -ge 2 ]] || { echo "error: --public-url requires a URL" >&2; exit 1; }
      PUBLIC_URL="$2"
      shift 2
      ;;
    --issuer)
      [[ $# -ge 2 ]] || { echo "error: --issuer requires a URL" >&2; exit 1; }
      OIDC_ISSUER="$2"
      shift 2
      ;;
    --client-id)
      [[ $# -ge 2 ]] || { echo "error: --client-id requires a value" >&2; exit 1; }
      OIDC_CLIENT_ID="$2"
      shift 2
      ;;
    --admin-sub)
      [[ $# -ge 2 ]] || { echo "error: --admin-sub requires a value" >&2; exit 1; }
      ADMIN_SUB="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown argument: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

if [[ -z "${ENV_FILE}" ]]; then
  ENV_FILE="${SELFHOST_DIR}/.env"
fi

TEMPLATE_FILE="${SELFHOST_DIR}/.env.example"
if [[ ! -f "${TEMPLATE_FILE}" ]]; then
  echo "error: template not found at ${TEMPLATE_FILE}" >&2
  exit 1
fi

if ! command -v openssl >/dev/null 2>&1; then
  echo "error: openssl is required to generate random 32-byte secrets" >&2
  exit 1
fi

# 若目标 .env 不存在，则从模板复制并锁定 0600 权限
created_new=0
if [[ ! -f "${ENV_FILE}" ]]; then
  mkdir -p "$(dirname "${ENV_FILE}")"
  cp "${TEMPLATE_FILE}" "${ENV_FILE}"
  chmod 600 "${ENV_FILE}"
  created_new=1
else
  chmod 600 "${ENV_FILE}"
fi

# 读取指定键当前的有效非空值（剥离外层单双引号，不输出明文到终端）
read_env_value() {
  local key="$1"
  local file="$2"
  awk -F= -v k="${key}" '
    $0 ~ "^[[:space:]]*" k "=" {
      val = substr($0, index($0, "=") + 1)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", val)
      if ((val ~ /^".*"$/) || (val ~ /^'\''.*'\''$/)) {
        val = substr(val, 2, length(val) - 2)
      }
      last = val
    }
    END { printf "%s", last }
  ' "${file}"
}

# 安全写入或取消注释更新键值（使用临时文件原子替换，避免 sed 转义注入）
set_env_value() {
  local key="$1"
  local val="$2"
  local quote_mode="$3" # plain | single
  local file="$4"
  local formatted="${val}"
  if [[ "${quote_mode}" == "single" ]]; then
    local escaped="${val//\'/\'\"\'\"\'}"
    formatted="'${escaped}'"
  fi

  local tmp_file
  tmp_file="$(mktemp "${file}.tmp.XXXXXX")"
  chmod 600 "${tmp_file}"

  KEY_TARGET="${key}" VAL_FORMATTED="${formatted}" awk '
    BEGIN {
      k = ENVIRON["KEY_TARGET"]
      v = ENVIRON["VAL_FORMATTED"]
      replaced = 0
    }
    $0 ~ "^[[:space:]]*" k "=" && !replaced {
      print k "=" v
      replaced = 1
      next
    }
    $0 ~ "^#[[:space:]]*" k "=" && !replaced {
      print k "=" v
      replaced = 1
      next
    }
    { print }
    END {
      if (!replaced) {
        print k "=" v
      }
    }
  ' "${file}" > "${tmp_file}"

  mv "${tmp_file}" "${file}"
  chmod 600 "${file}"
}

# 1. 按传入参数更新非机密基础连接项
if [[ -n "${PUBLIC_URL}" ]]; then
  set_env_value "TOLLARCH_PUBLIC_URL" "${PUBLIC_URL%/}" "plain" "${ENV_FILE}"
fi
if [[ -n "${OIDC_ISSUER}" ]]; then
  set_env_value "TOLLARCH_OIDC_ISSUER" "${OIDC_ISSUER}" "plain" "${ENV_FILE}"
fi
if [[ -n "${OIDC_CLIENT_ID}" ]]; then
  set_env_value "TOLLARCH_OIDC_CLIENT_ID" "${OIDC_CLIENT_ID}" "plain" "${ENV_FILE}"
fi
if [[ -n "${ADMIN_SUB}" ]]; then
  set_env_value "TOLLARCH_ADMIN_SUB" "${ADMIN_SUB}" "single" "${ENV_FILE}"
fi

# 2. 幂等生成会话签名密钥（32 字节 hex）与 Vault 主密封密钥（32 字节 base64）
session_state="preserved existing value"
if [[ -z "$(read_env_value "TOLLARCH_SESSION_SECRET" "${ENV_FILE}")" ]]; then
  set_env_value "TOLLARCH_SESSION_SECRET" "$(openssl rand -hex 32)" "single" "${ENV_FILE}"
  session_state="generated (32-byte hex)"
fi

seal_state="preserved existing value"
if [[ -z "$(read_env_value "TOLLARCH_CREDENTIAL_SEAL_KEY" "${ENV_FILE}")" ]]; then
  set_env_value "TOLLARCH_CREDENTIAL_SEAL_KEY" "$(openssl rand -base64 32)" "single" "${ENV_FILE}"
  seal_state="generated (32-byte base64)"
fi

current_url="$(read_env_value "TOLLARCH_PUBLIC_URL" "${ENV_FILE}")"
current_issuer="$(read_env_value "TOLLARCH_OIDC_ISSUER" "${ENV_FILE}")"
current_client="$(read_env_value "TOLLARCH_OIDC_CLIENT_ID" "${ENV_FILE}")"
has_client_secret="unset (required only for OIDC)"
if [[ -n "$(read_env_value "TOLLARCH_OIDC_CLIENT_SECRET" "${ENV_FILE}")" ]]; then
  has_client_secret="configured"
fi

if [[ "${created_new}" -eq 1 ]]; then
  echo "Created ${ENV_FILE} (mode 0600)."
else
  echo "Updated ${ENV_FILE} (mode 0600)."
fi
echo "  TOLLARCH_PUBLIC_URL          : ${current_url:-<unset>}"
echo "  TOLLARCH_OIDC_ISSUER         : ${current_issuer:-<unset>}"
echo "  TOLLARCH_OIDC_CLIENT_ID      : ${current_client:-<unset>}"
echo "  TOLLARCH_OIDC_CLIENT_SECRET  : ${has_client_secret}"
echo "  TOLLARCH_SESSION_SECRET      : ${session_state}"
echo "  TOLLARCH_CREDENTIAL_SEAL_KEY : ${seal_state}"
echo ""
if [[ -n "${current_issuer}" ]]; then
  echo "Register '${current_url:-<TOLLARCH_PUBLIC_URL>}/auth/callback' with your issuer."
  echo "Set TOLLARCH_OIDC_CLIENT_SECRET in ${ENV_FILE} before starting Tollarch."
fi
echo "Back up TOLLARCH_CREDENTIAL_SEAL_KEY outside the data volume."
echo "Start Tollarch from ${SELFHOST_DIR}: docker compose up -d"
