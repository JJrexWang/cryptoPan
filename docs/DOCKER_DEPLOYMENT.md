# cryptoPan Docker 部署指南

> **v0.5.0+**：cryptoPan 改用标准 Docker 镜像部署。fK fpk 模式已停止维护。
> 一次构建（多架构 linux/amd64 + linux/arm64），多环境自由部署。

## 一、为什么用 Docker

之前用飞牛 fnOS 第三方 fpk（`.fpk`）模式部署，折腾了 v0.2.0 → v0.3.1 共 5 个版本，
最终撞墙：

| fpk 痛点 | Docker 怎么解 |
|---|---|
| fnOS 第三方 fpk 不是完整 root，写不了 `/vol02/1000-1-*` 子目录 | bind mount 直接 mount 任何路径 |
| mount FUSE 需要 `CAP_SYS_ADMIN`，要 sudoers workaround | **v0.4.0 改成 userspace sync 守护进程，不需要 FUSE** |
| `install_callback` 各种 ACL 限制 | 容器内默认 root，独立文件系统 |
| 路径探测 5 路 fallback | compose 文件写死路径 |
| wizard 默认路径要避开各种雷区 | 用户改 `.env` 即可 |

**结论**：标准 Docker 模式**干净、可移植、可维护**。一次镜像构建，Ubuntu / fnOS / 群晖 / 极空间 / 任何 Linux 通吃。

---

## 二、架构

```
┌────────────── host (Ubuntu 26 / fnOS / 群晖 / 任何 Linux) ──────────────┐
│                                                                       │
│  /vol02/1000-1-*/备份盘/cryptopan/                                    │
│    ↑ 这是已挂载的云盘（rclone WebDAV / 任何目录）                      │
│    │                                                                   │
│    │ bind mount:ro → /ciphertext                                      │
│    ▼                                                                   │
│  ┌── docker container (cryptopan:v0.6.1) ────────────────────────┐    │
│  │                                                              │    │
│  │  cryptopan sync /etc/cryptopan/cryptopan.yaml                │    │
│  │    ├─ 监控 /plaintext 的 fsnotify 事件                        │    │
│  │    ├─ 明文 → 密文：XOR 加密写到 /ciphertext/.cpm/blobs/...    │    │
│  │    ├─ 密文 → 明文：从 /ciphertext 解密到 /plaintext           │    │
│  │    └─ 双向同步，mtime-newer-wins 冲突解决                     │    │
│  │                                                              │    │
│  │  /run/secrets/master.key  ←─ bind in  (ro, Docker secret)   │    │
│  │  /ciphertext              ←─ bind in  (ro)                  │    │
│  │  /plaintext               ←─ bind in/out (rw)               │    │
│  └──────────────────────────────────────────────────────────────┘    │
│         │                                                              │
│         │ bind mount:rw → /vol1/@appdata/cryptopan/plaintext          │
│         ▼                                                              │
│  host 上任意进程：                                                     │
│    cat /vol1/@appdata/cryptopan/plaintext/foo.txt  → 明文            │
│    echo hello > /vol1/@appdata/cryptopan/plaintext/bar.txt           │
│         ↓ (fsnotify in container)                                     │
│    container 自动加密写到 /vol02/.../备份盘/cryptopan/.cpm/blobs/    │
└───────────────────────────────────────────────────────────────────────┘
```

**关键点**：容器只是个 long-running 的 `cryptopan sync` 守护进程，**不需要 FUSE 设备、不需要 `CAP_SYS_ADMIN`**。

---

## 三、5 分钟快速上手（Ubuntu）

### 前置条件
- Docker 20.10+（`docker --version`）
- Docker Compose v2（`docker compose version`）
- 已挂载的云盘目录（rclone WebDAV / 任何目录）
- 一个空目录作为明文 vault（host 上要访问明文的位置）

### 部署

