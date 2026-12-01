//go:build cuda

package hcore

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	_ "github.com/townsendmerino/goinfer/cuda"
)

func init() {
	localGPUAvailable = hasNVIDIAGPU
}

func hasNVIDIAGPU() (bool, error) {
	for _, key := range []string{"CUDA_VISIBLE_DEVICES", "NVIDIA_VISIBLE_DEVICES"} {
		if value, set := os.LookupEnv(key); set {
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "", "-1", "none", "void":
				return false, nil
			}
		}
	}

	// Inspect device nodes without calling goinfer or initializing the CUDA driver.
	devices, err := os.ReadDir("/dev")
	if err != nil {
		return false, fmt.Errorf("read GPU device directory: %w", err)
	}
	return hasNVIDIADevice(devices)
}

func hasNVIDIADevice(devices []os.DirEntry) (bool, error) {
	for _, device := range devices {
		if !strings.HasPrefix(device.Name(), "nvidia") {
			continue
		}
		if _, err := strconv.ParseUint(strings.TrimPrefix(device.Name(), "nvidia"), 10, 32); err != nil {
			continue
		}
		info, err := device.Info()
		if err != nil {
			return false, fmt.Errorf("inspect GPU device %s: %w", device.Name(), err)
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			return true, nil
		}
	}
	return false, nil
}
