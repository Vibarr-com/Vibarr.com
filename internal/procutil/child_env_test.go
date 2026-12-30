package procutil

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func envHasPrefix(env []string, prefix string) string {
	for _, kv := range env {
		if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
			return kv
		}
	}
	return ""
}

func TestConfigureDropsAppVariablesFromChildEnv(t *testing.T) {
	t.Setenv("VIBARR_MASTER_KEY", "parent-only-value")
	t.Setenv("VIBARR_SETUP_TOKEN", "parent-only-value")
	t.Setenv("LIBVA_DRIVER_NAME", "iHD")

	inherited := exec.Command("true")
	Configure(inherited)
	if kv := envHasPrefix(inherited.Env, "VIBARR_"); kv != "" {
		t.Fatalf("child with inherited environment still gets %s", strings.SplitN(kv, "=", 2)[0])
	}
	if envHasPrefix(inherited.Env, "PATH=") == "" {
		t.Fatalf("PATH missing from child environment")
	}
	if envHasPrefix(inherited.Env, "LIBVA_DRIVER_NAME=iHD") == "" {
		t.Fatalf("hardware acceleration variable missing from child environment")
	}

	explicit := exec.Command("true")
	explicit.Env = append(os.Environ(), "CUDA_DEVICE_ORDER=PCI_BUS_ID", "vibarr_lowercase=x")
	Configure(explicit)
	if kv := envHasPrefix(explicit.Env, "VIBARR_"); kv != "" {
		t.Fatalf("child with caller-built environment still gets %s", strings.SplitN(kv, "=", 2)[0])
	}
	if envHasPrefix(explicit.Env, "CUDA_DEVICE_ORDER=PCI_BUS_ID") == "" {
		t.Fatalf("caller-provided variable missing from child environment")
	}
}

func TestChildProcessDoesNotSeeAppVariables(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the env program")
	}
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Skip("env program not found")
	}
	t.Setenv("VIBARR_MASTER_PASSPHRASE", "parent-only-value")

	cmd := exec.CommandContext(context.Background(), envBin)
	Configure(cmd)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run env: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "VIBARR_") {
			t.Fatalf("child process saw %s", strings.SplitN(line, "=", 2)[0])
		}
	}
	if !strings.Contains(string(out), "LC_NUMERIC=C") {
		t.Fatalf("child process did not get LC_NUMERIC=C")
	}
}
