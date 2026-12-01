//go:build linux && router_transport

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	N "github.com/metacubex/mihomo/common/net"
	"github.com/metacubex/mihomo/common/utils"
	"github.com/metacubex/mihomo/component/loopback"
	tlsC "github.com/metacubex/mihomo/component/tls"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/transport/vless"
	vmessSing "github.com/metacubex/sing-vmess"
	M "github.com/metacubex/sing/common/metadata"
	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

type microProxy struct {
	name        string
	addr        string
	sni         string
	kind        C.AdapterType
	dialer      net.Dialer
	reality     tlsC.RealityConfig
	fingerprint tlsC.UClientHelloID
	client      *vless.Client
	members     []*microProxy
}

var _ C.Proxy = (*microProxy)(nil)

func newSimpleProxy(name string, kind C.AdapterType, mark int) *microProxy {
	p := &microProxy{name: name, kind: kind, dialer: net.Dialer{KeepAlive: 30 * time.Second}}
	if mark != 0 {
		p.dialer.Control = func(_, _ string, conn syscall.RawConn) error {
			var socketErr error
			err := conn.Control(func(fd uintptr) {
				socketErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, mark)
			})
			return errors.Join(err, socketErr)
		}
	}
	return p
}

func (p *microProxy) Name() string                  { return p.name }
func (p *microProxy) Addr() string                  { return p.addr }
func (p *microProxy) Type() C.AdapterType            { return p.kind }
func (p *microProxy) SupportUDP() bool               { return true }
func (p *microProxy) SupportUOT() bool               { return p.kind == C.Vless }
func (p *microProxy) ProxyInfo() C.ProxyInfo          { return C.ProxyInfo{XUDP: p.kind == C.Vless} }
func (p *microProxy) Adapter() C.ProxyAdapter        { return p }
func (p *microProxy) IsL3Protocol(*C.Metadata) bool  { return p.kind == C.Direct }
func (p *microProxy) Unwrap(*C.Metadata, bool) C.Proxy { return nil }
func (p *microProxy) Close() error                  { return nil }
func (p *microProxy) AliveForTestUrl(string) bool     { return false }
func (p *microProxy) DelayHistory() []C.DelayHistory  { return nil }
func (p *microProxy) ExtraDelayHistories() map[string]C.ProxyState { return nil }
func (p *microProxy) LastDelayForTestUrl(string) uint16 { return 65535 }

func (p *microProxy) URLTest(context.Context, string, utils.IntRanges[uint16]) (uint16, error) {
	return 0, C.ErrNotSupport
}

func (p *microProxy) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"name": p.name, "type": p.kind.String()})
}

func (p *microProxy) stream(ctx context.Context, metadata *C.Metadata, udp bool) (net.Conn, error) {
	raw, err := p.dialer.DialContext(ctx, "tcp4", p.addr)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	conn, err := tlsC.GetRealityConn(ctx, raw, p.fingerprint, p.sni, &p.reality)
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("REALITY handshake: %w", err)
	}
	dst, err := destination(metadata, udp)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	stream, err := p.client.StreamConn(conn, dst)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return stream, nil
}

func destination(m *C.Metadata, udp bool) (*vless.DstAddr, error) {
	dst := &vless.DstAddr{UDP: udp, Mux: udp, Port: m.DstPort}
	if m.DstPort == 0 {
		return nil, errors.New("missing destination port")
	}
	if udp {
		return dst, nil
	}
	if m.Host != "" {
		if len(m.Host) > 255 {
			return nil, errors.New("invalid destination hostname")
		}
		dst.AddrType = vless.AtypDomainName
		dst.Addr = append([]byte{byte(len(m.Host))}, m.Host...)
	} else if m.DstIP.Unmap().Is4() {
		dst.AddrType = vless.AtypIPv4
		dst.Addr = m.DstIP.Unmap().AsSlice()
	} else {
		return nil, errors.New("IPv4 destination required")
	}
	return dst, nil
}

func (p *microProxy) DialContext(ctx context.Context, metadata *C.Metadata) (C.Conn, error) {
	var conn net.Conn
	var err error
	switch p.kind {
	case C.Reject:
		return nil, loopback.ErrReject
	case C.Direct:
		conn, err = p.dialer.DialContext(ctx, "tcp4", metadata.RemoteAddress())
	case C.Vless:
		conn, err = p.stream(ctx, metadata, false)
	case C.Selector, C.Fallback:
		var last error
		for i, member := range p.members {
			if i != 0 && p.kind == C.Selector {
				break
			}
			c, e := member.DialContext(ctx, metadata)
			if e == nil {
				c.AppendToChains(p)
				return c, nil
			}
			last = e
			if ctx.Err() != nil {
				break
			}
		}
		return nil, errors.Join(C.ErrNotSupport, last)
	default:
		return nil, C.ErrNotSupport
	}
	if err != nil {
		return nil, err
	}
	return &microConn{ExtendedConn: N.NewDeadlineConn(conn), connChain: p.chain()}, nil
}

