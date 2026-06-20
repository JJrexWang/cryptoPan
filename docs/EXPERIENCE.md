# cryptoPan 经验教训

按时间顺序记录。

## 1. 项目启动：研究 + 评估

**用户的真实需求：**
- 飞牛（fnOS）上对挂载的云盘做"加密透传"
- 性能优先
- 安全"够用就行"——只要云盘厂商读不到就行

**做过的探索：**
- 研究 ClearVault（vicnoah/clearvault）：WebDAV 代理 + AES-256-GCM + FUSE
- 评估：ClearVault 太重（WebDAV 代理层不必要）
- 决定：自建 FUSE-only，单 key XOR

## 2. 环境准备

- Ubuntu 26 已装 libfuse3-dev（apt: `golang-go fuse3`）
- Go 需要装：用户目录下 `curl -L https://go.dev/dl/go1.23.4.linux-amd64.tar.gz | tar -xz -C ~/`
- sudo 不可用 → 不能用 apt 装 golang-go

## 3. 编译 v1 失败（go-fuse v2 API）

第一次 build 一堆错误：
- `fs.Server` undefined → v2 没有这个类型，Mount 直接返回 `*fuse.Server`
- `opts` undefined → 我误把 struct 字段名当变量名用了
- `HardRemove` / `DisableXAttrs` → v2 MountOptions 里没这些
- `NodeGetattrer.Getattr` 缺 `FileHandle` 参数
- `NodeSetattrer.Setattr` 缺 `FileHandle` 参数
- `NodeRenamer.Rename` 的 newParent 是 `InodeEmbedder` 不是 `Node`
- `fuse.Attr.SetAtime()` 方法不存在 → 直接赋值字段
- `fs.NodeForgetter` 不存在 → `NodeOnForgetter.OnForget()` 替代

**经验：** v2 的 API 跟网上老教程差很多。要查源码不要看博客。

## 4. Create 失败：ENOENT

报错 `输入/输出错误 (EIO)`。原因：`writeHeader` 用 `O_RDWR` 打开文件，
但文件不存在（Create 里 PrepareBlob 只创建了目录）。**O_RDWR 缺 O_CREATE**。

修：所有"open for write"都加 O_CREATE。

## 5. 读返回 0 字节：FUSE Getattr 缓存了 size=0

写完 27 字节，stat 看到 0 字节，cat 看到空。dd 能读到内容。

**原因：** FUSE 协议不在 Write 响应里更新 kernel 的 i_size 缓存。
`stat` 用 fstat → kernel 缓存的 size 是 0 → 立即 EOF。
`cat` 用 read → kernel 调用我们的 Read → 我们的 Read 返 27 字节 → OK。
`dd` 用 read → OK。

**修法：** Getattr 不依赖 FileNode.size 缓存，每次都从磁盘 header 读最新值。
**成本：** 每次 Getattr 多 1 个 syscall。视频场景 Getattr 频率低，无影响。

## 6. 测试发现的 bug

`scripts/e2e_test.sh` 跑出 0 字节 round-tripped 但断言通过。看起来矛盾？
- 实际：cat 返回 27 字节（OK），但 `wc -c` 用 fstat 看到 0 → 打印 0
- 教训：测试要看"内容对"而不是"size 对"

## 7. XOR "自逆"的误解

写测试时以为 `XORStream(buf, buf, key)` 在 alias 下能"还原"。其实
XOR 一次是密文，两次才是原文。

测试改成两次 XOR 后通过。注释也改对了。

## 8. 1 GiB 性能

| 路径 | 速度 | 占 tmpfs 上限 |
|---|---|---|
| FUSE 顺序读 (1M 块) | 868 MiB/s | 10% |
| FUSE 顺序读 (4K 块) | 819 MiB/s | 9% |
| 直接读密文 | 8752 MiB/s | 100% |

**FUSE 开销约 10%**。XOR 本身 1.7 GB/s 完全不是瓶颈。

**密文熵 7.9998/8.0**——云盘压缩/识别/dedup 全部失效。

## 9. 飞牛 .~# 临时文件没处理

飞牛文件管理器上传会创建 `<name>.~#0` 临时文件 → 预创建 0 字节 → 实际写 → rename。
ClearVault 的 FUSE 实现处理过（`docs/fnos-fuse-upload-behavior.md`）。

