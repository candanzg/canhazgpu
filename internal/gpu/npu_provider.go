package gpu

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/russellb/canhazgpu/internal/types"
)

const npuProviderName = "npu"

// npuChipKey identifies an Ascend chip by its NPU ID and on-card chip ID.
type npuChipKey struct {
	npuID  int
	chipID int
}

// npuDevice is one schedulable Ascend chip parsed from 'npu-smi info'.
type npuDevice struct {
	npuID         int
	chipID        int
	name          string
	healthy       bool
	aicorePercent int
	usedMemoryMB  int
	totalMemoryMB int
}

// NPUProvider implements the GPUProvider interface for Huawei Ascend NPUs
// using npu-smi.
type NPUProvider struct{}

// NewNPUProvider creates a new Ascend NPU provider
func NewNPUProvider() *NPUProvider {
	return &NPUProvider{}
}

// Name returns the name of the provider
func (n *NPUProvider) Name() string {
	return npuProviderName
}

// IsAvailable checks if npu-smi is available on the system
func (n *NPUProvider) IsAvailable() bool {
	cmd := exec.Command("npu-smi", "-h")
	return cmd.Run() == nil
}

// DetectGPUUsage queries Ascend chip usage via npu-smi. Results are keyed by
// the CANN Chip Logic ID because that is the ID frameworks see through
// ASCEND_RT_VISIBLE_DEVICES.
func (n *NPUProvider) DetectGPUUsage(ctx context.Context) (map[int]*types.GPUUsage, error) {
	devices, processes, err := n.queryInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query NPU info: %v", err)
	}

	// The mapping query is best effort: without it, enumeration order and
	// npu_id*chips+chip_id are a reasonable fallback.
	logicIDs, _ := n.queryLogicIDs(ctx)
	return buildNPUUsage(devices, processes, logicIDs), nil
}

// buildNPUUsage converts parsed npu-smi data into GPUUsage keyed by Chip Logic
// ID. It is split out so tests can drive it with golden npu-smi output.
func buildNPUUsage(devices []npuDevice, processes map[npuChipKey][]types.GPUProcessInfo, logicIDs map[npuChipKey]int) map[int]*types.GPUUsage {
	maxChips := maxChipsPerNPU(devices)
	idleBaseline, _ := npuIdleBaselineMB(devices, processes)

	usage := make(map[int]*types.GPUUsage, len(devices))
	for _, dev := range devices {
		key := npuChipKey{npuID: dev.npuID, chipID: dev.chipID}
		chipProcesses := processes[key]

		logicID, ok := logicIDs[key]
		if !ok {
			logicID = dev.npuID*maxChips + dev.chipID
		}

		memoryMB := npuWorkloadMemoryMB(dev, len(chipProcesses) > 0, idleBaseline)
		utilization := dev.aicorePercent
		if !dev.healthy {
			// GPUUsage has no health field. Report an unhealthy chip as fully
			// used so allocation and idle-timeout logic never hand it out.
			memoryMB = dev.totalMemoryMB
			if memoryMB <= 0 {
				memoryMB = 1 << 20
			}
			utilization = 100
		}

		gpuUsage := &types.GPUUsage{
			GPUID:              logicID,
			MemoryMB:           memoryMB,
			UtilizationPercent: utilization,
			Processes:          []types.GPUProcessInfo{},
			Users:              make(map[string]bool),
			Provider:           "NPU",
			Model:              dev.name,
		}

		for _, proc := range chipProcesses {
			gpuUsage.Processes = append(gpuUsage.Processes, proc)
			if proc.User != "" {
				gpuUsage.Users[proc.User] = true
			}
		}

		usage[logicID] = gpuUsage
	}

	return usage
}

// npuIdleBaselineMB returns the driver-reserved HBM seen on chips that have no
// processes. Ascend chips hold a few GB of HBM even when idle, so this baseline
// must be subtracted or every idle chip reads as busy. The second return value
// reports whether a baseline could be determined.
func npuIdleBaselineMB(devices []npuDevice, processes map[npuChipKey][]types.GPUProcessInfo) (int, bool) {
	baseline := 0
	found := false
	for _, dev := range devices {
		if dev.totalMemoryMB <= 0 {
			continue
		}
		if len(processes[npuChipKey{npuID: dev.npuID, chipID: dev.chipID}]) > 0 {
			continue
		}
		if !found || dev.usedMemoryMB < baseline {
			baseline = dev.usedMemoryMB
			found = true
		}
	}
	return baseline, found
}

