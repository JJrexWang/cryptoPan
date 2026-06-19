#!/usr/bin/env bash
#============================================================
# cryptoPan Docker build script
# 用法:
#   ./scripts/build.sh              # 单架构 build（最快）
#   ./scripts/build.sh --push      # build + 推到 GHCR
#   ./scripts/build.sh --multi     # 多架构 build（amd64+arm64）
#   ./scripts/build.sh --tag v0.6.2 # 指定 tag
#   ./scripts/build.sh --test      # build + 跑端到端测试
#   ./scripts/build.sh --all       # buildx 多架构 + 推送
#============================================================
set -euo pipefail

# ---- Config ----
IMAGE_NAME="${IMAGE_NAME:-cryptopan}"
REGISTRY="${REGISTRY:-ghcr.io/jjrexwang}"
DEFAULT_TAG="$(git describe --tags --always 2>/dev/null || echo 'latest')"

# ---- Parse args ----
ACTION="build"          # build | push | test
TAG="${DEFAULT_TAG}"
MULTIARCH=false
SKIP_TESTS=false
TEST_DIR=""

while [[ $# -gt 0 ]]; do
  case $1 in
    --push)    ACTION="push";    shift ;;
    --multi)   MULTIARCH=true;    shift ;;
    --all)     MULTIARCH=true; ACTION="push"; shift ;;
    --test)    ACTION="test";     shift ;;
    --tag)     TAG="$2"; shift 2 ;;
    --skip-tests) SKIP_TESTS=true; shift ;;
    --test-dir) TEST_DIR="$2"; shift 2 ;;
    --help)
      echo "用法: $0 [选项]"
      echo "  --push          build 后推到 ${REGISTRY}"
      echo "  --multi         多架构 build（amd64+arm64，需要 buildx）"
      echo "  --all           等于 --multi --push"
      echo "  --tag <版本>     指定 tag（默认: ${DEFAULT_TAG}）"
      echo "  --test          build 后跑端到端测试"
      echo "  --skip-tests    跳过测试（测试时用）"
      echo "  --test-dir <路径>  测试用的临时目录"
      echo "  --help          显示此帮助"
      exit 0
      ;;
    *) echo "未知参数: $1"; exit 1 ;;
  esac
done

# Resolve absolute project root
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${PROJECT_ROOT}"

# ---- Env check ----
need_cmd() {
  command -v "$1" >/dev/null 2>&1 || { echo "需要 $1，但没找到。"; exit 1; }
}

# Note: jjrex has passwordless sudo configured via /etc/sudoers.d/jjrex-docker.
# All `sudo docker` and `sudo docker-compose` commands below run without password.

echo_step() {
  echo ""
  echo "=========================================="
  echo "  $1"
  echo "=========================================="
}

# ---- Build ----
do_build() {
  echo_step "Step 1/2: Build Docker 镜像"

  # Record Go version for cache busting
  GO_VERSION=$(go version 2>/dev/null | awk '{print $3}' || echo "unknown")

  if [[ "${MULTIARCH}" == "true" ]]; then
    need_cmd docker
    # Ensure buildx builder exists
    sudo docker buildx create --use 2>/dev/null || true
    sudo docker buildx inspect 2>/dev/null | grep -q "linux/amd64" || \
      sudo docker buildx create --driver docker-container 2>/dev/null || true

    echo "  Multi-arch build (linux/amd64 + linux/arm64)..."
    sudo docker buildx build \
      --platform linux/amd64,linux/arm64 \
      --tag "${IMAGE_NAME}:${TAG}" \
      --tag "${IMAGE_NAME}:latest" \
      --push false \
      --load \
      --build-arg GO_VERSION="${GO_VERSION}" \
      -f Dockerfile \
      "${PROJECT_ROOT}"
    echo "  ✅ Multi-arch 镜像构建成功"
    sudo docker images "${IMAGE_NAME}:${TAG}" --format "table {{.Repository}}:{{.Tag}}\t{{.Size}}\t{{.Architecture}}"
  else
    need_cmd docker
    echo "  单架构 build (linux/amd64)..."
    sudo docker build \
      --tag "${IMAGE_NAME}:${TAG}" \
      --tag "${IMAGE_NAME}:latest" \
      --build-arg GO_VERSION="${GO_VERSION}" \
      -f Dockerfile \
      "${PROJECT_ROOT}"
    echo "  ✅ 镜像构建成功"
    sudo docker images "${IMAGE_NAME}:${TAG}" --format "table {{.Repository}}:{{.Tag}}\t{{.Size}}"
  fi
}