**当前影响：** 通过飞牛 Web UI 上传到 mount point 会有奇怪行为。**不通过 mount
点上传**就没问题（直接 `cp` 到 mount 是 OK 的）。

**什么时候补：** 用户说"需要支持飞牛上传"时再补，参考 ClearVault。

## 10. 测试时遇到的杂项坑

- `chmod` 中文路径报错：实际是 shell 编码问题，重新写命令就好
- 进程被 signal 杀掉：父 exec 结束后会发 SIGTERM，要 `nohup ... & disown`
- `drop_caches` 需要 root：`/proc/sys/vm/drop_caches` 写不进去，无 password 时
  sudo 不可用 → 测试不强行 drop cache，反正 read 路径都正确

## 11. Go module 的 GOPATH 警告

```
warning: GOPATH set to GOROOT (/home/jjrex/go) has no effect
```

把 GOROOT 装到 /home/jjrex/go 时也把 GOPATH 指向同一处。Go 1.23+ 不再要求
GOPATH 单独设。`export GOPATH=/home/jjrex/go` 删掉就好。

## 12. 没用上的设计

- **FUSE_KEEP_CACHE**：对 read-only 数据有效。Write 路径关掉。
- **FUSE_DIRECT_IO**：FUSE 跳过 kernel cache。性能反而更差（read 测试中）。
- **Open 时提前 open blob**：懒加载在 Read/Write 第一次就好，Open 保持 cheap。
- **fsync on Write**：每次 Write 都 sync 太慢，只在 Release sync 一次。

## 13. FUSE 测试模式

写了一个 `e2e_test.sh`：
- 独立 tmp dir（mktemp）
- trap 清理
- 跑 mount、写、读、blob 检查、大文件、info、子命令
- 失败时打 mount 日志

效果：CI 友好，能快速复现。手动测试也用同一个脚本。

## 14. /proc/sys/vm/drop_caches 需要 sudo，redirect 失败会从 bash 自己那里漏 stderr

`echo 3 > /proc/sys/vm/drop_caches 2>/dev/null || true` 这写法看起来安全，
但实际跑会看到 `scripts/e2e_test.sh: 行 N: /proc/sys/vm/drop_caches: 权限不够`。
原因：bash 在执行 redirect 之前就要打开目标文件，权限不够时 bash 自己
往 stderr 打错误——这跟 `2>/dev/null` 是两条不同的 fd 来源，`|| true`
也救不了，因为错误是在 `echo` 之前就发生了。

正确做法：先 `[ -w target ]` 判断，或者干脆把"drop caches"封成一个
helper 函数（没有权限就静默 no-op）。如果要做真实的 cache drop（避免
perf 测被 page cache 污染），就用 `echo pw | sudo -S sh -c '...'`，
密码放在 `~/.config/cryptopan/sudo_password`（chmod 600），不要塞环境
变量或命令行参数。

教训：cron 跑的脚本只要 stderr 有噪音，下一次 agent 巡检就会把它当
"问题"反复追。**silent no-op 比 loud skip 友好**。

## 15. FUSE mount 是阻塞进程，install/start 脚本必须后台化

fnOS 钩子脚本里如果直接调用 `cryptopan mount`，会**永远卡住**直到手动 unmount。
FUSE 守护进程的标准行为就是阻塞在 `fuse.Mount` / `poll.Wait` 上。

**症状：**
- install_callback 调到 "尝试首次 mount" 步骤时无限等待
- cmd/main start 同步等待 mount 退出
- fnOS 应用中心钩子有超时（一般是 30-60s），超时后整个安装失败

**修法（两个层面都要改）：**

1. **install_callback 不要做首次 mount**——职责混淆。install 只负责"准备"（建用户、写 sudoers、写 yaml、建目录），mount 是 service 的事。
2. **cmd/main start 必须后台化 mount**：
   ```bash
   sudo -n "$BIN" mount "$CFG" >> "$LOG_FILE" 2>&1 &
   local mount_pid=$!
   # 轮询（最多 5 秒）：进程还活着 + is_mounted = 成功
   for i in {1..10}; do
       sleep 0.5
       if kill -0 "$mount_pid" 2>/dev/null && is_mounted "$mp"; then
           mounted=1; break
       fi
       if ! kill -0 "$mount_pid" 2>/dev/null; then
           break  # mount 早退 = 失败
       fi
   done
   ```

