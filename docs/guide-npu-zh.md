# NPU 安装部署与使用说明（中文）

本文面向华为昇腾（Ascend）NPU 共享服务器，介绍如何安装、初始化并使用 `npu` 命令协调多用户对 NPU 的占用。

`npu` 是 canhazgpu 的软链接别名，与本机 8 张 Ascend 910B4 环境匹配。它通过 Redis 记录预约和队列，通过 `npu-smi` 获取每块芯片的实际占用，在任务结束时自动释放设备。

---

## 一、部署架构

```text
用户命令 npu run / reserve / status
              │
              ▼
        Redis（预约、队列、心跳）
              │
              ▼
        npu-smi（设备数量、HBM、进程、健康状态）
              │
              ▼
        Ascend 910B4 × 8
```

部署完成后：

- `npu status` 查看哪些 NPU 空闲、被谁占用；
- `npu run` 自动预约设备、设置 `ASCEND_RT_VISIBLE_DEVICES`、执行命令并释放设备；
- `npu reserve` 为调试、Notebook 等场景预约一段时间；
- `npu web` 提供实时管理网页。

---

## 二、安装部署

### 第 1 步：确认 NPU 驱动正常

```bash
npu-smi info
```

应能看到全部 NPU，健康状态为 `OK`。本机示例为 8 张 Ascend 910B4。

如果该命令失败，应先修复 NPU 驱动/固件，不要继续初始化设备池。

### 第 2 步：准备 Go 工具链

仅从源码构建时需要 Go 1.25 或更高版本：

```bash
go version
```

本机使用 `/usr/local/go1.26.11`，临时加入 PATH：

```bash
export PATH=/usr/local/go1.26.11/bin:$PATH
export GOPROXY=https://goproxy.cn,direct
```

### 第 3 步：安装并启动 Redis

推荐使用 Docker 运行 Redis。Redis 不需要访问 NPU，因此可显式使用标准 `runc` 运行时：

```bash
docker run -d \
  --name canhazgpu-redis \
  --runtime=runc \
  --restart unless-stopped \
  -p 6379:6379 \
  redis:7-alpine
```

验证：

```bash
docker exec canhazgpu-redis redis-cli ping
# 应返回 PONG
```

`--restart unless-stopped` 可让 Redis 在 Docker 或服务器重启后自动恢复。

### 第 4 步：编译并安装命令

```bash
cd /root/bin/canhazgpu
make install
sudo ln -sf /usr/local/bin/canhazgpu /usr/local/bin/npu
```

安装内容包括：

- 主命令 `/usr/local/bin/canhazgpu`；
- NPU 入口 `/usr/local/bin/npu`；
- bash 补全 `/etc/bash_completion.d/autocomplete_canhazgpu.sh`。

验证：

```bash
npu --version
npu --help
```

重新登录或执行以下命令启用补全：

```bash
source /etc/bash_completion
```

### 第 5 步：初始化 NPU 设备池

```bash
npu admin --gpus 8 --provider npu
```

注意：`--gpus` 是**可调度计算 chip 数**，不一定等于物理卡数。多 die 设备可能一张卡包含多个计算 chip。

设备 ID 使用 `npu-smi info -m` 中的 **Chip Logic ID**。Mcu 等管理芯片不参与分配。

需要重新初始化时：

```bash
npu admin --gpus 8 --provider npu --force
```

> `--force` 会清空现有预约，不要在有任务运行时随意执行。

### 第 6 步：验证部署

```bash
npu status
npu run --gpus 1 -- bash -c 'echo $ASCEND_RT_VISIBLE_DEVICES'
```

预期结果：

- `status` 显示 8 个设备，空闲时为 `AVAILABLE`；
- `run` 输出类似 `Reserved 1 GPU(s): [0]`；
- 环境变量输出类似 `0`；
- 命令结束后设备自动回到 `AVAILABLE`。

---

## 三、配置

### 配置文件

默认读取：

1. `--config` 指定的文件；
2. `~/.canhazgpu.yaml`；
3. 当前目录 `.canhazgpu.yaml`。

虽然命令别名是 `npu`，配置文件名和环境变量前缀仍沿用项目原名。

### 推荐配置 `~/.canhazgpu.yaml`

```yaml
redis:
  host: "localhost"
  port: 6379
  db: 0

memory:
  threshold: 100

booking:
  protection_window: "30m"

run:
  gpus: 1
  timeout: "8h"
  idle-timeout: "30m"

reserve:
  gpus: 1
  duration: "2h"
  idle-timeout: "15m"

report:
  days: 30

web:
  host: "127.0.0.1"
  port: 8080

guard:
  enforce: false
  exclude-users: ["root"]
  exclude-commands: ["npu-smi", "dcgm-exporter"]
```

