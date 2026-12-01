//go:build linux && router_transport

package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"syscall"

	"github.com/metacubex/mihomo/adapter/inbound"
	"github.com/metacubex/mihomo/component/process"
	"github.com/metacubex/mihomo/component/resolver"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/listener/mixed"
	"github.com/metacubex/mihomo/listener/socks"
	"github.com/metacubex/mihomo/listener/tproxy"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "flashco-router:", err)
		os.Exit(1)
	}
}

func run() error {
	home := flag.String("d", "/etc/flashco", "state directory")
	filename := flag.String("f", "", "configuration file")
	check := flag.Bool("t", false, "validate configuration without listening")
	showVersion := flag.Bool("v", false, "show version")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument")
	}
	if *showVersion {
		fmt.Printf("Flashco Router Transport %s %s/%s %s\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return nil
	}
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(1)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(16 << 20)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	dir, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	if *filename == "" {
		*filename = filepath.Join(dir, "config.yaml")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	C.SetHomeDir(dir)
	C.MihomoName = "flashco-router"
	C.Version = version

	cfg, err := loadProfile(*filename)
	if err != nil {
		return err
	}
	proxies, rules, err := cfg.compile()
	if err != nil {
		return err
	}
	if *check {
		fmt.Println("configuration valid")
		return nil
	}
	log.SetLevel(cfg.LogLevel)
	resolver.DisableIPv6 = true
	resolver.SystemResolver = systemResolver{}
	tunnel.SetFindProcessMode(process.FindProcessOff)
	tunnel.SetMode(tunnel.Rule)
	tunnel.UpdateProxies(proxies, nil)
	tunnel.UpdateRules(rules, nil, nil)
	tunnel.OnRunning()
	defer tunnel.OnSuspend()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)

	limited := &boundedTunnel{Tunnel: tunnel.Tunnel, slots: make(chan struct{}, cfg.MaxTCP)}
	listeners, err := openListeners(cfg, limited)
	if err != nil {
		return err
	}
	defer closeListeners(listeners)
	<-stop
	return nil
}

type boundedTunnel struct {
	C.Tunnel
	slots chan struct{}
}

func (t *boundedTunnel) HandleTCPConn(conn net.Conn, metadata *C.Metadata) {
	select {
	case t.slots <- struct{}{}:
		defer func() { <-t.slots }()
		t.Tunnel.HandleTCPConn(conn, metadata)
	default:
		_ = conn.Close()
	}
}

func closeListeners(listeners []io.Closer) {
	for _, l := range listeners {
		_ = l.Close()
	}
}

func openListeners(cfg *profile, t C.Tunnel) ([]io.Closer, error) {
	inbound.SetAllowedIPs([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	inbound.SetDisAllowedIPs(nil)
	inbound.SetSkipAuthPrefixes(nil)
	var listeners []io.Closer
	add := func(l io.Closer, err error) error {
		if err != nil {
			closeListeners(listeners)
			return err
		}
		listeners = append(listeners, l)
		return nil
	}
	if cfg.MixedPort != 0 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.MixedPort))
		if err := add(mixed.New(addr, t)); err != nil {
			return nil, err
		}
		if err := add(socks.NewUDP(addr, t)); err != nil {
			return nil, err
		}
	}
	if cfg.TProxyPort != 0 {
		addr := net.JoinHostPort("0.0.0.0", strconv.Itoa(cfg.TProxyPort))
		if err := add(tproxy.New(addr, t)); err != nil {
			return nil, err
		}
		if err := add(tproxy.NewUDP(addr, t)); err != nil {
			return nil, err
		}
	}
	return listeners, nil
}