# ---- Push ----
do_push() {
  echo_step "Step 2/2: 推送镜像到 ${REGISTRY}"

  if [[ "${MULTIARCH}" == "true" ]]; then
    echo "  确保已登录 GHCR..."
    sudo docker buildx create --use 2>/dev/null || true

    echo "  构建并推送多架构镜像..."
    sudo docker buildx build \
      --platform linux/amd64,linux/arm64 \
      --tag "${REGISTRY}/${IMAGE_NAME}:${TAG}" \
      --tag "${REGISTRY}/${IMAGE_NAME}:latest" \
      --push \
      --build-arg GO_VERSION="${GO_VERSION}" \
      -f Dockerfile \
      "${PROJECT_ROOT}"
    echo "  ✅ 已推送到 ${REGISTRY}/${IMAGE_NAME}:${TAG}"
  else
    sudo docker tag "${IMAGE_NAME}:${TAG}" "${REGISTRY}/${IMAGE_NAME}:${TAG}"
    sudo docker tag "${IMAGE_NAME}:${TAG}" "${REGISTRY}/${IMAGE_NAME}:latest"
    echo "  推送中..."
    sudo docker push "${REGISTRY}/${IMAGE_NAME}:${TAG}"
    echo "  ✅ 已推送到 ${REGISTRY}/${IMAGE_NAME}:${TAG}"
  fi
}