```bash
# 1. 创建部署目录
mkdir -p ~/cryptopan && cd ~/cryptopan
mkdir -p secrets

# 2. 生成 master key（如果之前没用过 cryptopan）
head -c 32 /dev/urandom | base64 > secrets/master.key
chmod 600 secrets/master.key
cat secrets/master.key  # 记下来！丢了数据就没了
# 如果是从老版本（v0.1-v0.3 FUSE 模式）迁移，密钥是你之前的 32 hex chars

# 3. 写 .env（改两个路径！）
cat > .env <<'EOF'
CRYPTOPAN_CIPHERTEXT_DIR=/mnt/cloud/webdav-mount/cryptopan
CRYPTOPAN_PLAINTEXT_DIR=/home/jjrex/cryptopan-vault
CRYPTOPAN_KEY_FILE=./secrets/master.key
CRYPTOPAN_LOG_LEVEL=info
EOF

# 4. 拉镜像 + 启动
docker compose pull
docker compose up -d

# 5. 验证
docker compose ps        # 应该显示 healthy
docker compose logs -f   # 看启动日志
ls /home/jjrex/cryptopan-vault  # 明文目录（启动时是空的）

# 6. 测试写入
echo "hello cryptoPan" > /home/jjrex/cryptopan-vault/test.txt
sleep 1
ls /mnt/cloud/webdav-mount/cryptopan/.cpm/blobs/  # 应该出现加密 blob
```

---

## 四、跨平台部署

### 4.1 Ubuntu 26 工作站（一键脚本）

```bash
git clone https://github.com/jjrex/cryptopan.git ~/cryptopan
cd ~/cryptopan
bash deploy/ubuntu.sh
```

`deploy/ubuntu.sh` 会：
1. 创建 `/opt/cryptopan` 目录（compose + secrets 都在这）
2. 拉镜像
3. 启用 systemd 单元（开机自启）
4. 启动容器

之后管理：
```bash
sudo systemctl status cryptopan   # 服务状态
sudo systemctl restart cryptopan  # 重启
sudo journalctl -u cryptopan -f   # 日志
```

### 4.2 飞牛 fnOS（SSH 部署）

fnOS 应用中心**不显示**这个应用（因为不是 fpk），但**标准 docker 镜像可以跑**。
从 Ubuntu 上 SSH 到 fnOS 跑：

```bash
# Ubuntu 这边执行（一行命令）
FNOS_HOST=jjrex@192.168.99.3 bash deploy/fnos.sh
```

`deploy/fnos.sh` 会通过 SSH 在 fnOS 上：
1. 创建 `~/cryptopan/{secrets,data}` 目录
2. 确保 `/dev/fuse` 存在（虽然用不到，但保险起见建上）
3. 生成 master key（如果没有）
4. 验证 docker 可用（fnOS 自带 dockerd）
5. 拉镜像
6. 写 `.env`（路径指向 fnOS 的 `/vol02/.../备份盘/cryptopan` 和 `/vol1/@appdata/cryptopan/vault`）
7. `docker compose up -d`
8. 验证 mount + vault 可访问

**fnOS 上没 systemd，开机自启用：**

```bash
# 方法 A：Docker 自带（推荐）
# compose 里 restart: unless-stopped，fnOS 重启后 SSH 重启一下容器即可

# 方法 B：fnOS 计划任务
# fnOS Web UI → 系统设置 → 计划任务 → 开机启动
# 命令：cd ~/cryptopan && docker compose up -d
```

### 4.3 群晖 / 极空间 / 绿联 / unRAID

1. 在 Container Manager / Docker 应用里选"自定义" / "docker-compose"
2. 复制本项目的 `docker-compose.yml` 和 `.env`
3. 改 `.env` 里的两个路径
4. 上传 `secrets/master.key`（或用容器内 `genkey` 生成）
5. 启动

**所有 NAS 平台用同一个 compose 文件 + 同一个镜像**，只改路径。

---

## 五、配置详解

### 5.1 `.env` 文件

