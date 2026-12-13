package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/webhook"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// TestBinaryAPI: a webhook with a binary body stores it as binary data, the
// node run lists the reference, and the blob downloads as an attachment
// only through an execution of the caller's tenant (ADR 0024).
func TestBinaryAPI(t *testing.T) {
	st := storetest.Setup(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	reg := registry.New().Register(core.All()...).Register(webhook.Trigger{}, webhook.Respond{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...).RegisterCredentialTypes(webhook.CredentialTypes()...)
	c, svc := newServerWith(t, st, reg, func(d *api.Deps) {
		d.Events = store.NewExecutionEvents(st)
		d.Webhooks = api.WebhookConfig{MaxBody: 4096, ResponseTimeout: time.Second}
	})
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other, err := svc.Bootstrap(ctx, "globex", "Globex", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Files"}), 201, "project"), "id")
	wid := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, `{"schemaVersion":2,"name":"upload","nodes":[
	 {"id":"in","name":"In","type":"core.webhookTrigger@1","params":{"path":"upload"},"settings":{}},
	 {"id":"n","name":"Keep","type":"core.noop@1","settings":{}}],
	 "connections":[{"from":"in","fromPort":"main","to":"n","toPort":"main"}]}`)}), 201, "create"), "id")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{}), 201, "publish")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/activate", owner, nil), 200, "activate")

	png := "\x89PNG\r\n\x1a\n\x00\xff<svg onload=alert(1)>"
	s, _, body := c.hookRaw("POST", c.srv.URL+"/v1/hooks/acme/upload",
		map[string]string{"Content-Type": "image/png", "Content-Disposition": `attachment; filename="../logo.png"`}, png)
	if s != 202 {
		t.Fatalf("hook: %d %s", s, body)
	}
	var accepted map[string]any
	if err := json.Unmarshal([]byte(body), &accepted); err != nil {
		t.Fatal(err)
	}
	id, _ := accepted["executionId"].(string)
	if ex := c.waitExecution(owner, id); str(ex, "status") != "succeeded" {
		t.Fatalf("execution %v", ex.body)
	}
	nr := c.want(c.do("GET", "/v1/executions/"+id+"/node-runs/in", owner, nil), 200, "node run")
	outs, _ := nr.body["outputs"].(map[string]any)
	items, _ := outs["main"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["bodyBase64"] != nil || items[0].(map[string]any)["body"] != nil {
		t.Fatalf("trigger item %v", outs)
	}
	bin, _ := nr.body["binary"].(map[string]any)
	ref, _ := bin["main"].(map[string]any)["0"].(map[string]any)["data"].(map[string]any)
	if ref["mimeType"] != "image/png" || ref["fileName"] != "logo.png" || ref["size"] != float64(len(png)) {
		t.Fatalf("binary %v", nr.body["binary"])
	}
	blobID := ref["id"].(string)

	s, h, got := c.hookRaw("GET", c.srv.URL+"/v1/executions/"+id+"/blobs/"+blobID, map[string]string{"Authorization": "Bearer " + owner}, "")
	if s != 200 || got != png || h.Get("Content-Type") != "image/png" || h.Get("Content-Disposition") != "attachment" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != "sandbox" {
		t.Errorf("download: %d %q %v", s, got, h)
	}
	if s, _, _ := c.hookRaw("GET", c.srv.URL+"/v1/executions/"+id+"/blobs/"+blobID, map[string]string{"Authorization": "Bearer " + other}, ""); s != 404 {
		t.Errorf("other tenant: %d", s)
	}
	if s, _, _ := c.hookRaw("GET", c.srv.URL+"/v1/executions/"+id+"/blobs/sha256:"+fmt.Sprintf("%064d", 0), map[string]string{"Authorization": "Bearer " + owner}, ""); s != 404 {
		t.Errorf("unknown blob: %d", s)
	}
	// The same blob is not downloadable through another execution.
	id2 := str(c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"triggerNodeId": "in"}), 202, "manual run"), "executionId")
	c.waitExecution(owner, id2)
	if s, _, _ := c.hookRaw("GET", c.srv.URL+"/v1/executions/"+id2+"/blobs/"+blobID, map[string]string{"Authorization": "Bearer " + owner}, ""); s != 404 {
		t.Errorf("unrelated execution: %d", s)
	}
}