func resolveUDP(ctx context.Context, metadata *C.Metadata) error {
	if metadata.DstIP.Unmap().Is4() {
		metadata.DstIP = metadata.DstIP.Unmap()
		return nil
	}
	if metadata.Host == "" {
		return errors.New("IPv4 UDP destination required")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", metadata.Host)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return errors.New("no IPv4 destination")
	}
	metadata.DstIP = ips[0].Unmap()
	return nil
}

func (p *microProxy) ListenPacketContext(ctx context.Context, metadata *C.Metadata) (C.PacketConn, error) {
	if p.kind == C.Reject {
		return nil, loopback.ErrReject
	}
	if p.kind == C.Fallback || p.kind == C.Selector {
		var last error
		for i, member := range p.members {
			if i != 0 && p.kind == C.Selector {
				break
			}
			pc, err := member.ListenPacketContext(ctx, metadata)
			if err == nil {
				pc.AppendToChains(p)
				return pc, nil
			}
			last = err
			if ctx.Err() != nil {
				break
			}
		}
		return nil, errors.Join(C.ErrNotSupport, last)
	}
	if err := resolveUDP(ctx, metadata); err != nil {
		return nil, err
	}
	var pc net.PacketConn
	var err error
	switch p.kind {
	case C.Direct:
		lc := net.ListenConfig{Control: p.dialer.Control}
		pc, err = lc.ListenPacket(ctx, "udp4", "0.0.0.0:0")
	case C.Vless:
		var conn net.Conn
		conn, err = p.stream(ctx, metadata, true)
		if err == nil {
			var globalID [8]byte
			if metadata.SourceValid() {
				globalID = utils.GlobalID(metadata.SourceAddress())
			}
			pc = N.NewThreadSafePacketConn(vmessSing.NewXUDPConn(conn, globalID, M.SocksaddrFromNet(metadata.UDPAddr())))
		}
	default:
		return nil, C.ErrNotSupport
	}
	if err != nil {
		return nil, err
	}
	epc := N.NewEnhancePacketConn(pc)
	if p.kind == C.Vless {
		epc = N.NewDeadlineEnhancePacketConn(epc)
	}
	return &microPacketConn{EnhancePacketConn: epc, connChain: p.chain()}, nil
}

type connChain struct {
	names  C.Chain
	remote string
}

func (p *microProxy) chain() connChain {
	return connChain{names: C.Chain{p.name}, remote: p.addr}
}

func (c *connChain) Chains() C.Chain         { return c.names }
func (c *connChain) ProviderChains() C.Chain { return nil }
func (c *connChain) RemoteDestination() string { return c.remote }
func (c *connChain) AppendToChains(p C.ProxyAdapter) {
	c.names = append(c.names, p.Name())
}

type microConn struct {
	N.ExtendedConn
	connChain
}

func (c *microConn) Upstream() any           { return c.ExtendedConn }
func (c *microConn) ReaderReplaceable() bool { return true }
func (c *microConn) WriterReplaceable() bool { return true }

type microPacketConn struct {
	N.EnhancePacketConn
	connChain
}

func (c *microPacketConn) Upstream() any           { return c.EnhancePacketConn }
func (c *microPacketConn) ReaderReplaceable() bool { return true }
func (c *microPacketConn) WriterReplaceable() bool { return true }
func (c *microPacketConn) ResolveUDP(ctx context.Context, metadata *C.Metadata) error {
	return resolveUDP(ctx, metadata)
}

type systemResolver struct{}

func (systemResolver) LookupIP(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
}
func (systemResolver) LookupIPv4(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
}
func (systemResolver) LookupIPv6(context.Context, string) ([]netip.Addr, error) {
	return nil, errors.New("IPv6 disabled")
}
func (systemResolver) ResolveECH(context.Context, string) ([]byte, error) {
	return nil, C.ErrNotSupport
}
func (systemResolver) ExchangeContext(context.Context, *dns.Msg) (*dns.Msg, error) {
	return nil, C.ErrNotSupport
}
func (systemResolver) Invalid() bool { return false }
func (systemResolver) ClearCache() {}
func (systemResolver) ResetConnection() {}
