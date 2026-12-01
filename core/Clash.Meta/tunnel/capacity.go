//go:build !router_transport

package tunnel

import "github.com/metacubex/mihomo/component/nat"

const (
	queueCapacity  = 64
	senderCapacity = 128
	minUDPWorkers  = 4
)

func newNATTable() *nat.Table { return nat.New() }
