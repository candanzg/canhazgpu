# 安装部署与使用说明（中文）

canhazgpu 是一套面向**单台共享主机**的协作式 GPU/NPU 预约系统，通过 Redis 协调同一台机器上多个用户对加速卡的占用，避免显存/内存冲突、训练失败和反复排查。支持 NVIDIA、AMD 以及华为昇腾（Ascend）NPU。

> 适用：多人登录同一台多卡服务器、手动跑开发/训练/推理任务，希望互不干扰。
> 不适用：跨集群调度、配额/优先级/抢占等复杂策略（那类需求请用 Kubernetes 等）。

---

## 一、安装部署

### 1. 依赖

| 依赖 | 说明 |
|---|---|
| Go 1.25+ | 仅从源码构建时需要 |
| Redis | 默认监听 `localhost:6379`，用于状态协调 |
| 设备管理工具 | NVIDIA 用 `nvidia-smi`；AMD 用 `amd-smi`（ROCm 5.7+）；昇腾 NPU 用 `npu-smi` |
| `/proc` 或 `ps` | 用于识别进程属主与运行时长 |

### 2. 安装并启动 Redis

Ubuntu / Debian：

```bash
sudo apt update
sudo apt install -y redis-server
sudo systemctl enable --now redis-server
```

CentOS / RHEL / Fedora：

```bash
sudo dnf install -y redis
sudo systemctl enable --now redis
```

macOS：

```bash
brew install redis
brew services start redis
```

用 Docker（无本地 Redis 时最方便）：

```bash
docker run -d --name canhazgpu-redis -p 6379:6379 redis:7-alpine
```

验证：

```bash
redis-cli ping    # 应返回 PONG
# 容器方式：docker exec canhazgpu-redis redis-cli ping
```

### 3. 安装 canhazgpu

方式一：Homebrew（推荐）

```bash
brew tap russellb/canhazgpu
brew install canhazgpu
# 同时安装 canhazgpu、短别名 chg，以及 bash 补全
```

方式二：Go 安装

```bash
go install github.com/russellb/canhazgpu@latest
# 确保 $(go env GOPATH)/bin 在 PATH 中
```

方式三：源码构建

```bash
git clone https://github.com/russellb/canhazgpu.git
cd canhazgpu
make install
# 可选：创建短别名
sudo ln -sf /usr/local/bin/canhazgpu /usr/local/bin/chg
```

方式四：直接构建单文件二进制

```bash
go build -o canhazgpu .
sudo cp canhazgpu /usr/local/bin/
```

### 4. 启用 bash 补全（可选）

```bash
sudo cp autocomplete_canhazgpu.sh /etc/bash_completion.d/
source /etc/bash_completion    # 或重新登录
```

### 5. 初始化设备池（管理员，仅一次）

NVIDIA：

```bash
canhazgpu admin --gpus $(nvidia-smi -L | wc -l)
```

AMD：

```bash
canhazgpu admin --gpus $(amd-smi list --json | jq 'length')
```

昇腾 NPU（数量为**可调度 chip 数**，不是物理卡数）：

```bash
canhazgpu admin --gpus 8 --provider npu
```

不指定 `--provider` 时会自动探测；若同时探测到多个 provider，需用 `--provider` 明确指定。

重新初始化（会清空所有预约，谨慎）：

```bash
canhazgpu admin --gpus 8 --provider npu --force
```

---

## 二、配置

### 配置文件位置（按优先级）

1. `--config` 指定的文件
2. 家目录 `~/.canhazgpu.yaml`
3. 当前目录 `.canhazgpu.yaml`

支持 YAML / JSON / TOML。

### 常用配置示例 `~/.canhazgpu.yaml`

```yaml
redis:
  host: "localhost"
  port: 6379
  db: 0

# 判定「设备被占用」的内存阈值（MB）
memory:
  threshold: 100

booking:
  protection_window: "30m"   # run 预约避开未来该时段内被 booking 占用的卡

run:
  gpus: 1
  timeout: "8h"              # run 任务默认超时
  idle-timeout: "30m"        # 无占用自动释放（0 关闭）

reserve:
  gpus: 1
  duration: "2h"
  idle-timeout: "15m"

report:
  days: 30

web:
  port: 8080
  host: "0.0.0.0"

guard:
  enforce: false
  exclude-users: ["root"]
  exclude-commands: ["Xorg", "nvidia-smi", "amd-smi", "npu-smi", "dcgm-exporter"]
```