```bash
# 加密源（host 上的云盘目录 / 任何目录）
CRYPTOPAN_CIPHERTEXT_DIR=/mnt/cloud/webdav-mount/cryptopan

# 明文 vault（host 上要看到明文的位置）
CRYPTOPAN_PLAINTEXT_DIR=/home/jjrex/cryptopan-vault

# master key 文件路径（容器内会挂到 /run/secrets/master.key）
CRYPTOPAN_KEY_FILE=./secrets/master.key

# 日志级别
CRYPTOPAN_LOG_LEVEL=info
```

### 5.2 docker-compose.yml

```yaml
version: "3.8"

services:
  cryptopan:
    image: ghcr.io/jjrexwang/cryptopan:v0.6.1
    container_name: cryptopan
    restart: unless-stopped

    volumes:
      # master key（不要用 envvar，会被 ps 看到）
      - ${CRYPTOPAN_KEY_FILE}:/run/secrets/master.key:ro

      # 加密源（云盘挂载的目录，ro 防止容器误写）
      - ${CRYPTOPAN_CIPHERTEXT_DIR}:/ciphertext:ro

      # 明文 vault（rw，host 上要读写）
      - ${CRYPTOPAN_PLAINTEXT_DIR}:/plaintext:rw

    environment:
      - CRYPTOPAN_LOG_LEVEL=${CRYPTOPAN_LOG_LEVEL:-info}

    command: >
      sync
      --config /etc/cryptopan/cryptopan.yaml

    healthcheck:
      test: ["CMD", "cryptopan", "info", "--config", "/etc/cryptopan/cryptopan.yaml"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 10s

    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
```

容器内 `/etc/cryptopan/cryptopan.yaml` 是从镜像自带的，写死容器内的 `/ciphertext` 和 `/plaintext` 路径，
通过环境变量 / 配置文件都不需要改。

### 5.3 容器内 cryptopan.yaml

```yaml
masterKey: "@@FROM_SECRET_FILE@@"   # 容器启动时由 entrypoint 替换
ciphertextDir: "/ciphertext"
plaintextDir:  "/plaintext"
logFile: "/var/log/cryptopan.log"
sync:
  debounceMs: 500
  conflictPolicy: "mtime-newer-wins"
  scanIntervalSeconds: 60
```

`masterKey` 占位在容器启动时被替换成 `/run/secrets/master.key` 的内容，**避免把 key 写进镜像**。

---

## 六、安全考量

### 6.1 Master Key 管理

| 方式 | 安全性 | 推荐 |
|---|---|---|
| Docker secret file（`/run/secrets/`） | 高（不进 envvar、不进镜像） | ✅ |
| 环境变量 `CRYPTOPAN_MASTER_KEY` | 中（`docker inspect` 能看到） | ⚠️ 不推荐 |
| 写进 compose 文件 | 极低 | ❌ |

**推荐**：`secrets/master.key` 文件，chmod 600，gitignore。

### 6.2 加密源挂载 ro

```yaml
- ${CRYPTOPAN_CIPHERTEXT_DIR}:/ciphertext:ro
```

容器内**不能写**密文目录——所有写入明文 vault 的操作都是单向的（plaintext → ciphertext）。
这防的是：万一容器被入侵，攻击者没法直接删密文。

### 6.3 明文 vault 权限

明文 vault 在 host 上是你自己的目录，权限 700 / 750 就够：

```bash
chmod 700 /home/jjrex/cryptopan-vault
```

容器内跑 cryptopan sync 进程时是 root，**可以读写任何 host bind mount 进来的目录**。
如果你想让容器以非 root 跑（防御纵深），需要 `user: "1000:1000"` 配合 host 目录 chown。

### 6.4 日志脱敏

容器日志只记录"加密/解密成功"，**不记录文件内容或 key**。
如果发现 log 里有 key 痕迹，是 bug——请上报。

---

## 七、运维

### 7.1 常用命令

```bash
# 状态
docker compose ps
docker compose logs -f

# 重启
docker compose restart

# 升级镜像
docker compose pull
docker compose up -d

# 卸载
docker compose down

# 验证 FUSE / sync 状态
docker exec cryptopan cryptopan info --config /etc/cryptopan/cryptopan.yaml
```

### 7.2 升级流程