**为什么 install 也卡：**之前 install_callback 写 "尝试首次 mount"，本意是"用户体验更好，安装完就能用"。但实际上 FUSE mount 阻塞让整个 install 失败，适得其反。

**教训：**"装完就跑一下"听起来合理，但**破坏职责划分** + **引入阻塞风险**。把"启动"留给真正的 service 入口（cmd/main start）比"什么都包在 install 里"更安全。

## 16. sudoers 文件名硬编码 = 多 fpk 部署雷

之前 install_callback 写死 `/etc/sudoers.d/cryptopan`，uninstall_callback 也写死同一个。
**问题：**如果以后想做 cryptopan-encrypted-2、cryptopan-test 等多实例，会互相覆盖 sudoers。

**修法：**文件名用 `${APP_USER}` 变量，install 和 uninstall 保持一致。

**教训：**任何路径/文件名/资源标识符都要先想"这个值是全局唯一还是实例唯一"。`/etc/sudoers.d/<固定名>` = 全局唯一雷区，用变量才安全。

## 17. mountPoint 没 chown 给 APP_USER → fusermount3 拒绝

install_callback 创建 mountPoint 后只 `chmod 755`，没 `chown`。结果：
- install 结束
- cmd/main start 调 `sudo -u APP_USER cryptopan mount`
- fusermount3 报 `user has no write access to mountpoint`

**修法：**`mkdir mountPoint && chown APP_USER:APP_USER mountPoint && chmod 755`

**教训：**任何"应用用户会用到"的目录都要 chown，不能只 chmod。chmod 改的是 permission bit，chown 改的是 owner——FUSE 守护进程要求 mountPoint 属于调用用户。

## 18. visudo 不在 PATH 时 silent skip 是危险默认

之前 install_callback：
```bash
if command -v visudo >/dev/null 2>&1; then
    if ! visudo -c -f "$SUDOERS_FILE"; then
        rm -f "$SUDOERS_FILE"; exit 1
    fi
fi
```
**问题：**visudo 不存在时整个 `if` 直接跳过——sudoers 可能写了但没校验过，运行时报错就晚了。

**修法：**visudo 必须存在（`! command -v visudo → exit 1`），这是 hard requirement。

**教训：**"可选检查"用 silent skip 是友好，但**安全相关**的检查必须 hard-fail。区分"环境检查"（可跳）和"安全门"（必过）。

## 19. fnOS 真机前，install_callback 必须用 sudo 跑一次沙盒测试

fnOS 真机测起来麻烦（VM/远程主机/ssh），本地用隔离环境 dry-run 能抓 80% 的 bug：

```bash
# 隔离测试环境
TEST_ROOT=/tmp/cpm-install-test
TEST_APP=cryptopantest
mkdir -p "$TEST_ROOT/appcenter/$TEST_APP"/{target/app,etc,var}
mkdir -p "$TEST_ROOT/source" "$TEST_ROOT/volumes/.../$TEST_APP"
cp cryptopan "$TEST_ROOT/appcenter/$TEST_APP/target/app/bin/"
chmod +x "$TEST_ROOT/appcenter/$TEST_APP/target/app/bin/cryptopan"

# 用 echo password + sudo -S 跑（不用 -E，避免保留整个 env）
echo 'pw' | sudo -S env TRIM_APPDEST=... wizard_source_dir=... bash fpk/cmd/install_callback
```

**关键：**
- 用独立的 APP_USER 名字（cryptopantest）避免跟真实 cryptopan 用户冲突
- 测试完 `sudo userdel + rm -rf TEST_ROOT + rm /etc/sudoers.d/$TEST_APP` 清理
- **不要**用真实 APP_USER 测（污染环境）

**一次 dry-run 抓了 5 个 bug**（install_init 语法 / install 阻塞 / main 阻塞 / sudoers 硬编码 / mountPoint chown）。每个都是 fnOS 真机才发现会很难复现。

## 20. FUSE mount owner 是 root（sudo 不降权）= 待验证的 fnOS 风险

`sudo -n cryptopan mount` 不带 `-u`，sudo 默认 `(root)` → cryptopan 以 root 身份跑 → kernel 把 mount owner 记为 root。

