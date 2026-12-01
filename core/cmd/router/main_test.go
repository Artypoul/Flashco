//go:build linux && router_micro

package main

import (
	"testing"

	"github.com/metacubex/mihomo/component/process"
	"github.com/metacubex/mihomo/config"
)

func TestMicroProfile(t *testing.T) {
	raw := config.DefaultRawConfig()
	raw.MixedPort = 7890
	raw.DNS.CacheMaxSize = 4096
	if err := prepare(raw); err != nil {
		t.Fatal(err)
	}
	if raw.DNS.CacheMaxSize != 512 || raw.FindProcessMode != process.FindProcessOff {
		t.Fatal("memory defaults were not applied")
	}
}

func TestMicroRejectsUnsupportedFeatures(t *testing.T) {
	for name, modify := range map[string]func(*config.RawConfig){
		"tun":            func(c *config.RawConfig) { c.Tun.Enable = true },
		"firewall":       func(c *config.RawConfig) { c.IPTables.Enable = true },
		"geodata":        func(c *config.RawConfig) { c.Rule = []string{"GEOIP,CN,DIRECT"} },
		"provider":       func(c *config.RawConfig) { c.ProxyProvider = map[string]map[string]any{"remote": {}} },
		"too many nodes": func(c *config.RawConfig) { c.Proxy = make([]map[string]any, 33) },
		"controller":     func(c *config.RawConfig) { c.ExternalController = "0.0.0.0:9090" },
		"duplicate port": func(c *config.RawConfig) { c.TProxyPort = c.MixedPort },
	} {
		t.Run(name, func(t *testing.T) {
			raw := config.DefaultRawConfig()
			raw.MixedPort = 7890
			modify(raw)
			if err := prepare(raw); err == nil {
				t.Fatal("unsupported configuration accepted")
			}
		})
	}
}

func TestRealityDefaultsPreserveExplicitOptOut(t *testing.T) {
	modern := map[string]any{"public-key": "test"}
	legacy := map[string]any{"public-key": "test", "support-x25519mlkem768": false}
	applyRealityDefaults([]map[string]any{
		{"type": "vless", "reality-opts": modern},
		{"type": "vless", "reality-opts": legacy},
	})
	if modern["support-x25519mlkem768"] != true {
		t.Fatal("modern REALITY must offer ML-KEM")
	}
	if legacy["support-x25519mlkem768"] != false {
		t.Fatal("explicit legacy override was overwritten")
	}
}
