# NPU (Ascend) 支持方案

本文描述 canhazgpu 如何在不改变预约、队列、guard、报表等上层逻辑的前提下，
增加对华为昇腾 NPU 的支持，并说明 `npu-smi info` 的解析方式。

## 目标

- 同一份 canhazgpu 二进制可在 NVIDIA / AMD / Ascend NPU 主机上运行。
- NPU 主机通过 `npu-smi info` 判断每张卡（每个 chip）是否空闲。
- `run` / `reserve` 使用 NPU 正确的设备可见性环境变量
  `ASCEND_RT_VISIBLE_DEVICES`，而不是 `CUDA_VISIBLE_DEVICES`。
- 每台主机在 Redis 中仍然只记录一个 active provider，不改变现有部署模型。

## 非目标

- 同一台主机同时调度 NVIDIA 和 NPU（现有多 provider 只取第一个可用 provider，
  GPU ID 也没有厂商命名空间，混插需要更大的重构）。
- 处理 Ascend 分布式训练的 HCCL / `RANK_TABLE_FILE` 等框架级配置。

## 现有架构

provider 抽象已经存在，NPU 只需要实现同一接口：

```go
type GPUProvider interface {
    Name() string
    IsAvailable() bool
    DetectGPUUsage(ctx context.Context) (map[int]*types.GPUUsage, error)
    GetGPUCount(ctx context.Context) (int, error)
}
```

关键数据流：

```
status / run / reserve
  → AllocationEngine.queryGPUUsage()              internal/gpu/allocation.go
  → Redis 中读取 provider 名
  → NewProviderManagerFromNames([]string{name})
  → provider.DetectGPUUsage()
  → map[gpuID]GPUUsage{MemoryMB, UtilizationPercent, Processes, Users, Provider, Model}
```

空闲判定由 `IsGPUBusy()` 统一完成，只看 `MemoryMB > memoryThreshold`，
与厂商无关；预约、队列、MRU 分配、guard、report 均只使用整数 device ID。
因此 NPU provider 只要正确填充 `map[int]*GPUUsage`，上层无需感知厂商。

provider 名在 `canhazgpu admin` 时写入 Redis key `canhazgpu:provider`，
后续命令据此构建 provider。

## 设计决策

### 1. 每台主机一个 active provider

保持现状：`admin` 自动检测可用 provider，检测到多个时要求显式
`--provider`。NPU 主机设置 `--provider npu`。这样无需改动 Redis 数据结构、
分配引擎和 GPU ID 语义。

### 2. device ID = Chip Logic ID

canhazgpu 全局使用整数 device ID，并会把它写入可见设备环境变量。
对 Ascend 来说，这个整数必须是 CANN / torch_npu 认识的设备号，而不是
简单按行号编号。因此：

- 优先执行 `npu-smi info -m`，解析 `(NPU ID, Chip ID) → Chip Logic ID`；
- `DetectGPUUsage` 返回的 map key 使用 **Chip Logic ID**；
- `npu-smi info -m` 不可用时退化为 `npu_id * maxChipsPerNpu + chip_id`。

多 die 卡（一张卡两个 chip）会表现为两个可分配 device，`admin --gpus`
的数量应是 **chip 总数**，不是物理卡数。

### 3. 可见设备环境变量

新增 `gpu.VisibleDevicesEnv(providerName)`：

| provider | 环境变量 |
|---|---|
| `nvidia` / `amd` / `fake` | `CUDA_VISIBLE_DEVICES`（保持原有行为） |
| `npu` | `ASCEND_RT_VISIBLE_DEVICES` |

`run` 从 Redis 读取 provider 名后设置对应变量；`reserve` 在提示文案中输出
对应变量名。`reserve --short` 仍然只输出 ID，便于命令替换。

### 4. 空闲判定

对每个 chip：

```
free = health == OK
    && workloadMemMB <= memoryThreshold
    && 进程表中该 chip 没有进程
```

其中 `workloadMemMB` 已扣除空闲 HBM 基线（见下文「关键实测结论」）。
进程表用于进程归属（`getProcessOwner`）与运行时长，复用现有逻辑。
不健康（非 `OK`）的 chip 会以「已占满」的形式返回，避免被分配。

## `npu-smi` 输出与解析

### `npu-smi info`

设备区每张设备占两行，第一行是 NPU ID / Name / Health，
第二行是 Chip ID / Bus-Id / AICore / Memory / HBM：

```
+---------------------------+---------------+----------------------------------------------------+
| NPU   Name                | Health        | Power(W)    Temp(C)           Hugepages-Usage(page)|
| Chip                      | Bus-Id        | AICore(%)   Memory-Usage(MB)  HBM-Usage(MB)        |
+===========================+===============+====================================================+
| 0     Ascend 910B3        | OK            | 92.1        38                0    / 0             |
| 0                         | 0000:C1:00.0  | 0           0    / 0          2031 / 65536         |
+===========================+===============+====================================================+
| 1     Ascend 910B3        | OK            | 90.5        37                0    / 0             |
| 0                         | 0000:C2:00.0  | 0           0    / 0          0    / 65536         |
+===========================+===============+====================================================+
```

进程区：

