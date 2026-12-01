//go:build linux && router_transport

package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"testing"
)

func validProfile(t *testing.T) string {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`mixed-port: 7890
proxies:
  - name: node
    type: vless
    server: 127.0.0.1
    port: 443
    uuid: 11111111-1111-4111-8111-111111111111
    network: tcp
    tls: true
    servername: example.com
    reality-opts:
      public-key: %s
      short-id: "0123456789abcdef"
    flow: xtls-rprx-vision
rules:
  - MATCH,node
`, base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()))
}

func TestProfile(t *testing.T) {
	cfg, err := parseProfile(validProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	proxies, rules, err := cfg.compile()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || len(proxies) != 3 || !proxies["node"].(*microProxy).reality.SupportX25519MLKEM768 {
		t.Fatal("invalid compiled profile or missing ML-KEM default")
	}
}

func TestRejectInvalidProfile(t *testing.T) {
	for _, value := range []string{
		"ipv6: true\nmixed-port: 7890\nrules: [MATCH, DIRECT]",
		"mixed-port: 7890\nexternal-controller: 0.0.0.0:9090",
		"mixed-port: 7890\nrules: [DOMAIN,example.com,DIRECT]",
		"mixed-port: 7890\nmax-tcp-connections: 129",
	} {
		cfg, err := parseProfile(value)
		if err == nil {
			_, _, err = cfg.compile()
		}
		if err == nil {
			t.Fatalf("invalid profile accepted: %s", value)
		}
	}
}
