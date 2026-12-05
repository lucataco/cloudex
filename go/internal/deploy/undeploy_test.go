package deploy

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestUndeployRemovesAllCloudexResources(t *testing.T) {
	w, previewDeleted := previewsOn(t)
	w.cf["DELETE /accounts/acc/workers/scripts/cloudex-api"] = func(*http.Request) (int, any) { return 200, map[string]any{} }
	w.cf["DELETE /accounts/acc/containers/applications/ns1"] = func(*http.Request) (int, any) { return 200, map[string]any{} }
	w.cf["DELETE /accounts/acc/d1/database/db1"] = func(*http.Request) (int, any) { return 200, map[string]any{} }
	w.cf["DELETE /accounts/acc/r2/buckets/cloudex-backups"] = func(*http.Request) (int, any) { return 200, map[string]any{} }

	var out bytes.Buffer
	var question string
	res, err := Undeploy(context.Background(), UndeployOptions{
		Token:       "tok",
		ExistingURL: "https://" + apiHost,
		ExistingKey: oldKey,
		Confirm: func(q string) bool {
			question = q
			return true
		},
		Log: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(question, "cloudex-api") || !strings.Contains(question, "*.old.dev/*") {
		t.Fatalf("confirmation question missing details: %q", question)
	}
	if !res.WorkerDeleted || !res.ContainerAppDeleted || !res.DatabaseDeleted || !res.BucketDeleted || res.BucketNotEmpty {
		t.Fatalf("unexpected result: %+v", res)
	}
	if strings.Join(*previewDeleted, " ") != "/zones/z0/workers/routes/r1 /zones/z0/dns_records/d1" {
		t.Fatalf("preview deletes = %v", *previewDeleted)
	}
}

func TestUndeployRefusesWithoutConfirmation(t *testing.T) {
	w := newWorld(t)
	_, err := Undeploy(context.Background(), UndeployOptions{
		Token:   "tok",
		Confirm: func(string) bool { return false },
	})
	if err == nil || !strings.Contains(err.Error(), "not removed") {
		t.Fatalf("got err = %v", err)
	}
	if w.called("DELETE /accounts/acc/workers/scripts/cloudex-api") {
		t.Fatal("deleted Worker without confirmation")
	}
}

func TestUndeployHandlesNonEmptyR2AndAlreadyDeletedWorker(t *testing.T) {
	w := newWorld(t)
	w.cf["GET /accounts/acc/workers/scripts/cloudex-api/settings"] = func(*http.Request) (int, any) { return 404, 0 }
	w.cf["DELETE /accounts/acc/workers/scripts/cloudex-api"] = func(*http.Request) (int, any) { return 404, 0 }
	w.cf["GET /accounts/acc/containers/applications"] = func(*http.Request) (int, any) {
		return 200, []any{map[string]any{"id": "old", "name": "cloudex-api-sandbox", "durable_objects": map[string]any{"namespace_id": "old"}}}
	}
	w.cf["GET /accounts/acc/workers/durable_objects/namespaces"] = func(*http.Request) (int, any) { return 200, []any{} }
	w.cf["DELETE /accounts/acc/containers/applications/old"] = func(*http.Request) (int, any) { return 200, map[string]any{} }
	w.cf["GET /accounts/acc/d1/database"] = func(*http.Request) (int, any) { return 200, []any{} }
	w.cf["DELETE /accounts/acc/r2/buckets/cloudex-backups"] = func(*http.Request) (int, any) { return 409, 10008 }

	var out bytes.Buffer
	res, err := Undeploy(context.Background(), UndeployOptions{
		Token:   "tok",
		Confirm: func(string) bool { return true },
		Log:     &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.WorkerDeleted || !res.ContainerAppDeleted || res.DatabaseDeleted || res.BucketDeleted || !res.BucketNotEmpty {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(out.String(), "still holds backups or named saves") {
		t.Fatalf("expected non-empty R2 guidance in log: %q", out.String())
	}
}

func TestUndeployContinuesWhenAccountLacksContainers(t *testing.T) {
	w := newWorld(t)
	w.cf["GET /accounts/acc/workers/scripts/cloudex-api/settings"] = func(*http.Request) (int, any) { return 404, 0 }
	w.cf["DELETE /accounts/acc/workers/scripts/cloudex-api"] = func(*http.Request) (int, any) { return 404, 0 }
	w.cf["GET /accounts/acc/containers/applications"] = func(*http.Request) (int, any) { return 401, 1000 }
	w.cf["DELETE /accounts/acc/d1/database/db1"] = func(*http.Request) (int, any) { return 200, map[string]any{} }
	w.cf["DELETE /accounts/acc/r2/buckets/cloudex-backups"] = func(*http.Request) (int, any) { return 403, 10042 }

	var out bytes.Buffer
	res, err := Undeploy(context.Background(), UndeployOptions{
		Token:   "tok",
		Confirm: func(string) bool { return true },
		Log:     &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.WorkerDeleted || res.ContainerAppDeleted || !res.DatabaseDeleted || res.BucketDeleted {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(out.String(), "Containers are not enabled on this account") {
		t.Fatalf("expected skipped containers message in log: %q", out.String())
	}
	if !strings.Contains(out.String(), "R2 is not enabled on this account") {
		t.Fatalf("expected skipped R2 message in log: %q", out.String())
	}
}