// npuWorkloadMemoryMB converts raw HBM usage into the value the busy/idle
// checks compare against the memory threshold. A chip with processes is always
// busy and reports its full HBM usage; a chip without processes reports only
// usage above the idle baseline, which still catches workloads whose processes
// are not visible to npu-smi.
func npuWorkloadMemoryMB(dev npuDevice, hasProcesses bool, idleBaseline int) int {
	if hasProcesses {
		return dev.usedMemoryMB
	}
	memoryMB := dev.usedMemoryMB - idleBaseline
	if memoryMB < 0 {
		return 0
	}
	return memoryMB
}

// GetGPUCount returns the number of Ascend chips on the system
func (n *NPUProvider) GetGPUCount(ctx context.Context) (int, error) {
	devices, _, err := n.queryInfo(ctx)
	if err != nil {
		return 0, fmt.Errorf("npu-smi info failed: %v", err)
	}
	return len(devices), nil
}

func (n *NPUProvider) queryInfo(ctx context.Context) ([]npuDevice, map[npuChipKey][]types.GPUProcessInfo, error) {
	cmd := exec.CommandContext(ctx, "npu-smi", "info")
	output, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("npu-smi info failed: %v", err)
	}
	return parseNPUSmiInfo(string(output))
}

func (n *NPUProvider) queryLogicIDs(ctx context.Context) (map[npuChipKey]int, error) {
	cmd := exec.CommandContext(ctx, "npu-smi", "info", "-m")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseNPULogicIDs(string(output)), nil
}

var npuUsagePairPattern = regexp.MustCompile(`(\d+)\s*/\s*(\d+)`)

// parseNPUSmiInfo parses the device and process sections of 'npu-smi info'.
// Device rows come in pairs: the first row holds NPU ID, name and health, the
// second holds chip ID and the AICore/memory counters.
func parseNPUSmiInfo(output string) ([]npuDevice, map[npuChipKey][]types.GPUProcessInfo, error) {
	var deviceRows [][]string
	var processRows [][]string
	inProcessSection := false

	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := splitNPUTableCells(line)
		if len(cells) == 0 {
			continue
		}

		lower := strings.ToLower(strings.Join(cells, " "))
		if strings.Contains(lower, "process id") || strings.Contains(lower, "process name") {
			inProcessSection = true
			continue
		}
		if isNPUDeviceHeader(cells) {
			continue
		}

		if inProcessSection {
			processRows = append(processRows, cells)
		} else if npuFirstFieldIsInt(cells) {
			// Device rows always start with the numeric NPU ID (first row of a
			// pair) or chip ID (second row). This also drops the version banner
			// and any other non-data table lines.
			deviceRows = append(deviceRows, cells)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}

	return parseNPUDeviceRows(deviceRows), parseNPUProcessRows(processRows), nil
}

func npuFirstFieldIsInt(cells []string) bool {
	fields := strings.Fields(cells[0])
	if len(fields) == 0 {
		return false
	}
	_, err := strconv.Atoi(fields[0])
	return err == nil
}

func splitNPUTableCells(line string) []string {
	parts := strings.Split(line, "|")
	cells := make([]string, 0, len(parts))
	for _, part := range parts {
		if cell := strings.TrimSpace(part); cell != "" {
			cells = append(cells, cell)
		}
	}
	return cells
}

func isNPUDeviceHeader(cells []string) bool {
	lower := strings.ToLower(strings.Join(cells, " "))
	return strings.Contains(lower, "hugepages") ||
		strings.Contains(lower, "bus-id") ||
		strings.Contains(lower, "aicore")
}

func parseNPUDeviceRows(rows [][]string) []npuDevice {
	devices := make([]npuDevice, 0, len(rows)/2)

	for i := 0; i+1 < len(rows); i += 2 {
		top, bottom := rows[i], rows[i+1]

		topFields := strings.Fields(top[0])
		if len(topFields) == 0 {
			continue
		}
		npuID, err := strconv.Atoi(topFields[0])
		if err != nil {
			continue
		}

		device := npuDevice{
			npuID:   npuID,
			name:    strings.Join(topFields[1:], " "),
			healthy: true,
		}
		if len(top) >= 2 {
			device.healthy = isNPUHealthy(top[1])
		}

		if chipFields := strings.Fields(bottom[0]); len(chipFields) > 0 {
			if chipID, err := strconv.Atoi(chipFields[0]); err == nil {
				device.chipID = chipID
			}
		}

		if len(bottom) >= 3 {
			if detailFields := strings.Fields(bottom[2]); len(detailFields) > 0 {
				device.aicorePercent, _ = strconv.Atoi(strings.TrimSuffix(detailFields[0], "%"))
			}
			device.usedMemoryMB, device.totalMemoryMB = parseNPUMemoryUsage(bottom[2])
		}

		devices = append(devices, device)
	}

	return devices
}