### 环境变量

```bash
export CANHAZGPU_REDIS_HOST="localhost"
export CANHAZGPU_REDIS_PORT="6379"
export CANHAZGPU_RUN_TIMEOUT="8h"
export CANHAZGPU_MEMORY_THRESHOLD="100"
```

优先级：**命令行参数 > 环境变量 > 配置文件 > 内置默认值**。

---

## 四、日常使用

### 1. 查看设备状态

```bash
npu status          # 表格视图
npu status -v       # 显示进程名
npu status -vv      # 显示更多进程信息
npu status --json   # 供脚本使用
```

常见状态：

| 状态 | 含义 |
|---|---|
| `AVAILABLE` | 空闲，可预约 |
| `IN_USE / RUN` | 正在执行任务，命令结束后自动释放 |
| `IN_USE / MANUAL` | 手动预约，到期或释放后回收 |
| `UNRESERVED` | 未预约就使用 NPU，会被排除出分配池 |
| `FOREIGN` | 设备已有预约，但上面的进程属于其他用户 |

### 2. 执行训练或推理任务

```bash
npu run --gpus 1 -- python train.py
npu run --gpus 2 -- python train.py
npu run --gpu-ids 2,3 -- python train.py
```

`run` 会自动：

1. 检查真实设备占用；
2. 预约 NPU；
3. 设置 `ASCEND_RT_VISIBLE_DEVICES`；
4. 执行命令；
5. 维持心跳；
6. 在命令结束或异常退出后释放设备。

常用参数：

| 参数 | 说明 |
|---|---|
| `--gpus N` | 需要的设备数，默认 1 |
| `--gpu-ids 1,3` | 指定设备 ID |
| `--timeout 8h` | 超时后结束任务 |
| `--wait 30m` | 最多排队 30 分钟 |
| `--nonblock` | 无空闲设备时立即失败 |
| `--idle-timeout 30m` | 持续无占用后自动释放，0 为关闭 |
| `--note "说明"` | 给任务添加备注 |

长任务示例：

```bash
npu run --gpus 2 --timeout 12h --note "模型微调" -- python train.py
```

设备繁忙时默认按先来先服务排队。排队中按 Ctrl+C 可退出并移除自己的排队条目。

### 3. 手动预约设备

当前版本的 `reserve` 需要 root 执行，并通过 `--user` 指定目标用户：

```bash
sudo npu reserve --user alice --gpus 1 --duration 4h
sudo npu reserve --user alice --gpu-ids 0,2 --duration 2h
```

`reserve` 不会替目标用户设置环境变量，目标用户应按输出提示执行：

```bash
export ASCEND_RT_VISIBLE_DEVICES=0,2
```

脚本中可一步完成预约和设置：

```bash
export ASCEND_RT_VISIBLE_DEVICES=$(sudo npu reserve --user "$USER" --gpus 2 --duration 3h --short)
```

建议显式指定时长和闲置回收时间：

```bash
sudo npu reserve --user alice --gpus 1 --duration 2h --idle-timeout 30m --note "调试"
```

### 4. 释放预约

```bash
npu release                  # 释放当前用户所有 manual 预约
npu release --gpu-ids 0,2    # 精确释放指定设备
```

脚本建议使用 `--gpu-ids` 精确释放：

```bash
export ASCEND_RT_VISIBLE_DEVICES=$(sudo npu reserve --user "$USER" --gpus 2 --duration 3h --short)
trap 'npu release --gpu-ids "$ASCEND_RT_VISIBLE_DEVICES"' EXIT
python preprocess.py
python train.py
python evaluate.py
```

### 5. 查看和取消排队任务

```bash
npu queue
npu queue --json
npu cancel <taskID>
```

取消他人的任务需要：

```bash
npu cancel <taskID> --force
```

### 6. 预约未来时段

```bash
sudo npu reserve --user alice --start 14:00 --end 16:00 --gpus 2 --note "演示"
sudo npu reserve --user alice --start 'tomorrow 09:30' --duration 4h --gpus 8
```

查看排期：

```bash
npu schedule
npu schedule --date tomorrow
npu schedule --days 5
npu schedule --json
```

取消预约：

```bash
npu schedule --cancel <bookingID>
```

booking 到点后会激活预约并释放当前占用者的 reservation，但不会直接杀掉其进程。安排会抢占他人设备的预约前，应提前沟通。

### 7. 使用报表与违规记录

```bash
npu report --days 7
npu report --json
npu violations
npu violations --history --days 30
```

### 8. 守护进程

```bash
npu guard                 # 持续检查未预约占用
npu guard --once          # 只检查一次
npu guard --enforce       # 警告达到上限后终止违规进程
npu guard --enforce --dry-run  # 只报告，不实际终止
```

