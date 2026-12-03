package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestUsageEstimatesCloudflareAndNodeSandboxes(t *testing.T) {
	now := time.Now()
	twoHoursAgo := now.Add(-2 * time.Hour).UnixMilli()
	oneHourAgo := now.Add(-1 * time.Hour).UnixMilli()
	sandboxes := `[
		{"id":"cx-cf1","name":"web","state":"running","size":"standard-4","idleMinutes":30,"createdAt":1,"startedAt":` + jsonInt(twoHoursAgo) + `,"stoppedAt":null},
		{"id":"cx-nd1","name":"homelab","state":"running","size":"standard-2","idleMinutes":0,"createdAt":1,"startedAt":` + jsonInt(twoHoursAgo) + `,"stoppedAt":null,"placement":{"provider":"node","node":{"id":"nd-1","name":"box","online":true,"state":"online","lastSeenAt":` + jsonInt(oneHourAgo) + `},"cpus":4,"memoryMb":16384}}
	]`
	withFakeAPI(t, map[string]string{"GET /v1/sandboxes": sandboxes})

	code, out, errOut := run(t, "usage")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, want := range []string{"web", "standard-4", "$0.171/h", "$0/h (node)", "Running on Cloudflare: 1", "Running on nodes:      1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout %q missing %q", out, want)
		}
	}

	code, jout, errOut := run(t, "usage", "--json", "--cpu", "0")
	if code != 0 {
		t.Fatalf("--json code %d, stderr %q", code, errOut)
	}
	var rep usageReport
	if err := json.Unmarshal([]byte(jout), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.RunningCF != 1 || rep.RunningNodes != 1 || rep.BurnRatePerHour < 0.11 || rep.BurnRatePerHour > 0.12 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}
