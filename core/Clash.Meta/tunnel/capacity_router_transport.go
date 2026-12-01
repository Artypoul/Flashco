//go:build router_transport

package tunnel

import "github.com/metacubex/mihomo/component/nat"

const (
	queueCapacity  = 16
	senderCapacity = 4
	minUDPWorkers  = 1
)

func newNATTable() *nat.Table { return nat.NewLimited(64) }
