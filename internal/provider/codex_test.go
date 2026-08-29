package provider

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseCodexRateLimits(t *testing.T) {
	raw := json.RawMessage(`{
      "rateLimits": {
        "limitId": "codex",
        "primary": {"usedPercent": 34, "windowDurationMins": 300, "resetsAt": 1700000000},
        "secondary": {"usedPercent": 12, "windowDurationMins": 10080, "resetsAt": 1700600000},
        "planType": "plus"
      },
      "rateLimitsByLimitId": null
    }`)
	now := time.Unix(1699990000, 0)
	snapshot, err := parseCodexRateLimits(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Plan != "plus" {
		t.Fatalf("plan = %q", snapshot.Plan)
	}
	if len(snapshot.Windows) != 2 {
		t.Fatalf("windows = %d", len(snapshot.Windows))
	}
	if snapshot.Windows[0].Name != "5h" || snapshot.Windows[0].Used != 34 {
		t.Fatalf("primary = %#v", snapshot.Windows[0])
	}
	if snapshot.Windows[1].Name != "7d" || snapshot.Windows[1].Used != 12 {
		t.Fatalf("secondary = %#v", snapshot.Windows[1])
	}
}

func TestParseCodexMultiBucketStableOrder(t *testing.T) {
	raw := json.RawMessage(`{
      "rateLimits": {},
      "rateLimitsByLimitId": {
        "zeta": {"primary": {"usedPercent": 2, "windowDurationMins": 60}},
        "alpha": {"primary": {"usedPercent": 1, "windowDurationMins": 60}}
      }
    }`)
	snapshot, err := parseCodexRateLimits(raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Windows[0].Name; got != "alpha 1h" {
		t.Fatalf("first window = %q", got)
	}
}
