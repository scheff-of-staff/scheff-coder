package api

import (
	"testing"
)

// The store may be ready while the dashboard's token isn't set: the
// page then hears that key changes are off, and why.
func TestMaker_KeyChangesOffWithoutTheDashboardsToken(t *testing.T) {
	h := newHarness(t, nil)
	deploy := rsaKey(t)
	withKeys(t, h, deploy, deploy)
	h.svc.Dashboard = ""
	h.reregister()
	if _, out := h.do("GET", "/maker", "svc-token", nil); out["key_writes"] != "off: CODER_DASHBOARD_TOKEN is not set" || out["key_source"] != "deploy" {
		t.Fatalf("GET /maker: %v", out)
	}
}
