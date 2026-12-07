package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// risingGateway answers /key/info with the next figure on each call and
// then keeps the last: LiteLLM writes spend in batches, so the first
// reads after a run can be short of the final figure.
func risingGateway(t *testing.T, figures ...any) (*litellm.Client, func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		i := n
		if i >= len(figures) {
			i = len(figures) - 1
		}
		n++
		_ = json.NewEncoder(w).Encode(map[string]any{"info": map[string]any{"spend": figures[i]}})
	}))
	t.Cleanup(srv.Close)
	return &litellm.Client{BaseURL: srv.URL, Key: "sk-master"}, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func spendRunner(gw *litellm.Client) *Runner {
	return &Runner{LiteLLM: gw, SpendWait: 2 * time.Second, SpendStep: 5 * time.Millisecond, SpendSettle: 30 * time.Millisecond}
}

func withEngineCost(c float64) sandbox.Status {
	return sandbox.Status{Engine: &sandbox.Summary{Result: &sandbox.Result{CostUSD: c}}}
}

func TestSpend_WaitsForTheFigureToSettle(t *testing.T) {
	// The first run: read once at 0.7707 while the key had reached 1.0.
	gw, calls := risingGateway(t, nil, 0.4, 0.7707, 1.0)
	got, src := spendRunner(gw).spend(context.Background(), "sk-run", withEngineCost(0.9475))
	if got != 1.0 || src != "gateway" {
		t.Fatalf("spend = %v (%s), want the settled 1.0 from the gateway", got, src)
	}
	if calls() < 5 {
		t.Errorf("only %d reads: the figure must hold still before it's taken", calls())
	}
}

func TestSpend_TakesTheLastGatewayFigureAtTheDeadline(t *testing.T) {
	gw, _ := risingGateway(t, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1.0, 1.1, 1.2)
	r := spendRunner(gw)
	r.SpendWait, r.SpendSettle = 20*time.Millisecond, time.Hour
	got, src := r.spend(context.Background(), "sk-run", withEngineCost(2))
	if src != "gateway" || got <= 0 {
		t.Fatalf("spend = %v (%s)", got, src)
	}
}

func TestSpend_FallsBackToTheEngineWhenTheGatewayHasNothing(t *testing.T) {
	gw, _ := risingGateway(t, nil)
	r := spendRunner(gw)
	r.SpendWait = 20 * time.Millisecond
	got, src := r.spend(context.Background(), "sk-run", withEngineCost(0.25))
	if got != 0.25 || src != "engine estimate" {
		t.Fatalf("spend = %v (%s)", got, src)
	}
}

func TestSpend_NoWaitReadsOnce(t *testing.T) {
	gw, calls := risingGateway(t, 0.0195)
	r := spendRunner(gw)
	r.SpendWait = 0
	if got, src := r.spend(context.Background(), "sk-run", withEngineCost(0.02)); got != 0.0195 || src != "gateway" {
		t.Fatalf("spend = %v (%s)", got, src)
	}
	if calls() != 1 {
		t.Errorf("%d reads with SpendWait 0", calls())
	}
}
