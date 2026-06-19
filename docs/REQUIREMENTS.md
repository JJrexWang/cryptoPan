# cryptoPan 需求文档

## 1. 项目背景

用户在飞牛（fnOS）私有云上挂载了多个云盘（阿里云盘、夸克、115、移动云盘等），
通过 alist / rclone / clouddrive2 统一挂载到本地目录。云盘厂商能看到文件内容、
能做服务端压缩、dedup、转码。某些敏感文件（如个人视频）需要让云盘厂商"看不到
内容"，但用户**不在意国家级攻击者**——只在意云盘厂商的商业行为。

## 2. 功能需求

### 2.1 必须
- [x] 把挂载的云盘目录做"加密透传"（明文 ↔ 密文）
- [x] 飞牛（fnOS）原生支持（实际是 Linux FUSE）
- [x] 性能优先：大文件读写无感
- [x] 文件名混淆（云盘看不到原文件名）
- [x] 文件内容混淆（密文熵 ≥ 7.99 bits/byte）
- [x] 目录结构打散（云盘看不到目录树）
- [x] 单 key 配置（用户自己设定）
- [x] 简单的 CLI：genkey / init / mount / unmount / info

### 2.2 可选（v0.2+）
- [ ] 飞牛 Web UI 直接上传（.~# 临时文件）
- [ ] 写入中 rename 兼容
- [ ] S3 后端
- [ ] 多 mount 共享 vault
- [ ] FPK 打包（fnOS 原生应用）

## 3. 非功能需求

### 3.1 性能
| 指标 | 目标 | 实测 |
|---|---|---|
| 顺序读吞吐 | ≥ 500 MiB/s | **868 MiB/s** |
| 4K 随机读 | ≥ 500 MiB/s | **819 MiB/s** |
| 密文熵 | ≥ 7.9 bits/byte | **7.9998** |
| 启动时间 | < 1s | < 100ms |
| 内存占用 | < 50 MB | ~10 MB |

### 3.2 安全
- **威胁模型：** 云盘厂商（非攻击者）
- **加密：** 单 key XOR（档位 D）
- **不防：** 知道算法的攻击者、暴力破解、篡改

### 3.3 兼容性
- Linux + FUSE 3.x（Ubuntu 26、Debian、fnOS 内核）
- Go 1.23+（仅编译）

## 4. 部署环境

- **开发机：** Ubuntu 26.04 LTS（jjrex-Ubuntu）
- **目标：** 飞牛 fnOS（同样 Linux 内核 + FUSE 3）
- **云盘：** 阿里云盘、夸克、115 等通过 alist 挂载到 /vol1000/cloud/*

## 5. 交付物

- `cryptopan` 二进制（5 MB）
- `cryptopan.yaml` 配置文件
- `README.md` 用户文档
- `docs/DEPLOY.md` 部署指南
- `docs/DESIGN.md` 设计说明
- `docs/EXPERIENCE.md` 经验教训
- `scripts/e2e_test.sh` 端到端测试
- `scripts/perf_test.sh` 性能基准

## 6. 验收标准

- [x] 编译通过：`go build -o cryptopan ./cmd/cryptopan` 无错误
- [x] 单元测试：`go test ./...` 全过
- [x] 端到端：`bash scripts/e2e_test.sh` 全过
- [x] 性能：`bash scripts/perf_test.sh` 顺序读 ≥ 500 MiB/s
- [x] 文档完整：README、DEPLOY、DESIGN、EXPERIENCE 都写