# ---- Test ----
do_test() {
  echo_step "Step X: 运行端到端测试"

  # Find or create test dir
  if [[ -z "${TEST_DIR}" ]]; then
    TEST_DIR=$(mktemp -d /tmp/cryptopan-test-XXXXXX)
    NEED_CLEANUP=true
  else
    NEED_CLEANUP=false
  fi

  TEST_KEY_FILE="${TEST_DIR}/master.key"
  TEST_CIPHERTEXT="${TEST_DIR}/ciphertext"
  TEST_PLAINTEXT="${TEST_DIR}/plaintext"
  TEST_COMPOSE="${TEST_DIR}/docker-compose.yml"
  TEST_PORT=18999

  # Generate key
  mkdir -p "${TEST_DIR}"
  head -c 16 /dev/urandom | xxd -p > "${TEST_KEY_FILE}"
  chmod 600 "${TEST_KEY_FILE}"
  mkdir -p "${TEST_CIPHERTEXT}" "${TEST_PLAINTEXT}"

  # Write compose
  cat > "${TEST_COMPOSE}" <<EOF
services:
  cryptopan:
    image: ${IMAGE_NAME}:${TAG}
    container_name: cpm-test
    restart: "no"
    ports:
      - "127.0.0.1:${TEST_PORT}:8080"
    volumes:
      - type: bind
        source: ${TEST_KEY_FILE}
        target: /run/secrets/master.key
        read_only: true
      - type: bind
        source: ${TEST_CIPHERTEXT}
        target: /ciphertext
      - type: bind
        source: ${TEST_PLAINTEXT}
        target: /plaintext
    environment:
      - CRYPTOPAN_WEB_BIND=0.0.0.0
      - CRYPTOPAN_WEB_PORT=8080
    command: ["serve", "--config", "/etc/cryptopan/cryptopan.yaml"]
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/healthz"]
      interval: 5s
      timeout: 3s
      retries: 10
      start_period: 10s
EOF

  echo "  测试目录: ${TEST_DIR}"
  echo "  端口: ${TEST_PORT}"

  # Cleanup function
  cleanup() {
    echo "  清理容器..."
    sudo docker compose -f "${TEST_COMPOSE}" down --remove-orphans 2>/dev/null || true
    if [[ "${NEED_CLEANUP}" == "true" ]]; then
      # Note: root-owned files from container may remain; /tmp is auto-cleaned
      rm -rf "${TEST_DIR}" 2>/dev/null || true
      echo "  测试目录已清理（部分 root-owned 文件可能残留 /tmp，下次自动清理）"
      echo "  已删除测试目录"
    fi
  }
  trap cleanup EXIT

  # Run compose
  cd "${TEST_DIR}"
  sudo docker compose up -d
  sleep 8

  # Wait for healthy
  for i in $(seq 1 20); do
    STATUS=$(sudo docker inspect cpm-test --format '{{.State.Health.Status}}' 2>/dev/null || echo "none")
    if [[ "$STATUS" == "healthy" ]]; then
      echo "  ✅ 容器 healthy"
      break
    fi
    if [[ $i -eq 20 ]]; then
      echo "  ❌ 容器未达到 healthy 状态"
      sudo docker logs cpm-test 2>&1 | tail -10
      exit 1
    fi
    sleep 2
  done

  # Give the HTTP server a moment to settle after health check
  sleep 2

  # Run HTTP tests using Python (avoids bash pipe/quoting issues)
  cat > /tmp/cpm_e2e_test.py << PYEOF
import sys, os, time, glob, urllib.request, urllib.error, json, subprocess

PORT = int("${TEST_PORT}")
BASE = f"http://127.0.0.1:{PORT}"
CIPHERTEXT = "${TEST_CIPHERTEXT}"
PLAINTEXT = "${TEST_PLAINTEXT}"
TEST_DIR = "${TEST_DIR}"
FAILED = 0

def get(path):
    with urllib.request.urlopen(BASE + path, timeout=10) as r:
        return r.status, r.read()

def post(path, data=None, form_files=None):
    if form_files:
        import io
        boundary = b'----formboundary'
        body = b''
        for k, v in form_files.items():
            body += b'--' + boundary + b'\r\n'
            body += f'Content-Disposition: form-data; name="{k}"; filename="{os.path.basename(v)}"\r\n\r\n'.encode()
            body += open(v, 'rb').read() + b'\r\n'
        body += b'--' + boundary + b'--\r\n'
        req = urllib.request.Request(BASE + path, data=body,
                                     headers={'Content-Type': 'multipart/form-data; boundary=----formboundary'},
                                     method='POST')
    else:
        body = json.dumps(data).encode() if data else None
        req = urllib.request.Request(BASE + path, data=body,
                                     headers={'Content-Type': 'application/json'},
                                     method='POST')
    with urllib.request.urlopen(req, timeout=10) as r:
        return r.status, r.read()

def ok(name, cond):
    global FAILED
    prefix = "  " + name + " ... "
    if cond:
        print(prefix + "OK")
    else:
        print(prefix + "FAIL")
        FAILED = 1

try:
    # 1. healthz
    s, b = get("/healthz")
    ok("healthz", s == 200 and b == b"ok")

    # 2. dashboard
    s, b = get("/")
    ok("dashboard 200", s == 200 and len(b) > 100)

    # 3. api/status
    s, b = get("/api/status")
    d = json.loads(b)
    ok("api/status JSON", s == 200 and isinstance(d, dict))
    ok("api/status running", d.get("running") == True)

    # 4. write file to plaintext → check ciphertext blobs
    test_file = os.path.join(PLAINTEXT, "docker-test.txt")
    with open(test_file, "w") as f:
        f.write("file-from-docker-test")
    time.sleep(3)
    blobs = glob.glob(CIPHERTEXT + "/.cpm/blobs/*/data.bin")
    ok("文件加密到 ciphertext", len(blobs) > 0)

    # 5. upload via API
    upload_file = os.path.join(TEST_DIR, "upload-me.txt")
    with open(upload_file, "w") as f:
        f.write("upload-test-content")
    s, b = post("/upload?path=/", form_files={"file": upload_file})
    ok("upload API", s in (200, 303))

    # 6. download
    s, b = get("/download?path=/docker-test.txt")
    ok("download API", s == 200 and b"file-from-docker-test" in b)

    # 7. delete
    s, b = post("/delete", {"path": "/docker-test.txt"})
    rd = json.loads(b)
    ok("delete API", s == 200 and rd.get("ok") == True)

    # 8. rescan
    s, b = post("/rescan")
    rd = json.loads(b)
    ok("rescan API", s == 200 and rd.get("ok") == True)

except Exception as e:
    print(f"  ERROR: {e}")
    FAILED = 1

print("")
if FAILED == 0:
    print("==========================================")
    print("  ✅ 全部测试通过！")
    print("==========================================")
else:
    print("==========================================")
    print("  ❌ 有测试失败（见上）")
    print("==========================================")
    sys.exit(1)
PYEOF

  echo "  --- HTTP 测试 ---"
  python3 /tmp/cpm_e2e_test.py
  PYEXIT=$?
  rm -f /tmp/cpm_e2e_test.py
  if [[ $PYEXIT -ne 0 ]]; then
    sudo docker logs cpm-test 2>&1 | tail -5
    exit 1
  fi
}

# ---- Main ----
GO_VERSION=""

case $ACTION in
  build)
    do_build
    ;;
  push)
    do_build
    do_push
    ;;
  test)
    if [[ "${SKIP_TESTS}" == "false" ]]; then
      do_build
    fi
    do_test
    ;;
esac
