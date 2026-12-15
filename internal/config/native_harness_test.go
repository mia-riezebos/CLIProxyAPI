package config

import (
	"reflect"
	"testing"
)

func TestRoutingNativeHarnessParsesAndSurvivesV8Migration(t *testing.T) {
	raw := []byte(`routing:
  native-harness:
    claude: [claude]
    antigravity: [gemini]
`)
	want := map[string][]string{"claude": {"claude"}, "antigravity": {"gemini"}}

	cfg, err := ParseConfigBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Routing.NativeHarness, want) {
		t.Fatalf("native-harness = %v, want %v", cfg.Routing.NativeHarness, want)
	}
	if err = ValidateV8Config(raw); err != nil {
		t.Fatalf("v8 validation rejected routing.native-harness: %v", err)
	}
	migrated, _, err := NormalizeConfigLayout(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = ParseConfigBytes(migrated); err != nil || !reflect.DeepEqual(cfg.Routing.NativeHarness, want) {
		t.Fatalf("migration changed native-harness: %v error=%v\n%s", cfg.Routing.NativeHarness, err, migrated)
	}
}

func TestRoutingNativeHarnessDefaultsOff(t *testing.T) {
	cfg, err := ParseConfigBytes([]byte("routing: {strategy: round-robin}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Routing.NativeHarness) != 0 {
		t.Fatalf("native-harness = %v, want empty", cfg.Routing.NativeHarness)
	}
}
