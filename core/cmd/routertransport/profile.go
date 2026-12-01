//go:build linux && router_transport

package main

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/gofrs/uuid/v5"
	tlsC "github.com/metacubex/mihomo/component/tls"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/transport/vless"
	"go.yaml.in/yaml/v3"
)

const maxConfigBytes = 1 << 20

type toggle struct {
	Enable bool `yaml:"enable"`
}

type profile struct {
	MixedPort       int          `yaml:"mixed-port"`
	TProxyPort      int          `yaml:"tproxy-port"`
	MaxTCP          int          `yaml:"max-tcp-connections"`
	RoutingMark     int          `yaml:"routing-mark"`
	IPv6            bool         `yaml:"ipv6"`
	Mode            string       `yaml:"mode"`
	LogLevel        log.LogLevel `yaml:"log-level"`
	FindProcessMode string       `yaml:"find-process-mode"`
	AllowLAN        bool         `yaml:"allow-lan"`
	GeoAutoUpdate   bool         `yaml:"geo-auto-update"`
	DNS             toggle       `yaml:"dns"`
	Tun             toggle       `yaml:"tun"`
	IPTables        toggle       `yaml:"iptables"`
	Proxies         []nodeConfig `yaml:"proxies"`
	Groups          []groupConfig `yaml:"proxy-groups"`
	Rules           []string     `yaml:"rules"`
}

type realityOptions struct {
	PublicKey string `yaml:"public-key"`
	ShortID   string `yaml:"short-id"`
	MLKEM     *bool  `yaml:"support-x25519mlkem768"`
}

type nodeConfig struct {
	Name              string         `yaml:"name"`
	Type              string         `yaml:"type"`
	Server            string         `yaml:"server"`
	Port              int            `yaml:"port"`
	UUID              string         `yaml:"uuid"`
	Network           string         `yaml:"network"`
	TLS               bool           `yaml:"tls"`
	ServerName        string         `yaml:"servername"`
	ClientFingerprint string         `yaml:"client-fingerprint"`
	Flow              string         `yaml:"flow"`
	UDP               *bool          `yaml:"udp"`
	PacketEncoding    string         `yaml:"packet-encoding"`
	Encryption        string         `yaml:"encryption"`
	SkipCertVerify    bool           `yaml:"skip-cert-verify"`
	Reality           realityOptions `yaml:"reality-opts"`
}

type groupConfig struct {
	Name    string   `yaml:"name"`
	Type    string   `yaml:"type"`
	Proxies []string `yaml:"proxies"`
}

func loadProfile(path string) (*profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxConfigBytes {
		return nil, errors.New("configuration must be between 1 byte and 1 MiB")
	}
	return parseProfile(string(data))
}

func parseProfile(data string) (*profile, error) {
	cfg := &profile{MaxTCP: 64, Mode: "rule", LogLevel: log.WARNING, FindProcessMode: "off"}
	dec := yaml.NewDecoder(strings.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("only one YAML document is supported")
	}
	return cfg, nil
}

func (cfg *profile) compile() (map[string]C.Proxy, []C.Rule, error) {
	if cfg.IPv6 || cfg.AllowLAN || cfg.GeoAutoUpdate || cfg.DNS.Enable || cfg.Tun.Enable || cfg.IPTables.Enable ||
		cfg.Mode != "rule" || cfg.FindProcessMode != "off" {
		return nil, nil, errors.New("only IPv4 static rule profiles and externally managed firewall/DNS are supported")
	}
	if cfg.MixedPort < 0 || cfg.MixedPort > 65535 || cfg.TProxyPort < 0 || cfg.TProxyPort > 65535 ||
		(cfg.MixedPort == 0 && cfg.TProxyPort == 0) || (cfg.MixedPort != 0 && cfg.MixedPort == cfg.TProxyPort) {
		return nil, nil, errors.New("configure distinct valid mixed-port and/or tproxy-port")
	}
	if cfg.MaxTCP < 1 || cfg.MaxTCP > 128 || cfg.RoutingMark < 0 || len(cfg.Proxies) > 32 ||
		len(cfg.Groups) > 16 || len(cfg.Rules) == 0 || len(cfg.Rules) > 512 {
		return nil, nil, errors.New("profile resource limits exceeded")
	}
	proxies := map[string]C.Proxy{
		"DIRECT": newSimpleProxy("DIRECT", C.Direct, cfg.RoutingMark),
		"REJECT": newSimpleProxy("REJECT", C.Reject, cfg.RoutingMark),
	}
	for _, spec := range cfg.Proxies {
		if spec.Name == "" || proxies[spec.Name] != nil {
			return nil, nil, errors.New("empty or duplicate proxy name")
		}
		node, err := spec.compile(cfg.RoutingMark)
		if err != nil {
			return nil, nil, fmt.Errorf("proxy %q: %w", spec.Name, err)
		}
		proxies[spec.Name] = node
	}
	for _, g := range cfg.Groups {
		if g.Name == "" || proxies[g.Name] != nil || len(g.Proxies) == 0 || len(g.Proxies) > 32 {
			return nil, nil, errors.New("invalid or duplicate proxy group")
		}
		kind := C.Selector
		switch g.Type {
		case "fallback":
			kind = C.Fallback
		case "select":
		default:
			return nil, nil, fmt.Errorf("unsupported group type %q", g.Type)
		}
		group := newSimpleProxy(g.Name, kind, cfg.RoutingMark)
		seen := map[string]bool{}
		for _, name := range g.Proxies {
			node, ok := proxies[name].(*microProxy)
			if !ok || node.kind != C.Vless || seen[name] {
				return nil, nil, errors.New("groups require distinct static VLESS nodes")
			}
			seen[name] = true
			group.members = append(group.members, node)
		}
		proxies[g.Name] = group
	}
	rules := make([]C.Rule, 0, len(cfg.Rules))
	for i, line := range cfg.Rules {
		rule, err := parseRule(line)
		if err != nil {
			return nil, nil, err
		}
		if proxies[rule.target] == nil || (rule.kind == C.MATCH) != (i == len(cfg.Rules)-1) {
			return nil, nil, errors.New("rules must reference known proxies and end with exactly one MATCH")
		}
		rules = append(rules, rule)
	}
	return proxies, rules, nil
}