// parseNPUMemoryUsage extracts the used/total pair from the combined
// "AICore Memory-Usage HBM-Usage" cell. The last populated pair wins because
// HBM follows DDR memory and is the meaningful budget on 910-series chips;
// 310P boards only report Memory-Usage and are handled by the same rule.
func parseNPUMemoryUsage(detail string) (usedMB, totalMB int) {
	matches := npuUsagePairPattern.FindAllStringSubmatch(detail, -1)
	for _, match := range matches {
		used, _ := strconv.Atoi(match[1])
		total, _ := strconv.Atoi(match[2])
		if total > 0 {
			usedMB, totalMB = used, total
		}
	}
	if totalMB == 0 && len(matches) > 0 {
		usedMB, _ = strconv.Atoi(matches[0][1])
		totalMB, _ = strconv.Atoi(matches[0][2])
	}
	return usedMB, totalMB
}

func isNPUHealthy(health string) bool {
	switch strings.ToUpper(strings.TrimSpace(health)) {
	case "OK", "HEALTHY", "NORMAL", "正常":
		return true
	default:
		return false
	}
}

func parseNPUProcessRows(rows [][]string) map[npuChipKey][]types.GPUProcessInfo {
	processes := make(map[npuChipKey][]types.GPUProcessInfo)

	for _, cells := range rows {
		if len(cells) < 4 {
			continue
		}

		keyFields := strings.Fields(cells[0])
		if len(keyFields) == 0 {
			continue
		}
		var key npuChipKey
		if len(keyFields) >= 2 {
			key.npuID, _ = strconv.Atoi(keyFields[0])
			key.chipID, _ = strconv.Atoi(keyFields[1])
		} else {
			key.chipID, _ = strconv.Atoi(keyFields[0])
		}

		pid, err := strconv.Atoi(strings.TrimSpace(cells[1]))
		if err != nil {
			continue
		}

		memoryField := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cells[3]), "(MB)"))
		memoryField = strings.TrimSpace(strings.TrimSuffix(memoryField, "MB"))
		memoryMB := 0
		if memoryField != "" {
			memoryMB, _ = strconv.Atoi(memoryField)
		}

		user, err := getProcessOwner(pid)
		if err != nil {
			user = "unknown"
		}

		processes[key] = append(processes[key], types.GPUProcessInfo{
			PID:            pid,
			ProcessName:    cells[2],
			User:           user,
			MemoryMB:       memoryMB,
			ElapsedSeconds: getProcessElapsedSeconds(pid),
		})
	}

	return processes
}

// parseNPULogicIDs parses 'npu-smi info -m'. Depending on the driver version
// the output is either a '|'-delimited table or whitespace/tab-aligned columns:
//
//	NPU ID    Chip ID    Chip Logic ID    Chip Name
//	0         0          0                Ascend 910B4
//	0         1          -                Mcu
//
// Only schedulable compute chips have a numeric Chip Logic ID; management
// chips (Mcu) report "-" and are skipped. Header rows are non-numeric and are
// skipped by the same rule.
func parseNPULogicIDs(output string) map[npuChipKey]int {
	ids := make(map[npuChipKey]int)

	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var fields []string
		if strings.HasPrefix(line, "|") {
			fields = splitNPUTableCells(line)
		} else {
			fields = strings.Fields(line)
		}
		if len(fields) < 3 {
			continue
		}

		npuID, errNPU := strconv.Atoi(fields[0])
		chipID, errChip := strconv.Atoi(fields[1])
		logicID, errLogic := strconv.Atoi(fields[2])
		if errNPU != nil || errChip != nil || errLogic != nil {
			// Skips headers and non-compute chips such as Mcu ("-").
			continue
		}

		ids[npuChipKey{npuID: npuID, chipID: chipID}] = logicID
	}

	return ids
}

func maxChipsPerNPU(devices []npuDevice) int {
	counts := make(map[int]int)
	maxChips := 1
	for _, dev := range devices {
		counts[dev.npuID]++
		if counts[dev.npuID] > maxChips {
			maxChips = counts[dev.npuID]
		}
	}
	return maxChips
}
