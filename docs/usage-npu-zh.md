# NPU 使用说明（中文）

本文只介绍 NPU 设备的日常使用，不包含安装、部署和初始化内容。

## 一、常用命令速查

| 需求 | 命令 |
|---|---|
| 查看设备是否空闲 | `npu status` |
| 运行一个任务 | `npu run --gpus 1 -- python train.py` |
| 指定设备运行 | `npu run --gpu-ids 0,2 -- python train.py` |
| 预约设备用于调试 | `sudo npu reserve --user alice --gpus 1 --duration 4h` |
| 释放手动预约 | `npu release --gpu-ids 0` |
| 查看排队 | `npu queue` |
| 取消任务 | `npu cancel <taskID>` |
| 预约未来时段 | `sudo npu reserve --user alice --start 14:00 --end 16:00 --gpus 2` |
| 查看未来排期 | `npu schedule` |
| 查看使用报表 | `npu report --days 7` |
| 查看未预约占用 | `npu violations` |
| 打开管理网页 | `npu web --host 127.0.0.1 --port 8080` |

---

## 二、查看设备状态

开始任务前先执行：

```bash
npu status
```

输出包含设备 ID、状态、使用者、预约类型、进程、内存、利用率和备注。

```bash
npu status -v       # 显示进程名
npu status -vv      # 显示更多进程信息
npu status --json   # 输出 JSON，供脚本使用
```

状态说明：

| 状态 | 含义 | 是否可分配 |
|---|---|---|
| `AVAILABLE` | 空闲 | 可以 |
| `IN_USE`，类型 `RUN` | 正在运行任务 | 等任务结束 |
| `IN_USE`，类型 `MANUAL` | 已被手动预约 | 等预约释放或到期 |
| `UNRESERVED` | 未预约就使用设备 | 不会自动分配，需要先处理占用 |
| `FOREIGN` | 设备已有预约，但进程属于其他用户 | 需要检查占用冲突 |

查看当前空闲设备 ID：

```bash
npu status --json | jq -r '.[] | select(.status == "AVAILABLE") | .gpu_id'
```

---

## 三、运行任务：run

### 基本用法

```bash
npu run --gpus 1 -- python train.py
```

`--` 必须保留，它分隔 `npu` 参数和实际要执行的命令。

`run` 会自动预约设备、设置 `ASCEND_RT_VISIBLE_DEVICES`、执行命令，并在命令结束后释放设备。

### 使用多卡

```bash
npu run --gpus 2 -- python train.py
```

### 指定设备 ID

```bash
npu run --gpu-ids 0,1 -- python train.py
npu run --gpu-ids 2,3 -- python train.py
```

如果指定设备不可用，默认排队等待这些设备空出。

### 排队与失败策略

```bash
# 默认：一直排队，直到获得设备
npu run --gpus 2 -- python train.py

# 最多排队 30 分钟
npu run --wait 30m --gpus 2 -- python train.py

# 没有设备就立即失败
npu run --nonblock --gpus 2 -- python train.py
```

### 设置任务超时

```bash
npu run --gpus 2 --timeout 12h -- python train.py
```

超时后先发送 SIGINT，给任务留出退出时间；仍未退出时再强制结束。

### 添加备注

```bash
npu run --gpus 2 --note "模型微调" -- python train.py
```

备注会显示在 `npu status` 中，方便其他用户了解设备用途。

### 闲置自动释放

默认在持续无实际设备占用时自动释放预约：

```bash
npu run --gpus 1 --idle-timeout 30m -- python train.py
```

交互式调试或不希望闲置回收时：

```bash
npu run --gpus 1 --idle-timeout 0 -- python
```

### 常用完整示例

```bash
npu run \
  --gpus 2 \
  --timeout 12h \
  --wait 1h \
  --note "训练任务" \
  -- python train.py --epochs 100
```

---

## 四、手动预约：reserve

适合 Notebook、交互式调试、多步骤实验等不是只运行一条命令的场景。

当前版本的 `reserve` 需要 root 执行，并通过 `--user` 指定目标用户。

### 预约指定时长

```bash
sudo npu reserve --user alice --gpus 1 --duration 4h
```

### 预约指定设备

```bash
sudo npu reserve --user alice --gpu-ids 0,2 --duration 2h
```

### 设置闲置回收时间

```bash
sudo npu reserve --user alice \
  --gpus 1 \
  --duration 2h \
  --idle-timeout 30m \
  --note "交互式调试"
```

`--idle-timeout 0` 可关闭闲置自动释放，但用完后应主动释放。

### 设置设备可见性

`reserve` 不会自动修改目标用户的环境变量。预约成功后按输出提示执行：

```bash
export ASCEND_RT_VISIBLE_DEVICES=0,2
```

也可以在脚本中一步完成：

```bash
export ASCEND_RT_VISIBLE_DEVICES=$(sudo npu reserve --user "$USER" --gpus 2 --duration 3h --short)
```

---

## 五、释放预约：release

```bash
# 释放当前用户全部手动预约
npu release

# 只释放指定设备
npu release --gpu-ids 0,2
```

脚本中推荐使用精确释放：

```bash
export ASCEND_RT_VISIBLE_DEVICES=$(sudo npu reserve --user "$USER" --gpus 2 --duration 3h --short)
trap 'npu release --gpu-ids "$ASCEND_RT_VISIBLE_DEVICES"' EXIT

python preprocess.py
python train.py
python evaluate.py
```

`run` 创建的任务预约会在命令退出后自动释放，通常不需要手动执行 `release`。

---

## 六、排队与取消任务

查看队列：

```bash
npu queue
npu queue --json
```

队列按先来先服务处理。只有排在前面的请求所需设备数量能够被完整满足时才分配，不会先占住一部分设备等待。

