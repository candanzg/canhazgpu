package gpu

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/russellb/canhazgpu/internal/types"
)

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read testdata %s: %v", name, err)
	}
	return string(data)
}

// TestParseNPUSmiInfoGolden parses real 'npu-smi info' output captured on an
// 8x Ascend 910B4 host (driver 26.1.1.1).
func TestParseNPUSmiInfoGolden(t *testing.T) {
	devices, processes, err := parseNPUSmiInfo(readTestdata(t, "npu_smi_info.txt"))
	if err != nil {
		t.Fatalf("parseNPUSmiInfo: %v", err)
	}

	if len(devices) != 8 {
		t.Fatalf("expected 8 devices, got %d", len(devices))
	}
	for i, dev := range devices {
		if dev.npuID != i || dev.chipID != 0 {
			t.Errorf("device %d key = (%d,%d), want (%d,0)", i, dev.npuID, dev.chipID, i)
		}
		if dev.name != "910B4" {
			t.Errorf("device %d name = %q, want 910B4", i, dev.name)
		}
		if !dev.healthy {
			t.Errorf("device %d should be healthy", i)
		}
		if dev.totalMemoryMB != 32768 {
			t.Errorf("device %d total memory = %d, want 32768", i, dev.totalMemoryMB)
		}
	}
	if len(processes) != 0 {
		t.Errorf("expected no processes on idle host, got %d entries", len(processes))
	}
}

// TestParseNPULogicIDsGolden parses real 'npu-smi info -m' output, which is
// whitespace/tab aligned (no '|' borders) and includes non-compute Mcu chips
// whose Chip Logic ID is "-".
func TestParseNPULogicIDsGolden(t *testing.T) {
	ids := parseNPULogicIDs(readTestdata(t, "npu_smi_info_m.txt"))

	if len(ids) != 8 {
		t.Fatalf("expected 8 compute-chip mappings, got %d: %v", len(ids), ids)
	}
	for npu := 0; npu < 8; npu++ {
		got, ok := ids[npuChipKey{npuID: npu, chipID: 0}]
		if !ok {
			t.Errorf("missing mapping for NPU %d chip 0", npu)
			continue
		}
		if got != npu {
			t.Errorf("NPU %d chip 0 logic id = %d, want %d", npu, got, npu)
		}
		// The Mcu chip (chip 1) must not be schedulable.
		if _, ok := ids[npuChipKey{npuID: npu, chipID: 1}]; ok {
			t.Errorf("NPU %d Mcu chip should not be mapped", npu)
		}
	}
}

// TestBuildNPUUsageGoldenIdle verifies that an idle host (every chip holding
// ~2.6GB of driver-reserved HBM, no processes) yields chips that are NOT busy
// under the default 100MB threshold.
func TestBuildNPUUsageGoldenIdle(t *testing.T) {
	devices, processes, err := parseNPUSmiInfo(readTestdata(t, "npu_smi_info.txt"))
	if err != nil {
		t.Fatalf("parseNPUSmiInfo: %v", err)
	}
	logicIDs := parseNPULogicIDs(readTestdata(t, "npu_smi_info_m.txt"))

	usage := buildNPUUsage(devices, processes, logicIDs)
	if len(usage) != 8 {
		t.Fatalf("expected usage for 8 chips, got %d", len(usage))
	}
	for id := 0; id < 8; id++ {
		u, ok := usage[id]
		if !ok {
			t.Errorf("missing usage for logic id %d", id)
			continue
		}
		if u.Provider != "NPU" {
			t.Errorf("chip %d provider = %q, want NPU", id, u.Provider)
		}
		if IsGPUBusy(u, types.MemoryThresholdMB) {
			t.Errorf("idle chip %d reported busy (memory %dMB)", id, u.MemoryMB)
		}
	}
}

func TestNPUWorkloadMemoryMB(t *testing.T) {
	dev := npuDevice{usedMemoryMB: 2659, totalMemoryMB: 32768}

	// No processes: subtract the idle baseline -> idle.
	if got := npuWorkloadMemoryMB(dev, false, 2658); got != 1 {
		t.Errorf("idle chip memory = %d, want 1", got)
	}
	// No processes but usage above baseline -> invisible workload is caught.
	busy := npuDevice{usedMemoryMB: 12000, totalMemoryMB: 32768}
	if got := npuWorkloadMemoryMB(busy, false, 2658); got != 9342 {
		t.Errorf("invisible workload memory = %d, want 9342", got)
	}
	// Below baseline clamps to 0.
	if got := npuWorkloadMemoryMB(dev, false, 5000); got != 0 {
		t.Errorf("below-baseline memory = %d, want 0", got)
	}
	// With processes: report full HBM so the chip is definitely busy.
	if got := npuWorkloadMemoryMB(dev, true, 2658); got != 2659 {
		t.Errorf("chip with processes memory = %d, want 2659", got)
	}
}

func TestNPUIdleBaselineMB(t *testing.T) {
	devices := []npuDevice{
		{npuID: 0, chipID: 0, usedMemoryMB: 2659, totalMemoryMB: 32768},
		{npuID: 1, chipID: 0, usedMemoryMB: 2658, totalMemoryMB: 32768},
		{npuID: 2, chipID: 0, usedMemoryMB: 12000, totalMemoryMB: 32768}, // has a process
	}
	processes := map[npuChipKey][]types.GPUProcessInfo{
		{npuID: 2, chipID: 0}: {{PID: 1234}},
	}
	baseline, found := npuIdleBaselineMB(devices, processes)
	if !found {
		t.Fatal("expected a baseline to be found")
	}
	if baseline != 2658 {
		t.Errorf("baseline = %d, want 2658 (min over process-free chips)", baseline)
	}
}

// TestNPUProviderIntegration runs against the real npu-smi when present and is
// skipped elsewhere.
func TestNPUProviderIntegration(t *testing.T) {
	p := NewNPUProvider()
	if !p.IsAvailable() {
		t.Skip("npu-smi not available")
	}
	ctx := context.Background()

	count, err := p.GetGPUCount(ctx)
	if err != nil {
		t.Fatalf("GetGPUCount: %v", err)
	}
	if count <= 0 {
		t.Fatalf("expected >0 chips, got %d", count)
	}

	usage, err := p.DetectGPUUsage(ctx)
	if err != nil {
		t.Fatalf("DetectGPUUsage: %v", err)
	}
	if len(usage) != count {
		t.Errorf("usage covers %d chips, GetGPUCount = %d", len(usage), count)
	}
	for id, u := range usage {
		if u.GPUID != id {
			t.Errorf("usage key %d has GPUID %d", id, u.GPUID)
		}
		if u.Provider != "NPU" {
			t.Errorf("chip %d provider = %q", id, u.Provider)
		}
	}
	t.Logf("detected %d Ascend chips", count)
}