生产环境建议先以默认非强制模式运行，确认告警和识别结果后再考虑 `--enforce`。

---

## 五、管理网页与外网访问

启动网页并只监听本机：

```bash
npu web --host 127.0.0.1 --port 8080
```

网页提供实时设备状态、排队情况和预约报表。

> 网页没有认证，不建议直接通过 `--host 0.0.0.0` 暴露到公网。

### 使用 SSH 隧道访问

在**你自己的电脑**上执行：

```bash
ssh -N -L 8080:127.0.0.1:8080 root@<服务器IP>
```

> **隧道目标必须写 `127.0.0.1`，不要写 `localhost`。** 部分服务器的 `localhost`
> 会优先解析为 IPv6 `::1`，而 web 只监听 IPv4 `127.0.0.1`，否则会出现
> `channel ... open failed: connect failed: Connection refused`。
> 前面的本地端口和浏览器地址仍可使用 `localhost`。

保持窗口连接，然后本地浏览器访问：

```text
http://localhost:8080
```

如果本地 8080 已被占用：

```bash
ssh -N -L 9090:127.0.0.1:8080 root@<服务器IP>
```

此时访问 `http://localhost:9090`。

---

## 六、Docker 容器中使用 NPU

宿主机直接执行 `npu run` 不依赖 Ascend Docker Runtime。只有需要在 Docker 容器里使用 NPU 时，才需要该插件。

验证容器内设备：

```bash
docker run --rm \
  --runtime=ascend \
  -e ASCEND_VISIBLE_DEVICES=0 \
  <包含昇腾驱动运行环境的镜像> \
  npu-smi info
```

注意两个变量的用途不同：

| 变量 | 使用者 | 作用 |
|---|---|---|
| `ASCEND_VISIBLE_DEVICES` | Ascend Docker Runtime | 决定哪些 NPU 设备被挂载进容器 |
| `ASCEND_RT_VISIBLE_DEVICES` | CANN / 训练框架 / `npu run` | 决定进程能看到哪些设备 |

Redis 等普通容器不需要 NPU，建议使用 `--runtime=runc`，避免不必要的设备挂载。

---

## 七、空闲判定与权限说明

- 昇腾设备即使没有业务进程，也可能常驻占用约 2～3GB HBM。`npu` 会自动扣除空闲基线，不会因此把所有空闲设备误判为忙碌。
- 设备有业务进程时会报告实际占用；没有可见进程但 HBM 明显高于基线时，也会按占用处理。
- 非 root 用户运行 `npu-smi info` 可能无法看到其他用户的进程。用于整台服务器监控的 guard 应以足够权限运行。
- 如目标环境的默认占用差异较大，可通过 `--memory-threshold` 调整判定阈值。

---

## 八、重启后的检查

服务器重启后依次检查：

```bash
systemctl is-active docker
docker ps --filter name=canhazgpu-redis
docker exec canhazgpu-redis redis-cli ping
npu status
```

如果 Redis 容器是重建的，而不是对原容器执行 `docker start`，需要重新初始化：

```bash
npu admin --gpus 8 --provider npu
```

检查管理网页：

```bash
curl -I http://127.0.0.1:8080
```

未运行时重新启动：

```bash
nohup npu web --host 127.0.0.1 --port 8080 > /tmp/canhazgpu-web.log 2>&1 &
```

---

## 九、常见问题

| 现象 | 处理方法 |
|---|---|
| `npu-smi info` 失败 | 先修复 NPU 驱动/固件 |
| `failed to connect to Redis` | 检查容器状态和 `redis-cli ping` |
| `GPU pool not initialized` | 执行 `npu admin --gpus 8 --provider npu` |
| 没有足够的空闲设备 | 查看 `npu status` 和 `npu queue`，等待或减少卡数 |
| 空闲卡全部显示忙碌 | 使用支持 HBM 基线扣除的版本，必要时调整 `--memory-threshold` |
| 容器启动时报 ascend runtime 不存在 | 安装/修复 Ascend Docker Runtime，普通容器可临时使用 `--runtime=runc` |
| 容器内看不到 NPU | 使用 `--runtime=ascend` 并设置 `ASCEND_VISIBLE_DEVICES` |
| 被 guard 警告 | 说明未预约就使用了 NPU，下次先使用 `npu run` 或 `npu reserve` |

---

## 十、团队使用建议

1. 开始任务前先执行 `npu status`。
2. 统一通过 `npu run` 或 `npu reserve` 使用设备，不要绕过预约。
3. 长任务设置 `--timeout` 和 `--note`。
4. 按需申请，不多占，用完及时 `npu release`。
5. 自动化脚本使用 `--json`，不要解析表格文本。
6. 会抢占他人设备的未来预约，提前与占用者沟通。