### 环境变量

以 `CANHAZGPU_` 为前缀，嵌套用下划线：

```bash
export CANHAZGPU_REDIS_HOST="redis.example.com"
export CANHAZGPU_REDIS_PORT="6380"
export CANHAZGPU_RUN_TIMEOUT="1h"
export CANHAZGPU_MEMORY_THRESHOLD="2048"
```

### 优先级（高 → 低）

命令行参数 > 环境变量 > 配置文件 > 内置默认值。

---

## 三、使用说明

### 1. status —— 先看再动手

```bash
canhazgpu status          # 表格视图
canhazgpu status -v       # 显示进程名（最多两个）
canhazgpu status -vv      # 显示全部进程
canhazgpu status --json   # 机器可读
```

状态含义：

| 状态 | 含义 |
|---|---|
| `AVAILABLE` | 空闲，可预约 |
| `IN_USE` + `RUN` | 有人跑任务，进程结束自动释放 |
| `IN_USE` + `MANUAL` | 有人预约了一段时间 |
| `UNRESERVED` | 未预约就占用，会被排除出分配池并触发 guard |
| `FOREIGN` | 卡已被预约，但上面的进程属于别人 |

### 2. run —— 跑任务（首选）

`run` 自动预约、设置设备可见性环境变量、运行命令、结束自动释放。`--` 用于分隔 canhazgpu 参数与你的命令。

```bash
canhazgpu run --gpus 1 -- python train.py
canhazgpu run --gpus 2 -- python -m torch.distributed.launch --nproc_per_node=2 train.py
canhazgpu run --gpu-ids 2,3 -- python train.py     # 指定卡
canhazgpu run --nonblock --gpus 2 -- python x.py   # 没卡立即失败
canhazgpu run --wait 30m --gpus 4 -- python x.py   # 最多排队 30 分钟
canhazgpu run --gpus 1 -- python                   # 交互式 REPL 也支持
```

常用选项：

| 选项 | 含义 |
|---|---|
| `--gpus N` | 需要的卡数（默认 1） |
| `--gpu-ids 1,3` | 指定卡，会一直等到空出 |
| `--timeout 4h` | 超时自动结束（先 SIGINT 再 SIGKILL） |
| `--wait 1h` | 最多排队 1 小时 |
| `--nonblock` | 无卡立即失败，不排队 |
| `--idle-timeout 30m` | 无占用自动释放（0 关闭） |
| `--note "..."` | 备注，显示在 status 中 |

设备不可用时默认按先来先服务（FCFS）排队，排队中按 Ctrl+C 可退出并移除排队条目。

### 3. reserve —— 交互式/多步骤占用

注意：本版本中 `reserve` **只能由 root 运行，且必须用 `--user` 指定目标用户**。它**不会**自动设置环境变量，需在输出提示后由目标用户自行 export。

```bash
sudo canhazgpu reserve --user alice --gpus 1 --duration 4h
sudo canhazgpu reserve --user alice --gpu-ids 0,2 --duration 2h

# 预约并一步设置环境变量（NVIDIA/AMD）
export CUDA_VISIBLE_DEVICES=$(sudo canhazgpu reserve --user alice --gpus 2 --duration 3h --short)
# 昇腾 NPU 则使用 ASCEND_RT_VISIBLE_DEVICES（见第五节）
```

要点：

- 默认时长 30 分钟，建议总是显式 `--duration`。
- 默认连续 15 分钟无占用会被自动回收（`--idle-timeout`，0 关闭，最大 3 小时）。
- 预约期间会立即清理该卡上其他用户的进程。

### 4. release —— 释放手动预约

```bash
canhazgpu release                  # 释放当前用户所有 manual 预约
canhazgpu release --gpu-ids 0,2    # 精确释放指定卡（对 run 型也有效）
```

脚本中建议用 `--gpu-ids` 精确释放，避免误释放其它预约。

### 5. queue —— 查看排队

```bash
canhazgpu queue
canhazgpu queue --json
```

### 6. schedule —— 未来时段预约（像订会议室）