```bash
# 1. 备份 master key 和配置
cp secrets/master.key secrets/master.key.bak
cp .env .env.bak

# 2. 拉新镜像
docker compose pull

# 3. 滚动升级（容器会自动重启）
docker compose up -d

# 4. 验证
docker compose ps
docker compose logs --tail 50
```

### 7.3 故障排查

| 症状 | 原因 | 修法 |
|---|---|---|
| 容器一直 restarting | master key 文件不存在/权限不对 | `chmod 600 secrets/master.key` |
| 容器启动了但 vault 没文件 | ciphertextDir 路径在容器内看不到 | 检查 bind mount 路径在 fnOS 上对容器可见 |
| 写文件不出现密文 blob | sync 守护进程没启动 / log 有错 | `docker compose logs` |
| 读文件返回空 | 密文 .cpm 索引损坏 | `docker exec cryptopan cryptopan info` 看 blob 数量 |
| 性能差 | rclone WebDAV 慢 | 改用本地磁盘当 ciphertextDir |

### 7.4 备份

```bash
# 备份 master key（必须！）
cp secrets/master.key ~/backup/

# 备份密文（如果 ciphertextDir 在云盘，云盘厂商已经存了）
# 如果在本地磁盘，rsync 到另一个盘

# 备份明文 vault（如果想直接备份明文）
rsync -a /home/jjrex/cryptopan-vault/ ~/backup/plaintext-$(date +%F)/
```

---

## 八、跨架构支持

`ghcr.io/jjrexwang/cryptopan:v0.6.1` 镜像同时支持：
- `linux/amd64`（x86_64 NAS、Ubuntu 26、Mac M1/M2 用 Docker Desktop）
- `linux/arm64`（飞牛 fnOS ARM 版、群晖 ARM、绿联 ARM、苹果 M 系列）

Docker 自动拉匹配架构的镜像层，**不需要手动指定**。

---

## 九、从 fpk 模式迁移

如果你之前用过 fpk 模式（v0.2.x / v0.3.x），迁移步骤：

```bash
# 1. 在 host 上找到之前的 master key（一般在 /var/apps/cryptopan/etc/cryptopan.yaml）
ssh jjrex@fnos cat /var/apps/cryptopan/etc/cryptopan.yaml
# 复制 masterKey 字段

# 2. 写进 secrets/master.key
echo "a3f1e8b2c4d6e9f0a1b2c3d4e5f6a7b8" > secrets/master.key
chmod 600 secrets/master.key

# 3. ciphertextDir 指向之前的源目录（一般是 /vol02/.../备份盘/cryptopan）
# 4. plaintextDir 可以指向任何 host 上你想看到明文的位置

# 5. docker compose up -d

# 6. 验证：之前存的加密 blob 应该能解密
docker exec cryptopan cryptopan info --config /etc/cryptopan/cryptopan.yaml
ls /home/jjrex/cryptopan-vault
```

**关键**：master key 和 ciphertextDir 路径必须跟之前一致，否则解不开。

---

## 十、参考

- [README.md](../README.md) - 项目总览、加密方案、威胁模型
- [docs/EXPERIENCE.md](EXPERIENCE.md) - 第 26 节「fpk 死局」+ 第 27 节「Docker 决策」
- [docs/FPK_MIGRATION.md](FPK_MIGRATION.md) - 老 fpk 文档（已 deprecated，仅作迁移参考）
- [docs/DESIGN.md](DESIGN.md) - 文件格式、索引设计
- [docs/RUNBOOK.md](RUNBOOK.md) - 运维手册
---

## 十一、Web UI（v0.6.0+）

cryptoPan 启动 `serve` 子命令时**同时**跑 sync 守护进程 + HTTP server。
Web UI 提供状态监控、文件浏览、上传/下载、删除、rescan 等功能。

### 快速访问

容器默认 expose 8080 端口到 host 的 127.0.0.1:8080：

```
http://127.0.0.1:8080
```

### 页面

