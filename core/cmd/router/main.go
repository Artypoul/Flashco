//go:build linux && router_micro

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/metacubex/mihomo/adapter/inbound"
	"github.com/metacubex/mihomo/component/process"
	"github.com/metacubex/mihomo/config"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/listener/mixed"
	"github.com/metacubex/mihomo/listener/socks"
	"github.com/metacubex/mihomo/listener/tproxy"
	"github.com/metacubex/mihomo/tunnel"
)

var version = "dev"

const maxConfigBytes = 1 << 20

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "flashco-router:", err)
		os.Exit(1)
	}
}

func run() error {
	home := flag.String("d", "/etc/flashco", "state directory")
	path := flag.String("f", "", "configuration file (defaults to config.yaml in state directory)")
	check := flag.Bool("t", false, "validate configuration without listening")
	showVersion := flag.Bool("v", false, "show version")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	if *showVersion {
		fmt.Printf("Flashco Router Micro %s %s/%s %s\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return nil
	}
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(1)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(24 << 20)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	dir, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	if *path == "" {
		*path = filepath.Join(dir, "config.yaml")
	}
	filename, err := filepath.Abs(*path)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	C.SetHomeDir(dir)
	C.SetConfig(filename)
	C.MihomoName = "flashco-router"
	C.Version = version

	cfg, err := loadConfig(filename)
	if err != nil {
		return err
	}
	if *check {
		fmt.Println("configuration valid")
		return nil
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)
	executor.ApplyConfig(cfg, true)
	defer executor.Shutdown()

	listeners, err := openListeners(cfg.General)
	if err != nil {
		return err
	}
	defer closeListeners(listeners)
	<-stop
	return nil
}

func loadConfig(path string) (*config.Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxConfigBytes {
		return nil, errors.New("configuration must be between 1 byte and 1 MiB")
	}
	raw, err := config.UnmarshalRawConfig(data)
	if err != nil {
		return nil, err
	}
	if err = prepare(raw); err != nil {
		return nil, err
	}
	return config.ParseRawConfig(raw)
}

func prepare(raw *config.RawConfig) error {
	if raw.Tun.Enable || raw.IPTables.Enable || raw.GeoAutoUpdate ||
		len(raw.Listeners) != 0 || len(raw.RuleProvider) != 0 ||
		len(raw.ProxyProvider) != 0 || len(raw.SubRules) != 0 || len(raw.Tunnels) != 0 {
		return errors.New("Micro supports static profiles and externally managed firewall only")
	}
	if raw.ExternalController != "" || raw.ExternalControllerTLS != "" ||
		raw.ExternalControllerUnix != "" || raw.ExternalControllerPipe != "" {
		return errors.New("external controller is disabled in Micro")
	}
	if len(raw.Proxy) > 32 || len(raw.ProxyGroup) > 16 || len(raw.Rule) > 512 {
		return errors.New("profile exceeds Micro limits (32 nodes, 16 groups, 512 rules)")
	}
	for _, rule := range raw.Rule {
		upper := strings.ToUpper(rule)
		for _, kind := range []string{"GEOIP", "GEOSITE", "IP-ASN", "RULE-SET", "PROCESS-"} {
			if strings.Contains(upper, kind) {
				return fmt.Errorf("rule type %s is disabled in Micro", kind)
			}
		}
	}
	if raw.MixedPort < 0 || raw.MixedPort > 65535 ||
		raw.TProxyPort < 0 || raw.TProxyPort > 65535 ||
		(raw.MixedPort == 0 && raw.TProxyPort == 0) ||
		(raw.MixedPort != 0 && raw.MixedPort == raw.TProxyPort) {
		return errors.New("configure distinct valid mixed-port and/or tproxy-port")
	}
	if raw.Port != 0 || raw.SocksPort != 0 || raw.RedirPort != 0 || raw.TuicServer.Enable ||
		raw.ShadowSocksConfig != "" || raw.VmessConfig != "" {
		return errors.New("only mixed-port and tproxy-port listeners are supported")
	}
	applyRealityDefaults(raw.Proxy)
	raw.FindProcessMode = process.FindProcessOff
	raw.GlobalUA = "Flashco-Router/" + version
	raw.TCPConcurrent = false
	raw.Profile.StoreSelected = false
	if raw.DNS.CacheMaxSize <= 0 || raw.DNS.CacheMaxSize > 512 {
		raw.DNS.CacheMaxSize = 512
	}
	raw.DNS.FallbackFilter.GeoIP = false
	if len(raw.DNS.FallbackFilter.GeoSite) != 0 || raw.DNS.EnhancedMode == C.DNSFakeIP {
		return errors.New("geosite fallback and fake-ip DNS are disabled in Micro")
	}
	return nil
}

func closeListeners(listeners []io.Closer) {
	for _, l := range listeners {
		_ = l.Close()
	}
}

func openListeners(g *config.General) ([]io.Closer, error) {
	inbound.SetSkipAuthPrefixes(g.SkipAuthPrefixes)
	inbound.SetAllowedIPs(g.LanAllowedIPs)
	inbound.SetDisAllowedIPs(g.LanDisAllowedIPs)
	var listeners []io.Closer
	add := func(l io.Closer, err error) error {
		if err != nil {
			closeListeners(listeners)
			return err
		}
		listeners = append(listeners, l)
		return nil
	}
	if g.MixedPort != 0 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(g.MixedPort))
		if err := add(mixed.New(addr, tunnel.Tunnel)); err != nil {
			return nil, err
		}
		if err := add(socks.NewUDP(addr, tunnel.Tunnel)); err != nil {
			return nil, err
		}
	}
	if g.TProxyPort != 0 {
		addr := net.JoinHostPort("0.0.0.0", strconv.Itoa(g.TProxyPort))
		if err := add(tproxy.New(addr, tunnel.Tunnel)); err != nil {
			return nil, err
		}
		if err := add(tproxy.NewUDP(addr, tunnel.Tunnel)); err != nil {
			return nil, err
		}
	}
	return listeners, nil
}

func applyRealityDefaults(proxies []map[string]any) {
	for _, proxy := range proxies {
		if proxy["type"] != "vless" {
			continue
		}
		options, ok := proxy["reality-opts"].(map[string]any)
		if !ok {
			continue
		}
		if _, exists := options["support-x25519mlkem768"]; !exists {
			options["support-x25519mlkem768"] = true
		}
	}
}