func (n nodeConfig) compile(mark int) (*microProxy, error) {
	if n.Type != "vless" || n.Server == "" || n.ServerName == "" || n.Port < 1 || n.Port > 65535 ||
		!n.TLS || n.SkipCertVerify || (n.Network != "" && n.Network != "tcp" && n.Network != "raw") ||
		(n.Flow != "" && n.Flow != vless.XRV) || (n.Encryption != "" && n.Encryption != "none") ||
		(n.PacketEncoding != "" && n.PacketEncoding != "xudp") || (n.UDP != nil && !*n.UDP) {
		return nil, errors.New("expected VLESS RAW/TCP + authenticated REALITY with XUDP")
	}
	if _, err := uuid.FromString(n.UUID); err != nil {
		return nil, errors.New("invalid VLESS UUID")
	}
	keyBytes, err := base64.RawURLEncoding.DecodeString(n.Reality.PublicKey)
	if err != nil || len(keyBytes) != 32 || strings.Trim(string(keyBytes), "\x00") == "" {
		return nil, errors.New("invalid REALITY public key")
	}
	key, err := ecdh.X25519().NewPublicKey(keyBytes)
	if err != nil {
		return nil, errors.New("invalid REALITY public key")
	}
	short, err := hex.DecodeString(n.Reality.ShortID)
	if err != nil || len(short) > 8 {
		return nil, errors.New("invalid REALITY short ID")
	}
	reality := tlsC.RealityConfig{PublicKey: key, SupportX25519MLKEM768: n.Reality.MLKEM == nil || *n.Reality.MLKEM}
	copy(reality.ShortID[:], short)
	fp := n.ClientFingerprint
	if fp == "" {
		fp = "chrome"
	}
	fingerprint, ok := tlsC.GetFingerprint(fp)
	if !ok {
		return nil, errors.New("invalid REALITY client fingerprint")
	}
	var addons *vless.Addons
	if n.Flow != "" {
		addons = &vless.Addons{Flow: n.Flow}
	}
	client, err := vless.NewClient(n.UUID, addons)
	if err != nil {
		return nil, err
	}
	proxy := newSimpleProxy(n.Name, C.Vless, mark)
	proxy.addr = net.JoinHostPort(n.Server, strconv.Itoa(n.Port))
	proxy.sni = n.ServerName
	proxy.reality = reality
	proxy.fingerprint = fingerprint
	proxy.client = client
	return proxy, nil
}

type microRule struct {
	kind      C.RuleType
	payload   string
	target    string
	prefix    netip.Prefix
	noResolve bool
}

func parseRule(line string) (microRule, error) {
	p := strings.Split(line, ",")
	for i := range p {
		p[i] = strings.TrimSpace(p[i])
	}
	if len(p) == 2 && p[0] == "MATCH" && p[1] != "" {
		return microRule{kind: C.MATCH, target: p[1]}, nil
	}
	if len(p) < 3 || len(p) > 4 || p[1] == "" || p[2] == "" ||
		(len(p) == 4 && p[3] != "no-resolve") {
		return microRule{}, errors.New("invalid routing rule")
	}
	r := microRule{payload: p[1], target: p[2], noResolve: len(p) == 4}
	switch p[0] {
	case "DOMAIN":
		r.kind = C.Domain
	case "DOMAIN-SUFFIX":
		r.kind = C.DomainSuffix
	case "IP-CIDR":
		r.kind = C.IPCIDR
	case "SRC-IP-CIDR":
		r.kind = C.SrcIPCIDR
	default:
		return microRule{}, fmt.Errorf("unsupported rule type %q", p[0])
	}
	if r.kind == C.IPCIDR || r.kind == C.SrcIPCIDR {
		prefix, err := netip.ParsePrefix(r.payload)
		if err != nil || !prefix.Addr().Is4() {
			return microRule{}, errors.New("invalid IPv4 prefix")
		}
		r.prefix = prefix.Masked()
	}
	return r, nil
}

func (r microRule) RuleType() C.RuleType { return r.kind }
func (r microRule) Adapter() string     { return r.target }
func (r microRule) Payload() string     { return r.payload }
func (r microRule) ProviderNames() []string { return nil }

func (r microRule) Match(m *C.Metadata, helper C.RuleMatchHelper) (bool, string) {
	host := strings.ToLower(strings.TrimSuffix(m.RuleHost(), "."))
	value := strings.ToLower(strings.TrimSuffix(r.payload, "."))
	switch r.kind {
	case C.MATCH:
		return true, r.target
	case C.Domain:
		return host == value, r.target
	case C.DomainSuffix:
		return host == value || strings.HasSuffix(host, "."+value), r.target
	case C.IPCIDR:
		if !m.DstIP.IsValid() && !r.noResolve && helper.ResolveIP != nil {
			helper.ResolveIP()
		}
		return r.prefix.Contains(m.DstIP.Unmap()), r.target
	case C.SrcIPCIDR:
		return r.prefix.Contains(m.SrcIP.Unmap()), r.target
	default:
		return false, r.target
	}
}
