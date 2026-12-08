package gpu

import "testing"

const npuSmiInfoSample = `+------------------------------------------------------------------------------------------------+
| npu-smi 24.1.0                   Version: 24.1.0                                               |
+---------------------------+---------------+----------------------------------------------------+
| NPU   Name                | Health        | Power(W)    Temp(C)           Hugepages-Usage(page)|
| Chip                      | Bus-Id        | AICore(%)   Memory-Usage(MB)  HBM-Usage(MB)        |
+===========================+===============+====================================================+
| 0     Ascend 910B3        | OK            | 92.1        38                0    / 0             |
| 0                         | 0000:C1:00.0  | 0           0    / 0          2031 / 65536         |
+===========================+===============+====================================================+
| 1     Ascend 910B3        | Warning       | 90.5        37                0    / 0             |
| 0                         | 0000:C2:00.0  | 3           0    / 0          0    / 65536         |
+===========================+===============+====================================================+

+------------------------------------------------------------------------------------------------+
| NPU   Chip              | Process id        | Process name             | Process memory(MB)    |
+===========================+===============+====================================================+
| 0     0                 | 10593             | python                   | 2031                  |
+------------------------------------------------------------------------------------------------+
`

func TestParseNPUSmiInfo(t *testing.T) {
	devices, processes, err := parseNPUSmiInfo(npuSmiInfoSample)
	if err != nil {
		t.Fatalf("parseNPUSmiInfo returned error: %v", err)
	}

	if len(devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(devices))
	}

	first := devices[0]
	if first.npuID != 0 || first.chipID != 0 {
		t.Errorf("first device key = (%d,%d), want (0,0)", first.npuID, first.chipID)
	}
	if first.name != "Ascend 910B3" {
		t.Errorf("first device name = %q, want Ascend 910B3", first.name)
	}
	if !first.healthy {
		t.Error("first device should be healthy")
	}
	if first.aicorePercent != 0 {
		t.Errorf("first device AICore = %d, want 0", first.aicorePercent)
	}
	if first.usedMemoryMB != 2031 || first.totalMemoryMB != 65536 {
		t.Errorf("first device memory = %d/%d, want 2031/65536", first.usedMemoryMB, first.totalMemoryMB)
	}

	second := devices[1]
	if second.npuID != 1 || second.chipID != 0 {
		t.Errorf("second device key = (%d,%d), want (1,0)", second.npuID, second.chipID)
	}
	if second.healthy {
		t.Error("second device should be unhealthy")
	}

	firstProcesses := processes[npuChipKey{npuID: 0, chipID: 0}]
	if len(firstProcesses) != 1 {
		t.Fatalf("expected 1 process on (0,0), got %d", len(firstProcesses))
	}
	if firstProcesses[0].PID != 10593 {
		t.Errorf("process PID = %d, want 10593", firstProcesses[0].PID)
	}
	if firstProcesses[0].ProcessName != "python" {
		t.Errorf("process name = %q, want python", firstProcesses[0].ProcessName)
	}
	if firstProcesses[0].MemoryMB != 2031 {
		t.Errorf("process memory = %d, want 2031", firstProcesses[0].MemoryMB)
	}
}

func TestParseNPUSmiInfoMemoryOnly(t *testing.T) {
	// 310P-style output that only reports Memory-Usage.
	const output = `
| 0     310P3              | OK            | 40.1        37                0    / 0             |
| 0                         | 0000:C1:00.0  | 0           1024 / 32768                           |
`

	devices, _, err := parseNPUSmiInfo(output)
	if err != nil {
		t.Fatalf("parseNPUSmiInfo returned error: %v", err)
	}
	if len(devices) != 1 {
		t.Fatalf("expected 1 device, got %d", len(devices))
	}
	if devices[0].usedMemoryMB != 1024 || devices[0].totalMemoryMB != 32768 {
		t.Errorf("memory = %d/%d, want 1024/32768", devices[0].usedMemoryMB, devices[0].totalMemoryMB)
	}
}

func TestParseNPULogicIDs(t *testing.T) {
	const output = `+-------------------+-----------------+----------------------+----------------------------------+
| NPU ID            | Chip ID         | Chip Logic ID        | Chip Name                        |
+===================+=================+======================+==================================+
| 0                 | 0               | 0                    | Ascend 910B                      |
| 0                 | 1               | 1                    | Ascend 910B                      |
| 1                 | 0               | 2                    | Ascend 910B                      |
+-------------------+-----------------+----------------------+----------------------------------+
`

	ids := parseNPULogicIDs(output)
	want := map[npuChipKey]int{
		{npuID: 0, chipID: 0}: 0,
		{npuID: 0, chipID: 1}: 1,
		{npuID: 1, chipID: 0}: 2,
	}
	if len(ids) != len(want) {
		t.Fatalf("expected %d mappings, got %d", len(want), len(ids))
	}
	for key, expected := range want {
		got, ok := ids[key]
		if !ok {
			t.Errorf("missing mapping for %+v", key)
			continue
		}
		if got != expected {
			t.Errorf("logic id for %+v = %d, want %d", key, got, expected)
		}
	}
}

func TestParseNPUMemoryUsage(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantUsed  int
		wantTotal int
	}{
		{"HBM preferred over empty DDR", "0           0    / 0          2031 / 65536", 2031, 65536},
		{"memory only", "0           1024 / 32768", 1024, 32768},
		{"zero totals", "0           0    / 0", 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			used, total := parseNPUMemoryUsage(tt.input)
			if used != tt.wantUsed || total != tt.wantTotal {
				t.Errorf("parseNPUMemoryUsage(%q) = %d/%d, want %d/%d",
					tt.input, used, total, tt.wantUsed, tt.wantTotal)
			}
		})
	}
}

func TestIsNPUHealthy(t *testing.T) {
	tests := map[string]bool{
		"OK":      true,
		"Healthy": true,
		"正常":      true,
		"Warning": false,
		"警告":      false,
		"":        false,
	}
	for health, want := range tests {
		if got := isNPUHealthy(health); got != want {
			t.Errorf("isNPUHealthy(%q) = %v, want %v", health, got, want)
		}
	}
}

func TestVisibleDevicesEnv(t *testing.T) {
	tests := map[string]string{
		"nvidia": "CUDA_VISIBLE_DEVICES",
		"amd":    "CUDA_VISIBLE_DEVICES",
		"fake":   "CUDA_VISIBLE_DEVICES",
		"npu":    "ASCEND_RT_VISIBLE_DEVICES",
	}
	for provider, want := range tests {
		if got := VisibleDevicesEnv(provider); got != want {
			t.Errorf("VisibleDevicesEnv(%q) = %q, want %q", provider, got, want)
		}
	}
}
