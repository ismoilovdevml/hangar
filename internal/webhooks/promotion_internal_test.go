package webhooks

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
)

func TestPromotionSummary(t *testing.T) {
	env := Envelope{Event: core.EventPromotionRequested, Repository: "docker-prod", Subject: "team/api@2.15.0", Actor: "ci",
		Data: json.RawMessage(`{"from":"docker-staging","note":"release 2026.11","status":"pending"}`)}
	title, text := summary(env)
	if title != "Promotion of team/api@2.15.0 to docker-prod waits for approval" || !strings.Contains(text, "From: docker-staging") ||
		!strings.Contains(text, "Note: release 2026.11") {
		t.Fatalf("requested: %q %q", title, text)
	}
	env.Event, env.Data = core.EventPromotionDecided, json.RawMessage(`{"from":"docker-staging","status":"approved","requested_by":"ci"}`)
	if title, text = summary(env); title != "Promotion of team/api@2.15.0 to docker-prod approved" || !strings.Contains(text, "Asked by: ci") {
		t.Fatalf("decided: %q %q", title, text)
	}
	if pagerDutySeverity(core.EventPromotionRequested) != "warning" {
		t.Fatal("severity")
	}
}
