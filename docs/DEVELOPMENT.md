# cryptoPan 本地开发指南

## 快速开始

```bash
cd /home/jjrex/.openclaw/workspace/cryptoPan

# 第一次：单架构 build
make build

# 跑端到端测试（build + 测试）
make test

# 查看帮助
make help
```

## 日常迭代流程

```bash
# 1. 改代码
vim internal/web/server.go

# 2. 重新 build + 测试
make test

# 3. 看日志
make logs

# 4. 进容器看看
make shell

# 5. 停掉
make stop
```

## 脚本 vs Makefile

### `scripts/build.sh`（底层脚本）

```bash
# 单架构 build（最快，1-2 分钟）
./scripts/build.sh

# 多架构 build（amd64+arm64，5-10 分钟）
./scripts/build.sh --multi

# build + 跑端到端测试
./scripts/build.sh --test

# build + 推送 GHCR
./scripts/build.sh --push

# 多架构 + 推送
./scripts/build.sh --all

# 指定版本 tag
./scripts/build.sh --tag v0.7.0 --push
```

### `Makefile`（快捷方式）

```bash
make build        # ./scripts/build.sh（单架构）
make buildx       # ./scripts/build.sh --multi
make test         # build + 端到端测试
make testx        # buildx + 端到端测试
make push         # build + 推送 latest
make push TAG=v0.6.2  # 推送指定版本
make buildx-push  # 多架构 + 推送
make shell        # docker exec -it cpm-test sh
make logs         # docker logs -f cpm-test
make stop         # docker stop cpm-test
make clean        # 删除本地镜像
```

## 测试详情

`make test` 会：

1. 创建临时目录 `/tmp/cryptopan-test-XXXXXX/`
2. 生成随机 master key
3. 写 `docker-compose.yml`
4. `docker compose up -d`
5. 等待容器 healthy（约 10 秒）
6. 依次测试：
   - `GET /healthz` → `ok`
   - `GET /` → HTTP 200
   - `GET /api/status` → JSON，`running: true`
   - 写文件到 plaintext → 检查 ciphertext blobs 出现
   - `POST /upload` → HTTP 303
   - `GET /download?path=...` → 内容匹配
   - `POST /delete` → `{"ok":true}`
   - `POST /rescan` → `{"ok":true}`
7. 清理临时目录 + 容器

## 多架构 build（buildx）

```bash
# 需要 docker buildx（Docker 19.03+ 自带）
docker buildx create --use

# 多架构 build
make buildx

# 多架构 + 推送
make buildx-push
```

buildx 会同时构建 `linux/amd64` 和 `linux/arm64` 镜像，推送到同一个 tag，
设备会自动拉对应架构的镜像。

## 手动测试（不通过脚本）

```bash
# 1. build
docker build -t cryptopan:test -f Dockerfile .

# 2. 起容器
mkdir -p /tmp/cpm-test/{secrets,ciphertext,plaintext}
head -c 16 /dev/urandom | xxd -p > /tmp/cpm-test/secrets/master.key
chmod 600 /tmp/cpm-test/secrets/master.key

cat > /tmp/cpm-test/docker-compose.yml <<'EOF'
services:
  cryptopan:
    image: cryptopan:test
    container_name: cpm-test
    ports: ["127.0.0.1:8080:8080"]
    volumes:
      - /tmp/cpm-test/secrets/master.key:/run/secrets/master.key:ro
      - /tmp/cpm-test/ciphertext:/ciphertext
      - /tmp/cpm-test/plaintext:/plaintext
    environment:
      - CRYPTOPAN_WEB_BIND=0.0.0.0
    command: ["serve", "--config", "/etc/cryptopan/cryptopan.yaml"]
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/healthz"]
      interval: 5s
      timeout: 3s
      retries: 10
      start_period: 10s
EOF

cd /tmp/cpm-test && docker compose up -d
sleep 10
docker inspect cpm-test --format '{{.State.Health.Status}}'

# 3. 测试
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/

# 4. 清理
cd /tmp/cpm-test && docker compose down
```

## Go 开发（不碰 Docker）

```bash
# 编译
make go-build

# 运行（本地，需要 master.key + ciphertext + plaintext）
./cryptopan serve --config deploy/docker/cryptopan.yaml

# 单元测试
make go-test
```

## 推送新版本到 GHCR

```bash
# 1. 确保 git 干净
git status

# 2. 打 tag
git tag v0.6.2
git push origin v0.6.2    # ← GitHub Actions 自动 build + 推送

# 或本地 push（需要 GH token）
export GH_TOKEN="ghp_xxxx"
echo $GH_TOKEN | docker login ghcr.io -u jjrex --password-stdin
make push TAG=v0.6.2
```

GitHub Actions CI 触发条件：push `v*` tag，自动构建多架构镜像推 GHCR。

## 调试

```bash
# 容器没起来？
docker logs cpm-test

# 进了容器干啥
docker exec -it cpm-test sh
wget -qO- http://127.0.0.1:8080/healthz
cat /etc/cryptopan/cryptopan.yaml
ls -la /ciphertext/.cpm/
ls -la /tmp/cpm-secrets/
ps aux

# 看 entrypoint 日志
docker run --rm -it \
  --entrypoint sh \
  -v /tmp/cpm-test/secrets/master.key:/run/secrets/master.key:ro \
  cryptopan:test -c 'sh -x /usr/local/bin/entrypoint.sh serve --config /etc/cryptopan/cryptopan.yaml'

# rebuild without cache
docker build --no-cache -t cryptopan:test -f Dockerfile .
```