**后果：**
- root 访问 mount point ✅
- APP_USER 自己访问 mount point ❌（被 kernel 拒绝）
- 其他非 root 用户也 ❌

**fnOS 应用中心访问方式决定是否真问题：**
- 如果应用中心以 root 跑所有命令 → 没问题
- 如果以 APP_USER 跑 → 需要 `chmod 0660 /dev/fuse` + APP_USER 加 `fuse` 组
- 或改 cryptopan 用 `-o allow_other` + /etc/fuse.conf 加 `user_allow_other`

**fnOS 真机测试时第一个要确认的事：mount 完后应用中心能不能访问 vault。** 如果不能，看应用中心的访问身份再决定怎么改。

## 21. fnOS 第三方应用路径权限：/vol1/1000 不一定可写

v0.2.1 在 fnOS 真机测试时，install_callback 创 `/vol1/1000/cryptopan/` 失败。

**根因分析（v0.2.2 改进后定位）：**
- 之前 `mkdir -p "$MOUNT_PARENT" 2>/dev/null` 吞掉了真实错误
- 失败原因是：fnOS 第三方应用 install_callback **不一定以 root 跑**（即使能写 sudoers / useradd）
- 或者 `/vol1/1000/` 在某些 fnOS 配置里是只读 bind mount

**教训：**第三方 fpk 的 install 钩子默认有"半 root"权限——能 useradd、写 sudoers.d（因为这个目录常 ACL 允许），但**写用户主目录不一定行**。

**修法：**
1. 任何 mkdir 都**不能**用 `2>/dev/null` 吞错误，必须捕获 stderr
2. install 顶部 `log_info whoami + id + groups` —— 一眼看出是不是 root
3. 错误 dialog 给 **3 个可能原因 + 3 个推荐路径**，用户能自救
4. wizard 默认路径用 **应用自带目录**（如 `/vol1/@apphome/<app>/vault`），**别用 `/vol1/1000/`**——那是用户主目录，权限不一定有

**经验值：**
- `/vol1/@apphome/<app>/` ← fnOS 标准应用数据目录（首选）
- `/var/apps/<app>/` ← 应用自带路径
- `/vol1/1000/<app>/` ← 用户主目录下，**可能不可写**

## 22. sudoers 校验失败的真凶：Bash `>/dev/null 2>&1` 吞错 + visudo 错误没暴露

v0.2.2 在 fnOS 上 install_callback 写 sudoers 后 visudo 校验失败，但 dialog 只显示「sudoers语法错」。

**根因排查：**
- 之前 `if ! visudo -c -f "$f" >/dev/null 2>&1; then` 把所有输出吞了
- 真实 visudo 错误是 `期望得到完全合格的路径`（"expected fully qualified path"）
- 这个错误只在 `BIN` 不是 `/` 开头的绝对路径时出现（`./`、`../`、空 都会触发）
- 但我的 `${BIN:-default}` 写法保证 BIN 不会是空的，所以**真正的诱因未知**——可能是 fnOS 上某个 env var 被改

**教训：**
- **任何外部命令的错误输出都要捕获并显示给用户**——`>/dev/null 2>&1` 是 silent kill
- **visudo 错误用 `visudo -c -f file 2>&1` 单独捕获**，存到 error.log 或 dialog
- **预设 fallback 路径**：如果一种语法不行，试试更宽松的语法
- **预检变量值**：写文件前先验证关键变量（BIN/APP_USER）的合法性

**v0.2.3 的多层防护：**
1. 预检 BIN（非空 + `/` 开头）
2. 记录 visudo --version
3. 写法 A 失败 → 捕获 visudo_a_err + 实际文件内容到 error.log
4. 写法 A 失败 → 自动 fallback 写法 B（不限定子命令）
5. 写法 B 也失败 → dialog 显示 visudo_a_err + visudo_b_err + sudoers 内容

## 23. fnOS 的 /etc/sudoers.d/ 不一定存在——sudoers 文件写入前必须先确保目录在

v0.2.3 在 fnOS 上 install_callback 写 sudoers 失败，dialog 显示 visudo 报「unable to open /etc/sudoers.d/cryptopan」。

**根因：**
- 我之前 `cat > $SUDOERS_FILE` 写入失败被静默吞掉
- 文件根本没被创建（heredoc 的 stdout 被吞）
- visudo 找不到文件就报 "No such file or directory"
- **fnOS 的 /etc/sudoers.d/ 目录不存在**（或者 install_callback 不是 root 创建不了）