```
+------------------------------------------------------------------------------------------------+
| NPU   Chip              | Process id        | Process name             | Process memory(MB)    |
+===========================+===============+====================================================+
| 0     0                 | 10593             | python                   | 2031                  |
+------------------------------------------------------------------------------------------------+
```

解析规则：

1. 按行扫描，只处理以 `|` 开头的行，用 `|` 切分并 trim。
2. 遇到包含 `Process id` / `Process name` 的表头后进入进程区。
3. 跳过设备表头（包含 `Hugepages` / `Bus-Id` / `AICore` 的行）。
4. 设备数据行两两配对：第一行取 `NPU ID + Name + Health`，
   第二行取 `Chip ID`，剩余文本中提取 `AICore` 和内存 `used / total`。
5. 内存列存在 `Memory-Usage`（DDR）和 `HBM-Usage` 两种；取最后一个
   `total > 0` 的 `used / total`，即优先 HBM，兼容 310P 只有 Memory 的情况。
6. 进程行第一列是 `NPU ID Chip ID`，后面是 PID、进程名、进程显存。

### `npu-smi info -m`

实测（driver 26.1.1.1，8×910B4）该输出是**空白/tab 对齐的列，没有 `|` 边框**，
并且每张物理卡包含两个 chip：chip 0 是计算芯片（Ascend），chip 1 是管理单元
（Mcu，Chip Logic ID 为 `-`）：

```
NPU ID    Chip ID    Chip Logic ID    Chip Name
0         0          0                Ascend 910B4
0         1          -                Mcu
1         0          1                Ascend 910B4
1         1          -                Mcu
...
```

解析同时兼容 `|` 表格和空白对齐两种格式：逐行取前三个字段尝试转为整数，
任一转不成（表头、Mcu 的 `-`）就跳过。因此只有计算芯片进入映射，Mcu 不参与调度。

## 关键实测结论（8×910B4 真机验证）

1. **空闲 HBM 基线**：即使没有任何进程，每张 910B4 仍占约 2.6GB HBM（驱动常驻）。
   若直接用原始 HBM 与默认 100MB 阈值比较，会把全部空闲卡误判为忙碌、无法分配。
   因此 `DetectGPUUsage` 先计算基线（无进程 chip 的最小 HBM），再换算：
   - 有进程的 chip：上报完整 HBM（一定判定为忙）；
   - 无进程的 chip：上报 `HBM - 基线`（≥0），既能正确判空闲，也能发现
     「进程不可见但确在占用」的情况。
2. **`npu-smi` 帮助参数是 `-h`**（`--help` 在部分版本打印用法但行为不一致），
   `IsAvailable` 使用 `-h`。
3. **设备名可能不带 `Ascend ` 前缀**（如 `910B4`），model 展示与远程探测均已兼容。
4. **进程区可能只有 `No running processes found in NPU X`**，该行被跳过；
   进程表可能含第 5 列 `Process id in container`，解析只取前 4 列，兼容。

真机端到端验证结果：`admin --gpus 8 --provider npu` 初始化成功；`status`
显示 8 卡全部 `AVAILABLE`（0~1MB）；`run --gpus 2 -- ...` 分配到 `[0 4]` 并设置
`ASCEND_RT_VISIBLE_DEVICES=0,4`，`CUDA_VISIBLE_DEVICES` 保持为空。

## 改动清单

- [x] `internal/gpu/npu_provider.go`：新增 NPU provider、`npu-smi` 解析。
- [x] `internal/gpu/provider.go`：注册 `npu`；新增 `VisibleDevicesEnv`。
- [x] `internal/cli/admin.go`：允许 `--provider npu`。
- [x] `internal/cli/run.go`：按 provider 设置设备环境变量。
- [x] `internal/cli/reserve.go`：提示正确的设备环境变量。
- [x] `internal/cli/status.go`：远程主机 model 探测增加 `npu-smi`。
- [x] `internal/types/types.go`：provider 注释补充 `npu`。
- [x] `internal/gpu/npu_provider_test.go`：解析单测（设备、进程、逻辑 ID 映射）。
- [x] 文档：安装、命令说明补充 NPU。

## 使用方式

```bash
# 初始化（数量为 chip 总数）
canhazgpu admin --gpus 8 --provider npu

# 查看状态
canhazgpu status

# 跑任务：自动设置 ASCEND_RT_VISIBLE_DEVICES
canhazgpu run --gpus 1 -- python train.py
canhazgpu run --gpu-ids 0,1 -- python train.py

# 手动预约：输出中会提示 ASCEND_RT_VISIBLE_DEVICES
sudo canhazgpu reserve --user alice --gpus 2 --duration 4h
```

## 风险与限制

- **版本差异**：不同 driver/firmware 的 `npu-smi` 列名和排版略有差异。
  解析尽量基于 `|` 分列和 `used / total` 正则，但建议在目标机器上抓取实际
  输出补充 golden test。
- **权限**：非 root 运行 `npu-smi info` 可能看不到其他用户的进程，
  会导致 guard/status 误判空闲。托管场景建议以足够权限运行 guard。
- **多 die 卡**：必须以 `npu-smi info -m` 的 Chip Logic ID 为准。
- **内存阈值**：NPU 驱动可能常驻占用部分内存，默认 100MB 阈值可能偏小，
  可通过 `--memory-threshold` 调整。
- **混插主机**：本方案不支持同一主机同时管理 NVIDIA 与 NPU。
