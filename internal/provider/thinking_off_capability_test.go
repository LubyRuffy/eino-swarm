package provider

import (
	"testing"

	"github.com/LubyRuffy/eino-swarm/internal/config"
)

func TestAccountSourceProjectsThinkingOffCapability(t *testing.T) {
	src, err := NewAccountSource(
		config.AccountSourcePrefix+"origin",
		"Gateway",
		"https://gateway.invalid/v1",
		"token",
		Catalog{
			Names:       []string{"must-think", "can-stop", "silent"},
			Types:       map[string]string{"must-think": "chat", "can-stop": "chat", "silent": "chat"},
			ThinkingOff: map[string]bool{"must-think": false, "can-stop": true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	rows := src.rows(true, "")
	byName := map[string]Info{}
	for _, row := range rows {
		byName[row.Model] = row
	}
	if byName["must-think"].SupportsThinkingOff == nil || *byName["must-think"].SupportsThinkingOff {
		t.Fatalf("mandatory model must forbid Thinking off: %+v", byName["must-think"].SupportsThinkingOff)
	}
	if byName["can-stop"].SupportsThinkingOff == nil || !*byName["can-stop"].SupportsThinkingOff {
		t.Fatalf("catalog that lists none must allow Thinking off: %+v", byName["can-stop"].SupportsThinkingOff)
	}
	if byName["silent"].SupportsThinkingOff != nil {
		t.Fatalf("unknown capability must stay omitted: %+v", byName["silent"].SupportsThinkingOff)
	}
}

func TestPersonalProviderProjectsStoredThinkingOffCapability(t *testing.T) {
	cfg := configFor(t, true)
	cfg.Models.Providers[0].Catalog = []string{"must-think", "open"}
	cfg.Models.Providers[0].Model = "must-think"
	cfg.Models.Providers[0].ModelThinkingOff = map[string]bool{"must-think": false, "open": true}
	rows := listModels(cfg, false)
	byName := map[string]Info{}
	for _, row := range rows {
		byName[row.Model] = row
	}
	if byName["must-think"].SupportsThinkingOff == nil || *byName["must-think"].SupportsThinkingOff {
		t.Fatalf("stored false must forbid Thinking off: %+v", byName["must-think"].SupportsThinkingOff)
	}
	if byName["open"].SupportsThinkingOff == nil || !*byName["open"].SupportsThinkingOff {
		t.Fatalf("stored true must allow Thinking off: %+v", byName["open"].SupportsThinkingOff)
	}
}