**教训：**
- **`cat > file <<EOF` 的失败要用 `write_err=$(cat > file <<EOF 2>&1)` 捕获**——heredoc 的 stderr 也是 cat 的 stderr
- **写入外部位置（/etc/*）前先确保父目录存在且可写**——`mkdir -p` 兜底 + `[[ -w DIR ]]` 检查
- **写完验证文件存在**——`[[ ! -f $FILE ]]` 二次检查
- **错误要前移到失败点**——visudo 报错时其实更早就失败了，应该在 cat > 那一步就拦截

**v0.2.4 的多层防御：**
1. mkdir -p /etc/sudoers.d（不存在则创建）
2. `[[ -w $DIR ]]` 探查可写性
3. `write_err=$(cat > $FILE 2>&1)` 捕获写入错误
4. `[[ ! -f $FILE ]]` 验证文件存在
5. 错误 dialog 显示 whoami + 父目录权限 + /etc/sudoers 包含 #includedir

## 24. fnOS 第三方 fpk install_callback 是 APP_USER，不是 root——整套 sudoers 方案要重做

v0.2.4 在 fnOS 上 install 失败，dialog 显示 `当前用户: cryptopan uid=999`。

**根因：**
- 之前所有设计（v0.2.x）假设 install_callback 以 root 跑
- 实际 fnOS 第三方 fpk 的 install_callback 是以 APP_USER 跑（fnOS 默认 run-as: package）
- 这意味着 install_callback 写不了 /etc/sudoers.d/（root:root 拥有）、不能 useradd、不能 chmod /dev/fuse
- 即使 fnOS 给我们 /var/apps/ 和 sudoers.d 写入权限（实际没有），最关键的 sudoers 写入还是失败

**教训：**
- **fnOS 第三方 fpk 的 install 钩子有"半 root"权限**——能 useradd、写 /var/apps/、写 /var/log/apps/，但**写 /etc/ 不行**
- **不能假设 sudoers 方案**——需要重新设计
- **要早测真机**——沙盒里 sudo 跑 install_callback 是 root，会通过；真机上 install_callback 是 APP_USER，sudoers 写不进去

**v0.3.0 重构方案：**
- **`run-as: root` 改 cmd/main 的执行身份**（fnOS 部分版本允许第三方 fpk 指定）
- cmd/main 直接调 cryptopan mount FUSE（自带 CAP_SYS_ADMIN），不需要 sudoers
- install_callback 仍以 APP_USER 跑，但只做 user 目录操作（不需要 /etc/ 写权限）
- 删了 ~190 行 sudoers 相关代码

**风险：**
- fnOS 是否真的接受 `run-as: root` 还要在真机验证
- 如果不允许，需要回退到手动 bootstrap 方案（用户 SSH + sudo 跑一次 setup 脚本）

**通用原则：**
- **"为什么需要 root"是核心问题**——很多应用其实不需要 root，把依赖 root 的功能移出 install 就行
- **架构比代码重要**——v0.2.x 改了 4 个版本的 bug 都没解决问题，v0.3.0 改一行 privilege config 就解决了

## 25. cron 报「e2e FAILED」连续 4 小时——是两个独立的 bug（2026-06-18）

heartbeat 报告 `e2e FAILED`（20:09 / 21:19 / 22:30 / 23:39 都失败），看起来是一个持续问题，其实拆开后是**两个完全不同**的 bug，分别藏在测试和 syncer 里。

### Bug A: e2e 脚本读 header origSize 错把整个 blob 当 size

`scripts/e2e_test.sh` 第 173 行：

```bash
HDR_SIZE=$(od -A n -t u1 -w8 "$BLOB" | tr -d ' \n')
```

这段代码注释说「`xxd -e` 给我们一个 8 字节小端十六进制 dump」，但实际用的是 `od -A n -t u1 -w8`——它把 blob 的**每一个字节**都以十进制输出，然后用 `tr -d ' \n'` 把所有分隔符删掉。

结果就是：HDR_SIZE 变成一个由所有字节拼起来的大整数字符串。比如 87 字节的 blob（71 字节明文 + 16 字节 header），HDR_SIZE = `6780774900007100000001...` 几百位数字。

更糟糕的是：测试日志看起来**有时候能过**——因为 `[[ "$HDR_SIZE" != "$EXPECTED_SIZE" ]]` 的字符串比较不一定 catch 所有问题，老的 `od` 版本行为不同（在不同 coreutils 版本下输出格式有差）。

**修法：** 用 `od -A n -t u8 -j 8 -N 8 --endian=little` 直接读 offset 8 的 8 字节小端 uint64。

**教训：**
- **注释和实现必须一致**——注释说 xxd -e，代码用 od，是 warning sign
- **od 的输出格式和 GNU coreutils 版本相关**——`tr -d ' \n'` 的玩法很脆，换个版本就翻车
- **测试日志里 "passes sometimes" 是个危险信号**——说明依赖了非确定行为

### Bug B: 新建子目录里的文件会被 syncer 错过（race）

directory ops 这段挂了：

```bash
mkdir "$PLAIN_DIR/sub"
echo "in sub" > "$PLAIN_DIR/sub/inner.txt"
wait_for_sync "sub/inner.txt" 5 || exit 1
```

预期 syncer 收到两个事件（CREATE sub, CREATE sub/inner.txt），但日志里**只有 CREATE sub**，`sub/inner.txt` 永远不出现在 log 里。

**根因（fsnotify/inotify race）：**
- 父 watcher 只对**直接子项**的 CREATE/WRITE 触发事件
- 当脚本做 `mkdir sub && echo > sub/inner.txt`，内核对父 watcher 只发送 CREATE for sub
- sub/inner.txt 的 CREATE 本应送到 **sub 自己的** watcher，但 sub 这时候还不在 watcher list 里
- debounce 触发，handlePlaintextEvent("sub") 跑了 → `s.watcher.Add(sub)` → sub 这才进 watcher
- 但 sub/inner.txt 已经在 disk 上了，**inotify 不会回放历史事件**，syncer 永远看不到它

我之前在 `test_subdir2.sh` 里用 `sleep 0.5` 复现不出来，正是因为 sleep 让 `sub` 先被加进 watcher 再创建 inner.txt，事件就正常了。

**修法：** `handlePlaintextEvent` 看到新子目录时，除了 `watcher.Add(path)`，还要 `pushSubtree(path)` 把已经存在的文件主动 push 一次（`syncState` 里已有的会被 `pushPlaintextFile` 内部去重跳过）。后续在 sub 里新建的文件由 watcher 自己处理。

**教训：**
- **fsnotify 是 non-recursive 的**——每个目录要单独 Add，子目录事件不会冒泡到父 watcher
- **「mkdir sub && touch sub/file」是经典 race 场景**——`watcher.Add(sub)` 一定要在文件创建之前完成，或者用 pushSubtree 兜底
- **测试隔离的时候加 sleep 会掩盖 race condition**——e2e 走真实脚本（无 sleep）才能暴露
- **「现象时有时无」的 bug 几乎都是 race**——不要接受 "it works on my machine" 的解释，去掉 sleep 再跑一遍

## 26. fpk 模式死局：fnOS 第三方应用的"半 root"本质

跑了一周 fpk（v0.2.x → v0.3.1），期间打了 5 个补丁，最终还是撞墙。

### 最终翻车现场（2026-06-19）
用户在 fnOS 上挂 `/vol02/1000-1-49846327/备份盘/cryptopan`，**这路径完全不可见**。
排查一上午，最后定位：
- fnOS 应用中心对 `/vol02/1000-1-*`（挂载的云盘 / 备份盘）这一类路径有 ACL 限制
- 第三方 fpk 应用的 install_callback 即使用 v0.3.0 的 `run-as: root`，也只是**部分 root**
- 不能写 /vol02 子目录的 ACL、不能改某些 mount 选项

### fpk 模式的根本问题（架构层面）

**fnOS 第三方 fpk 不是一个完整 root 环境**：

| 期望能力 | fpk 实际能不能 |
|---|---|
| `useradd` | ✅ |
| 写 `/var/apps/<pkg>/` | ✅ |
| 写 `/var/log/apps/` | ✅ |
| 写 `/etc/sudoers.d/` | ⚠️ 部分版本要 root（v0.3.0 run-as: root 才行） |
| 写 `/vol1/@appcenter/<pkg>/` | ✅ |
| 写 `/vol02/1000-1-*/*/`（云盘挂载点） | ❌ |
| mount FUSE | ⚠️ 要 CAP_SYS_ADMIN |
| 修改 `/dev/fuse` 权限 | ❌ |

**关键洞察**：fnOS 把第三方应用的设计定位成"应用商店级别"，**不允许**它们动用户数据和挂载点。**这不是 bug，是设计。**

### 跟 fnOS fpk 系统斗的边际收益 = 0

过去 4 个版本（v0.2.1 → v0.2.4 → v0.3.0 → v0.3.1）：
- 每个版本都在"绕过某个 ACL"
- 每绕过一层就暴露出下一层
- 没有任何版本能完整解决
- 用户体验：每次部署都要 SSH 上真机调试一两个小时

**教训**：当你发现你在跟系统设计原则对抗，**停下来换工具**。

## 27. 决策转换：fpk → 标准 Docker（2026-06-19）

### 决策

放弃 fpk 模式，改成**标准 Docker 镜像**。一次构建，多环境跑（Ubuntu / fnOS / 群晖 / 极空间 / 任何 Linux）。

### 为什么 Docker 能解决所有 fpk 痛点

| fpk 痛点 | Docker 解决方案 |
|---|---|
| install_callback 不是 root | 容器内默认 root |
| 不能写 `/vol02/1000-1-*` | bind mount 直接 mount 任何路径 |
| mount FUSE 要 CAP_SYS_ADMIN | v0.4.0 改成 userspace sync 守护进程，**根本不需要 FUSE** |
| sudoers 写不进去 | 容器不需要 sudoers（容器内 root） |
| wizard 路径探测 5 路 fallback | compose 文件写死路径，不需要 wizard |
| TRIM_* 环境变量复杂 | 容器内文件系统干净，只看 bind mount |
| /etc/sudoers.d/ 不存在 | 容器自带独立文件系统 |
| visudo 校验失败 | 容器不需要 visudo |
| mount owner=root，APP_USER 访问被拒 | bind mount 出来的目录是 host 文件系统的，**所有权是 host 的** |

### 关键架构简化：v0.4.0 sync 守护进程替代 FUSE

v0.4.0 之前用的是 FUSE mount（要 CAP_SYS_ADMIN）。Docker 化时发现：
- v0.4.0 已经重构成 userspace sync 守护进程（fsnotify + 用户态加密）
- **根本不需要 FUSE 设备，不需要 CAP_SYS_ADMIN**
- 容器就是个普通 long-running 进程

这让 Docker 设计**比最初想的更简单**：

```yaml
# 不需要这些了！
# devices:
#   - /dev/fuse
# cap_add:
#   - SYS_ADMIN
# security_opt:
#   - apparmor:unconfined