```bash
canhazgpu schedule                          # 今天
canhazgpu schedule --date tomorrow          # 明天
canhazgpu schedule --days 5                 # 接下来 5 天

sudo canhazgpu reserve --user alice --start 14:00 --end 16:00 --gpus 2 --note "demo"
sudo canhazgpu reserve --user alice --start 'tomorrow 09:30' --duration 4h --gpus 8

canhazgpu schedule --cancel <bookingID>     # 取消自己的预约
```

行为：预约时即选定卡并显示在排期里；到点 booking 激活并**释放当前占用者的预约**（不杀进程）；生效前临时 `run`/`reserve` 会避开即将被预约的卡（默认未来 30 分钟）。

### 7. report —— 使用历史

```bash
canhazgpu report             # 最近 30 天
canhazgpu report --days 7
canhazgpu report --json
```

### 8. violations —— 违规记录

```bash
canhazgpu violations                 # 当前未解决的违规
canhazgpu violations --history       # 已解决的（默认最近 7 天）
canhazgpu violations --history --days 30
canhazgpu violations --json
```

### 9. guard —— 守护进程（托管主机以服务运行）

```bash
canhazgpu guard                 # 持续扫描，警告未预约占用者
canhazgpu guard --once          # 扫描一次（可配 cron）
canhazgpu guard --enforce       # 警告多次后终止进程（SIGINT→SIGTERM→SIGKILL）
canhazgpu guard --enforce --dry-run   # 只报告不真正杀进程
```

常用选项：`--interval`（默认 15s）、`--grace`、`--confirmations`、`--warn-interval`、`--max-warnings`、`--kill-grace`、`--max-kills-per-hour`、`--exclude-users`（默认 root）、`--exclude-commands`、`--channels`、`--log-file`、`--max-tasks-per-user`、`--max-gpus-per-user`、`--task-limit-hours`。

### 10. cancel —— 取消任务

```bash
canhazgpu cancel <taskID>           # 取消自己排队/运行中的任务
canhazgpu cancel <taskID> --force   # 取消他人任务（需权限）
```

任务 ID 见 `queue` / `status` 的 8 位短句柄。

### 11. web —— 实时仪表盘

```bash
canhazgpu web --port 8080 --host 0.0.0.0
canhazgpu web --demo        # 演示模式（模拟数据）
```

页面包含实时设备状态（自动刷新）、排队情况、预约报表等。

> **安全提示**：管理网页**没有认证**。不要长期用 `--host 0.0.0.0` 直接暴露到公网；
> 对外查看请用下面的 SSH 隧道方式，或套一层带认证的反向代理。

#### 外网/远程访问：SSH 隧道（推荐）

服务器侧让 web 只监听本机：

```bash
canhazgpu web --port 8080 --host 127.0.0.1
```

然后在**你自己电脑的终端**（Windows PowerShell / macOS / Linux 均可）建立隧道：

```bash
ssh -N -L 8080:127.0.0.1:8080 <用户名>@<服务器IP>
# 例：ssh -N -L 8080:127.0.0.1:8080 root@192.168.0.158
# SSH 非 22 端口时加 -p：ssh -p 2222 -N -L 8080:127.0.0.1:8080 root@服务器IP
```

> **隧道目标必须写 `127.0.0.1`，不要写 `localhost`。** 部分服务器的 `localhost`
> 会优先解析为 IPv6 `::1`，而 web 只监听 IPv4 `127.0.0.1`，此时会出现
> `channel ... open failed: connect failed: Connection refused`。
> 前面的本地端口和浏览器地址仍可使用 `localhost`。

保持该窗口连接（`-N` 表示只转发、不打开远程 shell，窗口停着不动是正常现象），
本地浏览器打开：

```
http://localhost:8080
```

说明：

- 原理是把**本地 8080** 转发到服务器的 `127.0.0.1:8080`，因此必须在有浏览器的那台电脑上建隧道。
- 本地 8080 被占用时换本地端口，例如 `ssh -N -L 9090:127.0.0.1:8080 root@服务器IP`，再访问 `http://localhost:9090`。
- macOS / Linux 想挂后台可加 `-f`：`ssh -f -N -L 8080:127.0.0.1:8080 root@服务器IP`。
- 关闭隧道窗口即断开；服务器上的 web 进程不受影响，重连隧道即可再次访问。