| 路径 | 功能 |
|---|---|
| `/` | Dashboard：状态、统计、最近事件 |
| `/browse?path=/` | 目录浏览（面包屑、表格、上传/下载/删除按钮） |
| `/logs?n=100` | 最近 log 事件（默认 100，可加 n=500/2000） |
| `/api/status` | JSON 状态快照（监控用） |
| `/api/info` | JSON 配置信息（不含 master key） |
| `/healthz` | 健康检查（**无需 auth**，Docker healthcheck 用） |

### 截图

```
┌─ Dashboard ──────────────────────────────────────────────┐
│  Daemon: Running    Plaintext: 12 files (3.4 MB)         │
│  Ciphertext: 12 blobs (3.4 MB)   Push/Pull/Del: 8/2/1   │
│                                                         │
│  [ Trigger Rescan ]                                     │
│                                                         │
│  Recent Events:                                         │
│   INFO  starting cryptopan serve ...                    │
│   INFO  pushed hello.txt -> blob a3f1...                │
└─────────────────────────────────────────────────────────┘
```

### 启用 Basic Auth

默认**不启用**auth，但**强制**只能从 localhost 访问（拒绝非 localhost 请求，返回 403）。
要暴露到公网或局域网，必须设 `CRYPTOPAN_WEB_USER` + `CRYPTOPAN_WEB_PASSWORD`：

```bash
# .env
CRYPTOPAN_WEB_BIND=0.0.0.0
CRYPTOPAN_WEB_USER=admin
CRYPTOPAN_WEB_PASSWORD=your-strong-password
```

```bash
# 浏览器打开
http://<host>:8080
# 弹窗输入 user/password
```

**安全要点：**
- ⚠️ **不要**用 `CRYPTOPAN_WEB_PASSWORD=...` 写进 git 跟踪的 .env
- 更好的做法：用 Docker secret（`CRYPTOPAN_WEB_AUTH_FILE=./secrets/web_auth`，内容 `user:password`）
- `/healthz` 始终免 auth（让 Docker healthcheck 不需要密码）
- 认证密码用 `subtle.ConstantTimeCompare` 防 timing attack

### 操作 API（JSON over HTTP）

所有 mutation 操作都用 POST + JSON body：

```bash
# Upload file
curl -X POST -F "file=@./local.txt" "http://localhost:8080/upload?path=/"

# Delete
curl -X POST -H "Content-Type: application/json" \
  -d '{"path":"/subdir/file.txt"}' \
  http://localhost:8080/delete

# Mkdir
curl -X POST -H "Content-Type: application/json" \
  -d '{"path":"/","name":"photos"}' \
  http://localhost:8080/mkdir

# Trigger full rescan
curl -X POST http://localhost:8080/rescan
```

### 架构

`cryptopan serve` 单进程同时跑：
1. **sync 守护进程**（goroutine 1）：监听 fsnotify、双向 sync
2. **HTTP server**（goroutine 2）：net/http，handlers 共享 syncer 的 in-memory 状态

Web UI **不引入新依赖**——只用 Go 标准库 `net/http` + `html/template` + `embed.FS`。
前端是纯 HTML + 一段 CSS（无 JS 框架），交互逻辑用极简 vanilla JS。

**优点**：
- 零额外 binary、零额外容器
- 状态共享（web UI 看到的就是 sync 守护进程的实时状态）
- Docker 镜像大小不变（+2MB net/http 链接）

### 故障排查

| 症状 | 原因 | 修法 |
|---|---|---|
| 容器一直 unhealthy | web UI 没启动 | `docker compose logs cryptopan` 看启动错误 |
| 403 Forbidden | localhost 限制 + 用了 0.0.0.0 bind 但没设 auth | 设 `CRYPTOPAN_WEB_USER` + `CRYPTOPAN_WEB_PASSWORD` |
| 401 Unauthorized | basic auth 失败 | 检查 user/password |
| 看不到日志 | `/healthz` 一直返回 ok 没问题 | web UI 是另一回事，看 `docker compose logs` |
| Upload 后 plaintext 出现但 ciphertext 没 blob | sync 没启 / debounce 没到 | 触发 `/rescan` 或等 500ms |