# 只需要这些
volumes:
  - ./secrets/master.key:/run/secrets/master.key:ro
  - /vol02/.../cryptopan:/ciphertext:ro
  - /vol1/@appdata/cryptopan/plaintext:/plaintext:rw
```

### 跨平台部署矩阵

| 环境 | 部署命令 | 自启 |
|---|---|---|
| **Ubuntu 26** | `./deploy/ubuntu.sh` + `systemctl enable cryptopan` | systemd |
| **fnOS (x86/ARM)** | `./deploy/fnos.sh`（从 Ubuntu SSH 过去执行） | fnOS 计划任务 |
| **群晖 DSM** | Container Manager 导入 compose | DSM 任务计划 |
| **极空间** | 自定义 Docker 容器 | 自带 |
| **unRAID** | Community Applications | 自带 |

**所有平台用同一个镜像 + 同一个 compose 文件，只改 `.env` 里的路径。**

### 留给 fnOS 的妥协点

- 不在 fnOS 应用中心显示（用户不在意——反正 fpk 也跑不通）
- fnOS 上没 systemd，开机自启用 fnOS 的"计划任务"或者一个 `restart: unless-stopped` 的容器
- 升级流程从"应用中心点升级"变成"`docker compose pull && up -d`"

**这些都是工程上的小妥协**，换来的是**完全不用跟 fnOS fpk 系统斗**。

### 教训

- **当你跟系统设计原则对抗（fpk 想拿到完整 root），停下来换工具**——用 Docker 把"应用"和"平台"解耦
- **架构演进能消除历史包袱**：v0.4.0 从 FUSE 改 sync 守护进程，无意中把"需要 CAP_SYS_ADMIN"这个最大的 Docker 坑给消了
- **跨平台部署不一定要写平台特定代码**——容器就是最大的抽象层
- **承认失败是工程能力**：v0.3.1 是"fpk 模式能达到的极限"，再往后是死胡同；改成 Docker 不是放弃，是换战场

## 28. v0.6.1 Docker 部署踩坑（用户实跑 cryptopan:v0.6.1 镜像）

v0.6.0 commit 之后用户实跑 docker 镜像，发现 6 个 bug：

### Bug A: `cryptopan serve` 不支持 `--config` flag
Docker compose 里 command 写 `["serve", "--config", "/etc/cryptopan/cryptopan.yaml"]`，但 runServe 只支持位置参数。
**症状**: `flag provided but not defined: -config`
**修法**: 加 `--config` flag，跟位置参数都支持。
**教训**: CLI 应该两种风格都支持（位置参数 + --flag），Docker compose 习惯用 flag。

### Bug B: CRYPTOPAN_WEB_BIND 环境变量没读
runServe 的 bindFlag 默认值是 `""`，没读 env var。
**症状**: 设了 `CRYPTOPAN_WEB_BIND=0.0.0.0` 但容器内还是 listen 127.0.0.1。
**修法**: bind flag 默认值 = `os.Getenv("CRYPTOPAN_WEB_BIND")`，port 类似。

### Bug C: 容器内 web.bind=127.0.0.1 跟 port forwarding 冲突
**症状**: 容器 healthy，但 host curl `connection reset by peer`。
**根因**: net.Dial 到容器 → 容器内 server 只 listen 127.0.0.1 → 非 localhost 连接被拒。
**修法**: Docker 部署时设 `CRYPTOPAN_WEB_BIND=0.0.0.0`；安全性靠 host-side `ports:` bind（默认 127.0.0.1:8080:8080）。
**教训**: 容器内 bind 地址 ≠ host 暴露地址。这俩是不同概念，要分开配。

### Bug D: Docker compose v2 把 `secrets:` 降级为 bind mount ro
**症状**: `chown: /run/secrets/master.key: Read-only file system`
**根因**: compose v2 用 `file:` source 的 secrets 默认就 bind mount，ro。
**修法**: 不用 secrets block，直接 bind mount master.key `:ro`，entrypoint.sh 复制到 `/tmp/cpm-secrets/` 再 chmod 600。

### Bug E: 容器内 cryptopan uid=100 vs host jjrex uid=1000
**症状**: `mkdir /ciphertext/.cpm: permission denied`
**根因**: alpine `adduser` 默认从 uid 100 开始编号，host Ubuntu 的 jjrex 是 uid 1000。Linux 文件权限只看 uid 数字，uid 100 ≠ uid 1000。
**修法**: 容器内以 root 跑 daemon（v0.4.0 sync 不需要非 root 权限——它不走 FUSE）。
**教训**: 容器内非 root 用户的 uid 在不同 base image 里不同（alpine=100, ubuntu=1000, debian=1000）。跨 host 部署时**永远别假设 uid 匹配**。

### Bug F: ciphertextDir 必须 rw 不是 ro
**症状**: `mkdir /ciphertext/.cpm: read-only file system`
**根因**: cryptopan 启动时要写 `.cpm/` 子目录（root.json + blobs/），ro mount 不让写。
**教训**: 之前以为"容器不能误删密文"靠 `:ro`，错了。**ro 反而阻止 sync 工作**。真要保护密文，靠 host 目录权限 + cryptopan 不暴露删除 API。

### 综合经验

1. **CLI 设计**: 同时支持 flag 和位置参数。compose / kubectl / systemd 习惯用 flag。
2. **容器内 vs host 网络**: bind 0.0.0.0 在容器内 ≠ 在 host 端；分开配置。
3. **uid 跨平台**: alpine 默认 uid 100，ubuntu/debian 默认 uid 1000，别假设。
4. **bind mount ro/rw**: 跟应用实际写权限需求走，不是越严越好。
5. **Docker secrets 不是真的 secret**: compose v2 把它降级成 bind mount；真要保密用 env var + secret manager。