---

## 四、多机查看（可选）

在配置文件中列出远程主机（SSH 地址，支持 `~/.ssh/config` 别名）后，`status` 可汇总显示：

```yaml
remote_hosts:
  - "gpu01"
  - "user@gpu02.example.com"
```

---

## 五、昇腾 NPU 使用专节

### 初始化

```bash
# --gpus 为可调度 chip 数（多 die 卡每 die 一个）
canhazgpu admin --gpus 8 --provider npu
```

设备 ID 采用 `npu-smi info -m` 中的 **Chip Logic ID**（CANN/torch_npu 识别的设备号）；管理单元 Mcu 不参与调度。

### 环境变量

- `run` 自动设置 **`ASCEND_RT_VISIBLE_DEVICES`**（不是 `CUDA_VISIBLE_DEVICES`）。
- `reserve` 在输出中提示 `export ASCEND_RT_VISIBLE_DEVICES=...`。

```bash
canhazgpu run --gpus 1 -- python train.py
# 或脚本：
export ASCEND_RT_VISIBLE_DEVICES=$(sudo canhazgpu reserve --user alice --gpus 2 --duration 3h --short)
```

### 重要说明（真机实测）

- **空闲内存基线**：昇腾卡即使无进程也常驻约 2~3GB HBM。canhazgpu 会自动扣除该基线再判定空闲，因此空闲卡不会被误判为忙碌。
- **权限**：非 root 运行 `npu-smi info` 可能看不到他人进程，建议 guard 以足够权限运行。
- **阈值**：如仍有个别误判，可调 `--memory-threshold`（单位 MB）。

更多设计与解析细节见 [NPU 支持方案](features-npu.md)。

---

## 六、最佳实践

1. 动手前先 `canhazgpu status`。
2. 一律通过 `run` 或 `reserve` 使用设备；未预约占用会显示 `UNRESERVED` 并触发 guard。
3. 长任务用 `--timeout`，并加 `--note` 说明用途：

   ```bash
   canhazgpu run --gpus 2 --timeout 12h --note "bert-finetune" -- ./train.sh
   ```

4. 批量任务优先 `run`（无需再包 `nohup`，SSH 断开也不受影响）。
5. 脚本用 `--json` 输出做自动化，不要解析表格：

   ```bash
   while ! canhazgpu status --json | jq -e 'any(.[]; .status=="AVAILABLE")' >/dev/null; do sleep 30; done
   canhazgpu run --gpus 1 -- python train.py
   ```

6. 多步骤脚本用精确释放：

   ```bash
   export CUDA_VISIBLE_DEVICES=$(sudo canhazgpu reserve --user "$USER" --gpus 2 --duration 3h --short)
   trap 'canhazgpu release --gpu-ids "$CUDA_VISIBLE_DEVICES"' EXIT
   python preprocess.py && python train.py && python evaluate.py
   ```

---

## 七、常见问题排查

| 现象 | 处理 |
|---|---|
| `Not enough GPUs available` | 先 `status` 再 `queue`；等待或减少请求数量 |
| `failed to connect to Redis` | `redis-cli ping`；确认 Redis 运行及 host/port/db 配置 |
| `provider not initialized` | 先运行 `canhazgpu admin --gpus <N> [--provider ...]` |
| 多个 provider 被探测到 | 用 `--provider nvidia/amd/npu` 明确指定 |
| 命令失败 | 设备会自动释放，检查命令自身输出 |
| 被 guard 警告 | 属于未预约占用；下次先 `run`/`reserve` |
| 卡被 booking 抢占 | 预约到点会释放 reservation，提前与他人沟通 |
| NPU 全部显示忙碌 | 升级到含基线扣除的版本；或调大 `--memory-threshold` |

---

## 八、相关文档

- [快速上手（中文）](quickstart-zh.md)
- [命令总览](commands.md)
- [run 详解](usage-run.md) / [reserve 详解](usage-reserve.md) / [schedule 详解](usage-schedule.md)
- [配置说明](configuration.md)
- [guard 与强制策略](features-guard.md)
- [NPU 支持方案](features-npu.md)
- [故障排查](admin-troubleshooting.md)