取消自己排队或运行中的任务：

```bash
npu cancel <taskID>
```

任务 ID 是 `npu queue` 或 `npu status` 中显示的短句柄。

确需取消他人任务时：

```bash
npu cancel <taskID> --force
```

---

## 七、预约未来时段

### 查看排期

```bash
npu schedule                     # 今天
npu schedule --date tomorrow     # 明天
npu schedule --date 2026-12-09   # 指定日期
npu schedule --days 5            # 连续多天
npu schedule --json              # JSON 输出
```

### 创建预约

```bash
# 今天 14:00 到 16:00，使用 2 卡
sudo npu reserve --user alice --start 14:00 --end 16:00 --gpus 2 --note "演示"

# 明天 09:30 开始，持续 4 小时
sudo npu reserve --user alice --start 'tomorrow 09:30' --duration 4h --gpus 4

# 从两小时以后开始，持续 2 小时
sudo npu reserve --user alice --start '+2h' --duration 2h --gpus 1
```

`--end` 相对于 `--start` 解释，因此可以跨天：

```bash
sudo npu reserve --user alice --start 22:00 --end 02:00 --gpus 2
```

### 取消未来预约

```bash
npu schedule --cancel <bookingID>
```

booking 到点后会激活预约，并释放该设备当前的 reservation，但不会直接杀掉占用进程。如果未来预约会影响他人，请提前沟通。

---

## 八、报表与违规记录

### 使用报表

```bash
npu report                 # 默认最近 30 天
npu report --days 7        # 最近 7 天
npu report --days 7 --json # JSON 输出
```

### 违规记录

```bash
npu violations                       # 当前未解决的违规
npu violations --history             # 最近 7 天的历史违规
npu violations --history --days 30   # 最近 30 天
npu violations --json                # JSON 输出
```

出现违规通常表示未通过 `run` 或 `reserve` 就直接使用了 NPU。

---

## 九、设备使用监控：guard

普通用户一般不需要手动运行 guard。需要单次检查时可执行：

```bash
npu guard --once
```

持续监控：

```bash
npu guard
```

只在确认告警策略准确后使用强制模式：

```bash
npu guard --enforce --dry-run  # 演练，只报告不终止
npu guard --enforce            # 警告达到上限后终止违规进程
```

---

## 十、管理网页

启动网页：

```bash
npu web --host 127.0.0.1 --port 8080
```

页面包含实时设备状态、排队情况、预约排期和使用报表。

### 从自己的电脑访问

在本地电脑建立 SSH 隧道：

```bash
ssh -N -L 8080:127.0.0.1:8080 root@<服务器IP>
```

保持连接，然后浏览器打开：

```text
http://localhost:8080
```

隧道目标必须写 `127.0.0.1`，不要写 `localhost`，否则可能因 IPv6 解析导致 `Connection refused`。

本地 8080 被占用时：

```bash
ssh -N -L 9090:127.0.0.1:8080 root@<服务器IP>
```

然后访问 `http://localhost:9090`。

---

## 十一、环境变量

| 变量 | 用途 |
|---|---|
| `ASCEND_RT_VISIBLE_DEVICES` | 控制当前进程可见的 NPU，`npu run` 会自动设置 |
| `ASCEND_VISIBLE_DEVICES` | Ascend Docker Runtime 使用，控制挂载进容器的设备 |

宿主机任务一般只需要关注 `ASCEND_RT_VISIBLE_DEVICES`。

查看当前任务的设备分配：

```bash
npu run --gpus 2 -- bash -c 'echo $ASCEND_RT_VISIBLE_DEVICES'
```

---

## 十二、脚本与自动化

### 等待至少一张设备空闲

```bash
while ! npu status --json | jq -e 'any(.[]; .status == "AVAILABLE")' >/dev/null; do
  sleep 30
done

npu run --gpus 1 -- python train.py
```

### 无设备时快速失败

```bash
if npu run --nonblock --gpus 1 -- python train.py; then
  echo "任务完成"
else
  echo "任务失败或当前无空闲设备"
fi
```

### 多步骤任务确保释放

```bash
#!/usr/bin/env bash
set -euo pipefail

export ASCEND_RT_VISIBLE_DEVICES=$(sudo npu reserve --user "$USER" --gpus 2 --duration 3h --short)
trap 'npu release --gpu-ids "$ASCEND_RT_VISIBLE_DEVICES"' EXIT

python preprocess.py
python train.py
python evaluate.py
```

自动化脚本应使用 `--json`，不要解析表格文本。

---

## 十三、常见问题

| 现象 | 处理方法 |
|---|---|
| `Not enough GPUs available` | 查看 `npu status` 和 `npu queue`，等待或减少设备数 |
| 任务结束后设备仍被占用 | 查看心跳和进程；必要时用 `npu release --gpu-ids ...` |
| 预约很快被释放 | 检查是否触发闲置超时，按需调整 `--idle-timeout` |
| 自己的设备出现 `FOREIGN` | 检查是否有其他用户的进程使用该设备 |
| 被 guard 警告 | 下次先通过 `npu run` 或 `npu reserve` 预约 |
| 未来预约抢占了当前设备 | booking 到点会激活；提前通过 `npu schedule` 规划并沟通 |
| SSH 隧道提示 `Connection refused` | 隧道目标使用 `127.0.0.1`，并确认 web 服务正在运行 |

---

## 十四、共享设备使用约定

1. 开始任务前先执行 `npu status`。
2. 统一通过 `run` 或 `reserve` 使用设备。
3. 长任务设置 `--timeout` 和 `--note`。
4. 按需申请，不多占，用完及时释放。
5. 会抢占他人设备的未来预约，提前沟通。
6. 自动化任务使用 `--json` 输出。
